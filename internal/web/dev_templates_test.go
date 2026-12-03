package web

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDevDirReparsesTemplatesFromDisk checks GW42_DEV_DIR mode: a page is
// rendered from the templates on disk, and an edit to the file shows on the
// next render without restarting.
func TestDevDirReparsesTemplatesFromDisk(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "templates"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "templates", name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("base.html", `<main>{{template "content" .}}</main>`)
	write("dashboard.html", `{{define "content"}}first{{end}}`)

	// Built before dev mode is on, so its templates are the embedded set and
	// hold every page; only the re-parse on render reads the directory.
	ws := testServer()
	ws.devDir = dir

	render := func() string {
		rec := httptest.NewRecorder()
		ws.renderPage(rec, "dashboard", nil)
		return rec.Body.String()
	}
	if got := render(); got != "<main>first</main>" {
		t.Fatalf("first render = %q", got)
	}
	write("dashboard.html", `{{define "content"}}second{{end}}`)
	if got := render(); got != "<main>second</main>" {
		t.Fatalf("render after edit = %q, want the edited template", got)
	}

	write("dashboard.html", `{{define "content"}}{{if}}{{end}}`)
	rec := httptest.NewRecorder()
	ws.renderPage(rec, "dashboard", nil)
	if rec.Code != 500 || !strings.Contains(rec.Body.String(), "template parse error") {
		t.Fatalf("broken template: code %d body %q, want 500 with the parse error", rec.Code, rec.Body.String())
	}
}
