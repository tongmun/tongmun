package broker

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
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
