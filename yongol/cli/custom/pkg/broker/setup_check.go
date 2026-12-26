package broker

import (
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"
	"tongmun/internal/tangdown/cli/services/policy"

	"github.com/gin-gonic/gin"
	tm "github.com/tangine/tangine/go/pkg/tangine"
)

// 설치 시 가장 최근에 Google 인증을 마친 한 사람의 토큰 해시만 보관한다.
// 두 단계의 교환은 기존 인증 처리가 성공한 뒤에만 관측하며 인증 결과를 바꾸지 않는다.
type installLogin struct{ generation, pending, access string }

var latestLogin atomic.Pointer[installLogin]

func installation() string {
	id := os.Getenv("TONGMUN_INSTALL_ID")
	if len(id) != 64 || strings.ToLower(id) != id {
		return ""
	}
	if _, err := hex.DecodeString(id); err != nil {
		return ""
	}
	return id
}

func ObserveGoogle(c tm.Context, args tm.Backing) error {
	id := installation()
	if id != "" {
		if token, err := tm.Arg[string](c, args, "token"); err == nil && token != "" {
			latestLogin.Store(&installLogin{generation: id, pending: digest([]byte(token))})
		}
	}
	return nil
}

func bearerHash(r *http.Request) string {
	if r == nil || len(r.Header.Values("Authorization")) != 1 {
		return ""
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		return ""
	}
	return digest([]byte(token))
}

func ObserveMFA(c tm.Context, args tm.Backing) error {
	login := latestLogin.Load()
	if login == nil || login.pending == "" {
		return nil
	}
	r, _ := tm.GoContext(c).Value(gin.ContextRequestKey).(*http.Request)
	if bearerHash(r) == login.pending {
		if token, err := tm.Arg[string](c, args, "token"); err == nil && token != "" {
			latestLogin.CompareAndSwap(login, &installLogin{generation: login.generation, access: digest([]byte(token))})
		}
	}
	return nil
}

type setupCheck struct {
	session, installation string
	expires               time.Time
	root, home            bool
}

func (b *browser) beginSetup(r *http.Request, email, session string, tokenExpiry time.Time) {
	login := latestLogin.Load()
	if login == nil || login.access == "" || login.access != bearerHash(r) {
		return
	}
	owner := os.Getenv("TONGMUN_REMOTE_ADMIN")
	c := tm.NewContext()
	c.Set("install", facts{
		"generation": login.generation != "" && login.generation == installation(),
		"admin":      webEmail(email) && email == os.Getenv("TONGMUN_OIDC_ALLOWED_EMAILS") && (owner == "" || owner == email),
		"fresh":      !tokenExpiry.Add(-15 * time.Minute).Before(b.started),
	})
	if !holds(c, policy.CheckingSeolchiRogeuin) || !latestLogin.CompareAndSwap(login, nil) {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.installDone {
		b.setup = &setupCheck{session: session, installation: login.generation, expires: tokenExpiry}
	}
}

type setupResponse struct {
	http.ResponseWriter
	check  *setupCheck
	status int
	count  int
	kind   string
	json   []byte
	failed bool
}

func (b *browser) inspectSetup(w http.ResponseWriter, session string) *setupResponse {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.setup == nil || b.setup.session != session || !time.Now().Before(b.setup.expires) {
		return nil
	}
	return &setupResponse{ResponseWriter: w, check: b.setup}
}

func (w *setupResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *setupResponse) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
		w.kind, _, _ = mime.ParseMediaType(w.Header().Get("Content-Type"))
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *setupResponse) Write(data []byte) (int, error) {
	n, err := w.ResponseWriter.Write(data)
	w.count += n
	if err != nil || n != len(data) {
		w.failed = true
	}
	// HTML에는 큰 이미지가 들어 있다. 홈 API의 JSON만 최대 1MiB까지 검사한다.
	if w.count <= 1<<20 && w.kind == "application/json" {
		w.json = append(w.json, data...)
	}
	return n, err
}

func (b *browser) finishSetup(w *setupResponse, path, actor string) {
	if w.status != http.StatusOK || w.failed || w.count == 0 {
		return
	}
	switch path {
	case "/":
		if w.kind != "text/html" {
			return
		}
	case "/api/front/home":
		var page struct {
			Email    string
			Services []json.RawMessage
		}
		if w.kind != "application/json" || len(w.json) != w.count || json.Unmarshal(w.json, &page) != nil || page.Email != actor || page.Services == nil {
			return
		}
	default:
		return
	}
	b.mu.Lock()
	check := b.setup
	if check != w.check || !time.Now().Before(check.expires) {
		b.mu.Unlock()
		return
	}
	check.root = check.root || path == "/"
	check.home = check.home || path == "/api/front/home"
	if !check.root || !check.home {
		b.mu.Unlock()
		return
	}
	b.setup = nil
	b.installDone = true
	b.mu.Unlock()
	slog.Info("tongmun.install.ready", "installation", check.installation)
}
