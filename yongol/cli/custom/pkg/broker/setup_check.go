package broker

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"time"
)

// 설치 확인은 기존 인증과 인가를 모두 마친 웹 요청의 결과만 관측한다.
// 설치당 관리자는 한 명이다. 재시도는 직전 대기를 대체하며 파드가 바뀌면 재시도한다.
type setupCheck struct {
	session, proof string
	expires        time.Time
	root, home     bool
}

func (b *browser) beginSetup(r *http.Request, email, session string, tokenExpiry time.Time) {
	vals := r.Header.Values("Tongctl-Setup")
	if len(vals) != 1 || len(vals[0]) != 64 || email == "" || email != os.Getenv("TONGMUN_OIDC_ALLOWED_EMAILS") {
		return
	}
	nonce, err := hex.DecodeString(vals[0])
	if err != nil {
		return
	}
	start := time.Unix(int64(binary.BigEndian.Uint64(nonce)), 0)
	now := time.Now()
	// 통문 웹 액세스 토큰은 15분이다. 기존 쿠키나 확인 시작 전의 토큰으로는 처리하지 않는다.
	if start.After(now) || now.Sub(start) >= 10*time.Minute || tokenExpiry.Add(-15*time.Minute).Before(start) {
		return
	}
	proof := digest([]byte("tongctl.setup.v1\n" + vals[0] + "\n" + b.host + "\n" + email))
	b.mu.Lock()
	b.setup = &setupCheck{session: session, proof: proof, expires: start.Add(10 * time.Minute)}
	b.mu.Unlock()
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
	b.mu.Unlock()
	slog.Info("tongmun.setup.ready", "proof", check.proof)
}
