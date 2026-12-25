// Package ui embeds shared Tongmun web components for static application pages.
package ui

import (
	_ "embed"
	"encoding/base64"
	"strings"
)

//go:embed ui.css
var styles string

//go:embed logo.png
var pine []byte

var components = newComponents()

func newComponents() *strings.Replacer {
	logo := base64.StdEncoding.EncodeToString(pine)
	img := `<img class="pine" alt="" width="72" height="72" src="data:image/png;base64,` + logo + `">`
	return strings.NewReplacer(
		"/*TONGMUN_UI*/", styles,
		"{{TONGMUN_LOGO}}", logo,
		"{{TONGMUN_FAVICON}}", logo,
		"{{TONGMUN_BRAND}}", `<div class="brand">`+img+`<h1>통문</h1></div>`,
		"{{TONGMUN_HOME}}", `<a class="brand" href="/" aria-label="통문 홈">`+img+`<span>통문</span></a>`,
	)
}

// Render expands static markers in a trusted page template before CSP hashes
// are computed. Render once at startup, before inserting any user data.
func Render(page string) string {
	return components.Replace(page)
}
