package broker

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"tongmun/internal/middleware"
	"tongmun/internal/tangdown/cli/services/policy"

	"github.com/gin-gonic/gin"
	tm "github.com/tangine/tangine/go/pkg/tangine"
	service "github.com/tangine/tangstd/go/pkg/errors"
)

func ask(t *testing.T, fn func(tm.Context, tm.Backing) error, key string, in map[string]any) (map[string]any, int, string) {
	t.Helper()
	claim, _, valid, err := middleware.APIKey(&http.Request{Header: http.Header{"Authorization": bearer(key)}}, "Authorization")
	if err != nil {
		return nil, 503, "service_unavailable"
	}
	if !valid {
		return nil, 401, "unauthorized"
	}
	gc, _ := gin.CreateTestContext(httptest.NewRecorder())
	gc.Request, _ = http.NewRequestWithContext(t.Context(), "POST", "/", nil)
	b := tm.Backing{tm.OutSpec{Name: "body", Path: []string{"body"}}}
	for k, v := range in {
		b = append(b, tm.InSpec{Name: k, Value: v})
	}
	c := flow{gc, tm.NewContext()}
	c.Set("current-claim", claim)
	if err := fn(c, b); err != nil {
		status, code := refusedAs(t, err)
		return nil, status, code
	}
	text, _ := c.Get("body")
	var out map[string]any
	if err := json.Unmarshal([]byte(text.(string)), &out); err != nil {
		t.Fatal(err)
	}
	return out, 200, ""
}

func start(t *testing.T, key, id string, data []byte) (map[string]any, int, string) {
	t.Helper()
	return ask(t, StartFile, key, map[string]any{"message-id": id, "size": int64(len(data)), "sha256": digest(data)})
}

func finish(t *testing.T, key string, ref any) (int, string) {
	t.Helper()
	_, status, code := ask(t, CompleteFile, key, map[string]any{"file": ref})
	return status, code
}

func download(t *testing.T, key, publisher, id string, ref any) (map[string]any, int, string) {
	t.Helper()
	return ask(t, DownloadFile, key, map[string]any{"publisher": publisher, "id": id, "file": ref})
}

func outcome(t *testing.T, what string, status int, code string, wantStatus int, wantCode string) {
	t.Helper()
	if status != wantStatus || code != wantCode {
		t.Fatalf("%s: %d %q, want %d %q", what, status, code, wantStatus, wantCode)
	}
}

// 사실이 하나라도 틀리거나 빠지면 허락하지 않는다.
func TestFilePolicy(t *testing.T) {
	good := func() map[string]facts {
		return map[string]facts{
			"connection": {"authenticated": true, "registered": true},
			"file":       {"publisher": true, "room": true, "sent": false, "own": true, "fresh": true, "status": "uploading", "matches": true},
			"delivery":   {"registered": true, "subscribed": true, "topic-allowed": true, "unacked": true, "reply": false},
			"ack":        {"delivered": true},
		}
	}
	for _, tt := range []struct {
		name   string
		holds  check
		status string
		bad    map[string]any
	}{
		{"올릴 주소", policy.CheckingOlrilJusoHeoyong, "uploading", map[string]any{"connection.authenticated": false, "file.publisher": false, "file.room": false, "file.sent": true, "file.fresh": false, "file.status": "ready"}},
		{"끝맺음", policy.CheckingOlrigiKkeutmaeteum, "uploading", map[string]any{"connection.authenticated": false, "file.own": false, "file.sent": true, "file.fresh": false, "file.status": "removing", "file.matches": false}},
		{"이미 끝남", policy.CheckingImiKkeutnanOlrigi, "ready", map[string]any{"connection.authenticated": false, "file.own": false, "file.status": "uploading"}},
		{"내려받기", policy.CheckingPailNaeryeobatgiHeoyong, "ready", map[string]any{"connection.authenticated": false, "connection.registered": false, "delivery.registered": false, "delivery.subscribed": false, "delivery.topic-allowed": false, "delivery.unacked": false, "delivery.reply": true, "ack.delivered": false, "file.fresh": false, "file.status": "removing"}},
	} {
		judge := func(path string, value any) bool {
			all := good()
			all["file"]["status"] = tt.status
			group, key, _ := strings.Cut(path, ".")
			if value != nil {
				all[group][key] = value
			} else if path != "" {
				delete(all[group], key)
			}
			c := tm.NewContext()
			for name, f := range all {
				c.Set(name, f)
			}
			return holds(c, tt.holds)
		}
		if !judge("", nil) {
			t.Error(tt.name, "정상인데 막습니다")
		}
		for path, value := range tt.bad {
			if judge(path, value) || judge(path, nil) {
				t.Error(tt.name, path)
			}
		}
	}
}
func refusedAs(t *testing.T, err error) (int, string) {
	t.Helper()
	var refused *service.ServiceError
	if !errors.As(err, &refused) || refused.Cause != nil {
		t.Fatal("가리지 않은 오류입니다")
	}
	return refused.Status, refused.Code
}

func TestFileLimitsAndBinding(t *testing.T) {
	db, d := shelf(t)
	publisher := grant(t, db, "writer", []string{"a"}, []string{})
	reader := grant(t, db, "reader", []string{}, []string{"a"})
	test := func(key, id string, n int64, status int) {
		t.Helper()
		_, got, code := ask(t, StartFile, key, map[string]any{"message-id": id, "size": n, "sha256": digest(nil)})
		if got != status {
			t.Fatalf("%s %d: %d %s", id, n, got, code)
		}
	}
	test(testKey("invalid"), "a", 1, 401)
	test(reader, "a", 1, 403)
	test(publisher, "a", 40<<20+1, 413)
	test(publisher, "a", 40<<20, 200)
	test(publisher, "a", 1, 400)
	do(t, db, `UPDATE tongmun.approvals SET file_limit=1073741824 WHERE instance='writer'`)
	test(publisher, "b", 1<<30+1, 413)
	test(publisher, "b", 1<<30, 429)
	do(t, db, `UPDATE tongmun.files SET status='removed' WHERE message_id='a'`)
	test(publisher, "b", 1<<30, 200)
	do(t, db, `UPDATE tongmun.approvals SET file_limit=41943040 WHERE instance='writer'`)
	test(publisher, "b", 1<<30, 413)
	do(t, db, `UPDATE tongmun.files SET status='removed' WHERE message_id='b'`)
	want(t, opPublish, publisher, message("a", "a", `{"file":"report.txt","file_id":100}`, ""), 200, "")
	d.uploads.free = func(string) (int64, error) { return 64 << 20, nil }
	test(publisher, "c", 100, 503)
	d.uploads.free = freeSpace
	ref := place(t, publisher, "c", []byte("data"))
	if _, s, _ := start(t, publisher, "c", []byte("different")); s != 409 {
		t.Fatal(s)
	}
	payload := fmt.Sprintf(`{"file":%q}`, ref)
	want(t, opPublish, publisher, message("wrong", "a", payload, ""), 409, "file_not_ready")
	other := grant(t, db, "other", []string{"a"}, []string{})
	want(t, opPublish, other, message("c", "a", payload, ""), 409, "file_not_ready")
	original := message("c", "a", payload, "")
	want(t, opPublish, publisher, original, 200, "")
	do(t, db, `UPDATE tongmun.files SET started_at=now()-interval '2 hours'`)
	want(t, opPublish, publisher, original, 200, "")
}

func TestFileRefusedBeforeBody(t *testing.T) {
	db, d := shelf(t)
	pub := grant(t, db, "writer", []string{"a"}, []string{})
	other := grant(t, db, "other", []string{"a"}, []string{})
	startOut, _, _ := start(t, pub, "m", []byte("abc"))
	ref := startOut["file"]
	check := func(key string, length int64, status int) {
		t.Helper()
		gc, _ := gin.CreateTestContext(httptest.NewRecorder())
		gc.Request = httptest.NewRequest("PUT", "/v1/files/content", io.NopCloser(untouched{t}))
		gc.Request.Header.Set("Content-Type", "application/octet-stream")
		gc.Request.ContentLength = length
		gc.Request.Header["Authorization"] = bearer(key)
		claim, _, _, _ := middleware.APIKey(gc.Request, "Authorization")
		c := flow{gc, tm.NewContext()}
		c.Set("current-claim", claim)
		err := WriteFile(c, tm.Backing{tm.InSpec{Name: "file", Value: ref}, tm.InSpec{Name: "offset", Value: int64(0)}})
		got, _ := refusedAs(t, err)
		if got != status {
			t.Fatalf("%v, want %v", got, status)
		}
	}
	check(testKey("invalid"), 3, 401)
	check(other, 3, 404)
	check(pub, -1, 400)
	check(pub, 4, 409)
	d.uploads.slots = 0
	check(pub, 3, 429)
	d.uploads.slots = 1
	d.uploads.free = func(string) (int64, error) { return 0, nil }
	check(pub, 3, 503)
	do(t, db, `UPDATE tongmun.approvals SET file_limit=2 WHERE instance='writer'`)
	check(pub, 3, 413)
	do(t, db, `UPDATE tongmun.approvals SET revoked_at=now() WHERE instance='writer'`)
	check(pub, 3, 401)
}
