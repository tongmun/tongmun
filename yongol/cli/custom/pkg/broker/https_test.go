package broker

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	tm "github.com/tangine/tangine/go/pkg/tangine"
	service "github.com/tangine/tangstd/go/pkg/errors"

	"tongmun/internal/db"
	"tongmun/internal/middleware"
)

func (w *waits) count() (total, keys int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.total, len(w.byKey)
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 150 {
		if ok() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal(what)
}

func TestWaitLimits(t *testing.T) {
	var w waits
	for i := range maxWaits {
		name := string(rune('a' + i/maxKeyWaits))
		if !w.enter(name) {
			t.Fatal("상한 전에 막았습니다:", i)
		}
		if i == maxKeyWaits-1 && w.enter(name) {
			t.Fatal("키 하나가 상한을 넘었습니다")
		}
	}
	if w.enter("new") {
		t.Fatal("전체 상한을 넘었습니다")
	}
	w.leave("a")
	if !w.enter("new") {
		t.Fatal("난 자리를 쓰지 못합니다")
	}
	w.leave("new")
	for i := 1; i < maxWaits; i++ {
		w.leave(string(rune('a' + i/maxKeyWaits)))
	}
	if total, keys := w.count(); total != 0 || keys != 0 {
		t.Fatal("자리나 이름이 남았습니다:", total, keys)
	}
}

// 기다리는 조회는 어떻게 끝나든 자리, 고루틴, DB 연결을 남기지 않는다.
func TestWaitingEndsClean(t *testing.T) {
	pool := store(t)
	send, read := grant(t, pool, "send", []string{"a"}, []string{}), grant(t, pool, "read", []string{}, []string{"a"})
	closing := make(chan struct{})
	var d *door
	reopen := func() {
		closing = make(chan struct{})
		d = &door{db: pool, closing: closing}
		opened.Store(d)
	}
	reopen()
	var wg sync.WaitGroup
	var last atomic.Int64
	// 진짜 HTTP 서버를 거쳐야 끊긴 연결이 요청의 맥락으로 전해지는지 본다.
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claim, _, _, _ := middleware.APIKey(r, "Authorization")
		gc, _ := gin.CreateTestContext(w)
		gc.Request = r
		c := flow{gc, tm.NewContext()}
		c.Set("current-claim", claim)
		c.Set("request", map[string]any{"wait": int64(30)})
		err := legacyDeliveries(c, tm.Backing{
			tm.InSpec{Name: "request", Value: tm.CtxRef{Path: []string{"request"}}},
			tm.OutSpec{Name: "body", Path: []string{"body"}},
		})
		if err != nil {
			var refused *service.ServiceError
			if errors.As(err, &refused) {
				w.WriteHeader(refused.Status)
			}
		}
	}))
	defer s.Close()
	fill := func(ctx context.Context) {
		for range maxKeyWaits {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r, _ := http.NewRequestWithContext(ctx, "GET", s.URL, nil)
				r.Header.Set("Authorization", "Bearer "+read)
				if res, err := http.DefaultClient.Do(r); err == nil {
					res.Body.Close()
					last.Store(int64(res.StatusCode))
				}
			}()
		}
		eventually(t, "기다리는 조회가 차지 않았습니다", func() bool { n, _ := d.waits.count(); return n == maxKeyWaits })
	}
	settled := func(why string) {
		t.Helper()
		wg.Wait()
		eventually(t, why+": 자리가 남았습니다", func() bool { n, keys := d.waits.count(); return n == 0 && keys == 0 })
		eventually(t, why+": DB 연결이 남았습니다", func() bool { return pool.Stat().AcquiredConns() == 0 })
		http.DefaultClient.CloseIdleConnections()
	}
	fill(t.Context())
	// 다 차도 기다리지 않는 조회와 다른 키는 막지 않는다.
	if _, status, code := call(t, opDeliveries, bearer(read), "", map[string]any{"wait": int64(1)}); status != 429 || code != "rate_limit_exceeded" {
		t.Fatal(status, code)
	}
	pull(t, read, nil)
	pull(t, send, map[string]any{"wait": int64(1)})
	do(t, pool, `UPDATE tongmun.approvals SET revoked_at = now() WHERE instance = 'read'`)
	settled("철회")
	if last.Load() != 401 {
		t.Fatal(last.Load())
	}
	do(t, pool, `UPDATE tongmun.approvals SET revoked_at = NULL WHERE instance = 'read'`)
	base := runtime.NumGoroutine()

	ctx, cancel := context.WithCancel(t.Context())
	fill(ctx)
	cancel()
	settled("연결 끊김")
	fill(t.Context())
	close(closing)
	settled("서버 종료")
	if last.Load() != 200 {
		t.Fatal(last.Load())
	}
	reopen()
	fill(t.Context())
	want(t, opPublish, send, message("1", "a", `{}`, ""), 200, "")
	settled("배달")
	eventually(t, "고루틴이 남았습니다", func() bool { return runtime.NumGoroutine() <= base+2 })

	// 쌓인 것이 있으면 자리가 없어도 준다.
	for range maxKeyWaits {
		d.waits.enter("read")
	}
	if got := pull(t, read, map[string]any{"wait": int64(1)}); len(got) != 1 {
		t.Fatal(got)
	}
}

// 동시에 청해도 기다리는 청은 상한을 넘지 않고, 끝난 청과 정한 청은 자리를 차지하지 않는다.
func TestPendingLoginCap(t *testing.T) {
	pool := store(t)
	const most, room = 1000, 5
	seed := `INSERT INTO tongmun.key_requests (request_hash, user_code, name, publish, subscribe, key_hash, status, expires_at)
		SELECT $1 || i, $1 || i, 'n', '{}', '{}', 'k', $2, now() + $3::interval FROM generate_series(1, $4::int) i`
	do(t, pool, seed, "live", "pending", "10 minutes", most-room)
	do(t, pool, seed, "gone", "pending", "-2 minutes", 50)
	do(t, pool, seed, "done", "approved", "-2 minutes", 50)
	start := func(id string) bool {
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Error(err)
			return false
		}
		defer tx.Rollback(t.Context())
		q := db.New(tx)
		if _, err := q.KeyRequestTurn(t.Context()); err != nil {
			t.Error(err)
		}
		if err := q.KeyRequestPurge(t.Context()); err != nil {
			t.Error(err)
		}
		_, err = q.KeyRequestCreate(t.Context(), db.KeyRequestCreateParams{RequestHash: id, UserCode: id, Name: "n", Publish: []string{}, Subscribe: []string{}, KeyHash: "k"})
		if err != nil && !strings.Contains(err.Error(), "no rows") {
			t.Error(err)
		}
		return err == nil && tx.Commit(t.Context()) == nil
	}
	var made atomic.Int64
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Go(func() {
			if start("new" + string(rune('a'+i))) {
				made.Add(1)
			}
		})
	}
	wg.Wait()
	if n := one[int](t, pool, `SELECT count(*) FROM tongmun.key_requests WHERE status = 'pending'`); made.Load() != room || n != most {
		t.Fatalf("새 청 %d, 기다리는 청 %d", made.Load(), n)
	}
	if n := one[int](t, pool, `SELECT count(*) FROM tongmun.key_requests WHERE status = 'approved'`); n != 50 {
		t.Fatal("정한 청의 기록이 줄었습니다")
	}
	do(t, pool, `UPDATE tongmun.key_requests SET expires_at = now() - interval '2 minutes' WHERE request_hash = 'live1'`)
	if !start("after") {
		t.Fatal("끝난 청의 자리가 나지 않았습니다")
	}
}

// 서버가 키를 확인한 뒤 본문을 읽는 사이에 승인이 바뀌면 작업이 다시 보고 거절한다.
func TestApprovalIsCheckedAgainAfterLookup(t *testing.T) {
	pool := store(t)
	bodies := map[string]string{"발행": message("1", "a", `{}`, ""), "확인": `{"publisher":"x","id":"1"}`}
	for why, change := range map[string]string{
		"철회": `revoked_at = now()`, "만료": `expires_at = now()`, "주제 변경": `publish = '{a,b}'`,
	} {
		do(t, pool, `TRUNCATE tongmun.approvals CASCADE`)
		claim, err := lookup(t.Context(), digest([]byte(grant(t, pool, "x", []string{"a"}, []string{"a"}))))
		if err != nil || claim["api-key-id"] != "x" {
			t.Fatal(claim, err)
		}
		do(t, pool, `UPDATE tongmun.approvals SET `+change)
		for name, op := range map[string]operation{"신원": opWhoami, "발행": opPublish, "조회": opDeliveries, "확인": opAck} {
			if _, status, code := admitted(t, op, claim, bodies[name], nil); status != 401 || code != "unauthorized" {
				t.Errorf("%s 뒤 %s: %d %q", why, name, status, code)
			}
		}
		if one[int](t, pool, `SELECT count(*) FROM tongmun.messages`) != 0 {
			t.Error(why, "뒤의 발행이 저장됐습니다")
		}
	}
	if _, status, _ := admitted(t, opWhoami, nil, "", nil); status != 401 {
		t.Error("확인한 키가 없는데 지나갔습니다:", status)
	}
}
