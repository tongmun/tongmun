package tongmun

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const (
	sessionApp       = "demo-app"
	sessionOperation = "demo-operation"

	// envSessionChild는 시험 바이너리를 자식 프로세스로 실행했음을 알리는 시험 전용 변수다.
	envSessionChild = "TONGMUN_TEST_SESSION_CHILD"

	// closeLimit은 유예 시간과 정리를 더한 Close의 한도다.
	closeLimit = 4500 * time.Millisecond
)

// sessionEnv는 임시 캐시와 환경변수만 쓰는 시험 환경 하나다.
type sessionEnv struct {
	t         *testing.T
	root      string // 인증 파일과 캐시를 모두 담은 임시 폴더
	cacheRoot string
	cache     string // os.UserCacheDir가 돌려주는 폴더
	port      string
}

func newSessionEnv(t *testing.T) *sessionEnv {
	t.Helper()
	e := &sessionEnv{t: t, root: t.TempDir()}
	e.cacheRoot = filepath.Join(e.root, "cache")
	if err := os.Mkdir(e.cacheRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"XDG_CACHE_HOME", "LocalAppData", "HOME"} {
		t.Setenv(name, e.cacheRoot)
	}
	for _, name := range []string{
		"TONGMUN_URL", envClientURL, envClientInstance, envClientTokenFile, envClientCAFile, envClientCertFile, envClientKeyFile,
	} {
		t.Setenv(name, "")
	}
	cache, err := os.UserCacheDir()
	if err != nil || !strings.HasPrefix(cache, e.cacheRoot) {
		t.Fatal("사용자 캐시가 임시 폴더로 바뀌지 않음")
	}
	e.cache = cache
	return e
}

func (e *sessionEnv) write(name string, data []byte) string {
	e.t.Helper()
	path := filepath.Join(e.root, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		e.t.Fatal(err)
	}
	return path
}

func (e *sessionEnv) target(rawURL string) {
	e.t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		e.t.Fatal(err)
	}
	e.port = u.Port()
	e.t.Setenv(envClientURL, rawURL)
	e.t.Setenv(envClientInstance, testInstance)
}

// plain은 ws 접속을 설정한다. 토큰 파일은 줄바꿈으로 끝난다.
func (e *sessionEnv) plain(rawURL string) {
	e.t.Helper()
	e.target(rawURL)
	e.t.Setenv(envClientTokenFile, e.write("token-file", []byte(testToken+"\n")))
}

// secure는 wss 접속을 설정한다.
func (e *sessionEnv) secure(addr string, ca *authority, cert *tls.Certificate) {
	e.t.Helper()
	e.target("wss://" + addr + "/ws")
	key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, f := range []struct {
		env, name, kind string
		der             []byte
	}{
		{envClientCAFile, "ca-file", "CERTIFICATE", ca.cert.Raw},
		{envClientCertFile, "cert-file", "CERTIFICATE", cert.Certificate[0]},
		{envClientKeyFile, "key-file", "PRIVATE KEY", key},
	} {
		e.t.Setenv(f.env, e.write(f.name, pem.EncodeToMemory(&pem.Block{Type: f.kind, Bytes: f.der})))
	}
}

// entries는 캐시 폴더 아래의 모든 파일과 폴더다.
func (e *sessionEnv) entries() []string {
	e.t.Helper()
	var got []string
	err := filepath.WalkDir(e.cacheRoot, func(path string, _ fs.DirEntry, err error) error {
		if path != e.cacheRoot {
			got = append(got, path)
		}
		return err
	})
	if err != nil {
		e.t.Error(err)
	}
	return got
}

// lockFile은 하나뿐인 잠금 파일을 확인하고 이름을 돌려준다.
func (e *sessionEnv) lockFile() string {
	e.t.Helper()
	files, err := os.ReadDir(filepath.Join(e.cache, "tongmun"))
	if err != nil {
		e.t.Fatal(err)
	}
	if len(files) != 1 {
		e.t.Fatalf("잠금 파일 수 = %d", len(files))
	}
	info, err := files[0].Info()
	if err != nil {
		e.t.Fatal(err)
	}
	if !info.Mode().IsRegular() || info.Size() != 0 {
		e.t.Errorf("잠금 파일이 빈 일반 파일이 아님: %v, %d바이트", info.Mode(), info.Size())
	}
	if strings.Contains(info.Name(), testInstance) {
		e.t.Errorf("잠금 파일 이름에 인스턴스가 있음: %s", info.Name())
	}
	return info.Name()
}

// safe는 warn이 받은 오류에 비공개 값이 없는지 본다.
func (e *sessionEnv) safe(err error) {
	noPrivate(e.t, err)
	for _, private := range []string{e.root, "-file", e.port} {
		if private != "" && strings.Contains(err.Error(), private) {
			e.t.Errorf("오류에 %q가 나옴: %v", private, err)
		}
	}
}

// warnings는 받은 오류를 모두 검사하고 채널로 넘기는 warn이다.
func (e *sessionEnv) warnings() (func(error), chan error) {
	got := make(chan error, 32)
	return func(err error) {
		e.safe(err)
		got <- err
	}, got
}

func (e *sessionEnv) start(warn func(error)) *Session {
	e.t.Helper()
	var s *Session
	within(e.t, "Start", func() { s = Start(context.Background(), sessionApp, sessionOperation, warn) })
	e.t.Cleanup(s.Close)
	return s
}

// sessionServer는 받은 메시지를 순서대로 넘겨주는 합성 서버다.
type sessionServer struct {
	url    string
	frames chan map[string]any
	peers  chan *peer
	ended  chan struct{} // 연결 하나가 끝날 때마다 받는다
}

// handler는 메시지를 기록한 뒤 answer를 부른다. 시험이 끝나기 전에 모든 연결을 정리한다.
func (e *sessionEnv) handler(answer func(*peer, map[string]any)) (*sessionServer, http.Handler) {
	srv := &sessionServer{
		frames: make(chan map[string]any, 64), peers: make(chan *peer, 16), ended: make(chan struct{}, 16),
	}
	var running sync.WaitGroup
	e.t.Cleanup(running.Wait) // 서버를 닫은 뒤에 돈다
	ws := handler(e.t, func(p *peer) {
		srv.peers <- p
		defer func() { srv.ended <- struct{}{} }()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		for {
			_, data, err := p.ws.Read(ctx)
			if err != nil {
				return
			}
			var f map[string]any
			if err := json.Unmarshal(data, &f); err != nil {
				e.t.Errorf("서버가 JSON이 아닌 메시지를 받음")
				return
			}
			for _, text := range []string{string(data), fmt.Sprint(f)} {
				if strings.Contains(text, testToken) || strings.Contains(text, e.root) {
					e.t.Errorf("서버가 받은 메시지에 토큰이나 경로가 있음: %s", data)
				}
			}
			srv.frames <- f
			answer(p, f)
		}
	})
	return srv, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		running.Add(1)
		defer running.Done()
		ws(w, r)
	})
}

func (e *sessionEnv) serve(answer func(*peer, map[string]any)) *sessionServer {
	e.t.Helper()
	srv, h := e.handler(answer)
	srv.url = serve(e.t, h)
	return srv
}

// reply는 요청을 받아들이는 서버의 응답이다.
func reply(p *peer, f map[string]any) {
	answer := map[string]any{"version": 1}
	switch f["type"] {
	case "register":
		answer["type"], answer["instance"] = "registered", f["instance"]
	case "publish":
		answer["type"], answer["instance"] = "accepted", f["publisher"]
		answer["publisher"], answer["id"] = f["publisher"], f["id"]
	case "ack":
		answer["type"], answer["publisher"], answer["id"] = "acked", f["publisher"], f["id"]
	default:
		return
	}
	data, err := json.Marshal(answer)
	if err != nil {
		p.t.Error(err)
	}
	p.send(string(data))
}

// holding은 kind 메시지의 응답을 release를 부를 때까지 미룬다.
func holding(t *testing.T, kind string) (answer func(*peer, map[string]any), release func()) {
	held := make(chan struct{})
	release = sync.OnceFunc(func() { close(held) })
	return func(p *peer, f map[string]any) {
		if f["type"] == kind {
			<-held
		}
		reply(p, f)
	}, release
}

func (srv *sessionServer) next(t *testing.T, kind string) map[string]any {
	t.Helper()
	f := take(t, kind+" 메시지", srv.frames)
	if f["type"] != kind || f["version"] != 1.0 {
		t.Fatalf("받은 메시지 = %v, 원하는 type = %s", f, kind)
	}
	return f
}

// rest는 연결이 끝나기를 기다리고 아직 꺼내지 않은 메시지를 돌려준다.
func (srv *sessionServer) rest(t *testing.T) []map[string]any {
	t.Helper()
	take(t, "연결 종료", srv.ended)
	var got []map[string]any
	for {
		select {
		case f := <-srv.frames:
			got = append(got, f)
		default:
			return got
		}
	}
}

func (srv *sessionServer) nothingMore(t *testing.T) {
	t.Helper()
	if got := srv.rest(t); len(got) != 0 {
		t.Errorf("더 보낸 메시지 = %v", got)
	}
}

func take[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatalf("%s: 기한 안에 오지 않음", what)
	}
	var zero T
	return zero
}

func noWarnings(t *testing.T, warned <-chan error) {
	t.Helper()
	select {
	case err := <-warned:
		t.Errorf("warn이 불림: %v", err)
	default:
	}
}

// checkState는 결과나 상태 발행의 주제와 payload를 확인한다.
func checkState(t *testing.T, f map[string]any, topic string, want map[string]any) {
	t.Helper()
	want["app"], want["operation"] = sessionApp, sessionOperation
	if f["topic"] != topic || !reflect.DeepEqual(f["payload"], want) {
		t.Errorf("publish = %v, 원하는 주제 = %s, payload = %v", f, topic, want)
	}
	if id, _ := f["id"].(string); id == "" {
		t.Error("publish에 id가 없음")
	}
}

func checkResult(t *testing.T, f map[string]any, outcome string, counts map[string]any) {
	t.Helper()
	checkState(t, f, testInstance+".result", map[string]any{"outcome": outcome, "counts": counts})
}

func statusRequest(id string) string {
	return strings.Replace(delivery(id), `"t.in"`, `"`+testInstance+`.status.requested"`, 1)
}

func sessionListener(t *testing.T) *net.TCPListener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln.(*net.TCPListener)
}

// untouched는 스스로 접속해 그것이 첫 접속인지 본다. 앞선 접속이 있으면 먼저 나온다.
func untouched(t *testing.T, ln *net.TCPListener) {
	t.Helper()
	own, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer own.Close()
	ln.SetDeadline(time.Now().Add(10 * time.Second))
	first, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if first.RemoteAddr().String() != own.LocalAddr().String() {
		t.Error("세션이 접속함")
	}
}

func TestSessionDisabledByDefault(t *testing.T) {
	e := newSessionEnv(t)
	ln := sessionListener(t)
	addr := ln.Addr().String()
	ca := newAuthority(t)
	e.secure(addr, ca, ca.client())
	e.plain("ws://" + addr + "/ws")
	t.Setenv("TONGMUN_URL", "ws://"+addr+"/ws")
	t.Setenv(envClientURL, "")

	warn, warned := e.warnings()
	for _, w := range []func(error){warn, nil} {
		s := e.start(w)
		within(t, "Report와 Close", func() {
			s.Report("success", map[string]int64{"n": 1})
			s.Report("synthetic-bad", nil)
			s.Close()
			s.Close()
		})
		if s.done != nil {
			t.Error("비연결 세션이 고루틴을 시작함")
		}
	}
	untouched(t, ln)
	noWarnings(t, warned)
	if got := e.entries(); len(got) != 0 {
		t.Errorf("캐시에 생긴 것 = %v", got)
	}
}

func TestSessionRegister(t *testing.T) {
	e := newSessionEnv(t)
	srv := e.serve(reply)
	e.plain(srv.url) // Bearer 토큰은 handler가 확인한다
	warn, warned := e.warnings()
	s := e.start(warn)
	want := map[string]any{
		"type": "register", "version": 1.0, "instance": testInstance,
		"publish":   []any{testInstance + ".result", testInstance + ".status"},
		"subscribe": []any{testInstance + ".status.requested"},
	}
	if f := srv.next(t, "register"); !reflect.DeepEqual(f, want) {
		t.Errorf("register = %v", f)
	}
	s.Close()
	srv.nothingMore(t)
	noWarnings(t, warned)
}

func TestSessionResult(t *testing.T) {
	e := newSessionEnv(t)
	srv := e.serve(reply)
	e.plain(srv.url)
	warn, warned := e.warnings()
	s := e.start(warn)
	srv.next(t, "register")

	counts := map[string]int64{"done": 3, "skipped": 0}
	s.Report("success", counts)
	counts["done"] = 99 // 호출자가 나중에 바꿔도 보고에는 영향이 없다
	f := srv.next(t, "publish")
	checkResult(t, f, "success", map[string]any{"done": 3.0, "skipped": 0.0})
	if f["publisher"] != testInstance {
		t.Errorf("publisher = %v", f["publisher"])
	}
	if _, ok := f["reply_to"]; ok {
		t.Errorf("답이 아닌 결과에 reply_to가 있음: %v", f)
	}
	// 앞 보고가 accepted를 받아야 다음 보고가 온다.
	s.Report("failure", nil)
	checkResult(t, srv.next(t, "publish"), "failure", map[string]any{})
	s.Close()
	srv.nothingMore(t)
	noWarnings(t, warned)
}

func TestSessionLatestReportOnly(t *testing.T) {
	report := func(t *testing.T, s *Session, from, to int64) {
		within(t, "응답 없는 서버에 Report", func() {
			for n := from; n <= to; n++ {
				s.Report("success", map[string]int64{"n": n})
			}
		})
	}
	t.Run("접속 중", func(t *testing.T) {
		e := newSessionEnv(t)
		answer, release := holding(t, "register")
		srv := e.serve(answer)
		t.Cleanup(release)
		e.plain(srv.url)
		warn, warned := e.warnings()
		s := e.start(warn)
		srv.next(t, "register")
		report(t, s, 1, 5)
		release()
		checkResult(t, srv.next(t, "publish"), "success", map[string]any{"n": 5.0})
		s.Close()
		srv.nothingMore(t)
		noWarnings(t, warned)
	})
	t.Run("앞 보고의 응답을 기다리는 중", func(t *testing.T) {
		e := newSessionEnv(t)
		answer, release := holding(t, "publish")
		srv := e.serve(answer)
		t.Cleanup(release)
		e.plain(srv.url)
		warn, warned := e.warnings()
		s := e.start(warn)
		srv.next(t, "register")
		report(t, s, 1, 1)
		checkResult(t, srv.next(t, "publish"), "success", map[string]any{"n": 1.0})
		report(t, s, 2, 5)
		release()
		checkResult(t, srv.next(t, "publish"), "success", map[string]any{"n": 5.0})
		s.Close()
		srv.nothingMore(t)
		noWarnings(t, warned)
	})
}

func TestSessionStatus(t *testing.T) {
	e := newSessionEnv(t)
	srv := e.serve(reply)
	e.plain(srv.url)
	warn, warned := e.warnings()
	s := e.start(warn)
	srv.next(t, "register")
	p := take(t, "서버 연결", srv.peers)

	status := func(id, outcome string, counts map[string]any) {
		t.Helper()
		f := srv.next(t, "publish")
		checkState(t, f, testInstance+".status",
			map[string]any{"outcome": outcome, "counts": counts, "request_id": id})
		if want := (map[string]any{"publisher": "synthetic-b", "id": id}); !reflect.DeepEqual(f["reply_to"], want) {
			t.Errorf("reply_to = %v, 원하는 값 = %v", f["reply_to"], want)
		}
		want := map[string]any{"type": "ack", "version": 1.0, "publisher": "synthetic-b", "id": id}
		if f := srv.next(t, "ack"); !reflect.DeepEqual(f, want) {
			t.Errorf("ack = %v", f)
		}
	}

	// 등록 응답보다 먼저 보내면 계약 위반이므로 첫 보고 없이 등록이 끝났음을 알 방법이 필요하다.
	// 첫 상태 요청은 reply 뒤에 보내는 아래 시험이 맡고, 여기서는 보고 뒤의 요청을 본다.
	s.Report("failure", map[string]int64{"failed": 2})
	checkResult(t, srv.next(t, "publish"), "failure", map[string]any{"failed": 2.0})
	p.send(statusRequest("d1"))
	status("d1", "failure", map[string]any{"failed": 2.0})

	// 새 결과의 publish가 왔으면 d1의 acked도 처리한 뒤다.
	s.Report("success", map[string]int64{"done": 7})
	checkResult(t, srv.next(t, "publish"), "success", map[string]any{"done": 7.0})
	p.send(statusRequest("d2"))
	status("d2", "success", map[string]any{"done": 7.0})

	s.Close()
	srv.nothingMore(t) // 상태 요청이 결과를 다시 발행하지 않았다
	noWarnings(t, warned)
}

// statusBus는 두 구독자(synthetic-b와 watcher)가 상태 주제를 함께 구독한 합성 서버다.
// knows가 거짓이면 0.1.1처럼 reply_to가 든 발행을 거절한다. 돌려주는 map은 구독자별로 배달한
// 요청 id이며 연결이 끝난 뒤에 읽는다.
func statusBus(e *sessionEnv, knows bool) (*sessionServer, map[string][]any) {
	got := map[string][]any{}
	srv := e.serve(func(p *peer, f map[string]any) {
		if f["type"] == "publish" {
			to, private := f["reply_to"].(map[string]any)
			if private && !knows {
				p.send(`{"type":"error","version":1,"code":"요청 형식 오류"}`)
				return
			}
			if f["topic"] == testInstance+".status" {
				for _, name := range []string{"synthetic-b", "watcher"} {
					if !private || to["publisher"] == name {
						got[name] = append(got[name], f["payload"].(map[string]any)["request_id"])
					}
				}
			}
		}
		reply(p, f)
	})
	return srv, got
}

func TestSessionStatusOnlyToRequester(t *testing.T) {
	e := newSessionEnv(t)
	srv, got := statusBus(e, true)
	e.plain(srv.url)
	warn, warned := e.warnings()
	s := e.start(warn)
	srv.next(t, "register")
	s.Report("success", nil)
	srv.next(t, "publish")
	take(t, "서버 연결", srv.peers).send(statusRequest("d1"))
	srv.next(t, "publish")
	srv.next(t, "ack")
	s.Close()
	srv.nothingMore(t)
	noWarnings(t, warned)
	if want := map[string][]any{"synthetic-b": {"d1"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("상태 배달 = %v, 원하는 값 = %v", got, want)
	}
}

// reply_to를 모르는 서버에서는 답을 퍼뜨리지 않고 알리기만 하며, 다음 요청과 보고는 이어진다.
func TestSessionStatusWithOlderServer(t *testing.T) {
	e := newSessionEnv(t)
	srv, got := statusBus(e, false)
	e.plain(srv.url)
	warn, warned := e.warnings()
	s := e.start(warn)
	srv.next(t, "register")
	p := take(t, "서버 연결", srv.peers)
	for _, id := range []string{"d1", "d2"} {
		s.Report("success", nil)
		checkResult(t, srv.next(t, "publish"), "success", map[string]any{})
		p.send(statusRequest(id))
		if f := srv.next(t, "publish"); f["reply_to"] == nil {
			t.Errorf("답에 reply_to가 없음: %v", f)
		}
		if f := srv.next(t, "ack"); f["id"] != id { // 답을 다시 보내지 않고 바로 확인한다
			t.Errorf("ack = %v", f)
		}
		if err := take(t, "warn", warned); !strings.Contains(err.Error(), "상태를 답하지 못함") || !strings.Contains(err.Error(), "요청 형식 오류") {
			t.Errorf("warn = %v", err)
		}
	}
	s.Report("failure", nil)
	checkResult(t, srv.next(t, "publish"), "failure", map[string]any{})
	s.Close()
	srv.nothingMore(t)
	noWarnings(t, warned)
	if len(got) != 0 {
		t.Errorf("상태가 퍼짐: %v", got)
	}
}

func TestSessionStatusBeforeReport(t *testing.T) {
	e := newSessionEnv(t)
	srv := e.serve(func(p *peer, f map[string]any) {
		reply(p, f)
		if f["type"] == "register" {
			p.send(statusRequest("d1"))
		}
	})
	e.plain(srv.url)
	warn, warned := e.warnings()
	s := e.start(warn)
	srv.next(t, "register")
	checkState(t, srv.next(t, "publish"), testInstance+".status",
		map[string]any{"outcome": "unknown", "counts": map[string]any{}, "request_id": "d1"})
	want := map[string]any{"type": "ack", "version": 1.0, "publisher": "synthetic-b", "id": "d1"}
	if f := srv.next(t, "ack"); !reflect.DeepEqual(f, want) {
		t.Errorf("ack = %v", f)
	}
	s.Close()
	srv.nothingMore(t)
	noWarnings(t, warned)
}

func TestSessionCloseDeliversLastReport(t *testing.T) {
	e := newSessionEnv(t)
	answer, release := holding(t, "publish")
	srv := e.serve(answer)
	t.Cleanup(release)
	e.plain(srv.url)
	warn, warned := e.warnings()
	s := e.start(warn)
	s.Report("success", map[string]int64{"n": 1})
	closed := make(chan struct{})
	go func() { s.Close(); close(closed) }()

	srv.next(t, "register")
	checkResult(t, srv.next(t, "publish"), "success", map[string]any{"n": 1.0})
	select {
	case <-closed:
		t.Error("accepted를 받기 전에 Close가 돌아옴")
	case <-time.After(100 * time.Millisecond):
	}
	release()
	take(t, "Close", closed)
	srv.nothingMore(t) // unregister도 보내지 않고 연결을 끊었다
	noWarnings(t, warned)
}

func TestSessionCloseGrace(t *testing.T) {
	for name, kind := range map[string]string{"등록 응답 없음": "register", "accepted 없음": "publish"} {
		t.Run(name, func(t *testing.T) {
			e := newSessionEnv(t)
			srv := e.serve(func(p *peer, f map[string]any) {
				if f["type"] != kind {
					reply(p, f)
				}
			})
			e.plain(srv.url)
			warn, warned := e.warnings()
			s := e.start(warn)
			s.Report("success", nil)
			srv.next(t, "register")
			if kind == "publish" {
				srv.next(t, "publish")
			}
			begin := time.Now()
			s.Close()
			if d := time.Since(begin); d < closeGrace-500*time.Millisecond || d > closeLimit {
				t.Errorf("Close에 %v 걸림", d)
			}
			if err := take(t, "warn", warned); !errors.Is(err, errCloseGrace) {
				t.Errorf("warn = %v", err)
			}
			srv.nothingMore(t)
		})
	}
}

func TestSessionCloseWithoutReport(t *testing.T) {
	t.Run("접속됨", func(t *testing.T) {
		e := newSessionEnv(t)
		srv := e.serve(reply)
		e.plain(srv.url)
		warn, warned := e.warnings()
		s := e.start(warn)
		srv.next(t, "register")
		within(t, "Close", func() { s.Close(); s.Close() })
		srv.nothingMore(t)
		s.Report("success", nil) // Close 뒤의 보고는 버린다
		noWarnings(t, warned)
	})
	t.Run("접속 중", func(t *testing.T) {
		e := newSessionEnv(t)
		srv := e.serve(func(*peer, map[string]any) {})
		e.plain(srv.url)
		warn, warned := e.warnings()
		s := e.start(warn)
		srv.next(t, "register")
		within(t, "Close", s.Close)
		srv.nothingMore(t)
		noWarnings(t, warned)
	})
}

func TestSessionFailureDoesNotDisturbCaller(t *testing.T) {
	at := func(kind string, act func(*peer)) func(*sessionEnv) {
		return func(e *sessionEnv) {
			e.plain(e.serve(func(p *peer, f map[string]any) {
				if f["type"] == kind {
					act(p)
					return
				}
				reply(p, f)
			}).url)
		}
	}
	for name, setup := range map[string]func(*sessionEnv){
		"닫힌 포트": func(e *sessionEnv) {
			ln := sessionListener(e.t)
			ln.Close()
			e.plain("ws://" + ln.Addr().String() + "/ws")
		},
		"토큰 파일 없음": func(e *sessionEnv) {
			ln := sessionListener(e.t)
			e.t.Cleanup(func() { untouched(e.t, ln) })
			e.plain("ws://" + ln.Addr().String() + "/ws")
			e.t.Setenv(envClientTokenFile, filepath.Join(e.root, "missing-file"))
		},
		"토큰 파일 미설정": func(e *sessionEnv) {
			ln := sessionListener(e.t)
			e.t.Cleanup(func() { untouched(e.t, ln) })
			e.plain("ws://" + ln.Addr().String() + "/ws")
			e.t.Setenv(envClientTokenFile, "")
		},
		"HTTP 응답 없이 끊김": func(e *sessionEnv) {
			e.plain(serve(e.t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
					conn.Close()
				}
			})))
		},
		"등록 거절":   at("register", func(p *peer) { p.send(`{"type":"error","version":1,"code":"synthetic_denied"}`) }),
		"등록 중 끊김": at("register", func(p *peer) { p.ws.CloseNow() }),
		"보고 중 끊김": at("publish", func(p *peer) { p.ws.CloseNow() }),
	} {
		t.Run(name, func(t *testing.T) {
			e := newSessionEnv(t)
			setup(e)
			record, warned := e.warnings()
			s := e.start(func(err error) {
				record(err)
				panic("synthetic panic")
			})
			within(t, "Report", func() { s.Report("success", nil) })
			take(t, "warn", warned)
			within(t, "실패 뒤 Report와 Close", func() {
				s.Report("failure", nil)
				s.Report("synthetic-bad", nil) // 이 호출 안에서 warn이 패닉한다
				s.Close()
			})

			quiet := e.start(nil)
			within(t, "warn 없는 Report", func() { quiet.Report("success", nil) })
			take(t, "warn 없는 세션의 종료", quiet.done)
			within(t, "warn 없는 Close", quiet.Close)
		})
	}
}

// 서버의 거절은 알리기만 하고 다음 보고는 계속 보낸다.
func TestSessionContinuesAfterRejectedReport(t *testing.T) {
	e := newSessionEnv(t)
	first := true
	srv := e.serve(func(p *peer, f map[string]any) {
		if f["type"] == "publish" && first {
			first = false
			p.send(`{"type":"error","version":1,"code":"synthetic_denied"}`)
			return
		}
		reply(p, f)
	})
	e.plain(srv.url)
	warn, warned := e.warnings()
	s := e.start(warn)
	srv.next(t, "register")
	s.Report("failure", nil)
	checkResult(t, srv.next(t, "publish"), "failure", map[string]any{})
	if err := take(t, "warn", warned); !strings.Contains(err.Error(), "synthetic_denied") {
		t.Errorf("warn = %v", err)
	}
	s.Report("success", nil)
	checkResult(t, srv.next(t, "publish"), "success", map[string]any{})
	s.Close()
	srv.nothingMore(t)
	noWarnings(t, warned)
}

func rejectingWith(code string) func(*sessionEnv) {
	return func(e *sessionEnv) {
		e.plain(e.serve(func(p *peer, _ map[string]any) {
			p.send(`{"type":"error","version":1,"code":"` + code + `"}`)
		}).url)
	}
}

// warnsSafely는 접속에 실패하는 세션의 warn을 검사한다. 검사는 warnings가 한다.
func warnsSafely(t *testing.T, setup func(*sessionEnv)) {
	e := newSessionEnv(t)
	setup(e)
	warn, warned := e.warnings()
	s := e.start(warn)
	take(t, "warn", warned)
	s.Close()
}

func TestSessionWarningsHidePrivateValues(t *testing.T) {
	for name, setup := range map[string]func(*sessionEnv){
		"토큰이 섞인 주소": func(e *sessionEnv) {
			e.plain("ws://127.0.0.1:1/ws")
			e.t.Setenv(envClientURL, "ws://"+testToken+"@127.0.0.1:1/ws")
		},
		"해석할 수 없는 주소": func(e *sessionEnv) {
			e.plain("ws://127.0.0.1:1/ws")
			e.t.Setenv(envClientURL, "ws://127.0.0.1:"+testToken+"/ws")
		},
		"헤더에 넣을 수 없는 토큰": func(e *sessionEnv) {
			e.plain("ws://127.0.0.1:1/ws")
			e.write("token-file", []byte(testToken+" "+testToken))
		},
		"토큰 자리에 폴더": func(e *sessionEnv) {
			e.plain("ws://127.0.0.1:1/ws")
			e.t.Setenv(envClientTokenFile, e.root)
		},
		"잠금 폴더 자리에 파일": func(e *sessionEnv) {
			e.plain("ws://127.0.0.1:1/ws")
			if err := os.MkdirAll(e.cache, 0o700); err != nil {
				e.t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(e.cache, "tongmun"), nil, 0o600); err != nil {
				e.t.Fatal(err)
			}
		},
		"토큰을 되돌려주는 HTTP 401": func(e *sessionEnv) {
			e.plain(serve(e.t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, r.Header.Get("Authorization"), http.StatusUnauthorized)
			})))
		},
		"토큰을 되돌려주는 code": rejectingWith(testToken),
		"문장이 온 code":     rejectingWith(testInstance + " at 127.0.0.1"),
		"비공개 값이 든 닫기 사유": func(e *sessionEnv) {
			e.plain(e.serve(func(p *peer, _ map[string]any) {
				p.ws.Close(websocket.StatusPolicyViolation, testToken+" "+testInstance)
			}).url)
		},
		"신뢰하지 않는 서버 인증서": func(e *sessionEnv) {
			ca, other := newAuthority(e.t), newAuthority(e.t)
			addr, _ := secureServer(e.t, &tls.Config{
				Certificates: []tls.Certificate{*other.server()}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: ca.pool,
			}, http.NotFoundHandler())
			e.secure(addr, ca, ca.client())
		},
		"거절된 클라이언트 인증서": func(e *sessionEnv) {
			ca, other := newAuthority(e.t), newAuthority(e.t)
			addr, _ := secureServer(e.t, &tls.Config{
				Certificates: []tls.Certificate{*ca.server()}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: ca.pool,
			}, http.NotFoundHandler())
			e.secure(addr, ca, other.client())
		},
	} {
		t.Run(name, func(t *testing.T) { warnsSafely(t, setup) })
	}
}

// 고정 이름 꼴의 거절 코드에 인스턴스나 주소가 들어 있어도 warn에 나오면 안 된다.
func TestSessionWarningHidesReflectedIdentity(t *testing.T) {
	for name, code := range map[string]string{"인스턴스": testInstance, "주소": "127.0.0.1"} {
		t.Run(name, func(t *testing.T) { warnsSafely(t, rejectingWith(code)) })
	}
}

func TestSessionMutualTLS(t *testing.T) {
	e := newSessionEnv(t)
	ca := newAuthority(t)
	srv, h := e.handler(reply) // Authorization이 없는지는 handler가 확인한다
	addr, _ := secureServer(t, &tls.Config{
		Certificates: []tls.Certificate{*ca.server()}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: ca.pool,
	}, h)
	e.secure(addr, ca, ca.client())
	t.Setenv(envClientTokenFile, e.write("token-file", []byte(testToken+"\n")))
	warn, warned := e.warnings()
	s := e.start(warn)
	if f := srv.next(t, "register"); f["instance"] != testInstance {
		t.Errorf("register = %v", f)
	}
	s.Report("success", map[string]int64{"n": 1})
	checkResult(t, srv.next(t, "publish"), "success", map[string]any{"n": 1.0})
	s.Close()
	srv.nothingMore(t)
	noWarnings(t, warned)
}

func TestSessionSecureFilesRequired(t *testing.T) {
	ca := newAuthority(t)
	cert := ca.client()
	for _, name := range []string{envClientCAFile, envClientCertFile, envClientKeyFile} {
		for kind, missing := range map[string]string{"미설정": "", "파일 없음": "missing-file"} {
			t.Run(name+" "+kind, func(t *testing.T) {
				e := newSessionEnv(t)
				ln := sessionListener(t)
				e.secure(ln.Addr().String(), ca, cert)
				if missing != "" {
					missing = filepath.Join(e.root, missing)
				}
				t.Setenv(name, missing)
				warn, warned := e.warnings()
				s := e.start(warn)
				take(t, "warn", warned)
				take(t, "세션 종료", s.done)
				untouched(t, ln)
			})
		}
	}
}

func TestSessionPlainOnlyOnLoopback(t *testing.T) {
	// 뒤의 둘은 시도했다면 시험 listener에 닿는 주소다.
	for _, host := range []string{"192.0.2.1", "localhost", "0.0.0.0"} {
		t.Run(host, func(t *testing.T) {
			e := newSessionEnv(t)
			ln := sessionListener(t)
			_, port, err := net.SplitHostPort(ln.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			e.plain("ws://" + net.JoinHostPort(host, port) + "/ws")
			warn, warned := e.warnings()
			s := e.start(warn)
			if err := take(t, "warn", warned); !strings.Contains(err.Error(), "루프백") || strings.Contains(err.Error(), host) {
				t.Errorf("warn = %v", err)
			}
			take(t, "세션 종료", s.done)
			untouched(t, ln)
		})
	}
}

func TestSessionLock(t *testing.T) {
	e := newSessionEnv(t)
	srv := e.serve(reply)
	e.plain(srv.url)
	warn, warned := e.warnings()
	winner, loser := e.start(warn), e.start(warn)
	srv.next(t, "register")
	select {
	case <-loser.done:
	case <-winner.done:
		winner, loser = loser, winner
	case <-time.After(10 * time.Second):
		t.Fatal("같은 인스턴스의 세션 둘이 모두 살아 있음")
	}
	name := e.lockFile()
	within(t, "접속하지 못한 세션의 Report와 Close", func() {
		loser.Report("failure", nil)
		loser.Close()
	})
	// 진 세션을 닫아도 이긴 세션의 잠금과 연결은 그대로다.
	again := e.start(warn)
	take(t, "잠긴 인스턴스의 세션 종료", again.done)
	winner.Report("success", nil)
	checkResult(t, srv.next(t, "publish"), "success", map[string]any{})
	winner.Close()
	srv.nothingMore(t)
	if got := e.lockFile(); got != name {
		t.Errorf("Close 뒤 잠금 파일 = %s, 앞서는 %s", got, name)
	}

	next := e.start(warn)
	srv.next(t, "register")
	next.Close()
	srv.nothingMore(t)
	if got := e.lockFile(); got != name {
		t.Errorf("다시 잡은 잠금 파일 = %s, 앞서는 %s", got, name)
	}
	noWarnings(t, warned)
}

func TestSessionInstancesAreIndependent(t *testing.T) {
	const other = "synthetic-c"
	e := newSessionEnv(t)
	srv := e.serve(reply)
	e.plain(srv.url)
	warn, warned := e.warnings()
	first := e.start(warn)
	if f := srv.next(t, "register"); f["instance"] != testInstance {
		t.Errorf("register = %v", f)
	}
	t.Setenv(envClientInstance, other)
	second := e.start(warn)
	if f := srv.next(t, "register"); f["instance"] != other {
		t.Errorf("register = %v", f)
	}
	first.Report("success", nil)
	checkResult(t, srv.next(t, "publish"), "success", map[string]any{})
	second.Report("failure", nil)
	checkState(t, srv.next(t, "publish"), other+".result", map[string]any{"outcome": "failure", "counts": map[string]any{}})
	first.Close()
	second.Close()
	noWarnings(t, warned)
}

const childEnded = "session-ended"

// TestSessionChild는 TestSessionAcrossProcesses가 자식 프로세스로 실행한다.
// 표준 입력이 닫힐 때까지 세션을 열어 두고, 세션이 먼저 끝나면 한 줄로 알린다.
func TestSessionChild(t *testing.T) {
	if os.Getenv(envSessionChild) == "" {
		t.Skip("자식 프로세스에서만 실행한다")
	}
	s := Start(context.Background(), sessionApp, sessionOperation, func(error) { t.Error("warn이 불림") })
	if s.done == nil {
		t.Fatal("비연결 세션이 됨")
	}
	stop := make(chan struct{})
	go func() {
		io.Copy(io.Discard, os.Stdin)
		close(stop)
	}()
	select {
	case <-s.done:
		fmt.Println(childEnded)
		<-stop
	case <-stop:
	}
	s.Close()
}

type sessionChild struct {
	cmd    *exec.Cmd
	stdin  io.Closer
	ended  chan struct{} // 자식의 세션이 접속 없이 끝나면 닫힌다
	output chan struct{} // 자식의 출력이 끝나면 닫힌다
}

func startSessionChild(t *testing.T) *sessionChild {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestSessionChild$", "-test.count=1", "-test.timeout=60s")
	cmd.Env = append(os.Environ(), envSessionChild+"=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	c := &sessionChild{cmd, stdin, make(chan struct{}), make(chan struct{})}
	go func() {
		defer close(c.output)
		ended := sync.OnceFunc(func() { close(c.ended) })
		for lines := bufio.NewScanner(stdout); lines.Scan(); {
			if lines.Text() == childEnded {
				ended()
			}
		}
	}()
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			c.kill()
		}
	})
	return c
}

func (c *sessionChild) kill() {
	c.cmd.Process.Kill()
	<-c.output
	c.cmd.Wait()
}

func (c *sessionChild) finish(t *testing.T) {
	t.Helper()
	c.stdin.Close()
	take(t, "자식 프로세스 종료", c.output)
	if err := c.cmd.Wait(); err != nil {
		t.Errorf("자식 프로세스 = %v", err)
	}
}

func TestSessionAcrossProcesses(t *testing.T) {
	e := newSessionEnv(t)
	srv := e.serve(reply)
	e.plain(srv.url)
	winner, loser := startSessionChild(t), startSessionChild(t)
	srv.next(t, "register")
	select {
	case <-loser.ended:
	case <-winner.ended:
		winner, loser = loser, winner
	case <-time.After(10 * time.Second):
		t.Fatal("같은 인스턴스의 프로세스 둘이 모두 접속하려 함")
	}
	loser.finish(t)
	select {
	case <-winner.ended:
		t.Fatal("두 프로세스의 세션이 모두 끝남")
	case <-srv.ended:
		t.Fatal("진 프로세스가 끝나면서 연결이 끊김")
	case f := <-srv.frames:
		t.Fatalf("두 번째 메시지 = %v", f)
	default:
	}
	name := e.lockFile()

	winner.kill() // 정리할 기회 없이 끝나도 운영체제가 잠금을 푼다
	srv.nothingMore(t)
	if got := e.lockFile(); got != name {
		t.Errorf("프로세스가 끝난 뒤 잠금 파일 = %s, 앞서는 %s", got, name)
	}

	// Windows는 강제로 끝난 프로세스의 잠금을 조금 늦게 풀 수 있다.
	for attempts := 20; ; attempts-- {
		next := startSessionChild(t)
		select {
		case f := <-srv.frames:
			if f["type"] != "register" {
				t.Errorf("새 프로세스의 메시지 = %v", f)
			}
			next.finish(t)
			srv.nothingMore(t)
			return
		case <-next.ended:
			next.finish(t)
			if runtime.GOOS != "windows" || attempts == 0 {
				t.Fatal("잠금이 풀렸는데 새 프로세스가 접속하지 않음")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("새 프로세스가 기한 안에 접속하지 않음")
		}
	}
}

func TestSessionReportValidation(t *testing.T) {
	e := newSessionEnv(t)
	srv := e.serve(reply)
	e.plain(srv.url)
	warn, warned := e.warnings()
	s := e.start(warn)
	srv.next(t, "register")
	for _, outcome := range []string{"", "unknown", "SUCCESS", "synthetic/outcome"} {
		s.Report(outcome, nil)
		if err := take(t, "warn", warned); !errors.Is(err, errReportOutcome) {
			t.Errorf("%q: warn = %v", outcome, err)
		}
	}
	for _, name := range []string{"", "synthetic/path", `synthetic\path`, "두 단어", "a b", "a\n", strings.Repeat("a", 65)} {
		s.Report("success", map[string]int64{"ok": 1, name: 1})
		if err := take(t, "warn", warned); !errors.Is(err, errReportCounts) {
			t.Errorf("%q: warn = %v", name, err)
		}
	}
	longest := strings.Repeat("a", 64)
	s.Report("success", map[string]int64{longest: -1})
	checkResult(t, srv.next(t, "publish"), "success", map[string]any{longest: -1.0})
	s.Close()
	srv.nothingMore(t)
	noWarnings(t, warned)
}

// 보낼 수 있는 크기를 넘은 보고는 버리고 알리며, 세션은 다음 보고를 계속 보낸다.
func TestSessionReportTooBig(t *testing.T) {
	e := newSessionEnv(t)
	srv := e.serve(reply)
	e.plain(srv.url)
	warn, warned := e.warnings()
	s := e.start(warn)
	srv.next(t, "register")
	counts := map[string]int64{}
	for i := range 20000 {
		counts[fmt.Sprintf("%064d", i)] = 1
	}
	s.Report("success", counts)
	select {
	case <-warned:
	case <-s.done:
		select {
		case <-warned:
		default:
			t.Error("warn 없이 세션이 끝남")
		}
		t.Fatal("너무 큰 보고 하나로 세션이 끝남")
	case <-time.After(10 * time.Second):
		t.Fatal("warn이 기한 안에 불리지 않음")
	}
	s.Report("failure", nil)
	checkResult(t, srv.next(t, "publish"), "failure", map[string]any{})
}
