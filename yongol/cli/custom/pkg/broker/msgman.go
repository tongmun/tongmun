package broker

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5/pgxpool"

	"tongmun/internal/apikey"
	"tongmun/internal/async"
)

const recheck = 500 * time.Millisecond
const forwardedCert = "X-Tongmun-Client-Cert"

var errMsgman = errors.New("MsgMan 연결 또는 응답을 확인하지 못했습니다")

type msgmanGateway struct {
	url   string
	roots *x509.CertPool
	cert  tls.Certificate
}

func msgmanSettings(secure bool) (*msgmanGateway, error) {
	dest, ca, crt, key := os.Getenv("TONGMUN_MSGMAN_URL"), os.Getenv("TONGMUN_MSGMAN_CA"), os.Getenv("TONGMUN_MSGMAN_CERT"), os.Getenv("TONGMUN_MSGMAN_KEY")
	if dest == "" && ca == "" && crt == "" && key == "" {
		return nil, nil
	}
	u, err := url.Parse(dest)
	if !secure || err != nil || u.Scheme != "wss" || u.Hostname() == "" || u.User != nil || u.Path != "/ws" || u.RawPath != "" || strings.ContainsAny(dest, "?#") {
		return nil, errMsgman
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 {
		return nil, errMsgman
	}
	trust, err := os.ReadFile(ca)
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(trust) {
		return nil, errMsgman
	}
	pair, err := tls.LoadX509KeyPair(crt, key)
	if err != nil {
		return nil, errMsgman
	}
	return &msgmanGateway{dest, roots, pair}, nil
}

// 서버 신뢰와 게이트웨이 자격을 따로 검증한다. 리다이렉트나 환경 프록시로 신원을 넘기지 않는다.
func (g *msgmanGateway) dial(ctx context.Context, h http.Header) (*websocket.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var asked atomic.Bool
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: g.roots, GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { asked.Store(true); return &g.cert, nil }}
	// mTLS를 요청하지 않은 서버에는 원 인증서를 담은 HTTP 헤더도 넘기지 않는다.
	tr := &http.Transport{DisableKeepAlives: true, DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		d := tls.Dialer{Config: tlsConfig}
		conn, err := d.DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		if !asked.Load() {
			conn.Close()
			return nil, errMsgman
		}
		return conn, nil
	}}
	client := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	conn, _, err := websocket.Dial(ctx, g.url, &websocket.DialOptions{HTTPClient: client, HTTPHeader: h})
	if err != nil {
		return nil, errMsgman
	}
	conn.SetReadLimit(maxSize)
	return conn, nil
}

// deskLife는 키 전용 연결 하나의 수명이다. 요청을 받은 때부터 승인과 중계를 합쳐 센다.
const deskLife = 60 * time.Second

// desk는 8444의 키 전용 연결이다. 브라우저 세션과 기기 인증서는 여기서 받지 않는다.
// 업그레이드와 닫기는 hub가 맡는다. 키는 승인할 때 헤더에서 지우고 hub의 사실에는 아무 신원도 넣지 않는다.
func (g *msgmanGateway) desk(hub *async.Hub, life context.Context, db *pgxpool.Pool, w http.ResponseWriter, r *http.Request) {
	deadline := time.Now().Add(deskLife)
	w.Header().Set("Cache-Control", "no-store")
	if r.TLS == nil || len(r.TLS.PeerCertificates) > 0 || r.Method != "GET" || r.ProtoMajor != 1 || r.ProtoMinor != 1 || r.URL.RequestURI() != "/ws" || !proxyWebSocket(r.Header) || len(r.Header.Values("Origin")) > 0 || len(r.Header.Values("Cookie")) > 0 || r.ContentLength != 0 || len(r.TransferEncoding) > 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var a credential
	var instance string
	var inner *websocket.Conn
	leave := func() {}
	// 승인한 뒤 업그레이드에 실패하면 중계 함수가 불리지 않는다. 자리와 안쪽 연결은 여기서 놓는다.
	defer func() {
		if inner != nil {
			inner.CloseNow()
		}
		leave()
	}()
	authorize := func(req *http.Request, _ map[string]any) error {
		key, ok := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
		r.Header.Del("Authorization")
		req.Header.Del("Authorization")
		hash, valid := apikey.Hash(key)
		if !ok || !valid {
			return &async.Refusal{Status: 401, Code: "unauthorized"}
		}
		a = credential{hash: hash}
		// hub가 정한 승인 시한이 더 짧으면 그것이 먼저 끝난다.
		ctx, cancel := context.WithDeadline(req.Context(), deadline)
		defer cancel()
		stop := context.AfterFunc(life, cancel)
		defer stop()
		unavailable := &async.Refusal{Status: 503, Code: "unavailable"}
		id, err := a.initial(ctx, db)
		if err != nil {
			return unavailable
		}
		if id == "" || a.principal == "" {
			return &async.Refusal{Status: 401, Code: "unauthorized"}
		}
		if g == nil {
			return unavailable
		}
		d := opened.Load()
		if d == nil {
			return unavailable
		}
		a.lease = &roleLease{trace: requestTrace(r.Context())}
		if err := d.roles.connect(ctx, id, a); err != nil {
			return err
		}
		if !d.waits.enter(id) {
			return &async.Refusal{Status: 429, Code: "rate_limit_exceeded"}
		}
		instance, leave = id, func() { d.waits.leave(id) }
		h := http.Header{}
		h.Set(traceHeader, a.lease.trace)
		for name, value := range map[string]string{"Instance": id, "Principal": a.principal, "Revision": a.revision} {
			h.Set("X-Tongmun-"+name, base64.RawURLEncoding.EncodeToString([]byte(value)))
		}
		conn, err := g.dial(ctx, h)
		if err != nil {
			return unavailable
		}
		inner = conn
		return nil
	}
	// 중계의 맥락은 hub의 것이다. 승인의 맥락이 끝나도 이어지고, 남은 수명과 hub의 종료가 끝낸다.
	hub.ServeBearerRelay(w, r, maxSize, authorize, func(ctx context.Context, _ async.Client, outer *websocket.Conn) error {
		ctx, cancel := context.WithDeadline(ctx, deadline)
		defer cancel()
		return bridge(ctx, db, a, instance, outer, inner)
	})
}

// bridge는 본문을 해석하지 않는다. 양방향을 각각 한 메시지씩 전달하며 대기열을 두지 않는다.
func bridge(parent context.Context, db *pgxpool.Pool, a credential, instance string, outer, inner *websocket.Conn) (outcome error) {
	var running sync.WaitGroup
	defer running.Wait()
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	if a.lease == nil || !time.Now().Before(a.lease.until) {
		cancel()
		return errExpired
	}
	cutoff := time.AfterFunc(time.Until(a.lease.until), cancel)
	defer cutoff.Stop()
	defer cancel()
	defer func() {
		if outcome != nil {
			outer.Close(websocket.StatusInternalError, "MsgMan unavailable")
		}
	}()
	result := make(chan error, 2)
	copyMessages := func(src, dst *websocket.Conn) {
		defer running.Done()
		for {
			typ, data, err := src.Read(ctx)
			if err != nil {
				result <- err
				return
			}
			if !a.until.IsZero() && !time.Now().Before(a.until) {
				result <- errExpired
				return
			}
			write, done := context.WithTimeout(ctx, 10*time.Second)
			err = dst.Write(write, typ, data)
			done()
			if err != nil {
				result <- err
				return
			}
		}
	}
	running.Add(2)
	go copyMessages(inner, outer)
	go copyMessages(outer, inner)
	tick := time.NewTicker(recheck)
	defer tick.Stop()
	var expiry <-chan time.Time
	if !a.until.IsZero() {
		timer := time.NewTimer(time.Until(a.until))
		defer timer.Stop()
		expiry = timer.C
	}
	revoke := func() error {
		inner.CloseNow()
		outer.Close(websocket.StatusPolicyViolation, "authorization expired")
		return nil
	}
	for {
		select {
		case <-parent.Done():
			outer.Close(websocket.StatusGoingAway, "")
			return nil
		case <-expiry:
			return revoke()
		case <-tick.C:
			id, err := a.identity(ctx, db)
			if err != nil {
				return errMsgman
			}
			d := opened.Load()
			if id != instance || d == nil || !d.roles.current(ctx, a.lease, a.role(id, a.lease.action)) {
				return revoke()
			}
			cutoff.Reset(time.Until(a.lease.until))
		case err := <-result:
			if errors.Is(err, errExpired) || websocket.CloseStatus(err) == websocket.StatusPolicyViolation {
				return revoke()
			}
			if websocket.CloseStatus(err) == websocket.StatusNormalClosure {
				outer.Close(websocket.StatusNormalClosure, "")
				return nil
			}
			return errMsgman
		}
	}
}

var errExpired = errors.New("승인 만료")
