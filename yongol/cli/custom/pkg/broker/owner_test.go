package broker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

var (
	allowList atomic.Pointer[[]string] // 시험의 허용 목록
	unset     func(string) bool        // 아무도 걸지 않았을 때의 함수
)

func allowOnly(emails ...string) { allowList.Store(&emails) }

// block은 시험이 끝날 때까지 모든 소유자를 막는다. 돌려준 함수는 다시 허용한다.
func block(t *testing.T) (restore func()) {
	t.Cleanup(func() { allowOnly("e") })
	allowOnly()
	return func() { allowOnly("e") }
}

func TestOwnerMustBeAllowed(t *testing.T) {
	db := store(t)
	if unset("e") {
		t.Fatal("허용 목록을 걸지 않았는데 허용합니다")
	}
	key := grant(t, db, "desk", []string{"a"}, []string{"a"})
	do(t, db, `INSERT INTO tongmun.users (id, issuer, subject, email) VALUES ('blank', 'i', 'b', ''), ('ghost', 'i', 'g', 'e')`)
	blank, ghost := testKey("blank"), testKey("ghost")
	if err := errors.Join(grantAs(t, db, "blank", "blank", blank, []string{}, []string{}, 0), grantAs(t, db, "ghost", "ghost", ghost, []string{}, []string{}, 0)); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("n", 64)
	do(t, db, `INSERT INTO tongmun.approvals (instance, token_hash, cert_uri, expires_at, publish, subscribe) VALUES
		('plain', $1, NULL, 'infinity', '{a}', '{a}'), ('org', NULL, 'spiffe://tongmun.test/org', 'infinity', '{a}', '{a}')`, digest([]byte(token)))
	organization := func() {
		t.Helper()
		for name, c := range map[string]credential{"plain": {hash: digest([]byte(token))}, "org": {uri: "spiffe://tongmun.test/org", cert: "c", until: time.Now().Add(time.Hour)}} {
			if id, err := c.identity(t.Context(), db); id != name || err != nil {
				t.Fatal(name, id, err)
			}
			if acl, err := whoami(t.Context(), db, name, c); !acl.valid || err != nil {
				t.Fatal(name, err)
			}
		}
	}
	before := row(t, db, "desk")
	restore := block(t)
	for name, op := range map[string]operation{"Whoami": opWhoami, "Publish": opPublish, "Deliveries": opDeliveries, "Ack": opAck} {
		body := map[string]string{"Publish": message("1", "a", `{}`, ""), "Ack": `{"publisher":"desk","id":"1"}`}[name]
		if _, status, code := call(t, op, bearer(key), body, nil); status != 401 || code != "unauthorized" {
			t.Errorf("%s: %d %q", name, status, code)
		}
	}
	organization()
	restore()
	organization()
	want(t, opWhoami, key, "", 200, "")
	expect(t, row(t, db, "desk"), before)

	// 이메일을 모르는 소유자는 목록에 빈 값이 섞여도 허용하지 않는다.
	allowOnly("e", "")
	want(t, opWhoami, blank, "", 401, "unauthorized")
	want(t, opWhoami, ghost, "", 200, "")
	do(t, db, `ALTER TABLE tongmun.approvals DROP CONSTRAINT approvals_owner_fkey`)
	do(t, db, `DELETE FROM tongmun.users WHERE id = 'ghost'`)
	want(t, opWhoami, ghost, "", 401, "unauthorized")

	// 허용된 소유자라도 끊긴 키와 만료된 키는 살지 않는다.
	for _, spoil := range []string{`revoked_at = now()`, `revoked_at = NULL, expires_at = now()`} {
		do(t, db, `UPDATE tongmun.approvals SET `+spoil+` WHERE instance = 'desk'`)
		want(t, opWhoami, key, "", 401, "unauthorized")
	}
}

// 막히기 전에 쌓인 배달은 되살아나면 이어 받고, 막힌 동안의 메시지는 만료된 이름과 같이 쌓지 않는다.
func TestBlockedKeyResumes(t *testing.T) {
	db := store(t)
	do(t, db, `INSERT INTO tongmun.users (id, issuer, subject, email) VALUES ('u2', 'i', 's2', 'other')`)
	allowOnly("e", "other")
	t.Cleanup(func() { allowOnly("e") })
	ann := grant(t, db, "ann", []string{"ask"}, []string{"answer"})
	worker := testKey("worker")
	if err := grantAs(t, db, "u2", "worker", worker, []string{"answer"}, []string{"ask"}, 0); err != nil {
		t.Fatal(err)
	}
	want(t, opPublish, ann, message("q1", "ask", `{}`, ""), 200, "")
	want(t, opPublish, ann, message("q2", "ask", `{}`, ""), 200, "")
	expect(t, ids(t, worker), "q1 q2")
	want(t, opPublish, worker, message("a1", "answer", `{}`, replyTo("ann", "q1")), 200, "")

	allowOnly("e") // 처리자가 막혔다
	want(t, opPublish, worker, message("a2", "answer", `{}`, replyTo("ann", "q2")), 401, "unauthorized")
	want(t, opAck, worker, `{"publisher":"ann","id":"q1"}`, 401, "unauthorized")
	want(t, opPublish, ann, message("q3", "ask", `{}`, ""), 200, "")
	expect(t, holders(t, db, "ann", "q3"), "")
	do(t, db, `UPDATE tongmun.approvals SET expires_at = now() WHERE instance = 'worker'`)
	want(t, opPublish, ann, message("q4", "ask", `{}`, ""), 200, "")
	expect(t, holders(t, db, "ann", "q4"), "")
	do(t, db, `UPDATE tongmun.approvals SET expires_at = 'infinity' WHERE instance = 'worker'`)

	allowOnly("other") // 요청자가 막혔다
	want(t, opDeliveries, ann, "", 401, "unauthorized")
	expect(t, ids(t, worker), "q1 q2")
	want(t, opAck, worker, `{"publisher":"ann","id":"q1"}`, 200, "")
	want(t, opPublish, worker, message("a2", "answer", `{}`, replyTo("ann", "q2")), 200, "")
	expect(t, holders(t, db, "worker", "a2"), "")

	allowOnly("e", "other")
	expect(t, ids(t, ann), "a1")
	want(t, opAck, ann, `{"publisher":"worker","id":"a1"}`, 200, "")
	want(t, opPublish, worker, message("a3", "answer", `{}`, replyTo("ann", "q2")), 200, "")
	expect(t, ids(t, ann), "a3")
}

func TestWaitEndsWithKey(t *testing.T) {
	db := store(t)
	key := grant(t, db, "read", []string{}, []string{"a"})
	restore := block(t)
	restore()
	wait := func() (int, time.Duration) {
		start := time.Now()
		_, status, _ := call(t, opDeliveries, bearer(key), "", map[string]any{"wait": int64(20)})
		return status, time.Since(start)
	}
	time.AfterFunc(700*time.Millisecond, func() { allowOnly() })
	if status, took := wait(); status != 401 || took < 600*time.Millisecond || took > 5*time.Second {
		t.Fatal("막힘:", status, took)
	}
	restore()
	// 조회하기 전에 정한 시각이므로 승인 행은 기다리는 동안 바뀌지 않는다.
	do(t, db, `UPDATE tongmun.approvals SET expires_at = clock_timestamp() + interval '1200 milliseconds'`)
	if status, took := wait(); status != 401 || took < time.Second || took > 5*time.Second {
		t.Fatal("만료:", status, took)
	}
}

// 소유자가 있는 토큰으로 열린 WebSocket 연결도 쉬는 동안 다시 확인한다.
func TestOwnedConnectionCloses(t *testing.T) {
	db := store(t)
	send := grant(t, db, "send", []string{"a"}, []string{})
	token := strings.Repeat("w", 64)
	do(t, db, `INSERT INTO tongmun.users (id, issuer, subject, email) VALUES ('u2', 'i', 's2', 'other')`)
	do(t, db, `INSERT INTO tongmun.approvals (instance, token_hash, expires_at, publish, subscribe, owner) VALUES ('mine', $1, 'infinity', '{}', '{a}', 'u2')`, digest([]byte(token)))
	// 허용 목록은 띄울 때 정해진다. 도는 동안의 변화는 소유자의 이메일로 만든다.
	allowOnly("e", "other") // 발행은 이 프로세스에서 한다
	t.Cleanup(func() { allowOnly("e") })
	serve := func(env ...string) *process {
		p := spawn(t, db, fmt.Sprintf("ws://127.0.0.1:%d/ws", port(t)), env...)
		return p.ready(p.addr)
	}
	for _, server := range []*process{serve(signIn("e")...), serve(signIn("")...), serve()} {
		if _, status := server.dial(token); status != 401 {
			t.Fatal("허용 목록에 없거나 로그인이 닫혔는데 붙습니다:", status)
		}
	}
	server := serve(signIn("e,other")...)
	email := func(to string) { t.Helper(); do(t, db, `UPDATE tongmun.users SET email = $1 WHERE id = 'u2'`, to) }
	open := func() peer {
		p := server.connect(token)
		p.send(`{"type":"register","version":1,"instance":"mine","publish":[],"subscribe":["a"]}`)
		p.read(`{"type":"registered","version":1,"instance":"mine"}`)
		return p
	}
	closes := func(p peer) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		if _, _, err := p.ws.Read(ctx); err == nil || ctx.Err() != nil {
			t.Fatal("연결이 남아 있습니다")
		}
	}
	delivery := `{"type":"delivery","version":1,"publisher":"send","id":"1","topic":"a","occurred_at":"2026-12-24T09:10:00.5+09:00","subject":"s","payload":{}}`
	p := open()
	want(t, opPublish, send, message("1", "a", `{}`, ""), 200, "")
	p.read(delivery)
	email("gone")
	closes(p)
	if _, status := server.dial(token); status != 401 {
		t.Fatal(status)
	}
	email("other")
	p = open()
	p.read(delivery) // 확인하지 않은 배달을 다시 받는다
	p.ws.Close(websocket.StatusNormalClosure, "")
	do(t, db, `UPDATE tongmun.approvals SET expires_at = clock_timestamp() + interval '1200 milliseconds' WHERE instance = 'mine'`)
	p = open()
	p.read(delivery)
	closes(p)
}

// 0.1.1에서 온 승인에는 소유자가 없다. 로그인이 꺼져 있어도 그대로 산다.
func TestUpgradedApprovalsHaveNoOwner(t *testing.T) {
	db := empty(t)
	old, _, _ := strings.Cut(schema, "-- 0.1.1 뒤에 더한 것")
	do(t, db, old)
	do(t, db, `INSERT INTO tongmun.approvals (instance, token_hash, expires_at, publish, subscribe) VALUES ('a', 'h', 'infinity', '{t}', '{t}');
		INSERT INTO tongmun.registrations (instance, publish, subscribe) VALUES ('a', '{t}', '{t}');
		INSERT INTO tongmun.messages (publisher, id, topic, occurred_at, subject, payload) VALUES ('a', '1', 't', '2026-12-24T09:10:00Z', 's', '{}');
		INSERT INTO tongmun.deliveries (instance, publisher, id) VALUES ('a', 'a', '1');`)
	if err := setup(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	block(t)
	c := credential{hash: "h"}
	if id, err := c.identity(t.Context(), db); id != "a" || err != nil {
		t.Fatal(id, err)
	}
	if got, err := next(t.Context(), db, "a", c); err != nil || got.ID != "1" {
		t.Fatal(got, err)
	}
	do(t, db, `INSERT INTO tongmun.users (id, issuer, subject, email) VALUES ('u1', 'i', 's', 'e')`)
	if err := grantAs(t, db, "u1", "a", "new", []string{}, []string{}, 0); !errors.Is(err, ErrNameTaken) {
		t.Fatal("소유자 없는 이름을 가져갔습니다:", err)
	}
}
