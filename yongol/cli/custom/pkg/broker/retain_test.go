package broker

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const day = 24 * time.Hour

// 강제 종료 시험이 자기 실행 파일을 다시 띄워 정리만 돌린다. 임시 PostgreSQL을 또 띄우지 않게 main 앞에서 끝낸다.
func init() {
	dsn := os.Getenv("TONGMUN_TEST_SWEEP")
	if dsn == "" {
		return
	}
	db, err := pgxpool.New(context.Background(), dsn)
	if err == nil {
		err = sweep(context.Background(), db, time.Now())
	}
	if err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func accepted(t *testing.T, db *pgxpool.Pool, id string) time.Time {
	t.Helper()
	return one[time.Time](t, db, `SELECT accepted_at FROM tongmun.messages WHERE id = $1`, id)
}

// older는 메시지를 그만큼 전에 접수한 것으로 바꾼다.
func older(t *testing.T, db *pgxpool.Pool, id string, by time.Duration) {
	t.Helper()
	do(t, db, `UPDATE tongmun.messages SET accepted_at = accepted_at - $2::interval WHERE id = $1`, id, by)
}

func clean(t *testing.T, db *pgxpool.Pool, now time.Time) {
	t.Helper()
	if err := sweep(t.Context(), db, now); err != nil {
		t.Fatal(err)
	}
}

// state는 메시지 한 건에 남은 것이다: 원문 full, 지문 print, 이력만 past, 행이 없으면 gone.
func state(t *testing.T, db *pgxpool.Pool, id string) string {
	t.Helper()
	return one[string](t, db, `SELECT COALESCE((SELECT CASE WHEN cleared_at IS NULL AND payload <> '' AND subject <> '' THEN 'full'
		WHEN cleared_at IS NOT NULL AND payload = '' AND subject = '' THEN CASE WHEN fingerprint IS NULL THEN 'past' ELSE 'print' END
		ELSE 'broken' END FROM tongmun.messages WHERE id = $1), 'gone')`, id)
}

func ackBody(publisher, id string) string {
	return fmt.Sprintf(`{"publisher":%q,"id":%q}`, publisher, id)
}

func shorten(t *testing.T, period time.Duration) {
	old := unackedFor
	unackedFor = period
	t.Cleanup(func() { unackedFor = old })
}

// logged는 시험 동안의 서버 기록을 모은다.
func logged(t *testing.T) func() string {
	var mu sync.Mutex
	var b bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(writer(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return b.Write(p)
	}), nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return func() string { mu.Lock(); defer mu.Unlock(); return b.String() }
}

type writer func([]byte) (int, error)

func (w writer) Write(p []byte) (int, error) { return w(p) }

// 지문이 같다고 보는 것과 sameJSON이 같다고 보는 것은 모든 쌍에서 같아야 한다.
func TestFingerprintAgreesWithSameJSON(t *testing.T) {
	bodies := []string{
		`{}`, ` { } `, `{"a":1}`, `{"a":1.0}`, `{"a":1e0}`, `{"a":1E0}`, `{"a":-0}`, `{"a":0}`, `{"a":"1"}`, `{"a":true}`, `{"a":"true"}`, `{"a":false}`,
		`{"a":null}`, `{"a":""}`, `{"a":[]}`, `{"a":{}}`, `{"a":[[]]}`, `{"a":[[],[]]}`, `{"a":[{}]}`, `{"a":[null]}`,
		`{"a":1,"b":2}`, "{\"b\":2,\n\"a\":1}", `{"a":2,"b":1}`, `{"a":[1,2]}`, `{"a":[2,1]}`, `{"a":[12]}`, `{"a":[1,[2]]}`, `{"a":[[1],2]}`,
		`{"ab":"c"}`, `{"a":"bc"}`, `{"a":"<"}`, `{"a":"\u003c"}`, `{"a":"&lt;"}`, `{"a":"\ud800"}`, `{"a":"\ufffd"}`, `{"a":"é"}`, `{"a":"e\u0301"}`,
		`{"a":18446744073709551616}`, `{"a":18446744073709551617}`, `{"a":{"b":{"c":1,"d":2}}}`, `{"a":{"b":{"d":2,"c":1}}}`, `{"a":{"b":{"c":1},"d":2}}`,
	}
	salt := bytes.Repeat([]byte{7}, 32)
	for _, x := range bodies {
		for _, y := range bodies {
			same, err := sameJSON([]byte(x), []byte(y))
			if err != nil {
				t.Fatal(err)
			}
			a, errA := fingerprint(salt, "s", []byte(x))
			b, errB := fingerprint(salt, "s", []byte(y))
			if errA != nil || errB != nil || (a == b) != same {
				t.Errorf("%s 와 %s: sameJSON %v, 지문 %v (%v %v)", x, y, same, a == b, errA, errB)
			}
		}
	}
	a, _ := newFingerprint("s", []byte(`{}`))
	b, _ := newFingerprint("s", []byte(`{}`))
	if a == b || len(a) != 128 {
		t.Fatal("소금이 메시지마다 다르지 않습니다")
	}
}

func TestContentErasedOnLastAck(t *testing.T) {
	db := store(t)
	ask := grant(t, db, "ask", []string{"q"}, []string{"r"})
	one1, two := grant(t, db, "one", []string{"r"}, []string{"q"}), grant(t, db, "two", []string{"r"}, []string{"q"})
	secret := "synthetic-" + strings.Repeat("z", 12)
	body := func(id, subject, payload string) string {
		return fmt.Sprintf(`{"id":%q,"topic":"q","occurred_at":"2026-12-24T09:10:00Z","subject":%q,"payload":%s}`, id, subject, payload)
	}
	full := body("q1", secret, `{"n":1.50,"k":"`+secret+`"}`)
	want(t, opPublish, ask, full, 200, "")
	pull(t, one1, nil)
	if got := pull(t, two, nil); len(got) != 1 || got[0].Subject != secret {
		t.Fatal("원문이 배달되지 않았습니다")
	}
	want(t, opAck, one1, ackBody("ask", "q1"), 200, "")
	want(t, opAck, one1, ackBody("ask", "q1"), 200, "")
	expect(t, state(t, db, "q1"), "full")
	if got := pull(t, two, nil); len(got) != 1 || !strings.Contains(string(got[0].Payload), secret) {
		t.Fatal("다른 이름이 확인한 뒤 원문이 바뀌었습니다")
	}
	want(t, opAck, two, ackBody("ask", "q1"), 200, "")
	expect(t, state(t, db, "q1"), "print")
	if one[bool](t, db, `SELECT bool_or(m::text LIKE '%' || $1 || '%') FROM tongmun.messages m`, secret) {
		t.Fatal("어느 열에 원문이 남았습니다")
	}
	want(t, opAck, two, ackBody("ask", "q1"), 200, "")
	for range 2 {
		want(t, opPublish, ask, body("q1", secret, `{ "k":"`+secret+`", "n":1.50}`), 200, "")
	}
	want(t, opPublish, ask, body("q1", secret, `{"n":1.5,"k":"`+secret+`"}`), 409, "message_conflict")
	want(t, opPublish, ask, body("q1", "s", `{"n":1.50,"k":"`+secret+`"}`), 409, "message_conflict")
	want(t, opPublish, ask, strings.Replace(full, "09:10", "09:11", 1), 409, "message_conflict")
	if got := pull(t, one1, nil); len(got) != 0 {
		t.Fatal("재발행이 다시 배달됐습니다")
	}
	// 원문이 없어도 받은 이는 답할 수 있고 답은 요청자에게 간다.
	want(t, opPublish, one1, message("r1", "r", `{}`, replyTo("ask", "q1")), 200, "")
	expect(t, holders(t, db, "one", "r1"), "ask")
}

func TestNoReceiverIsNeverStored(t *testing.T) {
	db := store(t)
	ask := grant(t, db, "ask", []string{"q"}, []string{})
	want(t, opPublish, ask, message("1", "q", `{"n":1}`, ""), 200, "")
	expect(t, state(t, db, "1"), "print")
	want(t, opPublish, ask, message("1", "q", `{"n":1}`, ""), 200, "")
	want(t, opPublish, ask, message("1", "q", `{"n":2}`, ""), 409, "message_conflict")
	late := grant(t, db, "late", []string{}, []string{"q"})
	want(t, opPublish, ask, message("1", "q", `{"n":1}`, ""), 200, "")
	if got := pull(t, late, nil); len(got) != 0 {
		t.Fatal("나중에 구독한 이름에 배달됐습니다")
	}
}

// 확인, 조회, 재발행, 정리가 겹쳐도 원문은 마지막 확인에서 한 번만 비고, 확인하지 않은 이름의 원문은 남는다.
func TestConcurrentAckAndSweep(t *testing.T) {
	db := store(t)
	ask := grant(t, db, "ask", []string{"q"}, []string{})
	const readers, messages = 6, 12
	keys := make([]string, readers)
	for i := range keys {
		keys[i] = grant(t, db, string(rune('a'+i))+"-r", []string{}, []string{"q"})
	}
	slow := grant(t, db, "slow", []string{}, []string{"q", "only"})
	do(t, db, `UPDATE tongmun.registrations SET subscribe = '{only}' WHERE instance = 'slow'`)
	for i := range messages {
		if i == messages-1 {
			do(t, db, `UPDATE tongmun.registrations SET subscribe = '{q}' WHERE instance = 'slow'`)
		}
		want(t, opPublish, ask, message(fmt.Sprint(i), "q", `{"n":1}`, ""), 200, "")
	}
	for _, key := range append(keys, slow) {
		pull(t, key, map[string]any{"limit": int64(100)})
	}
	try := func(op operation, key, body string) {
		if _, status, code := call(t, op, bearer(key), body, map[string]any{"limit": int64(100)}); status != 200 {
			t.Error(status, code)
		}
	}
	stop := make(chan struct{})
	var wg, noise sync.WaitGroup
	for range 2 {
		noise.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					if err := sweep(t.Context(), db, time.Now().Add(6*day)); err != nil {
						t.Error(err)
					}
				}
			}
		})
	}
	for i := range messages {
		for _, key := range keys {
			wg.Go(func() { try(opAck, key, ackBody("ask", fmt.Sprint(i))) })
		}
		wg.Go(func() { try(opPublish, ask, message(fmt.Sprint(i), "q", `{"n":1}`, "")) })
		wg.Go(func() { try(opDeliveries, keys[i%readers], "") })
	}
	wg.Wait()
	close(stop)
	noise.Wait()
	for i := range messages - 1 {
		expect(t, state(t, db, fmt.Sprint(i)), "print")
	}
	expect(t, state(t, db, fmt.Sprint(messages-1)), "full")
	if n := one[int](t, db, `SELECT count(*) FROM tongmun.deliveries WHERE expired_at IS NOT NULL`); n != 0 {
		t.Fatal("기간 안의 배달이 실패로 적혔습니다:", n)
	}
	want(t, opAck, slow, ackBody("ask", fmt.Sprint(messages-1)), 200, "")
	expect(t, state(t, db, fmt.Sprint(messages-1)), "print")
}

// 정확히 7일, 30일이 된 때부터 지난 것이다. 1마이크로초 전에는 아무것도 바뀌지 않는다.
func TestRetentionBoundaries(t *testing.T) {
	db := store(t)
	logs := logged(t)
	ask := grant(t, db, "ask", []string{"q"}, []string{})
	done, slow := grant(t, db, "done", []string{}, []string{"q"}), grant(t, db, "slow", []string{}, []string{"q"})
	want(t, opPublish, ask, message("held-id", "q", `{"n":"body-text"}`, ""), 200, "")
	pull(t, done, nil)
	pull(t, slow, nil)
	want(t, opAck, done, ackBody("ask", "held-id"), 200, "")
	at := accepted(t, db, "held-id")

	clean(t, db, at.Add(7*day-time.Microsecond))
	expect(t, state(t, db, "held-id"), "full")
	expect(t, logs(), "")
	clean(t, db, at.Add(7*day))
	expect(t, state(t, db, "held-id"), "past") // 원문과 지문의 기간이 같으므로 한 번에 끝난다
	expect(t, one[string](t, db, `SELECT string_agg(instance || ' ' || (acked_at IS NOT NULL) || ' ' || (expired_at IS NOT NULL) || ' ' || pending, ', ' ORDER BY instance) FROM tongmun.deliveries`),
		"done true false false, slow false true false")
	if got := logs(); strings.Count(got, "level=WARN") != 1 || !strings.Contains(got, "instance=slow count=1") || strings.Contains(got, "body-text") || strings.Contains(got, "held-id") {
		t.Fatal(got)
	}
	clean(t, db, at.Add(30*day-time.Microsecond))
	expect(t, state(t, db, "held-id"), "past")
	clean(t, db, at.Add(30*day))
	expect(t, state(t, db, "held-id"), "gone")
	if n := one[int](t, db, `SELECT count(*) FROM tongmun.deliveries`); n != 0 {
		t.Fatal(n)
	}
}

// 시한은 정리가 돌았는지와 상관없이 지킨다. 늦은 확인은 거절하고, 받았던 이름의 늦은 답은 받는다.
func TestLateAckAndLateReply(t *testing.T) {
	db := store(t)
	logged(t)
	ask := grant(t, db, "ask", []string{"q"}, []string{"r"})
	bot := grant(t, db, "bot", []string{"r"}, []string{"q"})
	for _, id := range []string{"late", "soon", "acked"} {
		want(t, opPublish, ask, message(id, "q", `{"n":1}`, ""), 200, "")
	}
	pull(t, bot, map[string]any{"limit": int64(100)})
	want(t, opAck, bot, ackBody("ask", "acked"), 200, "")
	older(t, db, "late", 7*day)
	older(t, db, "acked", 7*day)
	older(t, db, "soon", 7*day-time.Minute)
	for _, swept := range []bool{false, true} {
		if swept {
			clean(t, db, time.Now())
		}
		if got := pull(t, bot, map[string]any{"limit": int64(100)}); len(got) != 1 || got[0].ID != "soon" {
			t.Fatalf("정리 %v: %+v", swept, got)
		}
		want(t, opAck, bot, ackBody("ask", "late"), 404, "delivery_not_found")
		want(t, opAck, bot, ackBody("ask", "acked"), 200, "")
		want(t, opPublish, bot, message(fmt.Sprint("r", swept), "r", `{}`, replyTo("ask", "late")), 200, "")
		expect(t, holders(t, db, "bot", fmt.Sprint("r", swept)), "ask")
	}
	if one[bool](t, db, `SELECT bool_or(acked_at IS NOT NULL) FROM tongmun.deliveries WHERE id = 'late'`) {
		t.Fatal("늦은 확인이 기록됐습니다")
	}
	want(t, opAck, bot, ackBody("ask", "soon"), 200, "")
	// 지문까지 지운 id는 같은 내용이어도 접수했다고 답하지 않고 다시 배달하지도 않는다.
	want(t, opPublish, ask, message("late", "q", `{"n":1}`, ""), 409, "message_conflict")
	if got := pull(t, bot, nil); len(got) != 0 {
		t.Fatal(got)
	}
}

// 미확인 기간을 24시간으로 줄여도 중복 방지는 7일이다.
func TestShorterUnackedKeepsDuplicateWindow(t *testing.T) {
	db := store(t)
	logged(t)
	shorten(t, day)
	ask := grant(t, db, "ask", []string{"q"}, []string{})
	bot := grant(t, db, "bot", []string{}, []string{"q"})
	same := message("1", "q", `{"n":1}`, "")
	want(t, opPublish, ask, same, 200, "")
	pull(t, bot, nil)
	at := accepted(t, db, "1")
	clean(t, db, at.Add(day-time.Microsecond))
	expect(t, state(t, db, "1"), "full")
	clean(t, db, at.Add(day))
	expect(t, state(t, db, "1"), "print")
	clean(t, db, at.Add(7*day-time.Microsecond))
	expect(t, state(t, db, "1"), "print")
	want(t, opPublish, ask, same, 200, "")
	want(t, opPublish, ask, message("1", "q", `{"n":2}`, ""), 409, "message_conflict")
	want(t, opAck, bot, ackBody("ask", "1"), 404, "delivery_not_found")
	if got := pull(t, bot, nil); len(got) != 0 {
		t.Fatal(got)
	}
	clean(t, db, at.Add(7*day))
	expect(t, state(t, db, "1"), "past")
	want(t, opPublish, ask, same, 409, "message_conflict")
}

// 답이 살아 있는 동안은 30일이 지나도 요청의 이력을 지우지 않는다. 다만 새 답은 받지 않으므로 끝없이 늘어나지 않는다.
func TestHistoryWaitsForLiveReply(t *testing.T) {
	db := store(t)
	logged(t)
	ask := grant(t, db, "ask", []string{"q"}, []string{"r"})
	bot := grant(t, db, "bot", []string{"r"}, []string{"q"})
	want(t, opPublish, ask, message("q1", "q", `{}`, ""), 200, "")
	pull(t, bot, nil)
	want(t, opAck, bot, ackBody("ask", "q1"), 200, "")
	older(t, db, "q1", 30*day-time.Minute)
	clean(t, db, time.Now())
	expect(t, state(t, db, "q1"), "past")
	reply := message("r1", "r", `{"n":1}`, replyTo("ask", "q1"))
	want(t, opPublish, bot, reply, 200, "")
	older(t, db, "q1", 2*time.Minute)
	clean(t, db, time.Now())
	expect(t, state(t, db, "q1"), "past")
	want(t, opPublish, bot, reply, 200, "")
	want(t, opPublish, bot, message("r1", "r", `{"n":2}`, replyTo("ask", "q1")), 409, "message_conflict")
	want(t, opPublish, bot, message("r2", "r", `{}`, replyTo("ask", "q1")), 403, "reply_not_allowed")
	if got := pull(t, ask, map[string]any{"reply-to-id": "q1"}); len(got) != 1 {
		t.Fatal(got)
	}
	want(t, opAck, ask, ackBody("bot", "r1"), 200, "")
	clean(t, db, time.Now())
	expect(t, state(t, db, "q1"), "past")
	older(t, db, "r1", 7*day)
	clean(t, db, time.Now())
	expect(t, state(t, db, "q1"), "gone")
	expect(t, state(t, db, "r1"), "past")
	want(t, opPublish, bot, reply, 403, "reply_not_allowed")
}

// 답을 저장하는 트랜잭션이 요청을 붙든 동안 정리는 그 요청을 건너뛴다.
func TestSweepSkipsRequestBeingAnswered(t *testing.T) {
	db := store(t)
	ask := grant(t, db, "ask", []string{"q"}, []string{})
	want(t, opPublish, ask, message("q1", "q", `{}`, ""), 200, "")
	clean(t, db, time.Now().Add(8*day))
	tx, err := db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), `SELECT 1 FROM tongmun.messages FOR KEY SHARE`); err != nil {
		t.Fatal(err)
	}
	clean(t, db, time.Now().Add(31*day))
	expect(t, state(t, db, "q1"), "past")
	tx.Rollback(t.Context())
	clean(t, db, time.Now().Add(31*day))
	expect(t, state(t, db, "q1"), "gone")
}

// 전부터 있던 메시지는 얼마나 오래됐든, 확인됐든 아니든 정리도 확인도 비우지 않는다.
func TestExistingMessagesAreLeftAlone(t *testing.T) {
	first, _, _ := strings.Cut(schema, "-- 0.1.1 뒤에 더한 것")
	for name, old := range map[string]string{"0.1.1": first, "56761a2": schema} {
		t.Run(name, func(t *testing.T) {
			db := empty(t)
			logs := logged(t)
			do(t, db, old)
			do(t, db, `
				INSERT INTO tongmun.approvals (instance, token_hash, expires_at, publish, subscribe) VALUES ('a', 'ha', 'infinity', '{t}', '{t}'), ('b', 'hb', 'infinity', '{t}', '{t}');
				INSERT INTO tongmun.registrations (instance, publish, subscribe) VALUES ('a', '{t}', '{t}'), ('b', '{t}', '{t}');
				INSERT INTO tongmun.messages (publisher, id, topic, occurred_at, subject, payload, accepted_at)
				SELECT 'a', i::text, 't', '2026-12-24T09:10:00Z', 's', '{"n":1.0}', now() - interval '400 days' FROM generate_series(1, 4) i;
				INSERT INTO tongmun.deliveries (instance, publisher, id, delivered_at, acked_at)
				VALUES ('b', 'a', '1', now(), now()), ('b', 'a', '2', now(), NULL), ('b', 'a', '3', NULL, NULL)`)
			for range 2 {
				if err := setup(t.Context(), db); err != nil {
					t.Fatal(err)
				}
			}
			dump := func() string {
				return one[string](t, db, `SELECT string_agg(m::text, E'\n' ORDER BY id) || (SELECT string_agg(d::text, E'\n' ORDER BY id) FROM tongmun.deliveries d) FROM tongmun.messages m`)
			}
			before := dump()
			clean(t, db, time.Now())
			clean(t, db, time.Now().Add(400*day))
			expect(t, dump(), before)
			expect(t, logs(), "")

			key := func(name string) credential {
				c := credential{hash: "h" + name}
				if id, err := c.identity(t.Context(), db); id != name || err != nil {
					t.Fatal(id, err)
				}
				return c
			}
			send := func(name string, f frame) string {
				t.Helper()
				f.Version = 1
				res, err := handle(t.Context(), db, name, key(name), true, f)
				if err != nil {
					t.Fatal(err)
				}
				return res.Type + res.Code
			}
			for _, id := range []string{"2", "3"} {
				if got, err := next(t.Context(), db, "b", key("b")); err != nil || got.ID != id || string(got.Payload) != `{"n":1.0}` {
					t.Fatalf("%+v %v", got, err)
				}
				expect(t, send("b", frame{Type: "ack", Publisher: "a", ID: id}), "acked")
			}
			again := frame{Type: "publish", Publisher: "a", ID: "2", Topic: "t", OccurredAt: "2026-12-24T09:10:00Z", Subject: "s", Payload: []byte(`{ "n":1.0}`)}
			expect(t, send("a", again), "accepted")
			again.Payload = []byte(`{"n":1}`)
			expect(t, send("a", again), "error발행 내용 충돌")
			again.Payload, again.Subject = []byte(`{"n":1.0}`), "x"
			expect(t, send("a", again), "error발행 내용 충돌")
			// 오래된 요청에도 전처럼 답할 수 있다.
			expect(t, send("b", frame{Type: "publish", Publisher: "b", ID: "r", Topic: "t", OccurredAt: "2026-12-24T09:10:00Z", Subject: "s", Payload: []byte(`{}`), ReplyTo: &ref{"a", "1"}}), "accepted")
			clean(t, db, time.Now().Add(400*day))
			if n := one[int](t, db, `SELECT count(*) FROM tongmun.messages WHERE publisher = 'a' AND subject = 's' AND payload = '{"n":1.0}' AND fingerprint IS NULL AND cleared_at IS NULL`); n != 4 {
				t.Fatal("전부터 있던 메시지가 바뀌었습니다:", n)
			}
		})
	}
}

// 늦은 확인을 거절한 연결은 다음 배달을 이어 받는다. 다시 붙어도 끝난 배달은 오지 않는다.
func TestLateAckReleasesConnection(t *testing.T) {
	db := store(t)
	logged(t)
	ask := grant(t, db, "ask", []string{"q"}, []string{})
	token := strings.Repeat("w", 64)
	do(t, db, `INSERT INTO tongmun.approvals (instance, token_hash, expires_at, publish, subscribe) VALUES ('bot', $1, 'infinity', '{}', '{q}')`, digest([]byte(token)))
	server := launch(t, db)
	open := func() peer {
		p := server.connect(token)
		p.send(`{"type":"register","version":1,"instance":"bot","publish":[],"subscribe":["q"]}`)
		p.read(`{"type":"registered","version":1,"instance":"bot"}`)
		return p
	}
	delivery := `{"type":"delivery","version":1,"publisher":"ask","id":"%s","topic":"q","occurred_at":"2026-12-24T09:10:00.5+09:00","subject":"s","payload":{}}`
	bot := open()
	want(t, opPublish, ask, message("1", "q", `{}`, ""), 200, "")
	bot.read(fmt.Sprintf(delivery, "1"))
	want(t, opPublish, ask, message("2", "q", `{}`, ""), 200, "")
	older(t, db, "1", 7*day)
	clean(t, db, time.Now())
	bot.send(`{"type":"ack","version":1,"publisher":"ask","id":"1"}`)
	bot.read(`{"type":"error","version":1,"code":"확인할 배달 없음"}`)
	bot.read(fmt.Sprintf(delivery, "2"))
	bot.ws.CloseNow()
	bot = open()
	bot.read(fmt.Sprintf(delivery, "2"))
	bot.send(`{"type":"ack","version":1,"publisher":"ask","id":"2"}`)
	bot.read(`{"type":"acked","version":1,"publisher":"ask","id":"2"}`)
	bot.silent()
}

// flood는 기간이 지난 미확인 메시지를 이름 둘 앞에 쌓는다.
func flood(t *testing.T, db *pgxpool.Pool, n int) {
	t.Helper()
	grant(t, db, "ask", []string{"q"}, []string{})
	grant(t, db, "b1", []string{}, []string{"q"})
	grant(t, db, "b2", []string{}, []string{"q"})
	do(t, db, `INSERT INTO tongmun.messages (publisher, id, topic, occurred_at, subject, payload, fingerprint, accepted_at)
		SELECT 'ask', i::text, 'q', 'o', 's', '{}', 'f', now() - interval '8 days' FROM generate_series(1, $1::int) i`, n)
	do(t, db, `INSERT INTO tongmun.deliveries (instance, publisher, id, delivered_at) SELECT b, 'ask', id, now() FROM tongmun.messages, unnest('{b1,b2}'::text[]) b`)
}

// 정리하는 프로세스를 도중에 죽여도 반쯤 치운 메시지가 없고, 다음 정리가 나머지를 마친다. 서버 둘이 함께 돌아도 실패는 한 번씩만 알린다.
func TestSweepSurvivesKillAndSharesWork(t *testing.T) {
	db := store(t)
	logs := logged(t)
	const n = 1500
	flood(t, db, n)
	child := exec.Command(os.Args[0])
	child.Env = append(os.Environ(), "TONGMUN_TEST_SWEEP="+cluster+one[string](t, db, `SELECT current_database()`))
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	expired := func() int {
		return one[int](t, db, `SELECT count(*) FROM tongmun.deliveries WHERE expired_at IS NOT NULL`)
	}
	eventually(t, "정리가 시작되지 않았습니다", func() bool { return expired() >= 300 })
	child.Process.Kill()
	child.Wait()
	eventually(t, "죽은 정리의 연결이 남았습니다", func() bool {
		return one[int](t, db, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND pid <> pg_backend_pid() AND state <> 'idle'`) == 0
	})
	part := expired()
	if part == 0 || part >= 2*n || part%batchSize != 0 {
		t.Fatal("도중에 죽지 않았거나 묶음이 쪼개졌습니다:", part)
	}
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if err := sweep(t.Context(), db, time.Now()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	clean(t, db, time.Now()) // 서로 잠근 행을 건너뛴 것이 있으면 다음 정리가 마친다
	if got := one[int](t, db, `SELECT count(*) FROM tongmun.messages WHERE cleared_at IS NOT NULL AND payload = '' AND fingerprint IS NULL`); got != n || expired() != 2*n {
		t.Fatal(got, expired())
	}
	told := 0
	for line := range strings.Lines(logs()) {
		_, count, _ := strings.Cut(line, "count=")
		var k int
		fmt.Sscan(count, &k)
		told += k
	}
	if told != 2*n-part {
		t.Fatalf("알린 실패 %d, want %d", told, 2*n-part)
	}
}

// 한 단계가 실패해도 다른 단계는 하고, 고치면 다음 정리가 마친다. 기록에는 자료가 없다.
func TestSweepRetriesFailedStep(t *testing.T) {
	db := store(t)
	logs := logged(t)
	flood(t, db, 3)
	role := fmt.Sprintf("k%d", time.Now().UnixNano())
	do(t, db, `CREATE ROLE `+role+` LOGIN; GRANT USAGE ON SCHEMA tongmun TO `+role+`; GRANT SELECT, INSERT, UPDATE ON ALL TABLES IN SCHEMA tongmun TO `+role)
	limited, err := pgxpool.New(t.Context(), strings.Replace(cluster, "user=postgres", "user="+role, 1)+one[string](t, db, `SELECT current_database()`))
	if err != nil {
		t.Fatal(err)
	}
	defer limited.Close()
	if err := setup(t.Context(), limited); err != nil {
		t.Fatal(err)
	}
	if sweep(t.Context(), limited, time.Now().Add(30*day)) == nil {
		t.Fatal("DELETE 권한 없이 이력을 지웠습니다")
	}
	expect(t, state(t, db, "1"), "past")
	if got := logs(); !strings.Contains(got, "sqlstate=42501") || strings.Contains(got, "tongmun.") {
		t.Fatal(got)
	}
	do(t, db, `GRANT DELETE ON tongmun.messages, tongmun.deliveries TO `+role)
	clean(t, limited, time.Now().Add(30*day))
	expect(t, state(t, db, "1"), "gone")
}

func TestKeepRunsUntilCancelled(t *testing.T) {
	db := store(t)
	logged(t)
	flood(t, db, 1)
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() { keep(ctx, db); close(ended) }()
	eventually(t, "정리가 돌지 않았습니다", func() bool { return state(t, db, "1") == "past" })
	cancel()
	select {
	case <-ended:
	case <-time.After(3 * time.Second):
		t.Fatal("정리가 끝나지 않습니다")
	}
}

func TestRetentionLimits(t *testing.T) {
	t.Setenv("TONGMUN_URL", "ws://127.0.0.1:1/ws")
	t.Setenv("PGDATABASE", "")
	for period, ok := range map[time.Duration]bool{7 * day: true, day: true, 0: false, -day: false, 7*day + 1: false} {
		shorten(t, period)
		if err := checkRetention(); (err == nil) != ok {
			t.Errorf("%v: %v", period, err)
		}
		// 잘못된 값이면 DB에 닿기 전에 멈춘다.
		if ok {
			continue
		}
		if err := Open(nil, nil); err == nil || !strings.Contains(err.Error(), "보존 기간") {
			t.Errorf("%v: %v", period, err)
		}
	}
}

// 확인과 만료가 같은 순간에 겹치면 먼저 적은 쪽이 이긴다. 한 배달에 둘 다 적히지 않는다.
func TestAckLosesToExpiryInFlight(t *testing.T) {
	db := store(t)
	ask := grant(t, db, "ask", []string{"q"}, []string{})
	bot := grant(t, db, "bot", []string{}, []string{"q"})
	want(t, opPublish, ask, message("1", "q", `{}`, ""), 200, "")
	pull(t, bot, nil)
	tx, err := db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), `UPDATE tongmun.deliveries SET expired_at = now(), pending = false`); err != nil {
		t.Fatal(err)
	}
	answer := make(chan string, 1)
	go func() {
		_, _, code := call(t, opAck, bearer(bot), ackBody("ask", "1"), nil)
		answer <- code
	}()
	blocked(t, db)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	expect(t, <-answer, "delivery_not_found")
	if one[bool](t, db, `SELECT acked_at IS NOT NULL FROM tongmun.deliveries`) {
		t.Fatal("실패로 끝난 배달에 확인이 적혔습니다")
	}
}

// blocked는 이 DB에서 잠금을 기다리는 연결이 하나 생길 때까지 기다린다.
func blocked(t *testing.T, db *pgxpool.Pool) {
	t.Helper()
	eventually(t, "잠금을 기다리지 않습니다", func() bool {
		return one[int](t, db, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) == 1
	})
}

// 마지막 두 확인이 겹치면 나중 것이 앞의 확인을 기다렸다가 비운다. 서로 상대가 남았다고 보고 지나치지 않는다.
func TestLastTwoAcksOverlap(t *testing.T) {
	db := store(t)
	ask := grant(t, db, "ask", []string{"q"}, []string{})
	first, second := grant(t, db, "first", []string{}, []string{"q"}), grant(t, db, "second", []string{}, []string{"q"})
	want(t, opPublish, ask, message("1", "q", `{}`, ""), 200, "")
	pull(t, first, nil)
	pull(t, second, nil)
	tx, err := db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), `UPDATE tongmun.deliveries SET acked_at = now(), pending = false WHERE instance = 'first'`); err != nil {
		t.Fatal(err)
	}
	if err := eraseAcked(t.Context(), tx, "ask", "1"); err != nil {
		t.Fatal(err)
	}
	answer := make(chan int, 1)
	go func() {
		_, status, _ := call(t, opAck, bearer(second), ackBody("ask", "1"), nil)
		answer <- status
	}()
	blocked(t, db)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if status := <-answer; status != 200 {
		t.Fatal(status)
	}
	expect(t, state(t, db, "1"), "print")
}

// 요청의 이력이 지워지는 중이면 답은 그 결과를 보고 거절된다. 없는 요청을 가리키는 답이 저장되지 않는다.
func TestReplyWaitsForRequestRemoval(t *testing.T) {
	db := store(t)
	ask, bot := grant(t, db, "ask", []string{"q"}, []string{"r"}), grant(t, db, "bot", []string{"r"}, []string{"q"})
	want(t, opPublish, ask, message("q1", "q", `{}`, ""), 200, "")
	pull(t, bot, nil)
	tx, err := db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	for _, sql := range []string{`SELECT 1 FROM tongmun.messages FOR UPDATE`, `DELETE FROM tongmun.deliveries`, `DELETE FROM tongmun.messages`} {
		if _, err := tx.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	answer := make(chan string, 1)
	go func() {
		_, _, code := call(t, opPublish, bearer(bot), message("r1", "r", `{}`, replyTo("ask", "q1")), nil)
		answer <- code
	}()
	blocked(t, db)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	expect(t, <-answer, "reply_not_allowed")
	expect(t, state(t, db, "r1"), "gone")
}
