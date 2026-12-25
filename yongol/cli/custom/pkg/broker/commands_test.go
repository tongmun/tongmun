package broker

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestServiceCommands(t *testing.T) {
	db := store(t)
	user := "one@example.org"
	do(t, db, "UPDATE tongmun.users SET email=$1 WHERE id='u1'", user)
	old := ownerAllowed
	ownerAllowed = func(s string) bool { return s == user }
	defer func() { ownerAllowed = old }()
	key := grant(t, db, "desk", []string{}, []string{})
	s := secure(t)
	for _, pair := range s.env {
		k, v, _ := strings.Cut(pair, "=")
		if strings.HasPrefix(k, "TONGMUN_ROLEMAN_") {
			t.Setenv(k, v)
		}
	}
	const prefix = "/api/trman/commands"
	doc := `{"schema":"yongol-authz/v1","service":"trman","operations":[{"path":"/api/trman/commands","method":"GET","operation_id":"CommandSet"},{"path":"/api/trman/commands/status","method":"GET","operation_id":"ReadStatus"}]}`
	if err := os.WriteFile(filepath.Join(s.dir, "trman.json"), []byte(doc), 0600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int64
	var extra atomic.Bool
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Tongmun-Email") != user || r.Header.Get(traceHeader) != s.lastTrace.Load() {
			t.Error("위임 헤더 불일치")
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == prefix {
			json.NewEncoder(w).Encode(commandSet{"trman", []commandSpec{{"ReadStatus", prefix + "/status", []string{"service"}, map[string]string{"service": "string", "ready": "boolean"}}}})
			return
		}
		calls.Add(1)
		if r.URL.RequestURI() != prefix+"/status?service=frontman" {
			t.Error("예상하지 않은 작업")
		}
		out := map[string]any{"service": "frontman", "ready": true}
		if extra.Load() {
			out["other"] = true
		}
		json.NewEncoder(w).Encode(out)
	}))
	defer svc.Close()
	target, _ := url.Parse(svc.URL)
	b := browser{host: "site.test", roles: roleSettings(), db: db, apps: map[string]webService{"trman": {Name: "trman", Group: "MAN", Emails: []string{user}, target: target}}}
	h := b.wrap(http.NotFoundHandler())
	run := func(method, suffix, token string, code int) string {
		t.Helper()
		req := httptest.NewRequest(method, "https://site.test"+prefix+suffix, nil)
		req.Header.Set("X-Tongmun-Email", "forged")
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set(traceHeader, strings.Repeat("a", 32))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != code {
			t.Fatal(suffix, w.Code, code)
		}
		return w.Body.String()
	}
	if !strings.Contains(run("GET", "", key, 200), "ReadStatus") {
		t.Fatal("명령 누락")
	}
	run("GET", "/status?service=frontman", key, 200)
	run("GET", "/status?service=frontman&service=other", key, 400)
	run("GET", "/status?other=frontman", key, 400)
	run("GET", "/unknown", key, 403)
	run("GET", "", "", 401)
	run("POST", "", key, 403)
	s.roleDecision(t, "listOnly")
	if strings.Contains(run("GET", "", key, 200), "ReadStatus") {
		t.Fatal("회수 후 명령 노출")
	}
	run("GET", "/status?service=frontman", key, 403)
	s.roleDecision(t, "unavailable")
	run("GET", "", key, 503)
	if calls.Load() != 1 {
		t.Fatal("거부한 작업 실행")
	}
	s.roleDecision(t, "allow")
	extra.Store(true)
	run("GET", "/status?service=frontman", key, 502)
}
