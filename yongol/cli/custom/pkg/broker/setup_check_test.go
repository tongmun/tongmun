package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tangine/tangauth/go/pkg/auth"
	tm "github.com/tangine/tangine/go/pkg/tangine"
)

type installContext struct {
	context.Context
	*tm.MapContext
}

func observeLogin(t *testing.T, pending, access string) {
	t.Helper()
	gc, _ := gin.CreateTestContext(httptest.NewRecorder())
	gc.Request = installRequest(pending)
	c := installContext{gc, tm.NewContext()}
	if err := ObserveGoogle(c, tm.Backing{tm.InSpec{Name: "token", Value: "google"}}); err != nil {
		t.Fatal(err)
	}
	if err := ObserveMFA(c, tm.Backing{tm.InSpec{Name: "token", Value: access}}); err != nil {
		t.Fatal(err)
	}
}

func installRequest(token string) *http.Request {
	r := httptest.NewRequest("POST", "/api/tongmun/session", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	return r
}

func TestSetupCheckFresh(t *testing.T) {
	const email = "user@example.org"
	id := strings.Repeat("a", 64)
	t.Setenv("TONGMUN_OIDC_ALLOWED_EMAILS", email)
	t.Setenv("TONGMUN_REMOTE_ADMIN", email)
	now := time.Now().Truncate(time.Second)
	for _, tc := range []struct {
		name, generation, pending, access, actor string
		issued                                   time.Time
		ok                                       bool
	}{
		{"fresh", id, "google", "access", email, now, true},
		{"old login", id, "google", "access", email, now.Add(-time.Second), false},
		{"wrong actor", id, "google", "access", "other@example.org", now, false},
		{"old MFA challenge", id, "previous", "access", email, now, false},
		{"different access", id, "google", "other", email, now, false},
		{"previous installation", strings.Repeat("b", 64), "google", "access", email, now, false},
		{"disabled", "", "google", "access", email, now, false},
		{"invalid", "invalid", "google", "access", email, now, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			latestLogin.Store(nil)
			defer latestLogin.Store(nil)
			t.Setenv("TONGMUN_INSTALL_ID", tc.generation)
			observeLogin(t, tc.pending, tc.access)
			t.Setenv("TONGMUN_INSTALL_ID", id)
			b := browser{started: now}
			b.beginSetup(installRequest("access"), tc.actor, "new", tc.issued.Add(15*time.Minute))
			if (b.setup != nil) != tc.ok || b.inspectSetup(httptest.NewRecorder(), "old") != nil {
				t.Fatal("잘못된 설치 로그인 판정")
			}
		})
	}
}

func TestSetupCheckGateway(t *testing.T) {
	const email = "user@example.org"
	db := store(t)
	do(t, db, "INSERT INTO tongmun.users(id,issuer,subject,email) VALUES ('g','https://accounts.google.com','g',$1)", email)
	do(t, db, "INSERT INTO tongmun.user_mfa(user_id,secret_enc,confirmed_at) VALUES ('g','fake',now())")
	s := secure(t)
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Tongmun-Email") != email {
			t.Error("부적절한 위임")
		}
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<html>FrontMan</html>")
		case "/api/front/home":
			w.Header().Set("Content-Type", "application/json")
			if r.URL.RawQuery != "" {
				fmt.Fprint(w, "{}")
				return
			}
			fmt.Fprintf(w, "{\"email\":%q,\"services\":[]}", email)
		}
	}))
	defer mock.Close()
	apps, _ := json.Marshal([]webService{{Name: "front", Group: "MAN", Title: "Front", Origin: mock.URL, Emails: []string{email}}})
	for _, v := range s.env {
		k, value, _ := strings.Cut(v, "=")
		if strings.HasPrefix(k, "TONGMUN_ROLEMAN_") {
			t.Setenv(k, value)
		}
	}
	id := strings.Repeat("a", 64)
	t.Setenv("TONGMUN_INSTALL_ID", id)
	t.Setenv("TONGMUN_OIDC_ALLOWED_EMAILS", email)
	t.Setenv("TONGMUN_REMOTE_ADMIN", "")
	allowOnly(email)
	defer allowOnly("e")
	defer latestLogin.Store(nil)
	b, err := browserConfig(string(apps), s.https+"/v1/login")
	if err != nil {
		t.Fatal(err)
	}
	b.db, b.roles = db, roleSettings()
	defer b.shutdown()
	server := httptest.NewUnstartedServer(b.wrap(http.NotFoundHandler()))
	b.host = server.Listener.Addr().String()
	server.StartTLS()
	defer server.Close()
	var log output
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&log, nil)))
	defer slog.SetDefault(old)
	t.Setenv("TONGMUN_JWT_SECRET", strings.Repeat("0", 64))
	auth.Configure(auth.Config{SecretEnv: "TONGMUN_JWT_SECRET", Issuer: "tongmun", Audience: "tongmun", AccessTTL: 15 * time.Minute, SessionTTL: 720 * time.Hour})
	cl := server.Client()
	cl.Timeout = 5 * time.Second
	var cookie *http.Cookie
	send := func(path, token string, status int) {
		t.Helper()
		method := "GET"
		if token != "" {
			method = "POST"
		}
		req, _ := http.NewRequestWithContext(t.Context(), method, server.URL+path, nil)
		req.Header.Set("Origin", server.URL)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		res, err := cl.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		io.Copy(io.Discard, res.Body)
		if res.StatusCode != status {
			t.Fatalf("status %d want %d", res.StatusCode, status)
		}
		for _, v := range res.Cookies() {
			if v.Name == webCookie {
				cookie = v
			}
		}
	}
	send("/api/tongmun/session", browserToken(t, "g", email, false), 401)
	send("/api/tongmun/session", browserToken(t, "g", email, true), 204)
	send("/", "", 200)
	send("/api/front/home", "", 200)
	if strings.Contains(log.String(), id) {
		t.Fatal("Google 완료를 관측하지 않고 성공 처리")
	}
	previous := cookie
	cookie = nil
	token := browserToken(t, "g", email, true)
	observeLogin(t, "google", token)
	send("/api/tongmun/session", token, 204)
	if cookie == nil {
		t.Fatal("세션 없음")
	}
	send("/", "", 200)
	send("/api/front/home?bad=1", "", 200)
	fresh := cookie
	cookie = previous
	send("/api/front/home", "", 200)
	cookie = fresh
	if strings.Contains(log.String(), id) {
		t.Fatal("홈 확인 없이 성공 처리")
	}
	send("/api/front/home", "", 200)
	send("/api/front/home", "", 200)
	logged := log.String()
	if strings.Count(logged, `"installation":"`+id+`"`) != 1 || !strings.Contains(logged, `"msg":"tongmun.install.ready"`) || strings.Contains(logged, token) || strings.Contains(logged, cookie.Value) || strings.Contains(logged, email) {
		t.Fatal("검증 결과 중복·누락 또는 민감정보 기록")
	}
}
