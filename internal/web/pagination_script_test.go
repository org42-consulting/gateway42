package web

import (
	"io/fs"
	"strings"
	"testing"
)

// The pager the logs page uses lives in static/js/pagination.js so the
// settings page's Hugging Face search can page its results with the same
// buttons. Both pages must load it, and it must be in the embedded static/
// tree, since a missing file would 404 only at runtime.
func TestPagesLoadSharedPagination(t *testing.T) {
	initTemplates()
	render := func(page string, data any) string {
		t.Helper()
		var sb strings.Builder
		if err := tmpls[page].ExecuteTemplate(&sb, "base.html", data); err != nil {
			t.Fatalf("render %s: %v", page, err)
		}
		return sb.String()
	}
	settings := render("settings", SettingsData{})
	logs := render("logs", LogsData{})

	for page, out := range map[string]string{"settings": settings, "logs": logs} {
		if !strings.Contains(out, `src="/static/js/pagination.js"`) {
			t.Errorf("%s page does not load pagination.js", page)
		}
		if strings.Contains(out, "function buildPagination") {
			t.Errorf("%s page still defines its own buildPagination", page)
		}
	}
	if !strings.Contains(settings, `id="search-pagination"`) {
		t.Error("settings page has no search-pagination container")
	}

	js, err := fs.ReadFile(staticFS, "static/js/pagination.js")
	if err != nil {
		t.Fatalf("pagination.js not embedded: %v", err)
	}
	if !strings.Contains(string(js), "function buildPagination") {
		t.Error("embedded pagination.js does not define buildPagination")
	}
}
