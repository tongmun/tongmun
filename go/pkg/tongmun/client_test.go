package tongmun

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// 모든 값은 시험용으로 지어냈다.
const (
	testToken    = "synthetic-token-0001"
	testInstance = "synthetic-a"
)

// prompt는 취소나 닫기가 끝나야 하는 시간이다. 라이브러리의 5초 대기보다 짧다.
const prompt = 2 * time.Second

// peer는 합성 통문 서버 쪽 연결이다.
type peer struct {
	t  *testing.T
	ws *websocket.Conn
}

func (p *peer) read() map[string]any {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	kind, data, err := p.ws.Read(ctx)
	if err != nil {
		return nil
	}
	var f map[string]any
	if kind != websocket.MessageText || json.Unmarshal(data, &f) != nil {
		p.t.Errorf("서버가 JSON 텍스트가 아닌 메시지를 받음")
	}
	return f
}

func (p *peer) expect(kind string) map[string]any {
	f := p.read()
	if f["type"] != kind || f["version"] != float64(1) {
		p.t.Errorf("받은 메시지 = %v, 원하는 type = %s", f, kind)
	}
	return f
}

func (p *peer) send(s string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p.ws.Write(ctx, websocket.MessageText, []byte(s))
}

func (p *peer) register() map[string]any {
	f := p.expect("register")
	p.send(`{"type":"registered","version":1,"instance":"synthetic-a"}`)
	return f
}

// untilClosed는 상대가 연결을 끊을 때까지 기다리고, 그 전에 온 메시지를 돌려준다.
func (p *peer) untilClosed() []map[string]any {
	var got []map[string]any
	for {
		f := p.read()
		if f == nil {
			return got
		}
		got = append(got, f)
	}
}

func accepted(id string) string {
	return `{"type":"accepted","version":1,"instance":"synthetic-a","publisher":"synthetic-a","id":"` + id + `"}`
}

func delivery(id string) string {
	return `{"type":"delivery","version":1,"publisher":"synthetic-b","id":"` + id +
		`","topic":"t.in","occurred_at":"2026-01-02T03:04:05+09:00","subject":"s","payload":{"n":1}}`
}

func acked(id string) string {
	return `{"type":"acked","version":1,"publisher":"synthetic-b","id":"` + id + `"}`
}

func handler(t *testing.T, script func(*peer)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		want := []string{"Bearer " + testToken}
		if r.TLS != nil {
			want = nil // wss는 인증서로만 인증한다
		}
		if !reflect.DeepEqual(r.Header["Authorization"], want) || r.RequestURI != "/ws" {
			t.Errorf("접속 요청이 계약과 다름: %s", r.RequestURI)
		}
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("Accept: %v", err)
			return
		}
		ws.SetReadLimit(maxMessageBytes)
		defer ws.CloseNow()
		script(&peer{t, ws})
	}
}

func serve(t *testing.T, h http.Handler) string {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return "ws" + strings.TrimPrefix(s.URL, "http") + "/ws"
}

func testConfig(url string) Config {
	return Config{URL: url, Token: testToken, Instance: testInstance}
}

func testContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func dialScript(t *testing.T, script func(*peer)) *Client {
	t.Helper()
	c, err := Connect(testContext(t), testConfig(serve(t, handler(t, script))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func outgoing(id string) Message {
	return Message{ID: id, Topic: "t.out", Subject: "s", OccurredAt: time.Unix(1, 0).UTC(), Payload: json.RawMessage(`{"x":"<&>"}`)}
}

func within(t *testing.T, what string, f func()) {
	t.Helper()
	start := time.Now()
	f()
	if d := time.Since(start); d > prompt {
		t.Errorf("%s에 %v 걸림", what, d)
	}
}

// noPrivate는 오류에 토큰, 주소, 인스턴스, 인증서의 이름이 없는지 본다.
func noPrivate(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("오류가 나야 함")
	}
	for _, private := range []string{testToken, testInstance, "127.0.0.1", "localhost", ".invalid", "synthetic-person", "synthetic-server", "synthetic-private-ca"} {
		if strings.Contains(err.Error(), private) {
			t.Errorf("오류에 %q가 나옴: %v", private, err)
		}
	}
}

func TestConfigRejectedBeforeDial(t *testing.T) {
	for _, u := range []string{
		"", "://", "http://127.0.0.1:1/ws", "https://127.0.0.1:1/ws", "WSX://127.0.0.1:1/ws",
		"ws://localhost:1/ws", "ws://192.0.2.1:1/ws", "ws://0.0.0.0:1/ws", "ws://[2001:db8::1]:1/ws", "ws://[::1%25lo]:1/ws",
		"ws://127.0.0.1.example:1/ws", "ws://127.1:1/ws",
		"wss://" + testToken + "@example.invalid:1/ws", "wss://u:" + testToken + "@example.invalid:1/ws",
		"wss://example.invalid:1/ws?token=" + testToken, "wss://example.invalid:1/ws?",
		"wss://example.invalid:1/ws#" + testToken, "wss://example.invalid:1/ws#",
		"wss://example.invalid/ws", "wss://:1/ws", "wss://example.invalid:0/ws", "wss://example.invalid:65536/ws",
		"wss://example.invalid:1", "wss://example.invalid:1/", "wss://example.invalid:1/ws/", "wss://example.invalid:1/%77s",
		"wss://example.invalid:" + testToken + "/ws",
	} {
		_, err := Connect(context.Background(), testConfig(u))
		noPrivate(t, err)
		if strings.Contains(err.Error(), "접속 실패") {
			t.Errorf("%q: 접속을 시도함: %v", u, err)
		}
	}
	for _, u := range []string{"ws://127.0.0.1:1/ws", "ws://127.9.9.9:1/ws", "ws://[::1]:1/ws", "wss://example.invalid:1/ws"} {
		if err := checkURL(u); err != nil {
			t.Errorf("%q: %v", u, err)
		}
	}
	for _, change := range []func(*Config){
		func(c *Config) { c.Token = "" },
		func(c *Config) { c.Token = testToken + "\r\nX-Evil: 1" },
		func(c *Config) { c.Token = testToken + " " },
		func(c *Config) { c.Instance = "" },
		func(c *Config) { c.Instance = "\xff" },
		func(c *Config) { c.Publish = []string{""} },
	} {
		cfg := testConfig("ws://127.0.0.1:1/ws")
		change(&cfg)
		_, err := Connect(context.Background(), cfg)
		noPrivate(t, err)
		if strings.Contains(err.Error(), "접속 실패") {
			t.Errorf("잘못된 설정으로 접속을 시도함: %v", err)
		}
	}
}

func TestRegisterFrame(t *testing.T) {
	got := make(chan map[string]any, 2)
	url := serve(t, handler(t, func(p *peer) { got <- p.register(); p.untilClosed() }))
	cfg := testConfig(url)
	for _, want := range []map[string]any{
		{"type": "register", "version": 1.0, "instance": testInstance, "publish": []any{}, "subscribe": []any{}},
		{"type": "register", "version": 1.0, "instance": testInstance, "publish": []any{"t.out"}, "subscribe": []any{"t.in"}},
	} {
		c, err := Connect(testContext(t), cfg)
		if err != nil {
			t.Fatal(err)
		}
		c.Close()
		if f := <-got; !reflect.DeepEqual(f, want) {
			t.Errorf("register = %v, 원하는 값 = %v", f, want)
		}
		cfg.Publish, cfg.Subscribe = []string{"t.out"}, []string{"t.in"}
	}
}

func TestSubscriptionRulesReconnect(t *testing.T) {
	got := make(chan map[string]any, 3)
	cfg := testConfig(serve(t, handler(t, func(p *peer) { got <- p.register(); p.untilClosed() })))
	cfg.Subscribe = []string{"t.in"}
	doc := "## tangdown:주제\n- 이 문서는 `policy` 의 `Subscription` 이다\n" +
		"## tangdown:참조\n- `비교` 는 `tangstd/expression` 에서 참조한다\n" +
		"## tangdown:규칙\n- `대상` 은 {value: 맥락[\"payload\"][\"type\"], target: \"decision_required\"} 을 기준으로 하는 `비교`.`Equals` 쓰는 규칙이다\n" +
		"## tangdown:사안\n- `수신` 의 경우에\n  1. `대상` 은 일반 규칙이다\n"
	cfg.SubscriptionRules = []SubscriptionRule{{Topic: "t.in", Tangdown: doc}}
	for i := 0; i < 3; i++ {
		want := []any{map[string]any{"topic": "t.in", "tangdown": doc}}
		if i == 2 {
			cfg.SubscriptionRules = []SubscriptionRule{}
			want = []any{}
		}
		c, err := Connect(testContext(t), cfg)
		if err != nil {
			t.Fatal(err)
		}
		c.Close()
		if !reflect.DeepEqual((<-got)["subscription_rules"], want) {
			t.Fatal("등록 조건 전송 불일치")
		}
	}
}

func TestSubscriptionRuleLimits(t *testing.T) {
	cfg := testConfig("ws://127.0.0.1:1234/ws")
	for _, topic := range "abcdefghijklmnopqrstuvwxyzABCDEFG" {
		cfg.Subscribe = append(cfg.Subscribe, string(topic))
	}
	if err := checkConfig(cfg); err != nil {
		t.Fatal(err)
	}
	for _, rules := range [][]SubscriptionRule{
		{{"other", "x"}}, {{"a", "x"}, {"a", "y"}}, {{"a", " "}}, {{"a", "\xff"}}, {{"a", strings.Repeat("한", 2731)}},
	} {
		cfg.SubscriptionRules = rules
		if checkConfig(cfg) == nil {
			t.Fatal("잘못된 구독 조건 통과")
		}
	}
	for _, size := range []int{1, 8192} {
		cfg.SubscriptionRules = nil
		for i, topic := range cfg.Subscribe {
			cfg.SubscriptionRules = append(cfg.SubscriptionRules, SubscriptionRule{topic, strings.Repeat("x", size)})
			if (checkConfig(cfg) == nil) != (i < 32 && (i+1)*size <= 65536) {
				t.Fatal(i, size)
			}
		}
	}
}

func TestRegisterRejected(t *testing.T) {
	closed := make(chan struct{})
	url := serve(t, handler(t, func(p *peer) {
		p.expect("register")
		p.send(`{"type":"error","version":1,"code":"synthetic_denied"}`)
		p.untilClosed()
		close(closed)
	}))
	_, err := Connect(testContext(t), testConfig(url))
	var rejected *rejectedError
	if !errors.As(err, &rejected) || rejected.Code != "synthetic_denied" {
		t.Errorf("err = %v", err)
	}
	<-closed
}

func TestRedirectBlocked(t *testing.T) {
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer target.Close()
	for _, status := range []int{301, 302, 303, 307, 308} {
		url := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/ws?"+r.Header.Get("Authorization"), status)
		}))
		_, err := Connect(testContext(t), testConfig(url))
		noPrivate(t, err)
	}
	if hits.Load() != 0 {
		t.Error("리다이렉트를 따라감")
	}
}

func TestTokenReflectedByServer(t *testing.T) {
	for name, h := range map[string]http.Handler{
		"HTTP 401": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, r.Header.Get("Authorization"), http.StatusUnauthorized)
		}),
		"잘못된 101": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Connection", "Upgrade")
			w.Header().Set("Upgrade", testToken)
			w.WriteHeader(http.StatusSwitchingProtocols)
		}),
		"HTTP가 아닌 응답": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, _, _ := http.NewResponseController(w).Hijack()
			io.WriteString(conn, testToken+"\r\n\r\n")
			conn.Close()
		}),
		"error code": handler(t, func(p *peer) {
			p.expect("register")
			p.send(`{"type":"error","version":1,"code":"bad ` + testToken + `"}`)
			p.untilClosed()
		}),
		"닫기 사유": handler(t, func(p *peer) {
			p.expect("register")
			p.ws.Close(websocket.StatusPolicyViolation, testToken)
		}),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Connect(testContext(t), testConfig(serve(t, h)))
			noPrivate(t, err)
		})
	}
}

func TestPublishWhileReceiving(t *testing.T) {
	frames := make(chan map[string]any, 2)
	receiving := make(chan struct{})
	c := dialScript(t, func(p *peer) {
		p.register()
		frames <- p.expect("publish")
		p.send(delivery("d1")) // 응답보다 먼저 온 배달
		<-receiving
		p.send(accepted("e1"))
		frames <- p.expect("ack")
		p.send(acked("d1"))
		p.untilClosed()
	})
	ctx := testContext(t)
	got := make(chan Message, 1)
	go func() {
		m, err := c.Receive(ctx)
		if err != nil {
			t.Error(err)
		}
		got <- m
		close(receiving) // publish가 응답을 기다리는 중에 배달을 받았다
	}()
	if err := c.Publish(ctx, outgoing("e1")); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"type": "publish", "version": 1.0, "id": "e1", "publisher": testInstance, "topic": "t.out",
		"occurred_at": "1970-01-01T00:00:01Z", "subject": "s", "payload": map[string]any{"x": "<&>"}}
	if f := <-frames; !reflect.DeepEqual(f, want) {
		t.Errorf("publish = %v", f)
	}
	m := <-got
	if m.Publisher != "synthetic-b" || m.ID != "d1" || m.Topic != "t.in" || m.Subject != "s" || string(m.Payload) != `{"n":1}` ||
		m.OccurredAt.Format(time.RFC3339) != "2026-01-02T03:04:05+09:00" || m.ReplyTo != nil || m.Kind != "report" || m.Recipient != nil {
		t.Errorf("delivery = %+v", m)
	}
	if err := c.Ack(ctx, m); err != nil {
		t.Fatal(err)
	}
	if f := <-frames; !reflect.DeepEqual(f, map[string]any{"type": "ack", "version": 1.0, "publisher": "synthetic-b", "id": "d1"}) {
		t.Errorf("ack = %v", f)
	}
}

func TestRequestsAreSerial(t *testing.T) {
	const n = 8
	c := dialScript(t, func(p *peer) {
		p.register()
		in := make(chan map[string]any)
		go func() {
			defer close(in)
			for f := p.read(); f != nil; f = p.read() {
				in <- f
			}
		}()
		for range n {
			f := <-in
			select {
			case extra := <-in:
				t.Errorf("응답 전에 다음 요청이 옴: %v", extra)
			case <-time.After(20 * time.Millisecond):
			}
			id, _ := f["id"].(string)
			p.send(accepted(id))
		}
		for range in {
		}
	})
	errs := make(chan error, n)
	for i := range n {
		go func() { errs <- c.Publish(testContext(t), outgoing(string(rune('a'+i)))) }()
	}
	for range n {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
}

func TestNoAutomaticAck(t *testing.T) {
	extra := make(chan []map[string]any, 1)
	c := dialScript(t, func(p *peer) {
		p.register()
		p.send(delivery("d1"))
		extra <- p.untilClosed()
	})
	if _, err := c.Receive(testContext(t)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	c.Close()
	if got := <-extra; len(got) != 0 {
		t.Errorf("호출하지 않은 메시지를 보냄: %v", got)
	}
}

func TestAckOnlyReceivedDelivery(t *testing.T) {
	c := dialScript(t, func(p *peer) {
		p.register()
		p.expect("publish")
		p.send(delivery("d1"))
		p.send(accepted("e1"))
		p.expect("ack")
		p.send(`{"type":"error","version":1,"code":"synthetic_retry"}`)
		p.expect("ack")
		p.send(acked("d1"))
		p.send(delivery("d2"))
		p.untilClosed()
	})
	ctx := testContext(t)
	if err := c.Publish(ctx, outgoing("e1")); err != nil {
		t.Fatal(err)
	}
	m := Message{Publisher: "synthetic-b", ID: "d1"}
	if c.Ack(ctx, m) == nil {
		t.Error("receive 전에 ack함")
	}
	m, err := c.Receive(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if c.Ack(ctx, Message{Publisher: testInstance, ID: "d1"}) == nil {
		t.Error("원 발행자가 아닌 publisher로 ack함")
	}
	var rejected *rejectedError
	if err := c.Ack(ctx, m); !errors.As(err, &rejected) {
		t.Errorf("거절된 ack = %v", err)
	}
	if err := c.Ack(ctx, m); err != nil {
		t.Errorf("거절 뒤 다시 보낸 ack = %v", err)
	}
	if c.Ack(ctx, m) == nil {
		t.Error("이미 확인한 배달을 다시 ack함")
	}
	if next, err := c.Receive(ctx); err != nil || next.ID != "d2" {
		t.Errorf("다음 배달 = %v, %v", next, err)
	}
}

func TestContractViolationsCloseConnection(t *testing.T) {
	d := delivery("d1")
	for name, frames := range map[string][]string{
		"미확인 배달 두 건":    {d, delivery("d2")},
		"JSON 아님":       {`{`},
		"객체 아님":         {`[]`},
		"UTF-8 아님":      {"{\"type\":\"\xff\",\"version\":1}"},
		"다른 version":    {strings.Replace(d, `"version":1`, `"version":2`, 1)},
		"payload null":  {strings.Replace(d, `{"n":1}`, `null`, 1)},
		"payload 없음":    {strings.Replace(d, `,"payload":{"n":1}`, ``, 1)},
		"subject 없음":    {strings.Replace(d, `"subject":"s",`, ``, 1)},
		"시간대 없음":        {strings.Replace(d, `+09:00`, ``, 1)},
		"기다리지 않은 응답":    {accepted("e1")},
		"기다리지 않은 error": {`{"type":"error","version":1,"code":"x"}`},
	} {
		t.Run(name, func(t *testing.T) {
			c := dialScript(t, func(p *peer) {
				p.register()
				for _, f := range frames {
					p.send(f)
				}
				p.untilClosed()
			})
			<-c.done
			if _, err := c.Receive(testContext(t)); !errors.Is(err, errProtocol) {
				t.Errorf("err = %v", err)
			}
		})
	}
	for name, reply := range map[string]string{
		"다른 type":      acked("e1"),
		"다른 id":        accepted("e2"),
		"다른 instance":  strings.Replace(accepted("e1"), `"instance":"synthetic-a"`, `"instance":"synthetic-b"`, 1),
		"다른 publisher": strings.Replace(accepted("e1"), `"publisher":"synthetic-a"`, `"publisher":"synthetic-b"`, 1),
		"code 없음":      `{"type":"error","version":1}`,
	} {
		t.Run(name, func(t *testing.T) {
			c := dialScript(t, func(p *peer) { p.register(); p.expect("publish"); p.send(reply); p.untilClosed() })
			if err := c.Publish(testContext(t), outgoing("e1")); !errors.Is(err, errProtocol) {
				t.Errorf("err = %v", err)
			}
		})
	}
	t.Run("등록 전 배달", func(t *testing.T) {
		url := serve(t, handler(t, func(p *peer) { p.expect("register"); p.send(d); p.untilClosed() }))
		if _, err := Connect(testContext(t), testConfig(url)); !errors.Is(err, errProtocol) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("binary", func(t *testing.T) {
		c := dialScript(t, func(p *peer) {
			p.register()
			p.ws.Write(context.Background(), websocket.MessageBinary, []byte(d))
			p.untilClosed()
		})
		if _, err := c.Receive(testContext(t)); !errors.Is(err, errProtocol) {
			t.Errorf("err = %v", err)
		}
	})
}

// reply_to는 계약의 messageRef 그대로이고 이 클라이언트의 요청을 가리켜야 한다.
// 거절하지 않는 구현에서도 멈추지 않도록 done이 아니라 Receive의 결과를 기다린다.
func TestDeliveryReplyTo(t *testing.T) {
	receive := func(t *testing.T, ref string) (Message, error) {
		c := dialScript(t, func(p *peer) {
			p.register()
			p.send(strings.Replace(delivery("d1"), `"payload":`, `"reply_to":`+ref+`,"payload":`, 1))
			p.untilClosed()
		})
		ctx, cancel := context.WithTimeout(context.Background(), prompt)
		defer cancel()
		return c.Receive(ctx)
	}
	withID := func(id string) string { return `{"publisher":"synthetic-a","id":"` + id + `"}` }

	for name, ref := range map[string]string{
		"보통":     withID("e1"),
		"256바이트": withID(strings.Repeat("가", 85) + "x"),
	} {
		t.Run("허용/"+name, func(t *testing.T) {
			var want MessageRef
			if err := json.Unmarshal([]byte(ref), &want); err != nil {
				t.Fatal(err)
			}
			if m, err := receive(t, ref); err != nil || m.ID != "d1" || m.ReplyTo == nil || *m.ReplyTo != want {
				t.Errorf("배달 = %+v, %v", m, err)
			}
		})
	}
	for name, ref := range map[string]string{
		"null":              `null`,
		"문자열":               `"e1"`,
		"배열":                `[]`,
		"빈 객체":              `{}`,
		"publisher 없음":      `{"id":"e1"}`,
		"id 없음":             `{"publisher":"synthetic-a"}`,
		"publisher null":    `{"publisher":null,"id":"e1"}`,
		"id null":           `{"publisher":"synthetic-a","id":null}`,
		"id 숫자":             `{"publisher":"synthetic-a","id":1}`,
		"publisher 대소문자":    `{"Publisher":"synthetic-a","id":"e1"}`,
		"id 대소문자":           `{"publisher":"synthetic-a","ID":"e1"}`,
		"추가 필드":             `{"publisher":"synthetic-a","id":"e1","topic":"t.out"}`,
		"대소문자만 다른 추가 필드":    `{"publisher":"synthetic-a","id":"e1","ID":"e1"}`,
		"다른 요청자":            `{"publisher":"synthetic-b","id":"e1"}`,
		"대소문자가 다른 요청자":      `{"publisher":"Synthetic-a","id":"e1"}`,
		"빈 publisher":       `{"publisher":"","id":"e1"}`,
		"빈 id":              withID(""),
		"257바이트 id":         withID(strings.Repeat("x", 257)),
		"256자 이하 258바이트 id": withID(strings.Repeat("가", 86)),
		"257바이트 publisher":  `{"publisher":"` + strings.Repeat("x", 257) + `","id":"e1"}`,
		"앞 공백 id":           withID(" e1"),
		"뒤 공백 id":           withID("e1 "),
		"줄바꿈 id":            withID(`e\n1`),
		"NUL id":            withID(`e\u00001`),
	} {
		t.Run("거절/"+name, func(t *testing.T) {
			if m, err := receive(t, ref); !errors.Is(err, errProtocol) {
				t.Errorf("배달 = %+v, err = %v, 원하는 오류 = %v", m, err, errProtocol)
			}
		})
	}
}

func TestPublishReplyTo(t *testing.T) {
	ctx := testContext(t)
	c := dialScript(t, func(p *peer) {
		p.register()
		p.send(delivery("ask"))
		var previous map[string]any
		for i := 0; i < 2; i++ {
			f := p.expect("publish")
			if !reflect.DeepEqual(f["reply_to"], map[string]any{"publisher": "synthetic-b", "id": "ask"}) {
				t.Error("요청 참조가 달라졌습니다")
			}
			if i == 0 {
				previous = f
				p.send(`{"type":"error","version":1,"code":"답할 요청 없음"}`)
			} else {
				if !reflect.DeepEqual(previous, f) {
					t.Error("재시도 본문이 달라졌습니다")
				}
				p.send(accepted("answer"))
			}
		}
		p.expect("ack")
		p.send(acked("ask"))
		if f := p.untilClosed(); len(f) > 0 {
			t.Errorf("추가 발행 %d건", len(f))
		}
	})
	req, err := c.Receive(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m := outgoing("answer")
	for _, bad := range []MessageRef{{Publisher: req.Publisher}, {ID: req.ID}, {Publisher: "bad ", ID: req.ID}, {Publisher: req.Publisher, ID: strings.Repeat("가", 86)}} {
		m.ReplyTo = &bad
		if err := c.Publish(ctx, m); err == nil {
			t.Fatal("잘못된 참조를 보냈습니다")
		}
	}
	m.ReplyTo = &MessageRef{Publisher: req.Publisher, ID: req.ID}
	m.Recipient = testRecipient("synthetic-c")
	if err := c.Publish(ctx, m); err == nil {
		t.Fatal("요청자가 아닌 수신자에게 답을 보냈습니다")
	}
	m.Recipient = nil
	m.Kind = "command"
	if err := c.Publish(ctx, m); err == nil {
		t.Fatal("명령으로 답을 보냈습니다")
	}
	m.Kind = "report"
	var rejected *rejectedError
	if err := c.Publish(ctx, m); !errors.As(err, &rejected) || rejected.Code != "답할 요청 없음" {
		t.Fatal(err)
	}
	if err := c.Publish(ctx, m); err != nil {
		t.Fatal(err)
	}
	if err := c.Ack(ctx, req); err != nil {
		t.Fatal(err)
	}
}

func testRecipient(s string) *string { return &s }
func TestDeliveryKindAndRecipient(t *testing.T) {
	receive := func(t *testing.T, fields string) (Message, error) {
		c := dialScript(t, func(p *peer) {
			p.register()
			p.send(strings.Replace(delivery("d1"), `"payload":`, fields+`,"payload":`, 1))
			p.untilClosed()
		})
		ctx, cancel := context.WithTimeout(context.Background(), prompt)
		defer cancel()
		return c.Receive(ctx)
	}
	for fields, want := range map[string][2]string{
		`"kind":"report"`:                            {"report", ""},
		`"kind":"command"`:                           {"command", ""},
		`"recipient":"synthetic-a"`:                  {"report", "synthetic-a"},
		`"kind":"command","recipient":"synthetic-a"`: {"command", "synthetic-a"},
	} {
		t.Run("허용/"+fields, func(t *testing.T) {
			if m, err := receive(t, fields); err != nil || m.Kind != want[0] || (m.Recipient == nil) != (want[1] == "") || m.Recipient != nil && *m.Recipient != want[1] {
				t.Errorf("배달 = %+v, %v", m, err)
			}
		})
	}
	for _, fields := range []string{
		`"kind":""`, `"kind":null`, `"kind":1`, `"kind":"Report"`, `"kind":"query"`,
		`"recipient":""`, `"recipient":null`, `"recipient":1`, `"recipient":["synthetic-a"]`,
		`"recipient":"synthetic-b"`, `"recipient":"Synthetic-a"`, `"recipient":"synthetic-a "`,
	} {
		t.Run("거절/"+fields, func(t *testing.T) {
			if m, err := receive(t, fields); !errors.Is(err, errProtocol) {
				t.Errorf("배달 = %+v, err = %v, 원하는 오류 = %v", m, err, errProtocol)
			}
		})
	}
}

// 비운 필드는 보내지 않고, 거절당해도 필드를 빼고 다시 보내지 않는다.
func TestPublishKindAndRecipient(t *testing.T) {
	sent := []struct{ kind, recipient string }{
		{"", ""}, {"report", ""}, {"command", ""}, {"", "synthetic-b"}, {"command", "synthetic-b"},
	}
	c := dialScript(t, func(p *peer) {
		p.register()
		for _, want := range sent {
			f := p.expect("publish")
			for name, value := range map[string]string{"kind": want.kind, "recipient": want.recipient} {
				if got, ok := f[name]; ok != (value != "") || ok && got != value {
					t.Errorf("%s = %v, 원하는 값 = %q", name, got, value)
				}
			}
			p.send(accepted("e1"))
		}
		p.expect("publish")
		p.send(`{"type":"error","version":1,"code":"요청 형식 오류"}`)
		if f := p.untilClosed(); len(f) > 0 {
			t.Errorf("추가 발행 %d건", len(f))
		}
	})
	ctx := testContext(t)
	m := outgoing("e1")
	for _, s := range sent {
		m.Kind, m.Recipient = s.kind, nil
		if s.recipient != "" {
			m.Recipient = &s.recipient
		}
		if err := c.Publish(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	var rejected *rejectedError
	if err := c.Publish(ctx, m); !errors.As(err, &rejected) || rejected.Code != "요청 형식 오류" {
		t.Errorf("err = %v", err)
	}
}

func TestMessageSizeLimit(t *testing.T) {
	// 전송: 목록 봉투 64바이트를 포함해 정확히 1 MiB면 보내고 1바이트를 넘으면 보내지 않는다.
	m := outgoing("e1")
	m.Payload = json.RawMessage(`{"x":""}`)
	frame, err := encodeFrame(publishFrame{Type: "delivery", Version: 1, ID: m.ID, Publisher: testInstance, Topic: m.Topic,
		OccurredAt: m.OccurredAt, Subject: m.Subject, Payload: m.Payload})
	if err != nil {
		t.Fatal(err)
	}
	fill := strings.Repeat("x", maxMessageBytes-64-len(frame))
	c := dialScript(t, func(p *peer) {
		p.register()
		p.expect("publish")
		p.send(accepted("e1"))
		big := strings.Replace(delivery("d1"), `{"n":1}`, `{"x":""}`, 1)
		p.send(strings.Replace(big, `""`, `"`+strings.Repeat("x", maxMessageBytes-len(big))+`"`, 1))
		p.expect("ack")
		p.send(acked("d1"))
		p.send(strings.Replace(big, `""`, `"`+strings.Repeat("x", maxMessageBytes-len(big)+1)+`"`, 1))
		p.untilClosed()
	})
	ctx := testContext(t)
	m.Payload = json.RawMessage(`{"x":"` + fill + `x"}`)
	if err := c.Publish(ctx, m); !errors.Is(err, errTooBig) {
		t.Errorf("1 MiB 초과 전송 = %v", err)
	}
	m.Payload = json.RawMessage(`{"x":"` + fill + `"}`)
	if err := c.Publish(ctx, m); err != nil {
		t.Errorf("1 MiB 전송 = %v", err)
	}
	// 수신도 같은 경계를 쓴다.
	got, err := c.Receive(ctx)
	if err != nil {
		t.Fatalf("1 MiB 수신 = %v", err)
	}
	if err := c.Ack(ctx, got); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Receive(ctx); !errors.Is(err, errTooBig) {
		t.Errorf("1 MiB 초과 수신 = %v", err)
	}
}

// 통문 서버가 정한 거절 사유는 그대로 알리고 모르는 문장은 가린다. 거절해도 연결은 살아 있다.
func TestRejectionCodes(t *testing.T) {
	codes := map[string]string{"전달 불가": "전달 불가", "파일 준비 안 됨": "파일 준비 안 됨", "message_conflict": "message_conflict", "처음 보는 문장": "(숨김)"}
	for code := range knownCodes {
		codes[code] = code
	}
	c := dialScript(t, func(p *peer) {
		p.register()
		for f := p.read(); f != nil; f = p.read() {
			p.send(`{"type":"error","version":1,"code":"` + f["id"].(string) + `"}`)
		}
	})
	for code, want := range codes {
		var rejected *rejectedError
		if err := c.Publish(testContext(t), outgoing(code)); !errors.As(err, &rejected) || rejected.Code != want {
			t.Errorf("%s: err = %v", code, err)
		}
	}
}

func TestPublishRejectsBadMessage(t *testing.T) {
	extra := make(chan []map[string]any, 1)
	c := dialScript(t, func(p *peer) { p.register(); extra <- p.untilClosed() })
	for name, change := range map[string]func(*Message){
		"id":               func(m *Message) { m.ID = "" },
		"topic":            func(m *Message) { m.Topic = "" },
		"시각":               func(m *Message) { m.OccurredAt = time.Time{} },
		"payload 배열":       func(m *Message) { m.Payload = json.RawMessage(`[]`) },
		"payload 없음":       func(m *Message) { m.Payload = nil },
		"payload":          func(m *Message) { m.Payload = json.RawMessage(`{`) },
		"UTF-8":            func(m *Message) { m.Subject = "\xff" },
		"publisher":        func(m *Message) { m.Publisher = "synthetic-b" },
		"kind":             func(m *Message) { m.Kind = "query" },
		"kind 대소문자":        func(m *Message) { m.Kind = "Report" },
		"recipient 빈 값":    func(m *Message) { m.Recipient = testRecipient("") },
		"recipient 공백":     func(m *Message) { m.Recipient = testRecipient(" synthetic-b") },
		"recipient 줄바꿈":    func(m *Message) { m.Recipient = testRecipient("a\nb") },
		"recipient UTF-8":  func(m *Message) { m.Recipient = testRecipient("\xff") },
		"recipient 257바이트": func(m *Message) { m.Recipient = testRecipient(strings.Repeat("x", 257)) },
	} {
		m := outgoing("e1")
		change(&m)
		if c.Publish(testContext(t), m) == nil {
			t.Errorf("%s: 오류가 나야 함", name)
		}
	}
	c.Close()
	if got := <-extra; len(got) != 0 {
		t.Errorf("잘못된 메시지를 보냄: %v", got)
	}
}

func TestConnectCancelled(t *testing.T) {
	// 접속은 받지만 HTTP 응답을 보내지 않는 서버
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	badUpgrade := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, _ := http.NewResponseController(w).Hijack()
		defer conn.Close()
		io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: x\r\n\r\n")
		io.Copy(io.Discard, conn)
	}))
	silentRegister := serve(t, handler(t, func(p *peer) { p.expect("register"); p.untilClosed() }))
	for _, url := range []string{
		"ws://" + ln.Addr().String() + "/ws", "wss://" + ln.Addr().String() + "/ws", badUpgrade, silentRegister,
	} {
		cfg := testConfig(url)
		if strings.HasPrefix(url, "wss:") {
			cfg.ClientCertificate = newAuthority(t).client()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		within(t, "접속 취소", func() {
			if _, err := Connect(ctx, cfg); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("err = %v", err)
			}
		})
		cancel()
	}
}

func TestConnectContextDoesNotBoundConnection(t *testing.T) {
	url := serve(t, handler(t, func(p *peer) { p.register(); p.expect("publish"); p.send(accepted("e1")); p.untilClosed() }))
	ctx, cancel := context.WithCancel(context.Background())
	c, err := Connect(ctx, testConfig(url))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	cancel()
	time.Sleep(50 * time.Millisecond)
	if err := c.Publish(testContext(t), outgoing("e1")); err != nil {
		t.Error(err)
	}
}

func TestRequestCancelled(t *testing.T) {
	arrived := make(chan struct{})
	c := dialScript(t, func(p *peer) { p.register(); p.expect("publish"); close(arrived); p.untilClosed() })
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() { first <- c.Publish(ctx, outgoing("e1")) }()
	<-arrived

	// 순서를 기다리다 취소한 요청과 receive는 연결에 영향을 주지 않는다.
	short, cancelShort := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancelShort()
	if err := c.Publish(short, outgoing("e2")); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("대기 중 취소 = %v", err)
	}
	if _, err := c.Receive(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("receive 취소 = %v", err)
	}
	select {
	case <-c.done:
		t.Fatal("보내지 않은 요청의 취소로 연결이 닫힘")
	default:
	}

	// 이미 보낸 요청을 취소하면 늦은 응답을 오인하지 않도록 닫는다.
	within(t, "요청 취소", func() {
		cancel()
		if err := <-first; !errors.Is(err, context.Canceled) {
			t.Errorf("요청 취소 = %v", err)
		}
	})
	err := c.Publish(testContext(t), outgoing("e3"))
	if !errors.Is(err, errClosed) || errors.Is(err, context.Canceled) {
		t.Errorf("닫힌 뒤 publish = %v", err)
	}
}

func TestBlockedWriteCancelled(t *testing.T) {
	release := make(chan struct{})
	c := dialScript(t, func(p *peer) { p.register(); <-release })
	defer close(release)
	// 상대가 읽지 않는 동안 소켓 버퍼를 작게 해 쓰기를 막는다.
	c.raw.(*net.TCPConn).SetWriteBuffer(4096)
	m := outgoing("e1")
	m.Payload = json.RawMessage(`{"x":"` + strings.Repeat("x", maxMessageBytes-4096) + `"}`)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	within(t, "막힌 전송 취소", func() {
		if err := c.Publish(ctx, m); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v", err)
		}
	})
}

func TestCloseUnblocks(t *testing.T) {
	arrived := make(chan struct{})
	extra := make(chan []map[string]any, 1)
	c := dialScript(t, func(p *peer) { p.register(); p.expect("publish"); close(arrived); extra <- p.untilClosed() })
	errs := make(chan error, 2)
	go func() { errs <- c.Publish(testContext(t), outgoing("e1")) }()
	go func() { _, err := c.Receive(testContext(t)); errs <- err }()
	<-arrived
	within(t, "close", func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
		for range 2 {
			if err := <-errs; !errors.Is(err, errClosed) {
				t.Errorf("err = %v", err)
			}
		}
		c.Close()
	})
	if got := <-extra; len(got) != 0 {
		t.Errorf("close가 메시지를 보냄: %v", got)
	}
}

func TestDisconnect(t *testing.T) {
	t.Run("확인됨", func(t *testing.T) {
		got := make(chan map[string]any, 1)
		c := dialScript(t, func(p *peer) {
			p.register()
			got <- p.expect("unregister")
			p.send(`{"type":"unregistered","version":1,"instance":"synthetic-a"}`)
			p.ws.CloseNow() // 응답 직후 서버가 먼저 끊어도 성공이다
		})
		if err := c.Disconnect(testContext(t)); err != nil {
			t.Error(err)
		}
		if f := <-got; !reflect.DeepEqual(f, map[string]any{"type": "unregister", "version": 1.0, "instance": testInstance}) {
			t.Errorf("unregister = %v", f)
		}
		<-c.done
	})
	t.Run("거절됨", func(t *testing.T) {
		c := dialScript(t, func(p *peer) {
			p.register()
			p.expect("unregister")
			p.send(`{"type":"error","version":1,"code":"synthetic_denied"}`)
			p.untilClosed()
		})
		var rejected *rejectedError
		if err := c.Disconnect(testContext(t)); !errors.As(err, &rejected) {
			t.Errorf("err = %v", err)
		}
		<-c.done
	})
	t.Run("응답 없음", func(t *testing.T) {
		c := dialScript(t, func(p *peer) { p.register(); p.untilClosed() })
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		within(t, "disconnect", func() {
			if err := c.Disconnect(ctx); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("err = %v", err)
			}
		})
		<-c.done
	})
	t.Run("이미 취소된 context", func(t *testing.T) {
		c := dialScript(t, func(p *peer) { p.register(); p.untilClosed() })
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := c.Disconnect(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v", err)
		}
		<-c.done
	})
}

func TestReconnectReceivesUnackedAgain(t *testing.T) {
	var connections atomic.Int32
	url := serve(t, handler(t, func(p *peer) {
		first := connections.Add(1) == 1
		p.register()
		p.send(delivery("d1"))
		if !first {
			p.expect("ack")
			p.send(acked("d1"))
		}
		p.untilClosed()
	}))
	ctx := testContext(t)
	old, err := Connect(ctx, testConfig(url))
	if err != nil {
		t.Fatal(err)
	}
	m, err := old.Receive(ctx)
	if err != nil {
		t.Fatal(err)
	}
	old.Close()
	time.Sleep(50 * time.Millisecond)
	if connections.Load() != 1 {
		t.Error("스스로 재접속함")
	}
	if err := old.Ack(ctx, m); !errors.Is(err, errClosed) {
		t.Errorf("닫힌 연결의 ack = %v", err)
	}
	c, err := Connect(ctx, testConfig(url))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	again, err := c.Receive(ctx)
	if err != nil || again.ID != m.ID || again.Publisher != m.Publisher {
		t.Fatalf("재배달 = %+v, %v", again, err)
	}
	if err := c.Ack(ctx, again); err != nil {
		t.Error(err)
	}
}
