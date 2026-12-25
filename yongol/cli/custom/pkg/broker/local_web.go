package broker

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// 호스트에서 선택한 포트는 Host·Origin 검사용이다. 파드의 수신 주소는
// 변경할 수 없다. 이 포트는 Service에 등록하지 않고 port-forward로만 연결한다.
const localBind = "127.0.0.1:18080"
const bootstrapActor = "local@localhost.invalid"

type localOrigin struct{}

type localWeb struct {
	host string
	user *webSession
}

// 외부 전환 후에도 로그인·세션·기기 승인 원장의 이메일은 실제 계정이다.
// 최초 로컬 관리자의 역할과 앱별 허용 목록을 조회할 때에만 대응시킨다.
func serviceActor(email string) string {
	if email != "" && email == os.Getenv("TONGMUN_REMOTE_ADMIN") && email == os.Getenv("TONGMUN_OIDC_ALLOWED_EMAILS") {
		return bootstrapActor
	}
	return email
}

func localSettings(b *browser) (*localWeb, error) {
	port, owner := os.Getenv("TONGMUN_LOCAL_PORT"), os.Getenv("TONGMUN_LOCAL_ADMIN")
	account, allowed := os.Getenv("TONGMUN_REMOTE_ADMIN"), os.Getenv("TONGMUN_OIDC_ALLOWED_EMAILS")
	if port == "" && owner == "" && account == "" {
		return nil, nil
	}
	bad := errors.New("통문 운영 모드, 단일 관리자 계정과 FrontMan 허용 목록을 확인하세요")
	if b == nil || !webEmail(allowed) {
		return nil, bad
	}
	front := b.apps["front"].Emails
	if account != "" {
		if port != "" || owner != "" || account != allowed || account == bootstrapActor || !slices.Equal(front, []string{bootstrapActor}) {
			return nil, bad
		}
		return nil, nil
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n < 1024 || port != strconv.FormatUint(n, 10) || owner != allowed || !slices.Contains(front, owner) {
		return nil, bad
	}
	for _, name := range []string{"TONGMUN_JWT_SECRET", "TONGMUN_MFA_KEY", "TONGMUN_OIDC_CLIENT_ID", "TONGMUN_OIDC_CLIENT_SECRET"} {
		if os.Getenv(name) != "" {
			return nil, bad
		}
	}
	return &localWeb{host: "localhost:" + port, user: &webSession{email: owner, roleID: "local/" + rand.Text()}}, nil
}

func (l *localWeb) lookup(b *browser, ctx context.Context, key string) (*webSession, error) {
	if l == nil {
		return b.lookup(ctx, key)
	}
	return l.user, nil
}

func (l *localWeb) accepts(r *http.Request, ws bool) bool {
	addr, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !net.ParseIP(addr).IsLoopback() || r.TLS != nil || r.Host != l.host || r.URL.IsAbs() || r.URL.Host != "" {
		return false
	}
	// 이 리스너는 웹 UI만 제공한다. 계정·키·기기 업무는 원래 인증 경로에 남긴다.
	p := r.URL.Path
	if p == "/v1" || strings.HasPrefix(p, "/v1/") || strings.HasPrefix(p, "/api/tongmun/") || p == "/health" {
		return false
	}
	if _, rest, ok := strings.Cut(strings.TrimPrefix(p, "/api/"), "/"); strings.HasPrefix(p, "/api/") && ok && (rest == "commands" || strings.HasPrefix(rest, "commands/")) {
		return false
	}
	site := r.Header.Values("Sec-Fetch-Site")
	if len(site) > 1 || len(site) == 1 && site[0] != "same-origin" && site[0] != "none" {
		return false
	}
	origin := r.Header.Values("Origin")
	if len(origin) != 0 {
		return len(origin) == 1 && origin[0] == "http://"+l.host
	}
	return !ws && (r.Method == http.MethodGet || r.Method == http.MethodHead)
}

func (l *localWeb) start(ctx context.Context, b *browser) (*http.Server, error) {
	if l == nil {
		return nil, nil
	}
	if b.roles == nil {
		return nil, errors.New("로컬 화면에 RoleMan 설정이 필요합니다")
	}
	listener, err := net.Listen("tcp4", localBind)
	if err != nil {
		return nil, err
	}
	l.user.life = ctx
	server := &http.Server{
		Handler:           b.routes(http.NotFoundHandler(), l),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 60 * time.Second,
		WriteTimeout: 90 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 64 << 10,
	}
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("통문 로컬 화면 수신이 중단되었습니다")
		}
	}()
	return server, nil
}
