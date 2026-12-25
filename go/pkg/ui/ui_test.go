package ui

import (
	"bytes"
	"encoding/base64"
	"image/png"
	"strings"
	"testing"
)

func TestRender(t *testing.T) {
	const page = "<style>/*TONGMUN_UI*/</style>{{TONGMUN_HOME}}<script>/*fixture*/</script>"
	result := Render(page)
	for _, want := range []string{"<style>" + styles + "</style>", "<script>/*fixture*/</script>", `href="/"`, ".tm-list", ".button", ".shell"} {
		if !strings.Contains(result, want) {
			t.Fatal("missing component or altered script")
		}
	}
	for _, forbidden := range []string{"{{TONGMUN_", "/*TONGMUN_UI*/", "https:", "http:", "url(", "@import", "style="} {
		if strings.Contains(result, forbidden) {
			t.Fatalf("unexpected %q in components", forbidden)
		}
	}
	if Render(result) != result || Render("plain page") != "plain page" {
		t.Fatal("static page changed without markers")
	}
	if !strings.Contains(Render("{{TONGMUN_BRAND}}"), "<h1>통문</h1>") {
		t.Fatal("launcher title missing")
	}
}

func TestEmbeddedImages(t *testing.T) {
	for _, key := range []string{"LOGO", "FAVICON"} {
		raw, err := base64.StdEncoding.DecodeString(Render("{{TONGMUN_" + key + "}}"))
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(bytes.NewReader(raw))
		if err != nil || img.Bounds().Dx() != 1254 || img.Bounds().Dy() != 1254 || !bytes.Equal(raw, pine) {
			t.Fatalf("unexpected %s image size or format", key)
		}
		for _, pixel := range [][2]int{{0, 0}, {0, 1253}, {1253, 0}, {1253, 1253}} {
			if _, _, _, alpha := img.At(pixel[0], pixel[1]).RGBA(); alpha != 0 {
				t.Fatalf("%s corner %v is not transparent", key, pixel)
			}
		}
	}
}
