package broker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func grantAs(t *testing.T, db *pgxpool.Pool, owner, name, key string, publish, subscribe []string, lifetime time.Duration) error {
	return pgx.BeginFunc(t.Context(), db, func(tx pgx.Tx) error {
		return GrantKey(t.Context(), tx, owner, name, digest([]byte(key)), publish, subscribe, lifetime)
	})
}

func row(t *testing.T, db *pgxpool.Pool, name string) string {
	t.Helper()
	return one[string](t, db, `SELECT a.xmin::text || a::text || COALESCE(r::text, '') FROM tongmun.approvals a LEFT JOIN tongmun.registrations r USING (instance) WHERE instance = $1`, name)
}

func ids(t *testing.T, key string) string {
	t.Helper()
	var ids []string
	for _, d := range pull(t, key, map[string]any{"limit": int64(100)}) {
		ids = append(ids, d.ID)
	}
	return strings.Join(ids, " ")
}

func TestKeyLifetime(t *testing.T) {
	db := store(t)
	key := testKey("short")
	if err := grantAs(t, db, "u1", "short", key, []string{}, []string{}, time.Hour); err != nil {
		t.Fatal(err)
	}
	if !one[bool](t, db, `SELECT expires_at BETWEEN now() + interval '59 minutes' AND now() + interval '60 minutes' FROM tongmun.approvals`) {
		t.Fatal("만료 시각이 기간과 다릅니다")
	}
	if got := want(t, opWhoami, key, "", 200, ""); got["expires-at"] == nil {
		t.Fatal("만료 시각을 알리지 않습니다")
	}
	for _, bad := range []time.Duration{-time.Hour, 1} {
		if err := grantAs(t, db, "u1", "bad", testKey("bad"), []string{}, []string{}, bad); err == nil {
			t.Fatal(bad)
		}
	}
	// 짧게 받은 키를 만료된 뒤에 갱신하면 만료가 새로 정해진다.
	do(t, db, `UPDATE tongmun.approvals SET expires_at = now()`)
	want(t, opWhoami, key, "", 401, "unauthorized")
	next := testKey("next")
	if err := grantAs(t, db, "u1", "short", next, []string{}, []string{}, 0); err != nil {
		t.Fatal(err)
	}
	if got := want(t, opWhoami, next, "", 200, ""); got["expires-at"] != nil {
		t.Fatal(got)
	}
	want(t, opWhoami, key, "", 401, "unauthorized")
}

func TestRenewKey(t *testing.T) {
	db := store(t)
	do(t, db, `INSERT INTO tongmun.users (id, issuer, subject, email) VALUES ('u2', 'i', 's2', 'e')`)
	send := grant(t, db, "send", []string{"a", "b"}, []string{"r"})
	old := grant(t, db, "desk", []string{"r"}, []string{"a", "b"})
	want(t, opPublish, send, message("a1", "a", `{}`, ""), 200, "")
	want(t, opPublish, send, message("b1", "b", `{}`, ""), 200, "")
	expect(t, ids(t, old), "a1 b1")

	ended := make(chan int, 1)
	do(t, db, `UPDATE tongmun.deliveries SET acked_at = now()`)
	go func() {
		_, status, _ := call(t, opDeliveries, bearer(old), "", map[string]any{"wait": int64(20)})
		ended <- status
	}()
	time.Sleep(250 * time.Millisecond)
	renewed := testKey("renewed")
	if err := grantAs(t, db, "u1", "desk", renewed, []string{"r", "c"}, []string{"a"}, 0); err != nil {
		t.Fatal(err)
	}
	want(t, opWhoami, old, "", 401, "unauthorized")
	if status := <-ended; status != 401 {
		t.Fatal("옛 키의 조회가 계속 기다립니다:", status)
	}
	do(t, db, `UPDATE tongmun.deliveries SET acked_at = NULL`)
	// 새 키는 같은 이름이므로 옛 키가 받은 배달을 이어받아 확인하고 답한다. 빠진 주제는 보이지 않는다.
	expect(t, ids(t, renewed), "a1")
	want(t, opPublish, renewed, message("r1", "r", `{}`, replyTo("send", "a1")), 200, "")
	want(t, opPublish, renewed, message("r2", "r", `{}`, replyTo("send", "b1")), 403, "reply_not_allowed")
	want(t, opPublish, renewed, message("c1", "c", `{}`, ""), 200, "")
	want(t, opAck, renewed, `{"publisher":"send","id":"a1"}`, 200, "")
	want(t, opPublish, send, message("b2", "b", `{}`, ""), 200, "")
	expect(t, holders(t, db, "send", "b2"), "")
	// 뺐던 주제를 다시 넣으면 빼기 전에 쌓인 것부터 이어 받는다.
	if err := grantAs(t, db, "u1", "desk", old, []string{"r"}, []string{"a", "b"}, 0); err != nil {
		t.Fatal(err)
	}
	expect(t, ids(t, old), "b1")
	want(t, opWhoami, renewed, "", 401, "unauthorized")

	do(t, db, `INSERT INTO tongmun.approvals (instance, token_hash, cert_uri, expires_at, publish, subscribe, owner) VALUES
		('plain', 'h', NULL, 'infinity', '{}', '{}', NULL), ('cert', NULL, 'spiffe://t/c', 'infinity', '{}', '{}', 'u1')`)
	grant(t, db, "gone", []string{}, []string{})
	do(t, db, `UPDATE tongmun.approvals SET revoked_at = now(), expires_at = now() WHERE instance = 'gone'`)
	for _, c := range []struct {
		owner, name, key string
		err              error
	}{
		{"u2", "desk", "x", ErrNameTaken}, {"u1", "plain", "x", ErrNameTaken}, {"u1", "cert", "x", ErrNameTaken},
		{"u1", "gone", "x", ErrNameTaken}, {"u1", "desk", old, ErrKeyUsed},
	} {
		before := row(t, db, c.name)
		if err := grantAs(t, db, c.owner, c.name, c.key, []string{"z"}, []string{"z"}, 0); !errors.Is(err, c.err) {
			t.Errorf("%s가 %s: %v", c.owner, c.name, err)
		}
		expect(t, row(t, db, c.name), before)
	}
}

// 한 이름을 동시에 허락하면 줄을 선다. 주인이 같으면 마지막에 허락한 키 하나만 살고, 다르면 먼저 온 주인이 갖는다.
func TestGrantRace(t *testing.T) {
	db := store(t)
	do(t, db, `INSERT INTO tongmun.users (id, issuer, subject, email) VALUES ('u2', 'i', 's2', 'e')`)
	for round := range 5 {
		name := fmt.Sprint("desk", round)
		var wg sync.WaitGroup
		var won [2]atomic.Int64
		keys := make([]string, 12)
		for i := range keys {
			keys[i] = testKey(string(rune('a'+round)) + string(rune('a'+i)))
			wg.Go(func() {
				topic := fmt.Sprint(i)
				err := grantAs(t, db, []string{"u1", "u2"}[i%2], name, keys[i], []string{topic}, []string{topic}, 0)
				if err == nil {
					won[i%2].Add(1)
				} else if !errors.Is(err, ErrNameTaken) {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if a, b := won[0].Load(), won[1].Load(); a+b != 6 || a*b != 0 {
			t.Fatal("주인이 섞였습니다:", a, b)
		}
		live := 0
		for _, key := range keys {
			if _, status, _ := call(t, opWhoami, bearer(key), "", nil); status == 200 {
				live++
			}
		}
		if live != 1 || !one[bool](t, db, `SELECT a.publish = r.publish AND a.subscribe = r.subscribe FROM tongmun.approvals a JOIN tongmun.registrations r USING (instance) WHERE instance = $1`, name) {
			t.Fatal("살아 있는 키", live)
		}
	}
}

// 갱신이 커밋된 뒤에는 옛 키로 접수되는 것이 없다.
func TestRenewStopsOldKey(t *testing.T) {
	db := store(t)
	old := grant(t, db, "desk", []string{"a"}, []string{})
	grant(t, db, "read", []string{}, []string{"a"})
	var done atomic.Bool
	var late, sent atomic.Int64
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			for n := 0; ; n++ {
				after := done.Load()
				_, status, _ := call(t, opPublish, bearer(old), message(fmt.Sprint(i, "-", n), "a", `{}`, ""), nil)
				if status == 200 {
					sent.Add(1)
				}
				if after && status != 401 {
					late.Add(1)
				}
				if after {
					return
				}
			}
		})
	}
	eventually(t, "발행이 없습니다", func() bool { return sent.Load() > 20 })
	if err := grantAs(t, db, "u1", "desk", testKey("new"), []string{"a"}, []string{}, 0); err != nil {
		t.Error(err)
	}
	done.Store(true)
	wg.Wait()
	if late.Load() != 0 {
		t.Fatal("옛 키가 갱신 뒤에 받아들여졌습니다")
	}
}

// 갱신하는 사이에 관리자가 끊으면 끊긴 채로 남는다.
func TestRenewLosesToRevocation(t *testing.T) {
	db := store(t)
	grant(t, db, "desk", []string{}, []string{})
	admin, err := db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Rollback(context.Background())
	if _, err := admin.Exec(t.Context(), `UPDATE tongmun.approvals SET revoked_at = now()`); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	// GrantKey는 INSERT에서 먼저 기다린다. 판정과 쓰기 사이에 끊긴 경우를 보려고 renew를 바로 부른다.
	go func() {
		result <- pgx.BeginFunc(t.Context(), db, func(tx pgx.Tx) error {
			return renew(t.Context(), tx, "u1", "desk", digest([]byte(testKey("new"))), []string{}, []string{}, 0)
		})
	}()
	eventually(t, "갱신이 관리자의 변경을 기다리지 않았습니다", func() bool {
		return one[int](t, db, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%UPDATE tongmun.approvals SET token_hash%'`) == 1
	})
	if err := admin.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err == nil || errors.Is(err, ErrNameTaken) {
		t.Fatal("끊긴 키가 갱신됐습니다")
	}
	if !one[bool](t, db, `SELECT revoked_at IS NOT NULL AND token_hash = $1 FROM tongmun.approvals`, digest([]byte(testKey("desk")))) {
		t.Fatal("끊긴 승인이 바뀌었습니다")
	}
	if err := grantAs(t, db, "u1", "desk", testKey("new"), []string{}, []string{}, 0); !errors.Is(err, ErrNameTaken) {
		t.Fatal(err)
	}
}
