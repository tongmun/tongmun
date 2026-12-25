package broker

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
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
	first := s.start(t, db)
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
	if a == nil || !a.HttpOnly || !a.Secure || a.Path != "/" || a.SameSite != http.SameSiteLaxMode || a.MaxAge != 30*24*3600 {
		t.Fatal("unsafe session")
	}
	request("POST", "/api/tongmun/session", token, s.https, a, 401)
	b := session(browserToken(t, "b", two, true), s.https, 204)
	// 실제 생성 서버를 교체하고 액세스 토큰의 15분 시한을 넘긴 세션을 확인한다.
	do(t, db, "UPDATE tongmun.web_sessions SET issued_at=issued_at-interval '16 minutes', expires_at=expires_at-interval '16 minutes'")
	if err := first.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := first.wait(); err != nil {
		t.Fatal(err)
	}
	s.start(t, db)
	get("/api/front/home", a, 200)
	session(token, s.https, 401)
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

func TestOwnerHTTPReserve(t *testing.T) {
	const owner = "one@example.org"
	t.Setenv("TONGMUN_OIDC_ALLOWED_EMAILS", owner)
	old := ownerAllowed
	ownerAllowed = func(email string) bool { return email == owner }
	defer func() { ownerAllowed = old }()
	db := store(t)
	do(t, db, "UPDATE tongmun.users SET issuer='https://accounts.google.com', email=$1 WHERE id='u1'", owner)
	do(t, db, "INSERT INTO tongmun.user_mfa(user_id,secret_enc,confirmed_at) VALUES ('u1','synthetic',now())")
	s := secure(t)
	for _, pair := range s.env {
		k, v, _ := strings.Cut(pair, "=")
		if strings.HasPrefix(k, "TONGMUN_ROLEMAN_") {
			t.Setenv(k, v)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	hit := make(chan struct{}, 4)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery == "hold" {
			hit <- struct{}{}
			select {
			case <-r.Context().Done():
			case <-ctx.Done():
			}
		}
	}))
	defer target.Close()
	defer cancel()
	apps, _ := json.Marshal([]webService{{Name: "front", Group: "MAN", Title: "Front", Origin: target.URL, Emails: []string{owner}}})
	b, err := browserConfig(string(apps), "https://gateway.test/v1/login")
	if err != nil {
		t.Fatal(err)
	}
	b.db = db
	b.roles = roleSettings()
	life, end := context.WithCancelCause(ctx)
	defer end(nil)
	do(t, db, `INSERT INTO tongmun.web_sessions(cookie_hash,jti_hash,role_id,user_id,email_hash,enabled_since,mfa_at,expires_at)
 SELECT $1,'synthetic','test',u.id,$2,u.web_enabled_since,m.confirmed_at,now()+interval '720 hours'
 FROM tongmun.users u JOIN tongmun.user_mfa m ON u.id=m.user_id WHERE u.id='u1'`, digest([]byte("session")), digest([]byte(owner)))
	b.sessions[digest([]byte("session"))] = &webSession{roleID: "test", id: "u1", email: owner, life: life, cancel: end}
	entered := make(chan struct{}, 32)
	h := b.wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { entered <- struct{}{}; <-ctx.Done() }))
	for range 32 {
		go h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, "GET", "https://gateway.test/v1/login", nil))
	}
	for range 32 {
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("ordinary not saturated")
		}
	}
	call := func(c context.Context, ip, key, path string) int {
		r := httptest.NewRequestWithContext(c, "GET", "https://gateway.test"+path, nil)
		r.RemoteAddr = ip + ":443"
		r.Header.Set("X-Tongmun-Email", owner)
		r.Header.Set("X-Forwarded-For", "192.0.2.2")
		if key != "" {
			r.AddCookie(&http.Cookie{Name: webCookie, Value: key})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	const home = "/api/front/home"
	if call(ctx, "192.0.2.1", "", home) != 503 || call(ctx, "192.0.2.1", "bad", home) != 401 {
		t.Fatal("unauthenticated")
	}
	s.roleDecision(t, "deny")
	if call(ctx, "192.0.2.1", "session", home) != 403 {
		t.Fatal("denied")
	}
	s.roleDecision(t, "allow")
	for _, ip := range []string{"192.0.2.1", "198.51.100.2"} {
		if call(ctx, ip, "session", home) != 200 {
			t.Fatal("owner after mobile change")
		}
	}
	pending, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan struct{}, 4)
	for range 4 {
		go func() { call(pending, "192.0.2.1", "session", home+"?hold"); done <- struct{}{} }()
	}
	for range 4 {
		select {
		case <-hit:
		case <-ctx.Done():
			t.Fatal("reserve unreachable")
		}
	}
	if call(ctx, "192.0.2.1", "session", home) != 503 {
		t.Fatal("unbounded reserve")
	}
	stop()
	for range 4 {
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatal("cancel not propagated")
		}
	}
	if call(ctx, "192.0.2.1", "session", home) != 200 {
		t.Fatal("reserve leaked")
	}
	end(context.DeadlineExceeded)
	if call(ctx, "192.0.2.1", "session", home) != 401 {
		t.Fatal("expired")
	}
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

// 서로 다른 통문 인스턴스가 같은 PostgreSQL에서 동시에 같은 토큰을 교환한다.
func TestWebSessionAcrossInstances(t *testing.T) {
	db := store(t)
	const email = "one@example.org"
	old := ownerAllowed
	ownerAllowed = func(e string) bool { return e == email }
	defer func() { ownerAllowed = old }()
	do(t, db, "UPDATE tongmun.users SET email=$1 WHERE id='u1'", email)
	do(t, db, "INSERT INTO tongmun.user_mfa(user_id,secret_enc,confirmed_at) VALUES ('u1','synthetic',now())")
	t.Setenv("TONGMUN_JWT_SECRET", strings.Repeat("0", 64))
	auth.Configure(auth.Config{SecretEnv: "TONGMUN_JWT_SECRET", Issuer: "tongmun", Audience: "tongmun", AccessTTL: 15 * time.Minute, SessionTTL: 720 * time.Hour})
	a := &browser{db: db, sessions: map[string]*webSession{}}
	b := &browser{db: db, sessions: map[string]*webSession{}}
	defer a.shutdown()
	defer b.shutdown()
	exchange := func(server *browser, token string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "https://gateway.test/api/tongmun/session", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		server.exchange(w, r)
		return w
	}
	token := browserToken(t, "u1", email, true)
	responses := make(chan *httptest.ResponseRecorder, 2)
	for _, server := range []*browser{a, b} {
		go func() { responses <- exchange(server, token) }()
	}
	w, other := <-responses, <-responses
	if w.Code != 204 {
		w, other = other, w
	}
	if w.Code != 204 || other.Code != 401 || len(w.Result().Cookies()) != 1 {
		t.Fatal("duplicate exchange")
	}
	r := httptest.NewRequest("GET", "https://gateway.test/", nil)
	r.AddCookie(w.Result().Cookies()[0])
	identityReq := r.Clone(t.Context())
	identityReq.Header.Set("Authorization", "Bearer "+token)
	_, _, jti, _ := webIdentity(identityReq)
	if !one[bool](t, db, `SELECT cookie_hash=$1 AND jti_hash=$2 AND expires_at-issued_at=interval '720 hours' FROM tongmun.web_sessions`, browserKey(r), digest([]byte(jti))) {
		t.Fatal("wrong stored identifiers or lifetime")
	}
	ua, err := a.identify(r)
	if err != nil || ua == nil {
		t.Fatal("missing session")
	}
	ub, err := b.identify(r)
	if err != nil || ub == nil || ub.roleID != ua.roleID {
		t.Fatal("unstable role identity")
	}
	do(t, db, "ALTER TABLE tongmun.web_sessions RENAME TO offline_sessions")
	if err := b.logout(t.Context(), browserKey(r)); err == nil {
		t.Fatal("logout acknowledged during DB outage")
	}
	do(t, db, "ALTER TABLE tongmun.offline_sessions RENAME TO web_sessions")
	if err := b.logout(t.Context(), browserKey(r)); err != nil {
		t.Fatal(err)
	}
	if u, err := a.identify(r); err != nil || u != nil || ua.life.Err() == nil {
		t.Fatal("logout not effective on peer")
	}
	if exchange(a, token).Code != 401 {
		t.Fatal("reused jti after logout")
	}
	for _, change := range []string{
		"UPDATE tongmun.users SET web_enabled_since=NULL",
		"UPDATE tongmun.user_mfa SET confirmed_at=NULL",
		"UPDATE tongmun.web_sessions SET revoked_at=now()",
		"UPDATE tongmun.web_sessions SET issued_at=now()-interval '720 hours',expires_at=now()",
	} {
		res := exchange(a, browserToken(t, "u1", email, true))
		if res.Code != 204 {
			t.Fatalf("exchange status %d", res.Code)
		}
		req := httptest.NewRequest("GET", "https://gateway.test/", nil)
		req.AddCookie(res.Result().Cookies()[0])
		if u, err := b.identify(req); err != nil || u == nil {
			t.Fatal("missing before revocation")
		}
		do(t, db, change)
		if u, err := b.identify(req); err != nil || u != nil {
			t.Fatal("revocation or expiry ignored")
		}
		do(t, db, "UPDATE tongmun.users SET web_enabled_since=now() WHERE web_enabled_since IS NULL")
		do(t, db, "UPDATE tongmun.user_mfa SET confirmed_at=now() WHERE confirmed_at IS NULL")
		if u, err := a.identify(req); err != nil || u != nil {
			t.Fatal("old session resurrected")
		}
	}
}
