package broker

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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
	// 정하지 않으면 pgxpool이 2분을 쓴다. 응답 없는 접속 하나가 아래 15초를 다 쓰지 않게 한다.
	if config.ConnConfig.ConnectTimeout <= 0 {
		config.ConnConfig.ConnectTimeout = 3 * time.Second
	}
	pool, e := pgxpool.NewWithConfig(ctx, config)
	if e != nil {
		return nil, errors.New("PostgreSQL 설정 오류")
	}
	c, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if e := reach(c, pool.Ping, pause); e != nil {
		pool.Close()
		return nil, setupFailure(e)
	}
	if e := setupGateway(c, pool); e != nil {
		pool.Close()
		return nil, setupFailure(e)
	}
	return pool, nil
}

// reach는 DB가 응답할 때까지 기다린다. 일시적 연결 오류만 ctx의 시한 안에서 다시 시도하고, 끝내 닿지 못하면 마지막 연결 오류를 준다.
// 시도 중에 시한이 끝나면 그 시한 오류 대신 앞서 본 일시적 오류를 준다. 영구 오류는 언제나 그대로 준다.
func reach(ctx context.Context, ping func(context.Context) error, wait func(context.Context, time.Duration) error) error {
	var last error
	for delay := 250 * time.Millisecond; ; delay = min(2*delay, 2*time.Second) {
		err := ping(ctx)
		if err == nil {
			return nil
		}
		transient, permanent := connectFailure(err)
		if ctx.Err() != nil {
			if last != nil && !permanent && errors.Is(err, ctx.Err()) {
				return last
			}
			return err
		}
		if !transient || permanent {
			return err
		}
		last = err
		if wait(ctx, delay) != nil {
			return err
		}
	}
}

func pause(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// connectFailure는 연결 오류에 일시적인 것과 다시 해도 같은 것이 들어 있는지 본다. 모르는 오류는 어느 쪽도 아니다.
// pgx는 접속 시도마다의 오류를 묶어서 준다. sslmode=prefer면 TLS를 거절당한 오류와 평문 접속의 오류가 함께 온다.
func connectFailure(err error) (transient, permanent bool) {
	switch e := err.(type) {
	case nil:
		return false, false
	case *pgconn.PgError:
		switch e.Code {
		case "57P01", "57P02", "57P03", "53300", "08000", "08001", "08003", "08006":
			return true, false
		}
		return false, true
	case *tls.CertificateVerificationError:
		return false, true
	case *net.DNSError:
		return true, false
	case *net.OpError:
		// TLS 경고(인증서 거절 등)도 OpError로 오지만 Op가 "remote error"나 "local error"다.
		network := e.Op == "dial" || e.Op == "read" || e.Op == "write"
		ok := network && !errors.Is(e, os.ErrPermission)
		return ok, !ok
	case interface{ Unwrap() []error }:
		for _, one := range e.Unwrap() {
			t, p := connectFailure(one)
			transient, permanent = transient || t, permanent || p
		}
		return transient, permanent
	case interface{ Unwrap() error }:
		return connectFailure(e.Unwrap())
	}
	return err == io.EOF || err == io.ErrUnexpectedEOF || err == context.DeadlineExceeded, false
}

// setupFailure는 초기화 오류를 정해 둔 문구로만 바꾼다. 원문에는 주소, 계정, SQL이 섞일 수 있으므로 싣지도 감싸지도 않는다.
func setupFailure(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		switch pg.Code {
		case "42501":
			return errors.New("PostgreSQL 초기화 실패: 권한 부족(42501)")
		case "42P01":
			return errors.New("PostgreSQL 초기화 실패: 테이블 없음(42P01)")
		case "42703":
			return errors.New("PostgreSQL 초기화 실패: 열 없음(42703)")
		case "3F000":
			return errors.New("PostgreSQL 초기화 실패: 스키마 없음(3F000)")
		case "3D000":
			return errors.New("PostgreSQL 초기화 실패: 데이터베이스 없음(3D000)")
		case "28P01", "28000":
			return errors.New("PostgreSQL 초기화 실패: 인증 거절(" + pg.Code + ")")
		}
	}
	return errors.New("PostgreSQL 초기화 실패")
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
	unackedFor = maxUnacked
	if raw := os.Getenv("MSGMAN_UNACKED_FOR"); raw != "" {
		if unackedFor, err = time.ParseDuration(raw); err != nil {
			return errors.New("MSGMAN_UNACKED_FOR 형식 오류")
		}
	}
	if err := checkRetention(); err != nil {
		return err
	}
	gateway, err := msgmanSettings(secure)
	if err != nil {
		return err
	}
	roles := roleSettings()
	web, err := browserSettings()
	if err != nil {
		return err
	}
	if web != nil && !secure {
		return badServices
	}
	local, err := localSettings(web)
	if err != nil {
		return err
	}
	ctx := tm.GoContext(c)
	// 파일은 https 문으로만 주고받는다. 루프백 평문이면 둘 곳을 열지 않는다.
	var files *folder
	if secure {
		if files, err = openFiles(ctx); err != nil {
			return err
		}
	}
	db, err := database(ctx)
	if err != nil {
		return err
	}
	opening = db
	serve.OnListen(func(l *serve.Listener) error {
		if l.Name == "ws" {
			l.Addr, l.Plain = addr, !secure
		} else {
			l.Closed = !secure
		}
		return nil
	})
	relay.Hub.OnUpgrade(func(r *http.Request, client map[string]any) error {
		if err := approve(db, r, client); err != nil {
			return err
		}
		if gateway == nil || !secure {
			return &async.Refusal{Status: 503, Code: "unavailable", Message: "Service Unavailable"}
		}
		a := client["credential"].(credential)
		a.lease = &roleLease{trace: requestTrace(r.Context())}
		client["credential"] = a
		if err := roles.connect(r.Context(), client["instance"].(string), a); err != nil {
			return err
		}
		client["leaf"] = r.TLS.PeerCertificates[0].Raw
		return nil
	})
	relay.Hub.OnRelay(func(ctx context.Context, c async.Client, outer *websocket.Conn) error {
		a := c.Facts["credential"].(credential)
		raw := c.Facts["leaf"].([]byte)
		if len(raw) == 0 || base64.StdEncoding.EncodedLen(len(raw)) > 16<<10 {
			return errMsgman
		}
		h := http.Header{}
		h.Set(traceHeader, a.lease.trace)
		h.Set(forwardedCert, base64.StdEncoding.EncodeToString(raw))
		inner, err := gateway.dial(ctx, h)
		if err != nil {
			return err
		}
		defer inner.CloseNow()
		return bridge(ctx, db, a, c.Facts["instance"].(string), outer, inner)
	})
	if secure {
		if web != nil {
			web.db = db
			web.roles = roles
		}
		life, stop := context.WithCancel(ctx)
		if web != nil && web.startObserver(life) != nil {
			stop()
			return badServices
		}
		ui, err := local.start(life, web)
		if err != nil {
			stop()
			db.Close()
			return err
		}
		desk := async.NewHub(nil, nil) // 8444의 키 전용 연결만 맡는다
		serve.OnHTTP(func(next http.Handler) http.Handler {
			next = roles.keyAPI(db, next)
			if web != nil {
				next = web.wrap(next)
			}
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.Header.Del(traceHeader)
				if r.URL.Path == "/ws" {
					gateway.desk(desk, life, db, w, r)
					return
				}
				next.ServeHTTP(w, r)
			})
		})
		opened.Store(&door{local: ui, roles: roles, db: db, closing: life.Done(), stop: stop, desk: desk, files: files, web: web})
		if files != nil {
			go tidyFiles(ctx, db, files)
		}
	}
	return nil
}

// Close는 두 문이 모두 닫힌 뒤에 저장소를 닫는다.
func Close(tm.Context, tm.Backing) error {
	if d := opened.Swap(nil); d != nil {
		d.stop()
		// 생성된 서버는 이 hub를 모르므로 여기서 닫는다. 시한을 넘긴 연결은 hub가 끊는다.
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if d.local != nil {
			if d.local.Shutdown(ctx) != nil {
				d.local.Close()
			}
		}
		d.desk.Shutdown(ctx)
		cancel()
		if d.web != nil {
			d.web.shutdown()
		}
		d.waits.shutdown()
	}
	opening.Close()
	return nil
}

// approve는 연결을 열기 전에 누구인지 승인 목록과 대조한다. 찾은 이름과 신원 자료는 그 연결의 사실로 남는다.
func approve(db *pgxpool.Pool, r *http.Request, client map[string]any) error {
	if r.URL.RequestURI() != "/ws" || len(r.Header.Values("Origin")) != 0 {
		return &async.Refusal{Status: 404, Code: "not_found", Message: "Not Found"}
	}
	unauthorized := &async.Refusal{Status: 401, Code: "unauthorized", Message: "Unauthorized"}
	a, ok := credentials(r)
	if !ok {
		return unauthorized
	}
	id, err := a.initial(r.Context(), db)
	if err != nil {
		return &async.Refusal{Status: 503, Code: "unavailable", Message: "Service Unavailable"}
	}
	if id == "" {
		return unauthorized
	}
	r.Header.Del("Authorization")
	r.Header.Del(forwardedCert)
	client["instance"], client["credential"] = id, a
	return nil
}

type credential struct {
	lease               *roleLease
	deviceRevision      string
	owner               string
	revision, principal string
	hash, cert, uri     string
	until               time.Time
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

// 새 연결의 승인 조회가 풀 전체를 차지해 기존 세션의 재확인이 막히지 않게 한다.
var handshakes = make(chan struct{}, maxStore/2)

func (a *credential) initial(ctx context.Context, db *pgxpool.Pool) (string, error) {
	select {
	case handshakes <- struct{}{}:
		defer func() { <-handshakes }()
		return a.identity(ctx, db)
	default:
		return "", errMsgman
	}
}

// identity는 지금 유효한 승인의 이름이다. 없으면 빈 문자열이다. 처음 찾은 승인 행이 그 뒤에 바뀌어도 빈 문자열이다.
func (a *credential) identity(ctx context.Context, db *pgxpool.Pool) (string, error) {
	c, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var id, revision, device string
	var s standing
	err := db.QueryRow(c, `SELECT instance,xmin::text,COALESCE(owner,instance),`+deviceProjection+`,`+standingColumns+` FROM tongmun.approvals WHERE `+matchCredential, a.hash, a.uri, a.cert).Scan(append([]any{&id, &revision, &a.principal, &device}, s.fields()...)...)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	if a.revision == "" {
		a.revision = revision
		a.deviceRevision = device
	}
	a.owner = s.email
	ok := err == nil && device != "blocked" && device == a.deviceRevision && s.live() && revision == a.revision && id != "" && (a.cert == "" || time.Now().Before(a.until))
	facts := tm.NewContext()
	facts.Set("connection", map[string]any{"authenticated": ok})
	if v, _ := policy.CheckingJeopsokHeoyong(facts, nil); v > 0 {
		return id, nil
	}
	return "", nil
}

// 생성한 호환 경로에는 원장을 붙이지 않는다. WSS 본문은 OnRelay에서만 전달한다.
func Receive(c tm.Context, b tm.Backing) error    { return refuse("unavailable") }
func Publish(c tm.Context, b tm.Backing) error    { return refuse("unavailable") }
func Deliveries(c tm.Context, b tm.Backing) error { return refuse("unavailable") }
func Ack(c tm.Context, b tm.Backing) error        { return refuse("unavailable") }

// Funcs는 Tangdown이 부르는 함수다.
var Funcs = tm.Registry{
	"ObserveGoogle": {Fn: ObserveGoogle, Usage: "in: {token: string}\nout: {}\n"},
	"ObserveMFA":    {Fn: ObserveMFA, Usage: "in: {token: string}\nout: {}\n"},
	"Open":          {Fn: Open, Usage: ""},
	"Close":         {Fn: Close, Usage: ""},
	"Receive":       {Fn: Receive, Usage: "in:\n  connection: string\nout:\n  instance: string\n  publisher: string\n  id: string\n"},
	"Whoami":        {Fn: Whoami, Usage: "out:\n  name: string\n  actor-kind: string\n  publish: \"[]string\"\n  subscribe: \"[]string\"\n  expires-at: any\n"},
	"Publish":       {Fn: Publish, Usage: "in:\n  request: map[string]any\nout:\n  status: string\n  publisher: string\n  id: string\n"},
	"Deliveries":    {Fn: Deliveries, Usage: "in:\n  request: map[string]any\nout:\n  body: string\n"},
	"Ack":           {Fn: Ack, Usage: "in:\n  request: map[string]any\nout:\n  status: string\n  publisher: string\n  id: string\n"},
	"StartFile":     {Fn: StartFile, Usage: "in:\n  message-id: string\n  size: int64\n  sha256: string\nout:\n  body: string\n"},
	"WriteFile":     {Fn: WriteFile, Usage: "in:\n  file: string\n  offset: int64\nout:\n  body: string\n"},
	"ReadFile":      {Fn: ReadFile, Usage: "in:\n  publisher: string\n  id: string\n  file: string\nout:\n  path: string\n"},
	"CompleteFile":  {Fn: CompleteFile, Usage: "in:\n  file: string\nout:\n  body: string\n"},
	"DownloadFile":  {Fn: DownloadFile, Usage: "in:\n  publisher: string\n  id: string\n  file: string\nout:\n  body: string\n"},
}
