package broker

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	tm "github.com/tangine/tangine/go/pkg/tangine"
	"tongmun/internal/tangdown/cli/services/policy"
)

func database(ctx context.Context) (*pgxpool.Pool, error) {
	if os.Getenv("PGDATABASE") == "" {
		return nil, errors.New("PGDATABASE를 지정하세요")
	}
	pool, e := pgxpool.New(ctx, "")
	if e != nil {
		return nil, errors.New("PostgreSQL 설정 오류")
	}
	c, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if setup(c, pool) != nil {
		pool.Close()
		return nil, errors.New("PostgreSQL 초기화 실패")
	}
	return pool, nil
}
func digest(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

type session struct {
	ws   *websocket.Conn
	done chan struct{}
}
type endpoint struct {
	db   *pgxpool.Pool
	mu   sync.Mutex
	live map[string]*session
}

func listen(raw string) (addr string, secure bool, err error) {
	u, e := url.Parse(raw)
	if e != nil || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Path != "/ws" || u.RawPath != "" || u.Port() == "" || net.ParseIP(u.Hostname()) == nil || (u.Scheme != "ws" && u.Scheme != "wss") {
		return "", false, errors.New("TONGMUN_URL에 ws[s]://IP:port/ws 지정 필요")
	}
	if u.Scheme == "ws" && !net.ParseIP(u.Hostname()).IsLoopback() {
		return "", false, errors.New("ws는 로컬 루프백에만 허용됩니다")
	}
	return u.Host, u.Scheme == "wss", nil
}

// running은 이 프로세스가 연 WebSocket 문이다. Open이 채우고 Wait가 끝을 기다린다.
var running struct {
	db    *pgxpool.Pool
	ended chan error
}

// Open은 저장소를 갖추고 WebSocket 문을 연 뒤 바로 돌아온다. https는 https 문도 열지를 알린다.
// 루프백 평문에서는 서버 인증서가 없으므로 https 문을 열지 않는다.
func Open(c tm.Context, b tm.Backing) error {
	addr, secure, e := listen(os.Getenv("TONGMUN_URL"))
	if e != nil {
		return e
	}
	ctx := tm.GoContext(c)
	s := &http.Server{Addr: addr, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192, ErrorLog: log.New(io.Discard, "", 0), BaseContext: func(net.Listener) context.Context { return ctx }}
	if secure {
		pem, e := os.ReadFile(os.Getenv("TONGMUN_CLIENT_CA"))
		roots := x509.NewCertPool()
		if e != nil || !roots.AppendCertsFromPEM(pem) {
			return errors.New("클라이언트 CA를 확인하세요")
		}
		cert, e := tls.LoadX509KeyPair(os.Getenv("TONGMUN_TLS_CERT"), os.Getenv("TONGMUN_TLS_KEY"))
		if e != nil {
			return errStart
		}
		s.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots, NextProtos: []string{"http/1.1"}}
	}
	db, e := database(ctx)
	if e != nil {
		return e
	}
	l, e := net.Listen("tcp", addr)
	if e != nil {
		db.Close()
		return errStart
	}
	s.Handler = &endpoint{db: db, live: map[string]*session{}}
	running.db, running.ended = db, make(chan error, 1)
	go func() { <-ctx.Done(); s.Close() }()
	go func() {
		var e error
		if secure {
			e = s.ServeTLS(l, "", "")
		} else {
			e = s.Serve(l)
		}
		if errors.Is(e, http.ErrServerClosed) {
			running.ended <- nil
			return
		}
		running.ended <- errors.New("WebSocket 문이 멈췄습니다")
		// https 문은 종료 신호로만 끝난다. 한 문만 남은 채 돌지 않게 한다.
		if p, e := os.FindProcess(os.Getpid()); e == nil && secure {
			p.Signal(os.Interrupt)
		}
	}()
	if secure {
		opened.Store(&door{db: db, closing: ctx.Done()})
	}
	return b.Set(c, "https", secure)
}

var errStart = errors.New("WebSocket 시작 실패. 주소와 TLS 설정을 확인하세요")

// Wait는 WebSocket 문이 닫힐 때까지 기다린다.
func Wait(tm.Context, tm.Backing) error {
	e := <-running.ended
	running.db.Close()
	return e
}

type credential struct {
	revision        string
	hash, cert, uri string
	until           time.Time
}

const matchCredential = `(($1::text <> '' AND cert_uri IS NULL AND token_hash=$1 AND $2::text='') OR
 ($1='' AND $2<>'' AND token_hash IS NULL AND cert_uri=$2 AND (cert_hash='' OR cert_hash=$3)))`

// credentials는 WebSocket 문에 온 접속의 신원 자료를 읽는다. https 문의 키로는 구독 연결을 열 수 없다.
func credentials(r *http.Request) (credential, bool) {
	if r.TLS == nil {
		host, _, e := net.SplitHostPort(r.RemoteAddr)
		if e != nil || !net.ParseIP(host).IsLoopback() {
			return credential{}, false
		}
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || len(r.Header.Values("Authorization")) != 1 || len(token) < 32 || len(token) > 1024 || strings.ContainsAny(token, " \t\n\r") || strings.HasPrefix(token, keyPrefix) {
			return credential{}, false
		}
		return credential{hash: digest([]byte(token))}, true
	}
	if len(r.Header.Values("Authorization")) != 0 || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.PeerCertificates) == 0 {
		return credential{}, false
	}
	peer := r.TLS.PeerCertificates[0]
	if len(peer.URIs) != 1 || !peer.URIs[0].IsAbs() || peer.URIs[0].User != nil || peer.URIs[0].Host == "" || peer.IsCA || !slices.Contains(peer.ExtKeyUsage, x509.ExtKeyUsageClientAuth) {
		return credential{}, false
	}
	a := credential{cert: digest(peer.Raw), uri: peer.URIs[0].String(), until: peer.NotAfter}
	for _, crt := range r.TLS.VerifiedChains[0] {
		if crt.NotAfter.Before(a.until) {
			a.until = crt.NotAfter
		}
	}
	return a, true
}

// identity는 지금 유효한 승인의 이름이다. 없으면 빈 문자열이다. 처음 찾은 승인 행이 그 뒤에 바뀌어도 빈 문자열이다.
func (a *credential) identity(ctx context.Context, db *pgxpool.Pool) (string, error) {
	c, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var id, revision string
	err := db.QueryRow(c, `SELECT instance,xmin::text FROM tongmun.approvals WHERE `+matchCredential+` AND revoked_at IS NULL AND expires_at>clock_timestamp()`, a.hash, a.uri, a.cert).Scan(&id, &revision)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	if a.revision == "" {
		a.revision = revision
	}
	ok := err == nil && revision == a.revision && id != "" && (a.cert == "" || time.Now().Before(a.until))
	facts := tm.NewContext()
	facts.Set("connection", map[string]any{"authenticated": ok})
	if v, _ := policy.CheckingJeopsokHeoyong(facts, nil); v > 0 {
		return id, nil
	}
	return "", nil
}

func (s *endpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.RequestURI() != "/ws" || r.Method != "GET" || r.Header.Get("Origin") != "" {
		http.NotFound(w, r)
		return
	}
	a, ok := credentials(r)
	if !ok {
		w.WriteHeader(401)
		return
	}
	id, err := a.identity(r.Context(), s.db)
	if err != nil || id == "" {
		w.WriteHeader(401)
		return
	}
	r.Header.Del("Authorization")
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ws.SetReadLimit(maxSize)
	s.mu.Lock()
	old := s.live[id]
	current := &session{ws, make(chan struct{})}
	s.live[id] = current
	s.mu.Unlock()
	if old != nil {
		old.ws.CloseNow()
		<-old.done
	}
	defer func() {
		s.mu.Lock()
		close(current.done)
		if s.live[id] == current {
			delete(s.live, id)
		}
		s.mu.Unlock()
	}()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	type incoming struct {
		text bool
		data []byte
	}
	input := make(chan incoming)
	go func() {
		defer close(input)
		for {
			ty, data, e := ws.Read(ctx)
			if e != nil {
				return
			}
			select {
			case input <- incoming{ty == websocket.MessageText, data}:
			case <-ctx.Done():
				return
			}
		}
	}()
	send := func(f frame) bool {
		b, e := encode(f)
		if e != nil || len(b) > maxSize {
			return false
		}
		c, done := context.WithTimeout(ctx, 5*time.Second)
		defer done()
		return ws.Write(c, websocket.MessageText, b) == nil
	}
	same := func() bool {
		now, err := a.identity(ctx, s.db)
		return err == nil && now == id
	}
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	var pending frame
	registered := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if !same() {
				return
			}
		case m, ok := <-input:
			if !ok || !same() {
				return
			}
			req, obj, fields := parse(m.data)
			facts := tm.NewContext()
			facts.Set("connection", map[string]any{"authenticated": true, "registered": registered, "idle": true})
			facts.Set("message", map[string]any{"text": m.text, "size": len(m.data), "json": obj, "type": req.Type, "version": req.Version, "fields": fields})
			reply := frame{Type: "error", Version: 1, Code: "요청 형식 오류"}
			if v, _ := policy.CheckingYocheongBateum(facts, nil); v > 0 {
				c, done := context.WithTimeout(ctx, 5*time.Second)
				reply, err = handle(c, s.db, id, a, registered, req)
				done()
				if err != nil {
					return
				}
			}
			if !send(reply) {
				return
			}
			switch reply.Type {
			case "registered":
				registered = true
				if pending.ID != "" && !slices.Contains(req.Subscribe, pending.Topic) {
					pending = frame{}
				}
			case "unregistered":
				registered = false
				pending = frame{}
			case "acked":
				if reply.ID == pending.ID && reply.Publisher == pending.Publisher {
					pending = frame{}
				}
			}
		}
		if !registered || pending.ID != "" {
			continue
		}
		c, done := context.WithTimeout(ctx, 5*time.Second)
		pending, err = next(c, s.db, id, a)
		done()
		if err != nil {
			return
		}
		if pending.ID != "" && (!same() || !send(pending)) {
			return
		}
	}
}

// Funcs는 Tangdown이 부르는 함수다.
var Funcs = tm.Registry{
	"Open":       {Fn: Open, Usage: "out:\n  https: bool\n"},
	"Wait":       {Fn: Wait, Usage: ""},
	"Whoami":     {Fn: Whoami, Usage: "out:\n  name: string\n  publish: \"[]string\"\n  subscribe: \"[]string\"\n  expires-at: any\n"},
	"Publish":    {Fn: Publish, Usage: "in:\n  request: map[string]any\nout:\n  status: string\n  publisher: string\n  id: string\n"},
	"Deliveries": {Fn: Deliveries, Usage: "in:\n  request: map[string]any\nout:\n  body: string\n"},
	"Ack":        {Fn: Ack, Usage: "in:\n  request: map[string]any\nout:\n  status: string\n  publisher: string\n  id: string\n"},
}
