package web

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A Gateway42 box may run on a customer network without internet. Every
// page must then still render as designed, so nothing a page needs may come
// from another host: no CDN script, stylesheet, web font or image. Plain
// links the user may click (a model catalogue, documentation) are fine.

var (
	// Resources a browser fetches on its own while rendering a page.
	externalResource = regexp.MustCompile(`(?i)<(script|img|iframe|source)\b[^>]*\bsrc\s*=\s*["']?(https?:)?//|` +
		`<link\b[^>]*\bhref\s*=\s*["']?(https?:)?//|` +
		`url\(\s*["']?(https?:)?//|@import\s+(url\()?\s*["']?(https?:)?//`)
	staticRef = regexp.MustCompile(`(?:href|src)="(/static/[^"?#]+)"|url\((/static/[^)'"]+)\)`)
)

func TestNothingLoadsFromAnotherHost(t *testing.T) {
	files, _ := filepath.Glob("../../templates/*.html")
	css, _ := filepath.Glob("../../static/*.css")
	js, _ := filepath.Glob("../../static/js/*.js")
	all := append(append(files, css...), js...)
	if len(files) == 0 || len(css) == 0 {
		t.Fatal("no templates or stylesheets found; wrong working directory?")
	}
	for _, f := range all {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range externalResource.FindAllString(string(b), -1) {
			t.Errorf("%s loads %q from another host; serve it from /static instead", filepath.Base(f), m)
		}
	}
}

// Every /static file a page or stylesheet refers to exists, so a renamed or
// forgotten asset fails here rather than as an unstyled page.
func TestStaticReferencesExist(t *testing.T) {
	files, _ := filepath.Glob("../../templates/*.html")
	css, _ := filepath.Glob("../../static/*.css")
	seen := 0
	for _, f := range append(files, css...) {
		b, _ := os.ReadFile(f)
		for _, m := range staticRef.FindAllStringSubmatch(string(b), -1) {
			ref := m[1] + m[2]
			if strings.Contains(ref, "{{") {
				continue
			}
			seen++
			if _, err := os.Stat(filepath.Join("../..", ref)); err != nil {
				t.Errorf("%s refers to %s, which does not exist", filepath.Base(f), ref)
			}
		}
	}
	if seen == 0 {
		t.Fatal("found no /static references at all; the pattern is broken")
	}
}

// The dashboard's cascade depends on Tailwind's preflight coming after the
// gateway's own stylesheets, as the Play CDN appended it. Same for login.
func TestTailwindLoadsLast(t *testing.T) {
	for _, page := range []string{"base.html", "login.html"} {
		b, err := os.ReadFile(filepath.Join("../../templates", page))
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		gw := strings.Index(s, `href="/static/gateway42.css"`)
		tw := strings.Index(s, `href="/static/tailwind.css"`)
		fonts := strings.Index(s, `href="/static/fonts.css"`)
		if gw < 0 || tw < 0 || fonts < 0 {
			t.Errorf("%s: missing fonts.css, gateway42.css or tailwind.css", page)
			continue
		}
		if tw < gw {
			t.Errorf("%s: tailwind.css loads before gateway42.css; preflight would no longer override it as it did", page)
		}
	}
}
