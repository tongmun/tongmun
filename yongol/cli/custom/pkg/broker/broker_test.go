package broker

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	tm "github.com/tangine/tangine/go/pkg/tangine"
	service "github.com/tangine/tangstd/go/pkg/errors"
)

var cluster string // 임시 PostgreSQL의 접속 문자열. 도구가 없으면 비어 있다.

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	os.Exit(withPostgres(m))
}

// withPostgres는 유닉스 소켓만 여는 임시 PostgreSQL을 띄운다. 환경변수가 가리키는 DB는 건드리지 않는다.
func withPostgres(m *testing.M) int {
	for _, e := range os.Environ() {
		if name, _, _ := strings.Cut(e, "="); strings.HasPrefix(name, "PG") {
			os.Unsetenv(name)
		}
	}
	bin, _ := filepath.Glob("/usr/lib/postgresql/*/bin")
	if p, err := exec.LookPath("initdb"); err == nil {
		bin = append(bin, filepath.Dir(p))
	}
	if len(bin) == 0 {
		return m.Run()
	}
	tools := bin[len(bin)-1]
	dir, err := os.MkdirTemp("", "tongmun")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	data := filepath.Join(dir, "data")
	for _, c := range []*exec.Cmd{
		exec.Command(tools+"/initdb", "-D", data, "-U", "postgres", "-A", "trust", "-E", "UTF8", "--no-sync"),
		exec.Command(tools+"/pg_ctl", "-D", data, "-w", "-l", dir+"/log", "-o", "-c listen_addresses='' -c fsync=off -k "+dir, "start"),
	} {
		if err := c.Run(); err != nil {
			fmt.Fprintln(os.Stderr, "임시 PostgreSQL을 띄우지 못했습니다:", err)
			return 1
		}
	}
	defer exec.Command(tools+"/pg_ctl", "-D", data, "-m", "immediate", "stop").Run()
	cluster = "host=" + dir + " user=postgres dbname="
	return m.Run()
}

func empty(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if cluster == "" {
		t.Skip("PostgreSQL 도구가 없습니다")
	}
	name := fmt.Sprintf("t%d", time.Now().UnixNano())
	admin, err := pgx.Connect(t.Context(), cluster+"postgres")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(t.Context())
	if _, err := admin.Exec(t.Context(), "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	db, err := pgxpool.New(t.Context(), cluster+name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db
}

// store는 새 저장소를 갖추고 https 문을 그 위에 연다.
func store(t *testing.T) *pgxpool.Pool {
	t.Helper()
	db := empty(t)
	if err := setup(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	do(t, db, `INSERT INTO tongmun.users (id, issuer, subject, email) VALUES ('u1', 'i', 's', 'e')`)
	opened.Store(&door{db: db, closing: make(chan struct{})})
	t.Cleanup(func() { opened.Store(nil) })
	return db
}

func do(t *testing.T, db *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := db.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func one[T any](t *testing.T, db *pgxpool.Pool, sql string, args ...any) (v T) {
	t.Helper()
	if err := db.QueryRow(t.Context(), sql, args...).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// testKey는 이름마다 다른 합성 키다.
func testKey(name string) string {
	return keyPrefix + base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte(name + "-")[:2], 16))
}

func grant(t *testing.T, db *pgxpool.Pool, name string, publish, subscribe []string) string {
	t.Helper()
	key := testKey(name)
	if err := pgx.BeginFunc(t.Context(), db, func(tx pgx.Tx) error {
		return GrantKey(t.Context(), tx, "u1", name, digest([]byte(key)), publish, subscribe)
	}); err != nil {
		t.Fatal(err)
	}
	return key
}

type flow struct {
	context.Context
	*tm.MapContext
}

type operation struct {
	fn   func(tm.Context, tm.Backing) error
	outs []string
}

var (
	opWhoami     = operation{Whoami, []string{"name", "publish", "subscribe", "expires-at"}}
	opPublish    = operation{Publish, []string{"status", "publisher", "id"}}
	opDeliveries = operation{Deliveries, []string{"body"}}
	opAck        = operation{Ack, []string{"status", "publisher", "id"}}
)

// call은 생성 서버가 하듯 gin 요청을 담은 맥락으로 작업을 부른다. code는 거절 사유다.
func call(t *testing.T, op operation, headers []string, body string, query map[string]any) (out map[string]any, status int, code string) {
	t.Helper()
	gc, _ := gin.CreateTestContext(httptest.NewRecorder())
	r, err := http.NewRequestWithContext(t.Context(), "POST", "/", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header["Authorization"] = headers
	gc.Request = r
	c := flow{gc, tm.NewContext()}
	if query == nil {
		query = map[string]any{}
	}
	c.Set("request", query)
	b := tm.Backing{tm.InSpec{Name: "request", Value: tm.CtxRef{Path: []string{"request"}}}}
	for _, name := range op.outs {
		b = append(b, tm.OutSpec{Name: name, Path: []string{name}})
	}
	if err := op.fn(c, b); err != nil {
		var refused *service.ServiceError
		if !errors.As(err, &refused) {
			t.Fatal(err)
		}
		return nil, refused.Status, refused.Code
	}
	out = map[string]any{}
	for _, name := range op.outs {
		out[name], _ = c.Get(name)
	}
	return out, 200, ""
}

func bearer(key string) []string { return []string{"Bearer " + key} }

func pull(t *testing.T, key string, query map[string]any) []entry {
	t.Helper()
	out, status, code := call(t, opDeliveries, bearer(key), "", query)
	if status != 200 {
		t.Fatal(status, code)
	}
	var v struct{ Deliveries []entry }
	if err := json.Unmarshal([]byte(out["body"].(string)), &v); err != nil || v.Deliveries == nil {
		t.Fatalf("목록 = %v, %v", out["body"], err)
	}
	return v.Deliveries
}

func message(id, topic, payload, more string) string {
	return fmt.Sprintf(`{"id":%q,"topic":%q,"occurred_at":"2026-12-24T09:10:00.5+09:00","subject":"s","payload":%s%s}`, id, topic, payload, more)
}

func want(t *testing.T, op operation, key, body string, status int, code string) map[string]any {
	t.Helper()
	out, s, c := call(t, op, bearer(key), body, nil)
	if s != status || c != code {
		t.Fatalf("%d %q, want %d %q", s, c, status, code)
	}
	return out
}

// OpenAPI에 보안 요구가 없으므로 작업마다 키 없는 요청이 하나도 지나가지 않아야 한다.
func TestEveryOperationNeedsLiveKey(t *testing.T) {
	db := store(t)
	live := grant(t, db, "live", []string{"a"}, []string{"a"})
	revoked, expired := grant(t, db, "revoked", []string{"a"}, []string{"a"}), grant(t, db, "expired", []string{"a"}, []string{"a"})
	do(t, db, `UPDATE tongmun.approvals SET revoked_at = now() WHERE instance = 'revoked'`)
	do(t, db, `UPDATE tongmun.approvals SET expires_at = now() WHERE instance = 'expired'`)
	short := strings.Repeat("x", 64)
	do(t, db, `INSERT INTO tongmun.approvals (instance, token_hash, expires_at, publish, subscribe) VALUES ('loopback', $1, 'infinity', '{a}', '{a}')`, digest([]byte(short)))
	refused := map[string][]string{
		"머리말 없음":     nil,
		"빈 머리말":      {""},
		"없는 키":       bearer(testKey("zz")),
		"끊긴 키":       bearer(revoked),
		"만료된 키":      bearer(expired),
		"두 개":        {"Bearer " + live, "Bearer " + live},
		"소문자 bearer": {"bearer " + live},
		"Basic":      {"Basic " + live},
		"뒤 공백":       {"Bearer " + live + " "},
		"한 글자 짧음":    bearer(live[:len(live)-1]),
		"채움 문자":      bearer(live + "="),
		"표준 base64":  bearer(keyPrefix + strings.Repeat("+", 43)),
		"남는 비트":      bearer(keyPrefix + strings.Repeat("A", 42) + "B"),
		"앞붙이 없음":     bearer(strings.TrimPrefix(live, keyPrefix)),
		"ws 토큰":      bearer(short),
	}
	bodies := map[string]string{"Publish": message("1", "a", `{}`, ""), "Ack": `{"publisher":"live","id":"1"}`}
	for name, op := range map[string]operation{"Whoami": opWhoami, "Publish": opPublish, "Deliveries": opDeliveries, "Ack": opAck} {
		for why, headers := range refused {
			if out, status, code := call(t, op, headers, bodies[name], nil); status != 401 || code != "unauthorized" || out != nil {
				t.Errorf("%s, %s: %d %q", name, why, status, code)
			}
		}
	}
	if n := one[int](t, db, `SELECT count(*) FROM tongmun.messages`); n != 0 {
		t.Fatal("거절한 발행이 저장됐습니다")
	}
	opened.Store(nil)
	if _, status, code := call(t, opWhoami, bearer(live), "", nil); status != 503 || code != "unavailable" {
		t.Fatal(status, code)
	}
}

func TestWhoami(t *testing.T) {
	db := store(t)
	key := grant(t, db, "ask", []string{"a", "b"}, []string{})
	got := want(t, opWhoami, key, "", 200, "")
	if !reflect.DeepEqual(got, map[string]any{"name": "ask", "publish": []string{"a", "b"}, "subscribe": []string{}, "expires-at": nil}) {
		t.Fatalf("%v", got)
	}
	do(t, db, `UPDATE tongmun.approvals SET expires_at = '2999-01-02T03:04:05Z'`)
	if got := want(t, opWhoami, key, "", 200, ""); got["expires-at"] != "2999-01-02T03:04:05Z" {
		t.Fatalf("%v", got)
	}
}

func TestPublishOverHTTPS(t *testing.T) {
	db := store(t)
	key := grant(t, db, "ask", []string{"a"}, []string{})
	reader := grant(t, db, "read", []string{}, []string{"a"})
	first := message("1", "a", `{"n":18446744073709551616,"f":1.50,"h":"<&>","Key_a":1}`, `,"reply_to":{"publisher":"read","id":"q"}`)
	if got := want(t, opPublish, key, first, 200, ""); !reflect.DeepEqual(got, map[string]any{"status": "accepted", "publisher": "ask", "id": "1"}) {
		t.Fatalf("%v", got)
	}
	for _, tt := range []struct {
		name, body string
		status     int
		code       string
	}{
		{"같은 내용", first, 200, ""},
		{"공백과 순서만 다름", message("1", "a", `{ "f":1.50, "n":18446744073709551616,"h":"<&>","Key_a":1}`, `,"reply_to":{"id":"q","publisher":"read"}`), 200, ""},
		{"다른 payload", message("1", "a", `{}`, `,"reply_to":{"publisher":"read","id":"q"}`), 409, "message_conflict"},
		{"reply_to 없음", strings.Replace(first, `,"reply_to":{"publisher":"read","id":"q"}`, "", 1), 409, "message_conflict"},
		{"다른 reply_to", strings.Replace(first, `"id":"q"`, `"id":"r"`, 1), 409, "message_conflict"},
		{"허락 없는 주제", message("2", "b", `{}`, ""), 403, "topic_not_registered"},
		{"모르는 필드", message("2", "a", `{}`, `,"publisher":"read"`), 400, "bad_request"},
		{"중복 키", message("2", "a", `{"n":1,"n":2}`, ""), 400, "bad_request"},
		{"빈 reply_to", message("2", "a", `{}`, `,"reply_to":null`), 400, "bad_request"},
		{"모자란 reply_to", message("2", "a", `{}`, `,"reply_to":{"id":"q"}`), 400, "bad_request"},
		{"reply_to의 다른 필드", message("2", "a", `{}`, `,"reply_to":{"publisher":"p","id":"q","x":1}`), 400, "bad_request"},
		{"배열 payload", message("2", "a", `[]`, ""), 400, "bad_request"},
		{"JSON 아님", `nope`, 400, "bad_request"},
		{"본문 없음", ``, 400, "bad_request"},
		{"1 MiB 넘는 본문", message("2", "a", `{"n":"`+strings.Repeat("a", maxSize)+`"}`, ""), 413, "payload_too_large"},
		// 본문은 1 MiB 안이지만 발행자와 종류가 붙은 배달은 넘는다.
		{"배달이 1 MiB를 넘음", message("2", "a", `{"n":"`+strings.Repeat("a", maxSize-120)+`"}`, ""), 413, "payload_too_large"},
		{"이스케이프로 늘지 않음", message("3", "a", `{"n":"`+strings.Repeat("<", maxSize/2)+`"}`, ""), 200, ""},
	} {
		t.Run(tt.name, func(t *testing.T) { want(t, opPublish, key, tt.body, tt.status, tt.code) })
	}
	got := pull(t, reader, nil)
	if len(got) != 1 || string(got[0].Payload) != `{"n":18446744073709551616,"f":1.50,"h":"<&>","Key_a":1}` ||
		*got[0].ReplyTo != (ref{"read", "q"}) || got[0].Publisher != "ask" || got[0].OccurredAt != "2026-12-24T09:10:00.5+09:00" {
		t.Fatalf("%+v", got)
	}
	// 승인만 줄이고 등록은 그대로면 승인이 이긴다.
	do(t, db, `UPDATE tongmun.approvals SET publish = '{}' WHERE instance = 'ask'`)
	want(t, opPublish, key, message("4", "a", `{}`, ""), 403, "topic_not_allowed")
	do(t, db, `DELETE FROM tongmun.registrations WHERE instance = 'ask'`)
	want(t, opPublish, key, message("4", "a", `{}`, ""), 403, "topic_not_registered")
}

func TestDeliveriesAndAckOverHTTPS(t *testing.T) {
	db := store(t)
	ask := grant(t, db, "ask", []string{"q"}, []string{"r"})
	bot := grant(t, db, "bot", []string{"r"}, []string{"q"})
	other := grant(t, db, "other", []string{}, []string{"r"})
	want(t, opPublish, ask, message("q1", "q", `{}`, ""), 200, "")
	want(t, opPublish, bot, message("r0", "r", `{}`, ""), 200, "")
	want(t, opPublish, bot, message("r1", "r", `{}`, `,"reply_to":{"publisher":"ask","id":"q1"}`), 200, "")
	want(t, opPublish, bot, message("r2", "r", `{}`, `,"reply_to":{"publisher":"other","id":"q1"}`), 200, "")

	ids := func(key string, query map[string]any) (ids []string) {
		for _, d := range pull(t, key, query) {
			ids = append(ids, d.ID)
		}
		return ids
	}
	check := func(got []string, want ...string) {
		t.Helper()
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Fatalf("%v, want %v", got, want)
		}
	}
	want(t, opAck, ask, `{"publisher":"bot","id":"r0"}`, 404, "delivery_not_found") // 아직 받지 않았다
	check(ids(ask, nil), "r0")
	check(ids(ask, map[string]any{"limit": int64(100)}), "r0", "r1", "r2")
	check(ids(ask, map[string]any{"limit": int64(100), "reply-to-id": "q1"}), "r1") // 남의 q1에 대한 답은 빠진다
	for range 2 {
		if got := want(t, opAck, ask, `{"publisher":"bot","id":"r1"}`, 200, ""); got["status"] != "acked" || got["publisher"] != "bot" || got["id"] != "r1" {
			t.Fatalf("%v", got)
		}
	}
	check(ids(ask, map[string]any{"limit": int64(100)}), "r0", "r2")
	check(ids(ask, map[string]any{"reply-to-id": "q1"}))
	check(ids(other, map[string]any{"limit": int64(100)}), "r0", "r1", "r2")
	want(t, opAck, ask, `{"publisher":"bot","id":"none"}`, 404, "delivery_not_found")
	want(t, opAck, bot, `{"publisher":"bot","id":"r0"}`, 404, "delivery_not_found")
	want(t, opAck, ask, `{"publisher":"bot","id":"r0","x":1}`, 400, "bad_request")
	want(t, opAck, ask, `{"publisher":"bot"}`, 400, "bad_request")
	// 구독 허락을 거두면 쌓인 배달도 나오지 않는다.
	do(t, db, `UPDATE tongmun.approvals SET subscribe = '{}' WHERE instance = 'other'`)
	check(ids(other, map[string]any{"limit": int64(100)}))
}

func TestDeliveriesStaysUnderClientLimit(t *testing.T) {
	db := store(t)
	send, read := grant(t, db, "send", []string{"a"}, []string{}), grant(t, db, "read", []string{}, []string{"a"})
	for i := range 4 {
		want(t, opPublish, send, message(fmt.Sprint(i), "a", `{"n":"`+strings.Repeat("a", 700<<10)+`"}`, ""), 200, "")
	}
	out, _, _ := call(t, opDeliveries, bearer(read), "", map[string]any{"limit": int64(100)})
	if n := len(out["body"].(string)); n > 2<<20 {
		t.Fatal(n)
	}
	if got := pull(t, read, map[string]any{"limit": int64(100)}); len(got) != 2 {
		t.Fatal(len(got))
	}
}

func TestDeliveriesWaits(t *testing.T) {
	db := store(t)
	send, read := grant(t, db, "send", []string{"a"}, []string{}), grant(t, db, "read", []string{}, []string{"a"})
	start := time.Now()
	if got := pull(t, read, map[string]any{"wait": int64(1)}); len(got) != 0 || time.Since(start) < time.Second {
		t.Fatal(len(got), time.Since(start))
	}
	type answer struct {
		out    map[string]any
		status int
		code   string
	}
	wait := func() chan answer {
		ch := make(chan answer, 1)
		go func() {
			out, status, code := call(t, opDeliveries, bearer(read), "", map[string]any{"wait": int64(20)})
			ch <- answer{out, status, code}
		}()
		time.Sleep(250 * time.Millisecond) // 첫 조회와 다음 조회 사이
		return ch
	}
	ch := wait()
	if n := db.Stat().AcquiredConns(); n != 0 {
		t.Fatal("기다리는 동안 DB 연결을 쥐고 있습니다")
	}
	want(t, opPublish, send, message("1", "a", `{}`, ""), 200, "")
	if a := <-ch; a.status != 200 || !strings.Contains(a.out["body"].(string), `"id":"1"`) {
		t.Fatalf("%+v", a)
	}
	want(t, opAck, read, `{"publisher":"send","id":"1"}`, 200, "")
	ch = wait()
	do(t, db, `UPDATE tongmun.approvals SET revoked_at = now() WHERE instance = 'read'`)
	if a := <-ch; a.status != 401 {
		t.Fatalf("끊은 키가 계속 기다립니다: %+v", a)
	}
	do(t, db, `UPDATE tongmun.approvals SET revoked_at = NULL WHERE instance = 'read'`)
	closing := make(chan struct{})
	opened.Store(&door{db: db, closing: closing})
	ch = wait()
	close(closing)
	if a := <-ch; a.status != 200 || a.out["body"] != `{"deliveries":[]}` {
		t.Fatalf("%+v", a)
	}
}

func TestGrantKey(t *testing.T) {
	db := store(t)
	grant(t, db, "ask", []string{"a"}, []string{"b"})
	before := one[string](t, db, `SELECT a::text || r::text FROM tongmun.approvals a JOIN tongmun.registrations r USING (instance)`)
	if one[string](t, db, `SELECT owner || expires_at::text FROM tongmun.approvals`) != "u1infinity" {
		t.Fatal(before)
	}
	try := func(owner, name, hash string, publish []string) error {
		return pgx.BeginFunc(t.Context(), db, func(tx pgx.Tx) error {
			err := GrantKey(t.Context(), tx, owner, name, hash, publish, []string{})
			if errors.Is(err, ErrNameTaken) {
				// tx가 살아 있어야 부른 쪽이 청을 denied로 끝낼 수 있다.
				if _, e := tx.Exec(t.Context(), `SELECT 1`); e != nil {
					t.Fatal(e)
				}
			}
			return err
		})
	}
	hash := digest([]byte("other"))
	if err := try("u1", "ask", hash, []string{"c"}); !errors.Is(err, ErrNameTaken) {
		t.Fatal(err)
	}
	do(t, db, `UPDATE tongmun.approvals SET revoked_at = NULL`)
	if after := one[string](t, db, `SELECT a::text || r::text FROM tongmun.approvals a JOIN tongmun.registrations r USING (instance)`); after != before {
		t.Fatal("기존 승인이 바뀌었습니다")
	}
	for name, err := range map[string]error{
		"없는 주인":   try("u2", "x", hash, []string{}),
		"빈 이름":    try("u1", "", hash, []string{}),
		"nil 주제":  try("u1", "x", hash, nil),
		"대문자 해시":  try("u1", "x", strings.ToUpper(hash), []string{}),
		"키 원문":    try("u1", "x", testKey("x"), []string{}),
		"같은 해시":   try("u1", "x", digest([]byte(testKey("ask"))), []string{}),
		"중복된 주제":  try("u1", "x", hash, []string{"a", "a"}),
		"공백 낀 이름": try("u1", " x", hash, []string{}),
	} {
		if err == nil || errors.Is(err, ErrNameTaken) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := one[int](t, db, `SELECT count(*) FROM tongmun.approvals`); n != 1 {
		t.Fatal(n)
	}
}

// 0.1.1이 만든 DB를 자료를 잃지 않고 올린다.
func TestSetupUpgrades(t *testing.T) {
	db := empty(t)
	old, _, found := strings.Cut(schema, "-- 0.1.1 뒤에 더한 것")
	if !found {
		t.Fatal("0.1.1의 스키마를 찾지 못했습니다")
	}
	do(t, db, old)
	do(t, db, `
		INSERT INTO tongmun.approvals (instance, token_hash, expires_at, publish, subscribe) VALUES ('a', 'h', 'infinity', '{t}', '{t}');
		INSERT INTO tongmun.registrations (instance, publish, subscribe) VALUES ('a', '{t}', '{t}');
		INSERT INTO tongmun.messages (publisher, id, topic, occurred_at, subject, payload) VALUES ('a', '1', 't', '2026-12-24T09:10:00Z', 's', '{"n":1.0}');
		INSERT INTO tongmun.deliveries (instance, publisher, id) VALUES ('a', 'a', '1');`)
	if err := setup(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	acred := credential{hash: "h"}
	if id, err := acred.identity(t.Context(), db); id != "a" || err != nil {
		t.Fatal(id, err)
	}
	got, err := next(t.Context(), db, "a", acred)
	if err != nil || got.ID != "1" || string(got.Payload) != `{"n":1.0}` || got.ReplyTo != nil {
		t.Fatalf("%+v %v", got, err)
	}
	same := frame{Type: "publish", Version: 1, Publisher: "a", ID: "1", Topic: "t", OccurredAt: "2026-12-24T09:10:00Z", Subject: "s", Payload: json.RawMessage(`{"n":1.0}`)}
	if res, err := handle(t.Context(), db, "a", acred, true, same); err != nil || res.Type != "accepted" {
		t.Fatalf("%+v %v", res, err)
	}

	// 올린 뒤에는 표를 바꿀 권한이 없는 역할로도 시작한다.
	role := fmt.Sprintf("r%d", time.Now().UnixNano())
	do(t, db, `CREATE ROLE `+role+` LOGIN; GRANT USAGE ON SCHEMA tongmun TO `+role+`; GRANT SELECT ON ALL TABLES IN SCHEMA tongmun TO `+role)
	limited, err := pgxpool.New(t.Context(), strings.Replace(cluster, "user=postgres", "user="+role, 1)+one[string](t, db, `SELECT current_database()`))
	if err != nil {
		t.Fatal(err)
	}
	defer limited.Close()
	if err := setup(t.Context(), limited); err != nil {
		t.Fatal(err)
	}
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

func (p peer) read(want string) {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(p.t.Context(), 5*time.Second)
	defer cancel()
	_, got, err := p.ws.Read(ctx)
	if err != nil || string(got) != want {
		p.t.Fatalf("%s %v, want %s", got, err, want)
	}
}

func (p peer) silent() {
	p.t.Helper()
	p.send(`{"type":"ack","version":1,"publisher":"none","id":"none"}`)
	p.read(`{"type":"error","version":1,"code":"확인할 배달 없음"}`)
}

// 같은 메시지가 두 문의 구독자에게 가고, 한쪽의 조회와 확인이 다른 쪽을 바꾸지 않는다.
func TestDoorsShareMessagesNotState(t *testing.T) {
	db := store(t)
	ask := grant(t, db, "ask", []string{"q"}, []string{"q", "r"})
	token := strings.Repeat("x", 64)
	do(t, db, `INSERT INTO tongmun.approvals (instance, token_hash, expires_at, publish, subscribe) VALUES ('bot', $1, 'infinity', '{r}', '{q}')`, digest([]byte(token)))
	s := httptest.NewServer(&endpoint{db: db, live: map[string]*session{}})
	defer s.Close()
	dial := func(token string) (peer, int) {
		ws, res, err := websocket.Dial(t.Context(), s.URL+"/ws", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": bearer(token)}})
		if err != nil && res == nil {
			t.Fatal(err)
		}
		return peer{t, ws}, res.StatusCode
	}
	if _, status := dial(ask); status != 401 {
		t.Fatal("https 문의 키로 구독 연결이 열렸습니다:", status)
	}
	register := `{"type":"register","version":1,"instance":"bot","publish":["r"],"subscribe":["q"]}`
	bot, _ := dial(token)
	bot.send(register)
	bot.read(`{"type":"registered","version":1,"instance":"bot"}`)

	want(t, opPublish, ask, message("q1", "q", `{"n":1.50,"h":"<"}`, ""), 200, "")
	delivery := `{"type":"delivery","version":1,"publisher":"ask","id":"q1","topic":"q","occurred_at":"2026-12-24T09:10:00.5+09:00","subject":"s","payload":{"n":1.50,"h":"<"}}`
	bot.read(delivery)
	if got := pull(t, ask, nil); len(got) != 1 {
		t.Fatal(got)
	}
	want(t, opAck, ask, `{"publisher":"ask","id":"q1"}`, 200, "")
	if one[bool](t, db, `SELECT acked_at IS NOT NULL FROM tongmun.deliveries WHERE instance = 'bot'`) {
		t.Fatal("https의 확인이 wss 구독자의 배달에 적혔습니다")
	}

	// 확인하지 않고 끊으면 다시 받는다.
	bot.ws.CloseNow()
	bot, _ = dial(token)
	bot.send(register)
	bot.read(`{"type":"registered","version":1,"instance":"bot"}`)
	bot.read(delivery)
	bot.send(`{"type":"ack","version":1,"publisher":"ask","id":"q1"}`)
	bot.read(`{"type":"acked","version":1,"publisher":"ask","id":"q1"}`)
	bot.silent()

	answer := `{"type":"publish","version":1,"publisher":"bot","id":"r1","topic":"r","occurred_at":"2026-12-24T09:10:00Z","subject":"s","payload":{},"reply_to":{"publisher":"ask","id":"q1"}}`
	bot.send(answer)
	bot.read(`{"type":"accepted","version":1,"instance":"bot","publisher":"bot","id":"r1"}`)
	bot.send(strings.Replace(answer, `"id":"q1"`, `"id":"q2"`, 1))
	bot.read(`{"type":"error","version":1,"code":"발행 내용 충돌"}`)
	if got := pull(t, ask, map[string]any{"wait": int64(5), "reply-to-id": "q1"}); len(got) != 1 || got[0].ID != "r1" {
		t.Fatal(got)
	}
	do(t, db, `UPDATE tongmun.approvals SET revoked_at = now() WHERE instance = 'bot'`)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if _, _, err := bot.ws.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatal("끊은 승인의 연결이 남아 있습니다")
	}
}
