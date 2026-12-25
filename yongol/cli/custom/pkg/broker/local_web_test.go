package broker

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tangine/tangauth/go/pkg/auth"
)

func TestLocalSettings(t *testing.T) {
	for _, name := range []string{"TONGMUN_JWT_SECRET", "TONGMUN_MFA_KEY", "TONGMUN_OIDC_CLIENT_ID", "TONGMUN_OIDC_CLIENT_SECRET", "TONGMUN_LOCAL_ADMIN", "TONGMUN_LOCAL_PORT", "TONGMUN_REMOTE_ADMIN", "TONGMUN_OIDC_ALLOWED_EMAILS"} {
		t.Setenv(name, "")
	}
	b := &browser{apps: map[string]webService{"front": {Emails: []string{bootstrapActor}}}}
	if l, e := localSettings(b); l != nil || e != nil {
		t.Fatal("기본 리스너")
	}
	t.Setenv("TONGMUN_OIDC_ALLOWED_EMAILS", bootstrapActor)
	t.Setenv("TONGMUN_LOCAL_ADMIN", bootstrapActor)
	for _, p := range []string{"", "0", "80", "018080", "65536", "invalid"} {
		t.Setenv("TONGMUN_LOCAL_PORT", p)
		if _, e := localSettings(b); e == nil {
			t.Fatal(p)
		}
	}
	t.Setenv("TONGMUN_LOCAL_PORT", "19999")
	l, e := localSettings(b)
	if e != nil || l.host != "localhost:19999" {
		t.Fatal(e)
	}
	t.Setenv("TONGMUN_OIDC_CLIENT_ID", "sample")
	if _, e := localSettings(b); e == nil {
		t.Fatal("혼합 설정")
	}
	const email = "admin@example.com"
	t.Setenv("TONGMUN_REMOTE_ADMIN", email)
	if _, e := localSettings(b); e == nil {
		t.Fatal("동시 설정")
	}
	t.Setenv("TONGMUN_LOCAL_PORT", "")
	t.Setenv("TONGMUN_LOCAL_ADMIN", "")
	if _, e := localSettings(b); e == nil {
		t.Fatal("허용 계정 불일치")
	}
	t.Setenv("TONGMUN_OIDC_ALLOWED_EMAILS", email)
	if l, e := localSettings(b); e != nil || l != nil || serviceActor(email) != bootstrapActor || serviceActor("other@example.com") != "other@example.com" {
		t.Fatal("주체 매핑")
	}
	if q := (credential{owner: email}).role("agent", "view"); q.Grantor != bootstrapActor {
		t.Fatal("위임인")
	}
	t.Setenv("TONGMUN_OIDC_ALLOWED_EMAILS", email+",other@example.com")
	if _, e := localSettings(b); e == nil {
		t.Fatal("단독 관리자만 매핑")
	}
}

func TestLocalBrowserBoundary(t *testing.T) {
	l := localWeb{host: "localhost:18080"}
	for _, test := range []struct {
		method, path, host, origin, site string
		ok                               bool
	}{
		{"GET", "/", l.host, "", "none", true},
		{"GET", "/", l.host, "", "same-site", false},
		{"GET", "/", "example.org", "", "", false},
		{"GET", "/", "localhost:18081", "", "", false},
		{"GET", "/v1/login", l.host, "", "", false},
		{"GET", "/api/tongmun/login", l.host, "", "", false},
		{"GET", "/api/front/commands", l.host, "", "", false},
		{"GET", "/ws/erp", l.host, "", "", false},
		{"GET", "/ws/erp", l.host, "http://" + l.host, "same-origin", true},
		{"PUT", "/api/roleman/state", l.host, "", "", false},
		{"PUT", "/api/roleman/state", l.host, "https://" + l.host, "", false},
		{"PUT", "/api/roleman/state", l.host, "http://" + l.host, "same-origin", true},
	} {
		r := httptest.NewRequest(test.method, test.path, nil)
		r.Host = test.host
		r.RemoteAddr = "127.0.0.1:12345"
		if test.origin != "" {
			r.Header.Set("Origin", test.origin)
		}
		if test.site != "" {
			r.Header.Set("Sec-Fetch-Site", test.site)
		}
		ws := strings.HasPrefix(test.path, "/ws/")
		if l.accepts(r, ws) != test.ok {
			t.Error(test)
		}
		r.RemoteAddr = "192.0.2.20:12345"
		if l.accepts(r, ws) {
			t.Error("루프백 외부")
		}
	}
}

func TestLocalBrowserGateway(t *testing.T) {
	probe, err := net.Listen("tcp4", localBind)
	if err != nil {
		t.Skip("파드의 전용 포트가 사용 중입니다")
	}
	probe.Close()
	db := store(t)
	s := secure(t)
	const host = "localhost:19480"
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != host || r.Header.Get("X-Tongmun-Local-Origin") != "http://"+host || r.Header.Get("X-Tongmun-Email") != bootstrapActor || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("전달한 로컬 주체·출처")
		}
		fmt.Fprint(w, "FrontMan")
	}))
	defer mock.Close()
	apps, _ := json.Marshal([]webService{{Name: "front", Group: "MAN", Title: "Front", Origin: mock.URL, Emails: []string{bootstrapActor}}})
	s.env = append(s.env, "TONGMUN_LOCAL_ADMIN="+bootstrapActor, "TONGMUN_LOCAL_PORT=19480", "TONGMUN_OIDC_ALLOWED_EMAILS="+bootstrapActor, "TONGMUN_OIDC_REDIRECT_URL="+s.https+"/v1/login", "TONGMUN_SERVICES="+string(apps))
	p := spawn(t, db, s.url, s.env...)
	p.ready(s.httpsAt).ready(localBind)
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: s.with()}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	get := func(url, authority, origin string, status int) {
		t.Helper()
		req, _ := http.NewRequest("GET", url, nil)
		req.Host = authority
		req.Header.Set("X-Tongmun-Email", "other@example.org")
		req.Header.Set("X-Tongmun-Local-Origin", "http://example.org")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		if res.StatusCode != status || status == 200 && string(body) != "FrontMan" {
			t.Fatalf("%s status %d, want %d", url, res.StatusCode, status)
		}
	}
	get(s.https+"/", s.httpsAt, "", 303)
	get("http://"+localBind+"/", host, "https://example.org", 403)
	get("http://"+localBind+"/", host, "", 200)
	get("http://"+localBind+"/api/front/home", host, "", 200)
	s.roleDecision(t, "deny")
	get("http://"+localBind+"/", host, "", 403)
}

func TestRemoteBrowserAfterLocalInstall(t *testing.T) {
	const email = "user@example.org"
	db := store(t)
	do(t, db, "INSERT INTO tongmun.users(id,issuer,subject,email) VALUES ('a','i','a',$1)", email)
	do(t, db, "INSERT INTO tongmun.user_mfa(user_id,secret_enc,confirmed_at) VALUES ('a','fake',now())")
	s := secure(t)
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Tongmun-Email") != bootstrapActor || len(r.Header.Values("X-Tongmun-Local-Origin")) > 0 {
			t.Error("잘못된 관리자 주체 또는 로컬 전용 헤더")
		}
		fmt.Fprint(w, "FrontMan")
	}))
	defer mock.Close()
	apps, _ := json.Marshal([]webService{{Name: "front", Group: "MAN", Title: "Front", Origin: mock.URL, Emails: []string{bootstrapActor}}})
	s.env = append(s.env, "TONGMUN_REMOTE_ADMIN="+email, "TONGMUN_OIDC_ALLOWED_EMAILS="+email, "TONGMUN_OIDC_REDIRECT_URL="+s.https+"/v1/login", "TONGMUN_SERVICES="+string(apps))
	s.start(t, db)
	t.Setenv("TONGMUN_JWT_SECRET", strings.Repeat("0", 64))
	auth.Configure(auth.Config{SecretEnv: "TONGMUN_JWT_SECRET", Issuer: "tongmun", Audience: "tongmun", AccessTTL: 15 * time.Minute, SessionTTL: 720 * time.Hour})
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: s.with()}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	request := func(path, token string, c *http.Cookie, status int) *http.Cookie {
		t.Helper()
		method := "GET"
		if token != "" {
			method = "POST"
		}
		r, _ := http.NewRequest(method, s.https+path, nil)
		r.Header.Set("Origin", s.https)
		r.Header.Set("X-Tongmun-Local-Origin", "http://localhost:18080")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		if c != nil {
			r.AddCookie(c)
		}
		res, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != status {
			t.Fatalf("status %d, want %d", res.StatusCode, status)
		}
		for _, cookie := range res.Cookies() {
			if cookie.Name == webCookie {
				return cookie
			}
		}
		return nil
	}
	request("/", "", nil, 303)
	request("/api/tongmun/session", browserToken(t, "a", email, false), nil, 401)
	c := request("/api/tongmun/session", browserToken(t, "a", email, true), nil, 204)
	if c == nil {
		t.Fatal("세션 없음")
	}
	request("/", "", c, 200)
	s.roleDecision(t, "deny")
	request("/", "", c, 403)
}
