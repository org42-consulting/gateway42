package engine

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// aliasOMLX is a fake oMLX: /v1/models lists models under their alias, and
// status answers /v1/models/status, which names them by their own ID.
func aliasOMLX(t *testing.T, listed string, status http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(listed))
		case "/v1/models/status":
			status(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// oMLX lists an aliased model under its alias only, but answers to its own ID
// too, which is the name the admin console shows. Both must route.
func TestRouteAliasedModelByItsOwnID(t *testing.T) {
	srv := aliasOMLX(t, `{"data":[{"id":"chat"},{"id":"plain"}]}`, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"models":[
			{"id":"Big-Model-4bit","model_alias":"chat"},
			{"id":"plain"},
			{"id":"secret-model","model_alias":"secret","is_hidden":true},
			{"id":"unlisted-model","model_alias":"unlisted"}]}`))
	})
	reg := withRegistry(t)
	if err := reg.Save([]Config{{ID: 1, Name: "omlx", Type: TypeOMLX, BaseURL: srv.URL}}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"chat", "Big-Model-4bit", "plain"} {
		if got := reg.RouteModel(name); len(got) != 1 {
			t.Errorf("RouteModel(%q) = %d engines, want 1", name, len(got))
		}
		if _, rerr := reg.SelectEngine(name); rerr != RouteOK {
			t.Errorf("SelectEngine(%q) = %v, want RouteOK", name, rerr)
		}
	}
	// What oMLX keeps out of its listing stays unroutable.
	for _, name := range []string{"secret-model", "secret", "unlisted-model", "nope"} {
		if got := reg.RouteModel(name); got == nil || len(got) != 0 {
			t.Errorf("RouteModel(%q) = %v, want an empty list", name, got)
		}
	}
}

// A route alias — the Claude-shaped name a Claude Desktop config exports —
// routes to the local model it names, and only through that name: the engine
// holds the local model, never the alias.
func TestRouteAliasResolvesToLocalModel(t *testing.T) {
	srv := aliasOMLX(t, `{"data":[{"id":"qwen4"}]}`, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"models":[{"id":"qwen4"}]}`))
	})
	reg := withRegistry(t)
	if err := reg.Save([]Config{{ID: 1, Name: "omlx", Type: TypeOMLX, BaseURL: srv.URL}}); err != nil {
		t.Fatal(err)
	}
	alias := RouteAliasName("sonnet", "qwen4")
	if alias != "gw42-sonnet-qwen4" {
		t.Fatalf("RouteAliasName = %q", alias)
	}
	if got := RouteAliasModel(alias); got != "qwen4" {
		t.Errorf("RouteAliasModel(%q) = %q, want qwen4", alias, got)
	}
	if got := RouteAliasModel("qwen4"); got != "qwen4" {
		t.Errorf("RouteAliasModel of a plain name = %q, want it unchanged", got)
	}
	if got := reg.RouteModel(alias); len(got) != 1 {
		t.Errorf("RouteModel(%q) = %d engines, want 1", alias, len(got))
	}
	if _, rerr := reg.SelectEngine(alias); rerr != RouteOK {
		t.Errorf("SelectEngine(%q) = %v, want RouteOK", alias, rerr)
	}
	// A route for a model the engine does not hold stays unroutable.
	if got := reg.RouteModel(RouteAliasName("haiku", "gemma")); got == nil || len(got) != 0 {
		t.Errorf("RouteModel of a missing model = %v, want an empty list", got)
	}
}

// The own-ID lookup is an extra: failing or hanging, it must not cost the
// listed models their route.
func TestRouteListedModelsWithoutStatus(t *testing.T) {
	release := make(chan struct{})
	for name, status := range map[string]http.HandlerFunc{
		"fails": func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no", http.StatusUnauthorized) },
		"hangs": func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-release:
			case <-r.Context().Done():
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv := aliasOMLX(t, `{"data":[{"id":"chat"}]}`, status)
			reg := withRegistry(t)
			if err := reg.Save([]Config{{ID: 1, Name: "omlx", Type: TypeOMLX, BaseURL: srv.URL}}); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			if got := reg.RouteModel("chat"); len(got) != 1 {
				t.Errorf("RouteModel(chat) = %d engines, want 1", len(got))
			}
			if d := time.Since(start); d > 3*time.Second {
				t.Errorf("routing took %v", d)
			}
		})
	}
	close(release)
}
