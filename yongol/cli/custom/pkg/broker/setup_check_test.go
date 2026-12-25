package broker

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tangine/tangauth/go/pkg/auth"
)

func TestSetupCheckFresh(t *testing.T) {
	const email = "user@example.org"
	t.Setenv("TONGMUN_OIDC_ALLOWED_EMAILS", email)
	now := time.Now().Truncate(time.Second)
	for _, tc := range []struct {
		email         string
		start, issued time.Time
		ok            bool
	}{
		{email, now, now, true},
		{email, now, now.Add(-time.Second), false},
		{email, now.Add(-11 * time.Minute), now, false},
		{"other@example.org", now, now, false},
	} {
		b := browser{host: "test.example.org"}
		r := httptest.NewRequest("POST", "/api/tongmun/session", nil)
		r.Header.Set("Tongctl-Setup", fmt.Sprintf("%016x%048x", tc.start.Unix(), 1))
		b.beginSetup(r, tc.email, "new", tc.issued.Add(15*time.Minute))
		if (b.setup != nil) != tc.ok || b.inspectSetup(httptest.NewRecorder(), "old") != nil {
			t.Fatal("세션 및 발급 시각 검사 오류")
		}
	}
}

func TestSetupCheckGateway(t *testing.T) {
	const email = "user@example.org"
	db := store(t)
	do(t, db, "INSERT INTO tongmun.users(id,issuer,subject,email) VALUES ('g','https://accounts.google.com','g',$1)", email)
	do(t, db, "INSERT INTO tongmun.user_mfa(user_id,secret_enc,confirmed_at) VALUES ('g','fake',now())")
	s := secure(t)
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Tongctl-Setup") != "" || r.Header.Get("X-Tongmun-Email") != email {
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
	s.env = append(s.env, "TONGMUN_OIDC_ALLOWED_EMAILS="+email, "TONGMUN_OIDC_REDIRECT_URL="+s.https+"/v1/login", "TONGMUN_SERVICES="+string(apps))
	p := s.start(t, db)
	t.Setenv("TONGMUN_JWT_SECRET", strings.Repeat("0", 64))
	auth.Configure(auth.Config{SecretEnv: "TONGMUN_JWT_SECRET", Issuer: "tongmun", Audience: "tongmun", AccessTTL: 15 * time.Minute, SessionTTL: 720 * time.Hour})
	cl := &http.Client{Transport: &http.Transport{TLSClientConfig: s.with()}, Timeout: 5 * time.Second}
	defer cl.CloseIdleConnections()
	nonce := fmt.Sprintf("%016x%048x", time.Now().Unix(), 1)
	proof := digest([]byte("tongctl.setup.v1\n" + nonce + "\n" + s.httpsAt + "\n" + email))
	var cookie *http.Cookie
	send := func(path, token string, status int) {
		t.Helper()
		method := "GET"
		if token != "" {
			method = "POST"
		}
		req, _ := http.NewRequestWithContext(t.Context(), method, s.https+path, nil)
		req.Header.Set("Origin", s.https)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Tongctl-Setup", nonce)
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
	if cookie == nil {
		t.Fatal("세션 없음")
	}
	send("/", "", 200)
	send("/api/front/home?bad=1", "", 200)
	if strings.Contains(p.log.String(), proof) {
		t.Fatal("홈 확인 없이 성공 처리")
	}
	send("/api/front/home", "", 200)
	send("/api/front/home", "", 200)
	for i := 0; i < 100 && !strings.Contains(p.log.String(), proof); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	logged := p.log.String()
	if strings.Count(logged, proof) != 1 || !strings.Contains(logged, "\"msg\":\"tongmun.setup.ready\"") || strings.Contains(logged, nonce) || strings.Contains(logged, cookie.Value) || strings.Contains(logged, email) {
		t.Fatal("검증 결과 중복·누락 또는 민감정보 기록")
	}
}
