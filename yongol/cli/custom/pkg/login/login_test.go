package login

import (
	"os"
	"strings"
	"testing"

	tm "github.com/tangine/tangine/go/pkg/tangine"
)

func clearSettings(t *testing.T) {
	closed.Store(false)
	t.Cleanup(func() { closed.Store(false) })
	for _, name := range append([]string{emailsEnv}, startEnvs...) {
		t.Setenv(name, "")
	}
}

func TestPrepareClosesWithoutSettings(t *testing.T) {
	clearSettings(t)
	if err := Prepare(nil, nil); err != nil || isOpen() {
		t.Fatalf("설정이 없는데 열렸다: %v", err)
	}
	for _, name := range startEnvs {
		if len(os.Getenv(name)) != 64 {
			t.Errorf("%s가 채워지지 않았다", name)
		}
	}
	// 채운 값은 난수라 나중에 이메일이 들어와도 닫힌 채여야 한다.
	t.Setenv(emailsEnv, "a@example.com")
	if isOpen() {
		t.Error("닫은 로그인이 다시 열렸다")
	}
}

func TestPrepareKeepsPartialSettings(t *testing.T) {
	clearSettings(t)
	t.Setenv(emailsEnv, "a@example.com")
	if err := Prepare(nil, nil); err != nil || closed.Load() || os.Getenv("TONGMUN_JWT_SECRET") != "" {
		t.Fatalf("일부만 있는 설정을 채웠다: %v", err)
	}
	for raw, good := range map[string]bool{
		"https://tongmun.example/v1/login": true, "https://tongmun.example:8444/v1/login": true,
		"http://tongmun.example/v1/login": false, "https://tongmun.example/": false,
		"https://tongmun.example/v1/login?x=1": false, "https://u@tongmun.example/v1/login": false,
	} {
		t.Setenv(redirectEnv, raw)
		if err := Prepare(nil, nil); (err == nil) != good {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

func TestPrivateBootstrap(t *testing.T) {
	clearSettings(t)
	bootstrapMode = "private"
	defer func() { bootstrapMode = "" }()
	t.Setenv(emailsEnv, "owner@example.org")
	t.Setenv(redirectEnv, "https://jw.tongmun.com/v1/login")
	if err := Prepare(nil, nil); err != nil || isOpen() || !closed.Load() || os.Getenv(redirectEnv) != "https://jw.tongmun.com/v1/login" {
		t.Fatal("초기 설치는 로그인 없이 내부 프록시만 준비해야 합니다")
	}
}

func TestOpenNeedsAllowedEmail(t *testing.T) {
	clearSettings(t)
	for list, want := range map[string]bool{"": false, " , ": false, "a@example.com, B@example.com": true} {
		t.Setenv(emailsEnv, list)
		if isOpen() != want {
			t.Errorf("%q: %v", list, !want)
		}
	}
	if lower("\u212aA@x") != "\u212aa@x" {
		t.Error("ASCII가 아닌 글자를 바꿨다")
	}
}

// 로그인한 뒤에 허용 목록에서 빠지면 남은 토큰으로는 아무것도 못 한다.
func TestAdmitFollowsCurrentList(t *testing.T) {
	clearSettings(t)
	for list, want := range map[string]bool{"a@example.com": true, "b@example.com, A@Example.com": true, "b@example.com": false, "": false} {
		t.Setenv(emailsEnv, list)
		err := Admit(tm.NewContext(), tm.Backing{tm.InSpec{Name: "email", Value: "a@example.com"}})
		if (err == nil) != want || err != nil && err != error(errNotAllowed) {
			t.Errorf("%q: %v", list, err)
		}
	}
}

// 로그인이 꺼졌거나 목록이 비면 주인이 누구든 개인 키를 허용하지 않는다.
func TestOwnerNeedsOpenLogin(t *testing.T) {
	clearSettings(t)
	for list, want := range map[string]bool{"a@example.com": true, "x@example.com, A@EXAMPLE.com": true, "b@example.com": false, "": false, " , ": false} {
		t.Setenv(emailsEnv, list)
		if owner("a@example.com") != want {
			t.Errorf("%q: %v", list, !want)
		}
		if owner("") {
			t.Errorf("%q: 빈 이메일을 허용했다", list)
		}
	}
	t.Setenv(emailsEnv, "a@example.com")
	closed.Store(true)
	if owner("a@example.com") {
		t.Error("로그인이 꺼졌는데 허용했다")
	}
}

func TestWellFormed(t *testing.T) {
	for _, c := range []struct {
		name string
		subs any
		want bool
	}{
		{"desk", []any{"a.b"}, true}, {"한글 이름", []any{}, true},
		{"", []any{}, false}, {" desk", []any{}, false}, {"a\nb", []any{}, false}, {"a\x00b", []any{}, false},
		{strings.Repeat("가", 86), []any{}, false}, {"desk", []any{"a "}, false}, {"desk", []any{1}, false}, {"desk", nil, false},
	} {
		b := tm.Backing{tm.InSpec{Name: "name", Value: c.name}, tm.InSpec{Name: "publish", Value: []any{}}, tm.InSpec{Name: "subscribe", Value: c.subs}}
		if v, _ := WellFormed(tm.NewContext(), b); (v > 0) != c.want {
			t.Errorf("%q %v: %v", c.name, c.subs, v)
		}
	}
}

func TestUserCode(t *testing.T) {
	seen := map[string]bool{}
	for range 1000 {
		code := userCode()
		if len(code) != 9 || code[4] != '-' || strings.Trim(code, codeLetters+"-") != "" || seen[code] {
			t.Fatalf("확인 코드가 틀렸거나 겹쳤다: %s", code)
		}
		seen[code] = true
	}
}

func TestPagePolicy(t *testing.T) {
	if strings.Count(page, "<script") != 1 || strings.Count(page, "<style") != 1 || strings.Contains(page, "innerHTML") || strings.Contains(page, " style=") {
		t.Error("화면에 정책이 막는 것이나 HTML을 그대로 넣는 곳이 있다")
	}
	if !strings.Contains(page, `<link rel="icon" type="image/png" sizes="876x876" href="data:image/png;base64,iVBORw0KGgo`) {
		t.Error("파비콘이 페이지에 포함되지 않았다")
	}
	if strings.Count(page, "data:image/png;base64,iVBORw0KGgo") != 2 || strings.Contains(page, "{{TONGMUN_LOGO}}") || strings.Contains(page, "/*QR_SOURCE*/") {
		t.Error("로고 또는 QR 코드 모듈이 페이지에 포함되지 않았다")
	}
	for _, want := range []string{"default-src 'none'", "img-src data:;", "frame-ancestors 'none'", "form-action 'none'"} {
		if !strings.Contains(pagePolicy, want) {
			t.Errorf("정책에 %s가 없다", want)
		}
	}
}
