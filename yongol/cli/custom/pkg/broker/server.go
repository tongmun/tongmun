package broker

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	tm "github.com/tangine/tangine/go/pkg/tangine"

	"tongmun/internal/async"
	relay "tongmun/internal/async/cli"
	"tongmun/internal/serve"
	"tongmun/internal/tangdown/cli/services/policy"
)

// maxStore는 두 문이 함께 쓰는 DB 연결의 수다. 기본값은 노드의 CPU 수라 파드의 상한과 상관없이 커진다.
// 작업마다 잠깐 빌려 쓰고 돌려주므로 열린 연결의 수만큼 필요하지 않다.
const maxStore = 8

func database(ctx context.Context) (*pgxpool.Pool, error) {
	if os.Getenv("PGDATABASE") == "" {
		return nil, errors.New("PGDATABASE를 지정하세요")
	}
	config, e := pgxpool.ParseConfig("")
	if e != nil {
		return nil, errors.New("PostgreSQL 설정 오류")
	}
	config.MaxConns = maxStore
	pool, e := pgxpool.NewWithConfig(ctx, config)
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

// opening은 Open이 갖춘 저장소다. Close가 닫는다.
var opening *pgxpool.Pool

// Open은 저장소를 갖추고, 생성된 서버가 듣기 시작하기 전에 듣는 주소와 연결의 승인·배달을 건다.
// 루프백 평문에서는 서버 인증서가 없으므로 https 문을 열지 않는다.
func Open(c tm.Context, _ tm.Backing) error {
	addr, secure, err := listen(os.Getenv("TONGMUN_URL"))
	if err != nil {
		return err
	}
	if err := checkRetention(); err != nil {
		return err
	}
	ctx := tm.GoContext(c)
	db, err := database(ctx)
	if err != nil {
		return err
	}
	opening = db
	go keep(ctx, db)
	serve.OnListen(func(l *serve.Listener) error {
		if l.Name == "ws" {
			l.Addr, l.Plain = addr, !secure
		} else {
			l.Closed = !secure
		}
		return nil
	})
	relay.Hub.OnUpgrade(func(r *http.Request, client map[string]any) error { return approve(db, r, client) })
	relay.Hub.OnOpen(func(c async.Client) { begin(db, c) })
	relay.Hub.OnRefuse(refusal)
	relay.Hub.OnAnswer(func(c async.Client, _ string, _ error) {
		if s := find(c.ID); s != nil {
			s.answered()
		}
	})
	relay.Hub.OnClose(end)
	if secure {
		opened.Store(&door{db: db, closing: ctx.Done()})
	}
	return nil
}

// Close는 두 문이 모두 닫힌 뒤에 저장소를 닫는다.
func Close(tm.Context, tm.Backing) error {
	opening.Close()
	return nil
}

// approve는 연결을 열기 전에 누구인지 승인 목록과 대조한다. 찾은 이름과 신원 자료는 그 연결의 사실로 남는다.
func approve(db *pgxpool.Pool, r *http.Request, client map[string]any) error {
	if r.URL.RequestURI() != "/ws" || r.Header.Get("Origin") != "" {
		return &async.Refusal{Status: 404, Code: "not_found", Message: "Not Found"}
	}
	unauthorized := &async.Refusal{Status: 401, Code: "unauthorized", Message: "Unauthorized"}
	a, ok := credentials(r)
	if !ok {
		return unauthorized
	}
	id, err := a.identity(r.Context(), db)
	if err != nil || id == "" {
		return unauthorized
	}
	r.Header.Del("Authorization")
	client["instance"], client["credential"] = id, a
	return nil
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
	var s standing
	err := db.QueryRow(c, `SELECT instance,xmin::text,`+standingColumns+` FROM tongmun.approvals WHERE `+matchCredential, a.hash, a.uri, a.cert).Scan(append([]any{&id, &revision}, s.fields()...)...)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	if a.revision == "" {
		a.revision = revision
	}
	ok := err == nil && s.live() && revision == a.revision && id != "" && (a.cert == "" || time.Now().Before(a.until))
	facts := tm.NewContext()
	facts.Set("connection", map[string]any{"authenticated": ok})
	if v, _ := policy.CheckingJeopsokHeoyong(facts, nil); v > 0 {
		return id, nil
	}
	return "", nil
}

// Funcs는 Tangdown이 부르는 함수다.
var Funcs = tm.Registry{
	"Open":       {Fn: Open, Usage: ""},
	"Close":      {Fn: Close, Usage: ""},
	"Receive":    {Fn: Receive, Usage: "in:\n  connection: string\nout:\n  instance: string\n  publisher: string\n  id: string\n"},
	"Whoami":     {Fn: Whoami, Usage: "out:\n  name: string\n  publish: \"[]string\"\n  subscribe: \"[]string\"\n  expires-at: any\n"},
	"Publish":    {Fn: Publish, Usage: "in:\n  request: map[string]any\nout:\n  status: string\n  publisher: string\n  id: string\n"},
	"Deliveries": {Fn: Deliveries, Usage: "in:\n  request: map[string]any\nout:\n  body: string\n"},
	"Ack":        {Fn: Ack, Usage: "in:\n  request: map[string]any\nout:\n  status: string\n  publisher: string\n  id: string\n"},
}
