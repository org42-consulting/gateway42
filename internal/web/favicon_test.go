package web

import (
	"bytes"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The console's icon is images/favicon.png: linked from every page, and
// served at /favicon.ico for requests browsers make on their own.
func TestFavicon(t *testing.T) {
	want, err := fs.ReadFile(imageFS, "images/favicon.png")
	if err != nil {
		t.Fatalf("images/favicon.png is not embedded: %v", err)
	}
	for _, path := range []string{"/favicon.ico", "/images/favicon.png"} {
		rec := httptest.NewRecorder()
		setupRouter().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" || !bytes.Equal(rec.Body.Bytes(), want) {
			t.Errorf("GET %s: %d %q, %d bytes (want 200 image/png, %d bytes)",
				path, rec.Code, rec.Header().Get("Content-Type"), rec.Body.Len(), len(want))
		}
	}

	withSessionStore(t)
	withTestDB(t)
	initTemplates()
	rec := httptest.NewRecorder()
	setupRouter().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if !strings.Contains(rec.Body.String(), `<link rel="icon" type="image/png" href="/images/favicon.png">`) {
		t.Error("the login page does not link images/favicon.png as its icon")
	}
	rec = httptest.NewRecorder()
	setupRouter().ServeHTTP(rec, requestWithSession(t, http.MethodGet, "/admin/panel", map[interface{}]interface{}{"admin": true}))
	if !strings.Contains(rec.Body.String(), `<link rel="icon" type="image/png" href="/images/favicon.png">`) {
		t.Error("the admin pages do not link images/favicon.png as their icon")
	}
}
