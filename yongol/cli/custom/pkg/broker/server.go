package broker

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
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
	"github.com/jackc/pgx/v5/pgxpool"
	tm "github.com/tangine/tangine/go/pkg/tangine"
	"pyeonjeon/internal/tangdown/cli/services/policy"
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
		return "", false, errors.New("PYEONJEON_URL에 ws[s]://IP:port/ws 지정 필요")
	}
	if u.Scheme == "ws" && !net.ParseIP(u.Hostname()).IsLoopback() {
		return "", false, errors.New("ws는 로컬 루프백에만 허용됩니다")
	}
	return u.Host, u.Scheme == "wss", nil
}

// Serve는 용골 CLI가 호출하는 WebSocket 중개 업무다.
func Serve(c tm.Context, _ tm.Backing) error {
	addr, secure, e := listen(os.Getenv("PYEONJEON_URL"))
	if e != nil {
		return e
	}
	ctx, cancel := context.WithCancel(tm.GoContext(c))
	defer cancel()
	s := &http.Server{Addr: addr, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192, ErrorLog: log.New(io.Discard, "", 0), BaseContext: func(net.Listener) context.Context { return ctx }}
	if secure {
		pem, e := os.ReadFile(os.Getenv("PYEONJEON_CLIENT_CA"))
		roots := x509.NewCertPool()
		if e != nil || !roots.AppendCertsFromPEM(pem) {
			return errors.New("클라이언트 CA를 확인하세요")
		}
		s.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots, NextProtos: []string{"http/1.1"}}
	}
	db, e := database(ctx)
	if e != nil {
		return e
	}
	defer db.Close()
	s.Handler = &endpoint{db: db, live: map[string]*session{}}
	go func() { <-ctx.Done(); s.Close() }()
	if secure {
		e = s.ListenAndServeTLS(os.Getenv("PYEONJEON_TLS_CERT"), os.Getenv("PYEONJEON_TLS_KEY"))
	} else {
		e = s.ListenAndServe()
	}
	cancel()
	if !errors.Is(e, http.ErrServerClosed) {
		return errors.New("WebSocket 시작 실패. 주소와 TLS 설정을 확인하세요")
	}
	return nil
}

type credential struct {
	revision        string
	hash, cert, uri string
	until           time.Time
}

const matchCredential = `(($1::text <> '' AND cert_uri IS NULL AND token_hash=$1 AND $2::text='') OR
 ($1='' AND $2<>'' AND token_hash IS NULL AND cert_uri=$2 AND (cert_hash='' OR cert_hash=$3)))`

func credentials(r *http.Request) (credential, bool) {
	if r.TLS == nil {
		host, _, e := net.SplitHostPort(r.RemoteAddr)
		if e != nil || !net.ParseIP(host).IsLoopback() {
			return credential{}, false
		}
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || len(r.Header.Values("Authorization")) != 1 || len(token) < 32 || len(token) > 1024 || strings.ContainsAny(token, " \t\n\r") {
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

func (a *credential) identity(ctx context.Context, db *pgxpool.Pool) string {
	c, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var id, revision string
	err := db.QueryRow(c, `SELECT instance,xmin::text FROM pyeonjeon.approvals WHERE `+matchCredential+` AND revoked_at IS NULL AND expires_at>clock_timestamp()`, a.hash, a.uri, a.cert).Scan(&id, &revision)
	if a.revision == "" {
		a.revision = revision
	}
	ok := err == nil && revision == a.revision && id != "" && (a.cert == "" || time.Now().Before(a.until))
	facts := tm.NewContext()
	facts.Set("connection", map[string]any{"authenticated": ok})
	if v, _ := policy.CheckingJeopsokHeoyong(facts, nil); v > 0 {
		return id
	}
	return ""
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
	id := a.identity(r.Context(), s.db)
	if id == "" {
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
		b, e := json.Marshal(f)
		if e != nil || len(b) > maxSize {
			return false
		}
		c, done := context.WithTimeout(ctx, 5*time.Second)
		defer done()
		return ws.Write(c, websocket.MessageText, b) == nil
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
			if a.identity(ctx, s.db) != id {
				return
			}
		case m, ok := <-input:
			if !ok || a.identity(ctx, s.db) != id {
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
		if pending.ID != "" && (a.identity(ctx, s.db) != id || !send(pending)) {
			return
		}
	}
}

var Funcs = tm.Registry{
	"Serve": {Fn: Serve, Usage: "in: {}\nout: {}\n"},
}
