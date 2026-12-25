// Package login은 사람이 브라우저에서 키 발급 청을 정하는 절차의 값과 저장을 맡는다.
// 구글 로그인과 2단계 인증은 용골의 yongol/oidc와 yongol/mfa가 한다.
// 키 원문은 이 서버에 오지 않는다. request_id는 해시만 저장한다.
package login

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync/atomic"

	tm "github.com/tangine/tangine/go/pkg/tangine"
)

const (
	redirectEnv = "TONGMUN_OIDC_REDIRECT_URL"
	emailsEnv   = "TONGMUN_OIDC_ALLOWED_EMAILS"

	pagePath = "/v1/login"

	// 헷갈리는 글자와 모음을 뺐다. 여덟 글자면 256억 가지다.
	codeLetters = "BCDFGHJKLMNPQRSTVWXZ"
)

// startEnvs는 생성된 서버가 시작할 때 요구하는 로그인 설정이다.
var startEnvs = []string{"TONGMUN_JWT_SECRET", "TONGMUN_MFA_KEY", "TONGMUN_OIDC_CLIENT_ID", "TONGMUN_OIDC_CLIENT_SECRET", redirectEnv}

var closed atomic.Bool

// 비공개 초기 설치용 빌드에서만 설정한다. Google 자격을 입력하기 전까지 로그인을 닫는다.
var bootstrapMode string

// Prepare는 서버를 띄우기 전에 부른다. 로그인 설정이 하나도 없으면 로그인만 닫는다.
// 생성된 서버는 설정이 비면 시작하지 않으므로, 이때는 아무도 모르는 난수를 채운다.
// 일부만 있으면 잘못 적은 것이므로 채우지 않는다. 서버가 빠진 이름을 알리고 멈춘다.
func Prepare(tm.Context, tm.Backing) error {
	local := os.Getenv("TONGMUN_LOCAL_PORT") != "" && os.Getenv("TONGMUN_LOCAL_ADMIN") != ""
	if (bootstrapMode == "private" || local) && pageURL(os.Getenv(redirectEnv)) && len(allowed()) == 1 &&
		!slices.ContainsFunc(startEnvs[:4], func(name string) bool { return os.Getenv(name) != "" }) {
		closed.Store(true)
		for _, name := range startEnvs[:4] {
			raw := make([]byte, 32)
			rand.Read(raw)
			if err := os.Setenv(name, hex.EncodeToString(raw)); err != nil {
				return errors.New("비공개 초기 설정 실패")
			}
		}
		return nil
	}
	missing := !slices.ContainsFunc(append([]string{emailsEnv}, startEnvs...), func(name string) bool { return os.Getenv(name) != "" })
	if !missing {
		if raw := os.Getenv(redirectEnv); raw != "" && !pageURL(raw) {
			return errors.New(redirectEnv + "은 https://이름[:포트]" + pagePath + " 꼴이어야 합니다")
		}
		if len(allowed()) == 0 {
			slog.Warn("login: 허용 이메일이 비어 로그인을 닫습니다. 로그인으로 받은 키도 모두 막힙니다", "env", emailsEnv)
		}
		return nil
	}
	closed.Store(true)
	slog.Warn("login: 로그인 설정이 하나도 없어 로그인을 닫습니다. 로그인으로 받은 키도 모두 막힙니다")
	for _, name := range startEnvs {
		raw := make([]byte, 32)
		rand.Read(raw)
		if err := os.Setenv(name, hex.EncodeToString(raw)); err != nil {
			return errors.New("로그인을 닫지 못했습니다")
		}
	}
	return nil
}

func pageURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Path == pagePath && u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}

// Open은 로그인 설정이 모두 있을 때만 성립한다. 허용 이메일이 비면 아무도 들어올 수 없으므로 닫힌 것이다.
func Open(tm.Context, tm.Backing) (float64, any) {
	return verdict(isOpen())
}

func isOpen() bool { return !closed.Load() && len(allowed()) > 0 }

func verdict(ok bool) (float64, any) {
	if ok {
		return 1, nil
	}
	return -1, nil
}

func allowed() []string {
	var list []string
	for _, email := range strings.Split(os.Getenv(emailsEnv), ",") {
		if email = lower(strings.TrimSpace(email)); email != "" {
			list = append(list, email)
		}
	}
	return list
}

// 유니코드 소문자화는 다른 글자를 ASCII로 바꿔 두 주소를 하나로 만들 수 있다.
func lower(s string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

// WellFormed는 키 이름과 주제가 메시지 계약의 이름 꼴인지 본다.
func WellFormed(c tm.Context, b tm.Backing) (float64, any) {
	v, _ := b.Get(c, "name")
	s, _ := v.(string)
	ok := name(s)
	for _, field := range []string{"publish", "subscribe"} {
		v, _ := b.Get(c, field)
		list, is := v.([]any)
		ok = ok && is
		for _, item := range list {
			s, _ := item.(string)
			ok = ok && name(s)
		}
	}
	return verdict(ok)
}

func name(s string) bool {
	return s != "" && len(s) <= 256 && strings.TrimSpace(s) == s && !strings.ContainsAny(s, "\x00\n\r")
}

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func secret() string {
	raw := make([]byte, 32)
	rand.Read(raw)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func userCode() string {
	code := make([]byte, 0, 9)
	for len(code) < 9 {
		if len(code) == 4 {
			code = append(code, '-')
		}
		var raw [1]byte
		rand.Read(raw[:])
		// 20의 배수까지만 받아 글자가 고르게 나오게 한다.
		if raw[0] < 240 {
			code = append(code, codeLetters[raw[0]%20])
		}
	}
	return string(code)
}

// Issue는 청 하나의 값을 만든다. 주소는 요청의 Host가 아니라 설정에서 만든다.
func Issue(c tm.Context, b tm.Backing) error {
	id, code := secret(), userCode()
	for name, value := range map[string]string{
		"request-id": id, "request-hash": digest(id), "user-code": code,
		"verification-url": os.Getenv(redirectEnv) + "?user_code=" + code,
	} {
		if err := b.Set(c, name, value); err != nil {
			return err
		}
	}
	return nil
}

// Digest는 받은 request_id로 저장된 청을 찾을 해시를 낸다.
func Digest(c tm.Context, b tm.Backing) error {
	id, err := tm.Arg[string](c, b, "request-id")
	if err != nil {
		return err
	}
	return b.Set(c, "request-hash", digest(id))
}

// NewUser는 처음 로그인한 사람에게 줄 식별자를 낸다.
func NewUser(c tm.Context, b tm.Backing) error { return b.Set(c, "id", secret()) }

// Funcs는 Tangdown 업무가 부르는 함수다.
var Funcs = tm.Registry{
	"Prepare":    {Fn: Prepare, Usage: "in: {}\nout: {}\n"},
	"Open":       {Fn: Open, Usage: "in: {}\n"},
	"WellFormed": {Fn: WellFormed, Usage: "in: {name: string, publish: any, subscribe: any}\n"},
	"Issue":      {Fn: Issue, Usage: "in: {}\nout: {request-id: string, request-hash: string, user-code: string, verification-url: string}\n"},
	"Digest":     {Fn: Digest, Usage: "in: {request-id: string}\nout: {request-hash: string}\n"},
	"NewUser":    {Fn: NewUser, Usage: "in: {}\nout: {id: string}\n"},
	"Page":       {Fn: Page, Usage: "in: {}\nout: {content: string, policy: string}\n"},
	"Admit":      {Fn: Admit, Usage: "in: {email: string}\n"},
	"Approve":    {Fn: Approve, Usage: "in: {user-code: string, user-id: string, email: string}\nout: {status: string, name: string}\n"},
	"Deny":       {Fn: Deny, Usage: "in: {user-code: string, user-id: string, email: string}\nout: {status: string, name: string}\n"},
}
