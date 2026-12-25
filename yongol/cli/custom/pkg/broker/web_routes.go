package broker

import (
	"context"
	"net/http"
	"net/url"

	"strings"
	"time"
)

// /v1은 설치된 tongctl과 로그인 콜백이 사용한다. 브라우저 쿠키는 API 키가 아니다.
func (b *browser) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p == "/health" || p == "/v1" || strings.HasPrefix(p, "/v1/") {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "same-origin")
		if r.TLS == nil || !strings.EqualFold(r.Host, b.host) || !cleanWebPath(r.URL) {
			w.WriteHeader(400)
			return
		}
		ws := strings.HasPrefix(p, "/ws/")
		if !browserOrigin(r, ws) {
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
		if name == "" {
			w.WriteHeader(404)
			return
		}
		socket := ws && name == "tongmun"
		if socket {
			name = "front"
		}
		user, err := b.identify(r)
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
		if !app.permits(user.email, ws && !socket) {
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
		q := roleCheck{Actor: user.email, Session: user.roleID, Resource: "route/" + name, Action: operation, Conditions: user.life.Err() == nil && app.permits(user.email, ws)}
		q.lease = &roleLease{trace: requestTrace(ctx)}
		if status := b.roles.check(ctx, q); status != 200 {
			w.WriteHeader(status)
			return
		}
		if user.life.Err() != nil {
			w.WriteHeader(401)
			return
		}
		if ws {
			go b.monitor(ctx, browserKey(r), user, cancel, q)
		}
		listing := ""
		if name == "front" {
			listing = b.listing(user.email)
		}
		proxyService(w, r.WithContext(context.WithValue(ctx, proxyTrace{}, q.lease.trace)), app.target, user.email, listing, ws)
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
		b.end(browserKey(r), context.Canceled)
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
func (b *browser) monitor(ctx context.Context, key string, user *webSession, cancel context.CancelCauseFunc, q roleCheck) {
	expiry := time.AfterFunc(time.Until(q.lease.until), func() { cancel(context.DeadlineExceeded) })
	defer expiry.Stop()
	tick := time.NewTicker(recheck)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			active, err := b.active(ctx, user.id, user.email)
			if err != nil {
				cancel(err)
				return
			}
			if active && !b.roles.current(ctx, q.lease, q) {
				cancel(context.Canceled)
				return
			}
			expiry.Reset(time.Until(q.lease.until))
			if !active {
				if ctx.Err() == nil {
					b.end(key, context.Canceled)
				}
				return
			}
		}
	}
}
