package broker

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	policyViolation = 1008
	internalError   = 1011
)

// 이 파일의 시험은 생성된 실행 파일(cmd/tongmun)을 띄워 바깥에서 본다.

// program은 생성된 서버를 한 번 빌드한다. -race로 돌리면 서버도 그렇게 빌드한다.
var program = sync.OnceValues(func() (string, error) {
	path := filepath.Join(scratch, "tongmun")
	args := []string{"build", "-o", path}
	if info, ok := debug.ReadBuildInfo(); ok && slices.Contains(info.Settings, debug.BuildSetting{Key: "-race", Value: "true"}) {
		args = append(args, "-race")
	}
	out, err := exec.Command("go", append(args, "tongmun/cmd/tongmun")...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%w\n%s", err, out)
	}
	return path, nil
})

type output struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.String()
}

type process struct {
	t     *testing.T
	cmd   *exec.Cmd
	addr  string
	tls   *tls.Config // nil이면 평문
	log   *output
	fails bool // 오류로 끝나야 한다
	done  chan struct{}
	err   error // done이 닫힌 뒤에 읽는다
}

func port(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// spawn은 db를 쓰는 서버를 띄운다. 들을 때까지 기다리지 않는다.
func spawn(t *testing.T, db *pgxpool.Pool, url string, env ...string) *process {
	t.Helper()
	path, err := program()
	if err != nil {
		t.Fatal(err)
	}
	host, _, _ := strings.Cut(strings.TrimPrefix(cluster, "host="), " ")
	_, addr, _ := strings.Cut(url, "://")
	p := &process{t: t, cmd: exec.Command(path, "serve"), addr: strings.TrimSuffix(addr, "/ws"), log: &output{}, done: make(chan struct{})}
	p.cmd.Env = append([]string{
		"PATH=" + os.Getenv("PATH"), "PGHOST=" + host, "PGUSER=postgres", "PGDATABASE=" + one[string](t, db, `SELECT current_database()`), "TONGMUN_URL=" + url,
	}, env...)
	p.cmd.Stdout, p.cmd.Stderr = p.log, p.log
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		p.err = p.cmd.Wait()
		close(p.done)
	}()
	t.Cleanup(func() {
		p.cmd.Process.Signal(syscall.SIGTERM)
		if err := p.wait(); err != nil && !p.fails {
			t.Errorf("서버가 깨끗이 끝나지 않았습니다: %v", err)
		}
		if text := p.log.String(); t.Failed() || strings.Contains(text, "DATA RACE") || strings.Contains(text, "panic") {
			t.Errorf("서버의 기록:\n%s", text)
		}
	})
	return p
}

func (p *process) wait() error {
	p.t.Helper()
	select {
	case <-p.done:
		return p.err
	case <-time.After(20 * time.Second):
		p.cmd.Process.Kill()
		return errors.New("끝나지 않아 죽였습니다")
	}
}

// ready는 addr가 접속을 받을 때까지 기다린다.
func (p *process) ready(addr string) *process {
	p.t.Helper()
	for range 200 {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			return p
		}
		select {
		case <-p.done:
			p.t.Fatalf("서버가 멈췄습니다: %v\n%s", p.err, p.log)
		case <-time.After(50 * time.Millisecond):
		}
	}
	p.t.Fatalf("서버가 듣지 않습니다\n%s", p.log)
	return nil
}

// signIn은 로그인을 열고 그 이메일만 허용하는 설정이다. 이것이 없는 서버에서는 개인 키가 모두 막힌다.
func signIn(emails string) []string {
	secret := strings.Repeat("0", 64)
	return []string{
		"TONGMUN_JWT_SECRET=" + secret, "TONGMUN_MFA_KEY=" + secret, "TONGMUN_OIDC_CLIENT_ID=c", "TONGMUN_OIDC_CLIENT_SECRET=s",
		"TONGMUN_OIDC_REDIRECT_URL=https://localhost/v1/login", "TONGMUN_OIDC_ALLOWED_EMAILS=" + emails,
	}
}

// launch는 루프백 평문 서버를 띄운다. grant로 만든 키의 소유자를 허용한다.
func launch(t *testing.T, db *pgxpool.Pool) *process {
	t.Helper()
	p := spawn(t, db, fmt.Sprintf("ws://127.0.0.1:%d/ws", port(t)), signIn("e")...)
	return p.ready(p.addr)
}

// open은 접속을 청하고 응답의 상태를 준다. 101이 아니면 peer의 ws는 nil이다.
func (p *process) open(path string, header http.Header) (peer, int, error) {
	p.t.Helper()
	scheme, client := "ws", &http.Client{Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if p.tls != nil {
		scheme, client.Transport = "wss", &http.Transport{TLSClientConfig: p.tls}
	}
	ws, res, err := websocket.Dial(p.t.Context(), scheme+"://"+p.addr+path, &websocket.DialOptions{HTTPClient: client, HTTPHeader: header})
	status := 0
	if res != nil {
		status = res.StatusCode
	}
	if err != nil {
		return peer{}, status, err
	}
	ws.SetReadLimit(maxSize)
	p.t.Cleanup(func() { ws.CloseNow() })
	return peer{p.t, ws}, status, nil
}

func (p *process) dial(token string) (peer, int) {
	p.t.Helper()
	c, status, err := p.open("/ws", http.Header{"Authorization": bearer(token)})
	if err != nil && status == 0 {
		p.t.Fatal(err)
	}
	return c, status
}

func (p *process) connect(token string) peer {
	p.t.Helper()
	c, status := p.dial(token)
	if status != 101 {
		p.t.Fatal("접속이 거절됐습니다:", status)
	}
	return c
}

type peer struct {
	t  *testing.T
	ws *websocket.Conn
}

func (p peer) send(data string) {
	p.t.Helper()
	if err := p.ws.Write(p.t.Context(), websocket.MessageText, []byte(data)); err != nil {
		p.t.Fatal(err)
	}
}

// spelled는 프레임의 뜻이다. 키 순서는 보지 않고 payload는 글자 그대로 둔다.
func spelled(t *testing.T, data string) map[string]any {
	t.Helper()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(data), &raw); err != nil {
		t.Fatalf("%.300s: %v", data, err)
	}
	out := map[string]any{}
	for k, v := range raw {
		var value any
		if err := json.Unmarshal(v, &value); err != nil {
			t.Fatal(err)
		}
		if out[k] = value; k == "payload" {
			out[k] = string(v)
		}
	}
	return out
}

// read는 다음 프레임을 견준다. payload는 글자까지 같아야 한다.
func (p peer) read(want string) {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(p.t.Context(), 5*time.Second)
	defer cancel()
	_, got, err := p.ws.Read(ctx)
	if err != nil || !reflect.DeepEqual(spelled(p.t, string(got)), spelled(p.t, want)) {
		p.t.Fatalf("%.300s %v, want %.300s", got, err, want)
	}
}

func (p peer) silent() {
	p.t.Helper()
	p.send(`{"type":"ack","version":1,"publisher":"none","id":"none"}`)
	p.read(`{"type":"error","version":1,"code":"확인할 배달 없음"}`)
}

// closed는 남은 프레임 없이 연결이 닫히기를 기다린다.
func (p peer) closed(within time.Duration, code websocket.StatusCode) {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(p.t.Context(), within)
	defer cancel()
	_, got, err := p.ws.Read(ctx)
	if err == nil || ctx.Err() != nil || websocket.CloseStatus(err) != code {
		p.t.Fatalf("닫히기를 기다렸는데 %.300s %v, want %d", got, err, code)
	}
}

// wire는 ws 토큰으로 승인한 이름을 만들고 토큰을 준다.
func wire(t *testing.T, db *pgxpool.Pool, name string, publish, subscribe []string) string {
	t.Helper()
	token := strings.Repeat(name+".", 40)[:40]
	do(t, db, `INSERT INTO tongmun.approvals (instance, token_hash, expires_at, publish, subscribe) VALUES ($1, $2, 'infinity', $3, $4)`, name, digest([]byte(token)), publish, subscribe)
	return token
}

func (p peer) register(name, publish, subscribe string) {
	p.t.Helper()
	p.send(fmt.Sprintf(`{"type":"register","version":1,"instance":%q,"publish":[%s],"subscribe":[%s]}`, name, publish, subscribe))
	p.read(fmt.Sprintf(`{"type":"registered","version":1,"instance":%q}`, name))
}

const publication = `{"type":"publish","version":1,"publisher":%q,"id":%q,"topic":%q,"occurred_at":"2026-12-24T09:10:00Z","subject":"s","payload":%s}`

func (p peer) publish(publisher, id, topic, payload string) {
	p.t.Helper()
	p.send(fmt.Sprintf(publication, publisher, id, topic, payload))
	p.read(fmt.Sprintf(`{"type":"accepted","version":1,"instance":%q,"publisher":%q,"id":%q}`, publisher, publisher, id))
}

func deliveryOf(publisher, id, topic, payload string) string {
	return strings.Replace(fmt.Sprintf(publication, publisher, id, topic, payload), `"publish"`, `"delivery"`, 1)
}

func (p peer) ack(publisher, id string) {
	p.t.Helper()
	p.send(fmt.Sprintf(`{"type":"ack","version":1,"publisher":%q,"id":%q}`, publisher, id))
	p.read(fmt.Sprintf(`{"type":"acked","version":1,"publisher":%q,"id":%q}`, publisher, id))
}

// 초기화 오류는 정해 둔 문구로만 나가고, 원문은 문구에도 오류 사슬에도 남지 않는다.
func TestSetupFailureHidesOriginal(t *testing.T) {
	const base = "PostgreSQL 초기화 실패"
	for _, tt := range []struct{ code, want string }{
		{"42501", base + ": 권한 부족(42501)"},
		{"42P01", base + ": 테이블 없음(42P01)"},
		{"42703", base + ": 열 없음(42703)"},
		{"3F000", base + ": 스키마 없음(3F000)"},
		{"3D000", base + ": 데이터베이스 없음(3D000)"},
		{"28P01", base + ": 인증 거절(28P01)"},
		{"28000", base + ": 인증 거절(28000)"},
		{"XX000", base},
		{"secret", base},
	} {
		pg := &pgconn.PgError{Code: tt.code, Message: "secret", Detail: "secret", Hint: "secret", Where: "secret", InternalQuery: "secret", TableName: "secret"}
		for _, err := range []error{pg, fmt.Errorf("host=10.0.0.1 user=secret: %w", pg)} {
			got := setupFailure(err)
			if got.Error() != tt.want {
				t.Errorf("%s: %q, want %q", tt.code, got, tt.want)
			}
			if errors.Unwrap(got) != nil {
				t.Errorf("%s: 원문을 감쌌습니다", tt.code)
			}
		}
	}
	if got := setupFailure(errors.New("dial tcp 10.0.0.1:5432: secret")); got.Error() != base {
		t.Errorf("%q, want %q", got, base)
	}
}

// 일시적 연결 오류만 다시 시도한다. 묶인 오류에 다시 해도 같은 것이 하나라도 있으면 멈춘다.
func TestReachRetriesTransientOnly(t *testing.T) {
	code := func(c string) error { return fmt.Errorf("connect: %w", &pgconn.PgError{Code: c}) }
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
	noTLS := errors.New("server refused TLS connection")
	for _, tt := range []struct {
		name  string
		err   error
		retry bool
	}{
		{"접속 거절", refused, true},
		{"DNS 이름 없음", fmt.Errorf("resolve: %w", &net.DNSError{Err: "no such host", Name: "postgres", IsNotFound: true}), true},
		{"읽기 끊김", &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}, true},
		{"EOF", fmt.Errorf("receive: %w", io.ErrUnexpectedEOF), true},
		{"기동 중", code("57P03"), true},
		{"연결 수 초과", code("53300"), true},
		{"TLS 거절 뒤 기동 중", errors.Join(noTLS, code("57P03")), true},
		{"TLS 거절", noTLS, false},
		{"비밀번호", code("28P01"), false},
		{"인증", code("28000"), false},
		{"권한", code("42501"), false},
		{"구문", code("42601"), false},
		{"DB 없음", code("3D000"), false},
		{"접속 거절과 인증", errors.Join(refused, code("28P01")), false},
		{"서버 인증서", fmt.Errorf("tls: %w", &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}), false},
		{"클라이언트 인증서", &net.OpError{Op: "remote error", Err: errors.New("tls: bad certificate")}, false},
		{"소켓 권한", &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", syscall.EACCES)}, false},
		{"모르는 오류", errors.New("unknown"), false},
	} {
		calls, waits := 0, 0
		err := reach(t.Context(), func(context.Context) error {
			if calls++; calls == 1 {
				return tt.err
			}
			return nil
		}, func(context.Context, time.Duration) error { waits++; return nil })
		if tt.retry && (err != nil || calls != 2 || waits != 1) || !tt.retry && (err != tt.err || calls != 1 || waits != 0) {
			t.Errorf("%s: %v, 시도 %d, 대기 %d", tt.name, err, calls, waits)
		}
	}
}

// 간격은 250ms에서 두 배씩 늘어 2초에서 멈추고, 시한이 끝나면 마지막 연결 오류를 준다.
func TestReachBacksOffUntilDeadline(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	last := &pgconn.PgError{Code: "57P03"}
	var delays []time.Duration
	calls := 0
	err := reach(ctx, func(context.Context) error { calls++; return last }, func(ctx context.Context, d time.Duration) error {
		if delays = append(delays, d); len(delays) == 5 {
			cancel()
		}
		return ctx.Err()
	})
	want := []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second, 2 * time.Second}
	if err != error(last) || calls != 5 || !slices.Equal(delays, want) {
		t.Fatalf("%v, 시도 %d, 간격 %v", err, calls, delays)
	}
	if err := pause(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatal("시한이 끝났는데 기다렸습니다:", err)
	}
}

// 시도 중에 시한이 끝나면 앞서 본 일시적 오류를 준다. 앞선 오류가 없거나 영구 오류가 섞이면 그 시도의 오류를 준다.
func TestReachKeepsCauseAtDeadline(t *testing.T) {
	starting := &pgconn.PgError{Code: "57P03"}
	expired := fmt.Errorf("connect: %w", context.DeadlineExceeded)
	denied := errors.Join(expired, &pgconn.PgError{Code: "28P01"})
	for _, tt := range []struct {
		name  string
		first error // nil이면 첫 시도에서 시한이 끝난다
		final error
		want  error
	}{
		{"앞선 일시 오류", starting, expired, starting},
		{"앞선 오류 없음", nil, expired, expired},
		{"영구 오류 우선", starting, denied, denied},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		first := tt.first
		err := reach(ctx, func(ctx context.Context) error {
			if e := first; e != nil {
				first = nil
				return e
			}
			<-ctx.Done()
			return tt.final
		}, func(context.Context, time.Duration) error { return nil })
		cancel()
		if err != tt.want {
			t.Errorf("%s: %v, want %v", tt.name, err, tt.want)
		}
	}
}

// 소유자가 아닌 역할은 빈 저장소를 갖추지 못하고, 권한 부족만 알린다.
func TestDatabaseReportsMissingPrivilege(t *testing.T) {
	db := empty(t)
	role := fmt.Sprintf("r%d", time.Now().UnixNano())
	do(t, db, `CREATE ROLE `+role+` LOGIN`)
	t.Setenv("PGHOST", scratch)
	t.Setenv("PGUSER", role)
	t.Setenv("PGDATABASE", one[string](t, db, `SELECT current_database()`))
	t.Setenv("PGPASSFILE", "/dev/null")
	t.Setenv("PGPORT", "5432")
	started, err := database(t.Context())
	if err == nil {
		started.Close()
		t.Fatal("권한 없이 저장소를 갖췄습니다")
	}
	expect(t, err.Error(), "PostgreSQL 초기화 실패: 권한 부족(42501)")
	if one[bool](t, db, `SELECT to_regnamespace('tongmun') IS NOT NULL`) {
		t.Fatal("실패한 초기화가 스키마를 남겼습니다")
	}
}

// 형식이 틀린 프레임은 거절하고 연결은 둔다. 1 MiB를 넘는 프레임만 연결을 닫는다.
func TestUpgradeIsRefused(t *testing.T) {
	db := store(t)
	httpsPort := port(t)
	env := append(signIn("e"), fmt.Sprintf("BACKEND_HTTP_PORT=%d", httpsPort))
	server := spawn(t, db, fmt.Sprintf("ws://127.0.0.1:%d/ws", port(t)), env...)
	server.ready(server.addr)
	token := wire(t, db, "a", []string{}, []string{})
	key := grant(t, db, "key", []string{}, []string{})
	for _, tt := range []struct {
		name, path string
		header     http.Header
		status     int
	}{
		{"평문 거절", "/ws", http.Header{"Authorization": bearer(token)}, 401},
		{"토큰 없음", "/ws", nil, 401},
		{"모르는 토큰", "/ws", http.Header{"Authorization": bearer(strings.Repeat("z", 40))}, 401},
		{"토큰 둘", "/ws", http.Header{"Authorization": {"Bearer " + token, "Bearer " + token}}, 401},
		{"https 문의 키", "/ws", http.Header{"Authorization": bearer(key)}, 401},
		{"Origin", "/ws", http.Header{"Authorization": bearer(token), "Origin": {"http://" + server.addr}}, 401},
		{"질의", "/ws?x=1", http.Header{"Authorization": bearer(token)}, 401},
		{"빈 질의", "/ws?", http.Header{"Authorization": bearer(token)}, 401},
		{"끝의 빗금", "/ws/", http.Header{"Authorization": bearer(token)}, 404},
		{"다른 경로", "/", http.Header{"Authorization": bearer(token)}, 404},
	} {
		if _, status, _ := server.open(tt.path, tt.header); status != tt.status {
			t.Errorf("%s: %d, want %d", tt.name, status, tt.status)
		}
	}
	// 평문이면 https 문은 열지 않는다.
	if c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", httpsPort)); err == nil {
		c.Close()
		t.Error("평문인데 https 문이 열렸습니다")
	}
}
