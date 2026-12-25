package broker

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// /v1은 설치된 tongctl과 로그인 콜백이 사용한다. 브라우저 쿠키는 API 키가 아니다.
func (b *browser) wrap(next http.Handler) http.Handler {
	return b.routes(next, nil)
}

// 로컬 주체는 전용 루프백 리스너만 전달한다. 요청 헤더나 URL에서 선택하지 않는다.
func (b *browser) routes(next http.Handler, local *localWeb) http.Handler {
	ordinary := make(chan struct{}, 32)
	reserved := make(chan struct{}, 4)
	// 단일 Google 허용 계정만 소유자로 식별할 수 있다. 복수 계정은 자동 승격하지 않는다.
	owner := strings.TrimSpace(os.Getenv("TONGMUN_OIDC_ALLOWED_EMAILS"))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		ws := strings.HasPrefix(p, "/ws/")
		if local != nil && !local.accepts(r, ws) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		overflow := false
		if !ws && p != "/health" {
			select {
			case ordinary <- struct{}{}:
				defer func() { <-ordinary }()
			default:
				overflow = true
			}
		}
		if overflow && (p == "/v1" || strings.HasPrefix(p, "/v1/") || strings.HasPrefix(p, "/api/tongmun/") || browserKey(r) == "") {
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if p == "/health" || p == "/v1" || strings.HasPrefix(p, "/v1/") {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "same-origin")
		if local == nil && (r.TLS == nil || !strings.EqualFold(r.Host, b.host)) || !cleanWebPath(r.URL) {
			w.WriteHeader(400)
			return
		}
		if local == nil && !browserOrigin(r, ws) {
			w.WriteHeader(403)
			return
		}
		if !ws && proxyUpgrades(r.Header) {
			w.WriteHeader(400)
			return
		}
		if strings.HasPrefix(p, "/api/tongmun/") {
			b.ownAPI(w, r, next)
			return
		}
		name, web := serviceRoute(p)
		if prefix := "/api/" + name + "/commands"; name != "" && (p == prefix || strings.HasPrefix(p, prefix+"/")) {
			if overflow {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			b.commands(w, r, name, prefix)
			return
		}
		if name == "" {
			w.WriteHeader(404)
			return
		}
		socket := ws && name == "tongmun"
		if socket {
			name = "front"
		}
		user, err := local.lookup(b, r.Context(), browserKey(r))
		if err != nil {
			w.WriteHeader(503)
			return
		}
		if user == nil {
			if web && r.Method == "GET" {
				http.Redirect(w, r, webLogin, http.StatusSeeOther)
				return
			}
			w.WriteHeader(401)
			return
		}
		app, exists := b.apps[name]
		if !exists {
			w.WriteHeader(404)
			return
		}
		var binding string
		if app.Web != nil {
			binding = b.binding(r.Context(), app, false)
		}
		if app.Web != nil && binding == "" {
			w.WriteHeader(403)
			return
		}
		active := local != nil && user == local.user || ownerAllowed(user.email)
		if !app.permitsSubject(user.email, ws && !socket, active) {
			w.WriteHeader(403)
			return
		}
		if socket {
			// FrontMan은 자체 구독을 사용한다. 호환 경로에서 거짓 연결 성공을 알리지 않는다.
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithCancelCause(r.Context())
		defer cancel(context.Canceled)
		detach := context.AfterFunc(user.life, func() { cancel(context.Cause(user.life)) })
		defer detach()
		if user.life.Err() != nil {
			w.WriteHeader(401)
			return
		}
		if ws && (!proxyWebSocket(r.Header) || r.Method != "GET") {
			w.WriteHeader(400)
			return
		}
		if b.roles == nil {
			w.WriteHeader(503)
			return
		}
		operation := "connect"
		if !ws {
			operation = b.roles.operation(name, r.Method, p)
		}
		q := roleCheck{Actor: serviceActor(user.email), Session: user.roleID, Resource: "route/" + name, Action: operation, Conditions: user.life.Err() == nil && app.permitsSubject(user.email, ws, active)}
		q.lease = &roleLease{trace: requestTrace(ctx)}
		if status := b.roles.check(ctx, q); status != 200 {
			w.WriteHeader(status)
			return
		}
		if user.life.Err() != nil {
			w.WriteHeader(401)
			return
		}
		if app.Web != nil && b.binding(ctx, app, false) != binding {
			w.WriteHeader(403)
			return
		}
		if overflow {
			if user.email != owner || ctx.Err() != nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			select {
			case reserved <- struct{}{}:
				defer func() { <-reserved }()
			default:
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		}
		if ws {
			go b.monitor(ctx, browserKey(r), user, cancel, q, local)
		}
		listing := ""
		if name == "front" {
			listing = b.listingFor(ctx, user.email, active)
		}
		if local != nil {
			ctx = context.WithValue(ctx, localOrigin{}, "http://"+local.host)
		}
		var proof *setupResponse
		if local == nil && name == "front" && user.email == owner && r.Method == "GET" && (p == "/" || p == "/api/front/home") {
			proof = b.inspectSetup(w, browserKey(r))
			if proof != nil {
				r.Header.Set("Accept-Encoding", "identity")
				w = proof
			}
		}
		proxyService(w, r.WithContext(context.WithValue(ctx, proxyTrace{}, q.lease.trace)), app.target, q.Actor, listing, ws)
		if proof != nil && ctx.Err() == nil {
			b.finishSetup(proof, p, q.Actor)
		}
	})
}

func cleanWebPath(u *url.URL) bool {
	if !strings.HasPrefix(u.Path, "/") || strings.Contains(u.Path, "//") || strings.ContainsAny(u.Path, "\\%\x00\r\n;") || u.RawPath != "" {
		return false
	}
	for _, part := range strings.Split(u.Path, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}

func browserOrigin(r *http.Request, ws bool) bool {
	origin := r.Header.Values("Origin")
	if len(origin) > 0 {
		return len(origin) == 1 && strings.EqualFold(origin[0], "https://"+r.Host)
	}
	if ws || (r.Method != "GET" && r.Method != "HEAD") {
		return false
	}
	return r.Header.Get("Sec-Fetch-Site") != "cross-site" || r.Header.Get("Sec-Fetch-Mode") == "navigate" && r.Header.Get("Sec-Fetch-Dest") == "document"
}

func serviceRoute(p string) (name string, web bool) {
	if p == "/" || p == "/front" {
		return "front", true
	}
	first, rest, slash := strings.Cut(strings.TrimPrefix(p, "/"), "/")
	if !slash {
		return "", false
	}
	switch first {
	case "ws":
		if strings.Contains(rest, "/") {
			return "", false
		}
		return rest, false
	case "api":
		service, _, ok := strings.Cut(rest, "/")
		if !ok {
			return "", false
		}
		return service, false
	default:
		return first, true
	}
}

func (b *browser) ownAPI(w http.ResponseWriter, r *http.Request, next http.Handler) {
	switch r.URL.Path {
	case "/api/tongmun/session":
		if r.Method != "POST" {
			w.WriteHeader(405)
			return
		}
		b.exchange(w, r)
	case "/api/tongmun/logout":
		if r.Method != "POST" {
			w.WriteHeader(405)
			return
		}
		if err := b.logout(r.Context(), browserKey(r)); err != nil {
			w.WriteHeader(503)
			return
		}
		setWebCookie(w, "", -1)
		http.Redirect(w, r, webLogin, http.StatusSeeOther)
	default:
		clone := r.Clone(r.Context())
		clone.URL.Path = "/v1/" + strings.TrimPrefix(r.URL.Path, "/api/tongmun/")
		clone.RequestURI = clone.URL.RequestURI()
		next.ServeHTTP(w, clone)
	}
}

// 허용 목록과 2단계 인증 등록이 유지되는 동안만 장기 연결을 둔다.
func (b *browser) monitor(ctx context.Context, key string, user *webSession, cancel context.CancelCauseFunc, q roleCheck, local *localWeb) {
	expiry := time.AfterFunc(time.Until(q.lease.until), func() { cancel(context.DeadlineExceeded) })
	defer expiry.Stop()
	tick := time.NewTicker(recheck)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			current, err := local.lookup(b, ctx, key)
			if err != nil {
				cancel(err)
				return
			}
			if current != user || !b.roles.current(ctx, q.lease, q) {
				cancel(context.Canceled)
				return
			}
			expiry.Reset(time.Until(q.lease.until))
		}
	}
}
