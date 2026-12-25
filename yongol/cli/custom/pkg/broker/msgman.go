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

// desk는 8444의 키 전용 연결이다. 브라우저 세션과 기기 인증서는 여기서 받지 않는다.
func (g *msgmanGateway) desk(life context.Context, db *pgxpool.Pool, w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.TLS == nil || len(r.TLS.PeerCertificates) > 0 || r.Method != "GET" || r.ProtoMajor != 1 || r.ProtoMinor != 1 || r.URL.RequestURI() != "/ws" || !proxyWebSocket(r.Header) || len(r.Header.Values("Origin")) > 0 || len(r.Header.Values("Cookie")) > 0 || r.ContentLength != 0 || len(r.TransferEncoding) > 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	hash, valid := apikey.Hash(key)
	ok = ok && len(r.Header.Values("Authorization")) == 1
	r.Header.Del("Authorization")
	if !ok || !valid {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	stop := context.AfterFunc(life, cancel)
	defer stop()
	a := credential{hash: hash}
	instance, err := a.initial(ctx, db)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	if instance == "" || a.principal == "" {
		w.WriteHeader(401)
		return
	}
	if g == nil {
		w.WriteHeader(503)
		return
	}
	d := opened.Load()
	if d == nil || !d.waits.enter(instance) {
		w.WriteHeader(429)
		return
	}
	defer d.waits.leave(instance)
	h := http.Header{}
	for name, value := range map[string]string{"Instance": instance, "Principal": a.principal, "Revision": a.revision} {
		h.Set("X-Tongmun-"+name, base64.RawURLEncoding.EncodeToString([]byte(value)))
	}
	inner, err := g.dial(ctx, h)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	defer inner.CloseNow()
	outer, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer outer.CloseNow()
	outer.SetReadLimit(maxSize)
	_ = bridge(ctx, db, a, instance, outer, inner)
}

// bridge는 본문을 해석하지 않는다. 양방향을 각각 한 메시지씩 전달하며 대기열을 두지 않는다.
func bridge(parent context.Context, db *pgxpool.Pool, a credential, instance string, outer, inner *websocket.Conn) (outcome error) {
	var running sync.WaitGroup
	defer running.Wait()
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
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
			if id != instance {
				return revoke()
			}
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
