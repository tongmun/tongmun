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

	"github.com/jackc/pgx/v5"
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
	Web       *webRelease `json:"web,omitempty"`
	Name      string      `json:"name"`
	Title     string      `json:"title"`
	Group     string      `json:"group"`
	Origin    string      `json:"origin"`
	Emails    []string    `json:"emails"`
	WS        bool        `json:"ws"`
	Subscribe []string    `json:"subscribe"`
	target    *url.URL
}

type browser struct {
	observer *pgxpool.Pool
	roles    *roleGate
	host     string
	apps     map[string]webService
	order    []string

	db          *pgxpool.Pool
	mu          sync.Mutex
	sessions    map[string]*webSession
	setup       *setupCheck
	installDone bool
	started     time.Time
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
	b := &browser{started: time.Now().Truncate(time.Second), host: site.Host, apps: map[string]webService{}, sessions: map[string]*webSession{}}
	var fields []map[string]json.RawMessage
	if !utf8.ValidString(raw) || json.Unmarshal([]byte(raw), &fields) != nil {
		return nil, badServices
	}
	for _, obj := range fields {
		if string(obj["web"]) == "null" {
			return nil, badServices
		}
		for k := range obj {
			if !slices.Contains([]string{"name", "title", "origin", "emails", "group", "ws", "subscribe", "web"}, k) {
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
		if !app.validBinding() {
			return nil, badServices
		}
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
	return a.permitsSubject(email, ws, ownerAllowed(email))
}

func (a webService) permitsSubject(email string, ws, active bool) bool {
	c := tm.NewContext()
	c.Set("browser", facts{"registered": a.target != nil, "active": active, "allowed": slices.Contains(a.Emails, serviceActor(email)), "ordinary": a.Group == "APP" || a.Group == "ADM", "socket": a.WS})
	if ws {
		return holds(c, policy.CheckingSoketHeoyong)
	}
	return holds(c, policy.CheckingSeobiseuHeoyong)
}

func (b *browser) listing(ctx context.Context, email string) string {
	return b.listingFor(ctx, email, ownerAllowed(email))
}

func (b *browser) listingFor(ctx context.Context, email string, active bool) string {
	out := make([]map[string]any, 0, len(b.order))
	for _, name := range b.order {
		a := b.apps[name]
		if name != "front" && a.permitsSubject(email, false, active) {
			item := map[string]any{"name": name, "title": a.Title, "group": a.Group}
			if a.Web != nil {
				token := b.binding(ctx, a, false)
				if token == "" {
					continue
				}
				item["webToken"] = token
			}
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

const webLifetime = 30 * 24 * time.Hour

// 해지 행도 만료까지 남겨 쿠키를 지워도 같은 jti를 다시 교환하지 못하게 한다.
const revokeWeb = `UPDATE tongmun.web_sessions SET revoked_at=clock_timestamp()
 WHERE cookie_hash=$1 AND revoked_at IS NULL`

func (b *browser) logout(ctx context.Context, key string) error {
	if key == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if _, err := b.db.Exec(ctx, revokeWeb, key); err != nil {
		return err
	}
	b.end(key, context.Canceled)
	return nil
}

func (b *browser) exchange(w http.ResponseWriter, r *http.Request) {
	id, email, jti, until := webIdentity(r)
	if id == "" || !ownerAllowed(email) || !until.After(time.Now()) || time.Until(until) > 15*time.Minute {
		w.WriteHeader(401)
		return
	}
	previous := browserKey(r)
	raw := rand.Text()
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	err := transact(ctx, b.db, func(tx pgx.Tx) error {
		// MFA·계정의 현재 세대보다 앞서 발급된 액세스 토큰도 제외한다.
		cmd, err := tx.Exec(ctx, `INSERT INTO tongmun.web_sessions
 (cookie_hash,jti_hash,role_id,user_id,email_hash,enabled_since,mfa_at,expires_at)
 SELECT $1,$2,$3,u.id,$4,u.web_enabled_since,m.confirmed_at,now()+interval '720 hours'
 FROM tongmun.users u JOIN tongmun.user_mfa m ON u.id=m.user_id
 WHERE u.id=$5 AND u.email=$6 AND $7::timestamptz>clock_timestamp()
 AND date_trunc('second',u.web_enabled_since)<=$7::timestamptz-interval '15 minutes'
 AND date_trunc('second',m.confirmed_at)<=$7::timestamptz-interval '15 minutes'
 ON CONFLICT (jti_hash) DO NOTHING`, digest([]byte(raw)), digest([]byte(jti)), rand.Text(), digest([]byte(email)), id, email, until)
		if err != nil {
			return err
		}
		if cmd.RowsAffected() != 1 {
			return pgx.ErrNoRows
		}
		if previous != "" {
			if _, err := tx.Exec(ctx, revokeWeb, previous); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, "DELETE FROM tongmun.web_sessions WHERE expires_at<=now()")
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		w.WriteHeader(401)
		return
	}
	if err != nil {
		w.WriteHeader(503)
		return
	}
	b.end(previous, context.Canceled)
	b.beginSetup(r, email, digest([]byte(raw)), until)
	setWebCookie(w, raw, int(webLifetime/time.Second))
	w.WriteHeader(http.StatusNoContent)
}

// PostgreSQL이 유일한 세션 근거다. 메모리는 이 파드의 진행 중인 연결을 취소할 때만 쓴다.
func (b *browser) lookup(ctx context.Context, key string) (*webSession, error) {
	if key == "" {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var row webSession
	var remaining int64
	err := b.db.QueryRow(ctx, `SELECT s.role_id,u.id,u.email,
 (EXTRACT(EPOCH FROM (LEAST(s.expires_at,s.issued_at+interval '720 hours')-clock_timestamp()))*1000000)::bigint
 FROM tongmun.web_sessions s JOIN tongmun.users u ON u.id=s.user_id
 JOIN tongmun.user_mfa m ON m.user_id=u.id
 WHERE s.cookie_hash=$1 AND s.revoked_at IS NULL AND s.expires_at>clock_timestamp()
 AND s.enabled_since=u.web_enabled_since AND s.mfa_at=m.confirmed_at
 AND s.email_hash=encode(sha256(convert_to(u.email,'UTF8')),'hex')`, key).
		Scan(&row.roleID, &row.id, &row.email, &remaining)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if err != nil || remaining <= 0 || !ownerAllowed(row.email) {
		b.end(key, context.Canceled)
		return nil, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if user := b.sessions[key]; user != nil {
		if user.life.Err() != nil || user.roleID != row.roleID {
			return nil, nil
		}
		return user, nil
	}
	row.life, row.cancel = context.WithCancelCause(context.Background())
	timer := time.AfterFunc(time.Duration(remaining)*time.Microsecond, func() { b.end(key, context.DeadlineExceeded) })
	context.AfterFunc(row.life, func() { timer.Stop() })
	b.sessions[key] = &row
	return &row, nil
}

func (b *browser) identify(r *http.Request) (*webSession, error) {
	return b.lookup(r.Context(), browserKey(r))
}

func browserSettings() (*browser, error) {
	return browserConfig(os.Getenv("TONGMUN_SERVICES"), os.Getenv("TONGMUN_OIDC_REDIRECT_URL"))
}
