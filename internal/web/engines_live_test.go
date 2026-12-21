package web

import (
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// omlxAnswers is an oMLX server that answers each path with a fixed body, 404
// for any other.
func omlxAnswers(t *testing.T, bodies map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := bodies[r.URL.Path]
		if !ok {
			w.WriteHeader(404)
			return
		}
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// plain is a fragment's text with every run of white space as one space.
func plain(fragment string) string {
	var b strings.Builder
	in := false
	for _, r := range fragment {
		switch {
		case r == '<':
			in = true
		case r == '>':
			in = false
		case !in:
			b.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(html.UnescapeString(b.String())), " ")
}

func TestOverviewShowsWhatEachModelDoes(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	withLiveEngines(t, omlxAnswers(t, map[string]string{
		"/health":     `{}`,
		"/v1/models":  `{"data":[]}`,
		"/api/status": `{"version":"0.8.6"}`,
		"/v1/models/status": `{"models":[{"id":"gen","loaded":true},{"id":"read","loaded":true},{"id":"rest","loaded":true},
			{"id":"older","loaded":true},{"id":"busy","loaded":true},{"id":"silent","loaded":true}]}`,
		"/admin/api/activity": `{"active_models":{"models":[
			{"id":"gen","active_requests":1,"generating":[{"tokens_per_second":41.6}]},
			{"id":"read","active_requests":1,"prefilling":[{"processed":500,"total":2000}]},
			{"id":"rest","idle_seconds":240},
			{"id":"older","active_requests":1,"generating":[{}]},
			{"id":"busy","active_requests":2,"waiting_requests":3,"generating":[{"tokens_per_second":10},{"tokens_per_second":10}]}]}}`,
	}))
	rec := serveEngines(t, adminGet(t, "/admin/engines/1/overview"))
	got := plain(between(rec.Body.String(), `id="ov-models-h"`, "</section>"))
	for _, want := range []string{"gen Generating · 42 tok/s", "read Reading the prompt · 25%", "rest Idle 4m",
		"older Generating busy", "busy Generating · 20 tok/s · 2 running · 3 waiting", "silent Loaded"} {
		if !strings.Contains(got, want) {
			t.Errorf("models card lacks %q in: %s", want, got)
		}
	}
}

// splashOverview is the Overview of an oMLX that serves a model through Splash
// and gives settings as its global settings.
func splashOverview(t *testing.T, settings string) string {
	t.Helper()
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	withLiveEngines(t, omlxAnswers(t, map[string]string{
		"/health":                    `{}`,
		"/v1/models":                 `{"data":[]}`,
		"/api/status":                `{"version":"0.8.6"}`,
		"/v1/models/status":          `{"models":[{"id":"Qwen4-35B","model_alias":"chat","loaded":true,"external_engine":"splash"}]}`,
		"/admin/api/activity":        `{"active_models":{"models":[]}}`,
		"/admin/api/global-settings": settings,
	}))
	return serveEngines(t, adminGet(t, "/admin/engines/1/overview")).Body.String()
}

func TestSplashPanel(t *testing.T) {
	body := splashOverview(t, `{"auth":{"api_key":"main-secret"},"external_engines":{"splash":{"version":"1.6.1","label":"Splash",
		"models":[{"id":"Qwen4-35B","memory_bytes":38000000000,"memory_budget_bytes":45000000000}]}}}`)
	got := plain(between(body, `id="ov-splash-h"`, "</section>"))
	for _, want := range []string{"Splash 1.6.1", "Qwen4-35B 38.0 GB of its 45.0 GB budget", "oMLX starts and stops it by itself."} {
		if !strings.Contains(got, want) {
			t.Errorf("splash card lacks %q in: %s", want, got)
		}
	}
	if !strings.Contains(between(body, `id="ov-models-h"`, "</section>"), "clients see: chat") {
		t.Error("the Overview does not name the alias clients see")
	}
	if strings.Contains(body, "main-secret") {
		t.Error("the Overview shows oMLX's key")
	}
}

func TestNoSplashPanelOnOlderOMLX(t *testing.T) {
	for _, settings := range []string{`{"auth":{}}`, `{"external_engines":{"splash":{"version":"1.6.1","models":[]}}}`} {
		if body := splashOverview(t, settings); strings.Contains(body, "ov-splash-h") {
			t.Errorf("a Splash card for %s", settings)
		}
	}
}
