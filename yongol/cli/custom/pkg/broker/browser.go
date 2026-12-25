package broker

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"tongmun/internal/tangdown/cli/services/policy"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tangine/tangauth/go/pkg/auth"
	tm "github.com/tangine/tangine/go/pkg/tangine"
)

const (
	webCookie = "__Host-tongmun"
	webLogin  = "/api/tongmun/login"
)

var serviceName = regexp.MustCompile("^[a-z][a-z0-9-]{0,62}$")
var badServices = errors.New("TONGMUN_SERVICES의 등록 정보와 로그인 설정을 확인하세요")

type webService struct {
	Name      string   `json:"name"`
	Title     string   `json:"title"`
	Group     string   `json:"group"`
	Origin    string   `json:"origin"`
	Emails    []string `json:"emails"`
	WS        bool     `json:"ws"`
	Subscribe []string `json:"subscribe"`
	target    *url.URL
}

type browser struct {
	roles *roleGate
	host  string
	apps  map[string]webService
	order []string

	db       *pgxpool.Pool
	mu       sync.Mutex
	sessions map[string]*webSession
	spent    map[string]time.Time
}

type webSession struct {
	roleID    string
	id, email string
	life      context.Context
	cancel    context.CancelCauseFunc
}

func browserConfig(raw, redirect string) (*browser, error) {
	if raw == "" {
		return nil, nil
	}
	site, err := url.Parse(redirect)
	if err != nil || site.Scheme != "https" || site.Host == "" || site.User != nil || site.RawQuery != "" || site.Fragment != "" || site.Path != "/v1/login" {
		return nil, badServices
	}
	b := &browser{host: site.Host, apps: map[string]webService{}, sessions: map[string]*webSession{}, spent: map[string]time.Time{}}
	var fields []map[string]json.RawMessage
	if !utf8.ValidString(raw) || json.Unmarshal([]byte(raw), &fields) != nil {
		return nil, badServices
	}
	for _, obj := range fields {
		for k := range obj {
			if !slices.Contains([]string{"name", "title", "origin", "emails", "group", "ws", "subscribe"}, k) {
				return nil, badServices
			}
		}
	}
	var apps []webService
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if unique(json.NewDecoder(strings.NewReader(raw)), 0) != nil || dec.Decode(&apps) != nil || dec.Decode(new(any)) != io.EOF {
		return nil, badServices
	}
	for _, app := range apps {
		if !serviceName.MatchString(app.Name) || strings.HasSuffix(app.Name, "-") || slices.Contains([]string{"api", "ws", "health", "v1", "tongmun"}, app.Name) || b.apps[app.Name].target != nil {
			return nil, badServices
		}
		if !valid(app.Title) || strings.ContainsFunc(app.Title, unicode.IsControl) || !slices.Contains([]string{"MAN", "APP", "ADM"}, app.Group) || app.Name == "front" && app.Group != "MAN" || app.WS && app.Group == "MAN" {
			return nil, badServices
		}
		if len(app.Subscribe) > 0 && (app.Group != "MAN" || app.Name == "front" || !topics(app.Subscribe)) {
			return nil, badServices
		}
		if len(app.Emails) == 0 || !topics(app.Emails) {
			return nil, badServices
		}
		for _, email := range app.Emails {
			if !webEmail(email) {
				return nil, badServices
			}
		}
		target, err := url.Parse(app.Origin)
		if err != nil || !internalOrigin(target) || strings.EqualFold(target.Host, site.Host) {
			return nil, badServices
		}
		app.target = target
		b.apps[app.Name] = app
		b.order = append(b.order, app.Name)
	}
	if b.apps["front"].target == nil {
		return nil, badServices
	}
	return b, nil
}

// 통문과 같은 신뢰 경계 안에 있는 전용 서비스만 연결한다.
func internalOrigin(u *url.URL) bool {
	if (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return false
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback() || ip.IsPrivate()
	}
	parts := strings.Split(strings.TrimSuffix(host, ".cluster.local"), ".")
	return len(parts) == 3 && parts[2] == "svc" && serviceName.MatchString(parts[0]) && serviceName.MatchString(parts[1])
}

func webEmail(s string) bool {
	if !valid(s) || strings.Count(s, "@") != 1 || strings.ToLower(s) != s {
		return false
	}
	return strings.IndexFunc(s, func(r rune) bool { return r < '!' || r > '~' || r == ',' }) < 0
}

func (a webService) permits(email string, ws bool) bool {
	c := tm.NewContext()
	c.Set("browser", facts{"registered": a.target != nil, "active": ownerAllowed(email), "allowed": slices.Contains(a.Emails, email), "ordinary": a.Group == "APP" || a.Group == "ADM", "socket": a.WS})
	if ws {
		return holds(c, policy.CheckingSoketHeoyong)
	}
	return holds(c, policy.CheckingSeobiseuHeoyong)
}

func (b *browser) listing(email string) string {
	out := make([]map[string]any, 0, len(b.order))
	for _, name := range b.order {
		a := b.apps[name]
		if name != "front" && a.permits(email, false) {
			item := map[string]any{"name": name, "title": a.Title, "group": a.Group}
			if a.Group == "MAN" && len(a.Subscribe) > 0 {
				item["subscribe"] = a.Subscribe
			}
			out = append(out, item)
		}
	}
	body, _ := json.Marshal(out)
	return base64.RawURLEncoding.EncodeToString(body)
}

// JWT의 서명·시한·발행자·대상은 용골이 초기화한 TangAuth로 확인한다.
// 등록·인증 중에 발급하는 임시 토큰은 브라우저 세션이 될 수 없다.
func webIdentity(r *http.Request) (string, string, string, time.Time) {
	var none time.Time
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(r.Header.Values("Authorization")) != 1 {
		return "", "", "", none
	}
	c := tm.NewContext()
	if auth.VerifyToken(c, tm.Backing{tm.InSpec{Name: "token", Value: token}, tm.OutSpec{Name: "claims", Path: []string{"claims"}}}) != nil {
		return "", "", "", none
	}
	v, _ := c.Get("claims")
	claims, _ := v.(map[string]any)
	id, _ := claims["id"].(string)
	email, _ := claims["email"].(string)
	jti, _ := claims["jti"].(string)
	exp, _ := claims["exp"].(int64)
	amr, _ := claims["amr"].([]any)
	if claims["typ"] != nil && claims["typ"] != "access" || !slices.Contains(amr, any("mfa")) || !webEmail(email) || id == "" || jti == "" {
		return "", "", "", none
	}
	return id, email, jti, time.Unix(exp, 0)
}

func (b *browser) active(ctx context.Context, id, email string) (bool, error) {
	if !ownerAllowed(email) {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var ok bool
	err := b.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tongmun.users u JOIN tongmun.user_mfa m ON m.user_id=u.id
 WHERE u.id=$1 AND u.email=$2 AND m.confirmed_at IS NOT NULL)`, id, email).Scan(&ok)
	return ok, err
}

func browserKey(r *http.Request) string {
	cookies := r.CookiesNamed(webCookie)
	if len(cookies) != 1 || cookies[0].Value == "" {
		return ""
	}
	return digest([]byte(cookies[0].Value))
}

func (b *browser) end(key string, reason error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.endLocked(key, reason)
}

func (b *browser) endLocked(key string, reason error) {
	if user := b.sessions[key]; user != nil {
		delete(b.sessions, key)
		user.cancel(reason)
	}
}

func (b *browser) shutdown() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for key, s := range b.sessions {
		delete(b.sessions, key)
		s.cancel(http.ErrServerClosed)
	}
}

func setWebCookie(w http.ResponseWriter, value string, age int) {
	http.SetCookie(w, &http.Cookie{Name: webCookie, Value: value, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: age})
}

func (b *browser) exchange(w http.ResponseWriter, r *http.Request) {
	id, email, jti, until := webIdentity(r)
	if id == "" {
		w.WriteHeader(401)
		return
	}
	active, err := b.active(r.Context(), id, email)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	if !active {
		w.WriteHeader(401)
		return
	}
	previous := browserKey(r)
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	if _, used := b.spent[jti]; used || !until.After(now) {
		w.WriteHeader(401)
		return
	}
	b.endLocked(previous, context.Canceled)
	raw := rand.Text()
	key := digest([]byte(raw))
	life, cancel := context.WithCancelCause(context.Background())
	b.sessions[key] = &webSession{roleID: rand.Text(), id: id, email: email, life: life, cancel: cancel}
	b.spent[jti] = until
	time.AfterFunc(time.Until(until), func() {
		b.end(key, context.DeadlineExceeded)
		b.mu.Lock()
		delete(b.spent, jti)
		b.mu.Unlock()
	})
	setWebCookie(w, raw, max(1, int(until.Sub(now)/time.Second)))
	w.WriteHeader(http.StatusNoContent)
}

func (b *browser) identify(r *http.Request) (*webSession, error) {
	key := browserKey(r)
	b.mu.Lock()
	user := b.sessions[key]
	b.mu.Unlock()
	if user == nil {
		return nil, nil
	}
	active, err := b.active(r.Context(), user.id, user.email)
	if err != nil {
		return nil, err
	}
	if !active || user.life.Err() != nil {
		b.end(key, context.Canceled)
		return nil, nil
	}
	return user, nil
}

func browserSettings() (*browser, error) {
	return browserConfig(os.Getenv("TONGMUN_SERVICES"), os.Getenv("TONGMUN_OIDC_REDIRECT_URL"))
}
