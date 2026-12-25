package login

import (
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"strings"

	tm "github.com/tangine/tangine/go/pkg/tangine"
)

//go:embed page.html
var templateHTML string

//go:embed qrcode.js
var qrSource string

//go:embed logo.png
var logoPNG []byte

var page = strings.NewReplacer(
	"/*QR_SOURCE*/", qrSource,
	"{{TONGMUN_LOGO}}", base64.StdEncoding.EncodeToString(logoPNG),
).Replace(templateHTML)

// 화면의 스크립트와 꾸밈은 이 파일의 것만 돈다. 틀(frame) 안에서는 열리지 않는다.
var pagePolicy = "default-src 'none'; img-src data:; script-src " + source("script") + "; style-src " + source("style") +
	"; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

func source(tag string) string {
	_, rest, _ := strings.Cut(page, "<"+tag+">")
	body, _, _ := strings.Cut(rest, "</"+tag+">")
	sum := sha256.Sum256([]byte(body))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}

// Page는 로그인 화면과 그 화면의 콘텐츠 보안 정책을 낸다.
func Page(c tm.Context, b tm.Backing) error {
	if err := b.Set(c, "content", page); err != nil {
		return err
	}
	return b.Set(c, "policy", pagePolicy)
}
