package broker

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tangine/tangauth/go/pkg/auth"
	tm "github.com/tangine/tangine/go/pkg/tangine"
)

func browserToken(t *testing.T, id, email string, mfa bool) string {
	t.Helper()
	claims := map[string]any{"id": id, "email": email}
	if mfa {
		claims["amr"] = []string{"mfa"}
	}
	tc := tm.NewContext()
	if err := auth.IssueToken(tc, tm.Backing{tm.InSpec{Name: "claims", Value: claims}, tm.OutSpec{Name: "access-token", Path: []string{"access"}}}); err != nil {
		t.Fatal(err)
	}
	v, _ := tc.Get("access")
	return v.(string)
}

func TestBrowserGateway(t *testing.T) {
	db := store(t)
	const one = "one@example.org"
	const two = "two@example.org"
	do(t, db, "INSERT INTO tongmun.users(id,issuer,subject,email) VALUES ('a','i','a',$1),('b','i','b',$2)", one, two)
	do(t, db, "INSERT INTO tongmun.user_mfa(user_id,secret_enc,confirmed_at) VALUES ('a','fake',now()),('b','fake',now())")
	certified(t, db, "office", officeURI, []string{"ask", "other"}, []string{})
	s := secure(t)
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.Header.Values(traceHeader)) != 1 || r.Header.Get(traceHeader) != s.lastTrace.Load() {
			t.Error("missing or unrelated trace")
		}
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.Header.Get("X-Tongmun-Email") != one || r.Host != s.httpsAt {
			t.Errorf("unsafe forwarded credentials")
			w.WriteHeader(500)
			return
		}
		if r.URL.Path == "/api/pushman/policy" && (r.Method != "PUT" || r.Header.Get("Origin") != s.https) {
			t.Error("PushMan 정책 변경의 메서드 또는 출처가 달라졌다")
		}
		if r.URL.Path == "/ws/erp" {
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer c.CloseNow()
			c.Write(r.Context(), websocket.MessageText, []byte("erp"))
			c.Read(r.Context())
			return
		}
		listing, _ := base64.RawURLEncoding.DecodeString(r.Header.Get("X-Tongmun-Services"))
		w.Write([]byte(r.URL.RequestURI() + string(listing)))
	}))
	defer mock.Close()
	apps, _ := json.Marshal([]webService{
		{Name: "front", Group: "MAN", Title: "Front", Origin: mock.URL, Emails: []string{one, two}},
		{Name: "trman", Group: "MAN", Title: "TRMan", Origin: mock.URL, Emails: []string{one}},
		{Name: "msgman", Group: "MAN", Title: "MsgMan", Origin: mock.URL, Emails: []string{one}},
		{Name: "pushman", Group: "MAN", Title: "PushMan", Origin: mock.URL, Emails: []string{one}},
		{Name: "office", Group: "MAN", Title: "Office", Origin: mock.URL, Emails: []string{one}, Subscribe: []string{"ask"}},
		{Name: "erp", Group: "APP", Title: "ERP", Origin: mock.URL, Emails: []string{one}, WS: true},
		{Name: "release", Group: "ADM", Title: "Release", Origin: mock.URL, Emails: []string{two}},
	})
	s.env = append(s.env, "TONGMUN_OIDC_REDIRECT_URL="+s.https+"/v1/login", "TONGMUN_OIDC_ALLOWED_EMAILS="+one+","+two, "TONGMUN_SERVICES="+string(apps))
	s.start(t, db)
	t.Setenv("TONGMUN_JWT_SECRET", strings.Repeat("0", 64))
	auth.Configure(auth.Config{SecretEnv: "TONGMUN_JWT_SECRET", Issuer: "tongmun", Audience: "tongmun", AccessTTL: 15 * time.Minute, SessionTTL: 720 * time.Hour})
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: s.with()}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	request := func(method, path, token, origin string, cookie *http.Cookie, status int) (string, *http.Cookie) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, method, s.https+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if method == "GET" && origin == "" {
			req.Header.Set("Sec-Fetch-Site", "cross-site")
			req.Header.Set("Sec-Fetch-Mode", "navigate")
			req.Header.Set("Sec-Fetch-Dest", "document")
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Tongmun-Email", "forged")
		req.Header.Set(traceHeader, strings.Repeat("a", 32))
		req.Header.Set("X-Tongmun-Services", "forged")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != status {
			t.Fatalf("%s status %d want %d err %v", path, resp.StatusCode, status, err)
		}
		for _, c := range resp.Cookies() {
			if c.Name == webCookie {
				return string(body), c
			}
		}
		return string(body), nil
	}
	get := func(path string, c *http.Cookie, status int) string {
		t.Helper()
		body, _ := request("GET", path, "", s.https, c, status)
		return body
	}
	session := func(token, origin string, status int) *http.Cookie {
		t.Helper()
		_, c := request("POST", "/api/tongmun/session", token, origin, nil, status)
		return c
	}
	get("/", nil, 303)
	get("/api/erp/orders", nil, 401)
	if !strings.Contains(get(webLogin, nil, 200), "web-login") {
		t.Fatal("browser login missing")
	}
	// 확인 코드와 구글 콜백은 브라우저가 읽는다. 서버는 주소 조합만 판정하고 같은 화면을 보낸다.
	page := get("/v1/login", nil, 200)
	for _, query := range []string{
		"user_code=BCDF-GHJK",
		"code=synthetic-code&state=synthetic-state",
		"code=synthetic-code&state=synthetic-state&scope=openid%20email&authuser=0&prompt=consent&hd=example.org&iss=https%3A%2F%2Faccounts.google.com",
		"state=synthetic-state&error=access_denied",
		"state=synthetic-state&error=access_denied&error_description=declined&error_uri=https%3A%2F%2Fexample.org",
	} {
		if get("/v1/login?"+query, nil, 200) != page {
			t.Fatal("로그인 주소에 따라 고정 화면이 달라졌습니다")
		}
	}
	session("bad", s.https, 401)
	session(browserToken(t, "a", one, false), s.https, 401)
	token := browserToken(t, "a", one, true)
	session(token, "https://other.test", 403)
	a := session(token, s.https, 204)
	if a == nil || !a.HttpOnly || !a.Secure || a.Path != "/" || a.SameSite != http.SameSiteLaxMode || a.MaxAge <= 0 || a.MaxAge > 900 {
		t.Fatal("unsafe session")
	}
	request("POST", "/api/tongmun/session", token, s.https, a, 401)
	b := session(browserToken(t, "b", two, true), s.https, 204)
	get("/api/front/unknown", a, 403)
	request("POST", "/api/front/home", "", s.https, a, 403)
	for _, tc := range []struct {
		decision string
		status   int
	}{{"deny", 403}, {"insufficient", 403}, {"unknown", 503}, {"wrong", 503}, {"unavailable", 503}, {"allow", 200}} {
		s.roleDecision(t, tc.decision)
		request("POST", "/api/trman/change", "", s.https, a, tc.status)
	}
	for _, path := range []string{"/", "/front", "/front/", "/api/front/home"} {
		body := get(path, a, 200)
		if !strings.Contains(body, `"subscribe":["ask"]`) || !strings.Contains(body, "office") || !strings.Contains(body, "pushman") || !strings.Contains(body, "erp") || strings.Contains(body, "release") {
			t.Fatal(body)
		}
	}
	for _, path := range []string{"/office/", "/api/erp/orders?q=1", "/pushman/", "/api/pushman/repos"} {
		if body := get(path, a, 200); body != path {
			t.Fatal(body)
		}
	}
	if body := get("/msgman/", a, 200); body != "/msgman/" {
		t.Fatal(body)
	}
	get("/msgman/", b, 403)
	get("/pushman/", b, 403)
	get("/api/pushman/repos", b, 403)
	get("/ws/pushman", a, 403)
	// 외부 계정 승인 후 돌아오는 문서 탐색을 중계한다. 코드 검증은 PushMan의 몫이다.
	const callbackPath = "/pushman/?code=synthetic-code&state=synthetic-state"
	if body, _ := request("GET", callbackPath, "", "", a, 200); body != callbackPath {
		t.Fatal(body)
	}
	const policyPath = "/api/pushman/policy"
	request("PUT", policyPath, "", s.https, b, 403)
	request("PUT", policyPath, "", "", a, 403)
	request("PUT", policyPath, "", "https://other.test", a, 403)
	request("PUT", policyPath, "", s.https, nil, 401)
	if body, _ := request("PUT", policyPath, "", s.https, a, 200); body != policyPath {
		t.Fatal(body)
	}
	get("/ws/msgman", a, 403)
	get("/release/", a, 403)
	get("/api/tongmun/whoami", a, 401)
	get("/v1/whoami", a, 401)
	get("/erp/", b, 403)
	get("/api/erp/orders", b, 403)
	get("/unknown/", a, 404)
	get("/office/%2e%2e/erp", a, 400)
	get("/ws/office", a, 403)
	get("/ws/erp", b, 403)
	get("/ws/erp/", a, 404)
	dial := func(path string, c *http.Cookie) *websocket.Conn {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		conn, _, err := websocket.Dial(ctx, "wss://"+s.httpsAt+path, &websocket.DialOptions{HTTPClient: client, HTTPHeader: http.Header{"Origin": {s.https}, "Cookie": {c.Name + "=" + c.Value}}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.CloseNow() })
		return conn
	}
	read := func(c *websocket.Conn, want string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		_, body, err := c.Read(ctx)
		if want == "" {
			if websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
				t.Fatal(err, string(body))
			}
			return
		}
		if err != nil || string(body) != want {
			t.Fatal(string(body), err)
		}
	}
	_, res, err := websocket.Dial(t.Context(), "wss://"+s.httpsAt+"/ws/tongmun", &websocket.DialOptions{HTTPClient: client, HTTPHeader: http.Header{"Origin": {s.https}, "Cookie": {a.Name + "=" + a.Value}}})
	if err == nil || res == nil || res.StatusCode != 503 {
		t.Fatal("구독을 잘못 수락했습니다", err)
	}
	do(t, db, "ALTER TABLE tongmun.user_mfa RENAME TO unavailable")
	get("/api/front/home", a, 503)
	session(browserToken(t, "b", two, true), s.https, 503)

	do(t, db, "ALTER TABLE tongmun.unavailable RENAME TO user_mfa")
	get("/api/front/home", a, 200)
	revoked := dial("/ws/erp", a)
	read(revoked, "erp")
	s.roleDecision(t, "deny")
	wait, stop := context.WithTimeout(t.Context(), 4*time.Second)
	defer stop()
	if _, _, err := revoked.Read(wait); err == nil || wait.Err() != nil {
		t.Fatal("인가 회수 후 연결 유지")
	}
	s.roleDecision(t, "allow")
	erp := dial("/ws/erp", a)
	read(erp, "erp")
	request("POST", "/api/tongmun/logout", "", "https://other.test", a, 403)
	get("/erp/", a, 200)
	request("POST", "/api/tongmun/logout", "", s.https, a, 303)
	get("/api/erp/orders", a, 401)

	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	if _, _, err := erp.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatal("ERP still connected", err)
	}
	do(t, db, "UPDATE tongmun.user_mfa SET confirmed_at=NULL WHERE user_id='b'")

	get("/api/front/home", b, 401)
}

func TestBrowserUnavailableDB(t *testing.T) {
	old := ownerAllowed
	ownerAllowed = func(string) bool { return true }
	defer func() { ownerAllowed = old }()
	b := &browser{db: store(t), sessions: map[string]*webSession{}}
	r := httptest.NewRequest("GET", "https://gateway.test/", nil)
	r.AddCookie(&http.Cookie{Name: webCookie, Value: "a"})
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	user := &webSession{roleID: "test", id: "id", email: "one@example.org", life: ctx, cancel: cancel}
	key := browserKey(r)
	b.sessions[key] = user
	do(t, b.db, "ALTER TABLE tongmun.user_mfa RENAME TO unavailable")
	if got, err := b.identify(r); err == nil || got != nil || b.sessions[key] != user || ctx.Err() != nil {
		t.Fatal("DB outage permitted access or destroyed session")
	}
	do(t, b.db, "ALTER TABLE tongmun.unavailable RENAME TO user_mfa")
	if got, err := b.identify(r); err != nil || got != nil || ctx.Err() == nil {
		t.Fatal("revoked user session retained")
	}
}

func TestBrowserRegistry(t *testing.T) {
	const site = "https://gateway.test/v1/login"
	const good = `[{"name":"front","title":"첫 화면","group":"MAN","origin":"http://front.apps.svc.cluster.local:8080","emails":["one@example.org"]}]`
	if b, err := browserConfig("", site); b != nil || err != nil {
		t.Fatal("unexpected browser routes")
	}
	if _, err := browserConfig(good, site); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{
		{"front.apps.svc.cluster.local", "example.com"},
		{"front.apps.svc.cluster.local", "169.254.169.254"},
		{"front.apps.svc.cluster.local", "name:password@front.apps.svc"},
		{":8080", ":8080/private"},
		{"MAN", "APP"},
		{`"group"`, `"ws":true,"group"`},
		{`"group"`, `"Group":"MAN","group"`},
		{`"group"`, `"group":"MAN","group"`},
		{"첫 화면", `hello\tworld`},
		{"one@example.org", "*"},
	} {
		if _, err := browserConfig(strings.Replace(good, pair[0], pair[1], 1), site); err == nil {
			t.Error(pair)
		}
	}
}
