package web

import (
	"context"
	"gateway42/internal/engine"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// tileOMLX is an oMLX server reporting used/ceiling bytes of model memory
// and active/waiting requests, with memory pressure at soft/hard (0: off).
func tileOMLX(t *testing.T, used, ceiling int64, active, waiting int, soft, hard int64) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health", "/v1/models", "/admin/api/device-info":
			w.Write([]byte(`{}`))
		case "/api/status":
			w.Write([]byte(`{"version":"0.7.3","active_requests":` + itoa(active) + `,"waiting_requests":` + itoa(waiting) + `,"model_memory_used":` + itoa64(used) + `,"model_memory_max":` + itoa64(ceiling) + `}`))
		case "/admin/api/activity":
			enabled := "false"
			if soft > 0 {
				enabled = "true"
			}
			w.Write([]byte(`{"active_models":{"models":[],"model_memory_used":` + itoa64(used) + `,"memory_pressure":{"enabled":` + enabled + `,"soft_bytes":` + itoa64(soft) + `,"hard_bytes":` + itoa64(hard) + `}}}`))
		case "/v1/models/status":
			w.Write([]byte(`{"final_ceiling":` + itoa64(ceiling) + `,"models":[]}`))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func itoa(n int) string     { return strconv.Itoa(n) }
func itoa64(n int64) string { return strconv.FormatInt(n, 10) }

func omlxEngines(t *testing.T, srvs ...*httptest.Server) {
	t.Helper()
	var cfgs []engine.Config
	adapters := map[int]engine.Engine{}
	for i, s := range srvs {
		c := engine.Config{ID: i + 1, Name: "mac" + itoa(i+1), Type: engine.TypeOMLX, BaseURL: s.URL}
		cfgs = append(cfgs, c)
		adapters[c.ID] = engine.NewAdapter(c, 2)
	}
	useEngines(t, cfgs, adapters)
}

const gb = int64(1e9)

func TestOMLXTileSums(t *testing.T) {
	omlxEngines(t, tileOMLX(t, 20*gb, 50*gb, 2, 1, 0, 0), tileOMLX(t, 10*gb, 50*gb, 1, 0, 0, 0))
	tile := testServer().buildOMLXTile(context.Background())
	if !tile.Has || tile.Value != "30.0 GB / 100.0 GB" || tile.Pct != 30 {
		t.Errorf("value = %+v", tile)
	}
	if tile.Note != "3 active · 1 waiting" || tile.Alert {
		t.Errorf("note/alert = %q %v", tile.Note, tile.Alert)
	}
}

func TestOMLXTileAlertPastSoft(t *testing.T) {
	omlxEngines(t, tileOMLX(t, 45*gb, 54*gb, 0, 0, 40*gb, 48*gb))
	if tile := testServer().buildOMLXTile(context.Background()); !tile.Alert {
		t.Errorf("past soft: %+v, want Alert", tile)
	}
}

func TestOMLXTileAlertWhenDown(t *testing.T) {
	down := tileOMLX(t, 0, 0, 0, 0, 0, 0)
	down.Close()
	omlxEngines(t, tileOMLX(t, 10*gb, 50*gb, 0, 0, 0, 0), down)
	tile := testServer().buildOMLXTile(context.Background())
	if !tile.Alert || !strings.Contains(tile.Note, "1 not answering") {
		t.Errorf("one engine down: %+v", tile)
	}
}

func TestOMLXTileNoEngine(t *testing.T) {
	useEngines(t, nil, nil)
	tile := testServer().buildOMLXTile(context.Background())
	if tile.Has || tile.Value != "—" || tile.Note != "No oMLX engine" {
		t.Errorf("no engine: %+v", tile)
	}
}

func TestDashboardFastWhenOMLXHangs(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	release := make(chan struct{})
	hang := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-time.After(5 * time.Second):
		}
	}))
	t.Cleanup(hang.Close)
	t.Cleanup(func() { close(release) })
	omlxEngines(t, hang)
	start := time.Now()
	rec := httptest.NewRecorder()
	testServer().handleAdminPanel(rec, adminGet(t, "/admin/panel"))
	// The dashboard's own cold-cache probe warm is bounded at 3s; the tile's
	// 1.5s must run alongside it, not after it.
	if d := time.Since(start); d > 3500*time.Millisecond {
		t.Fatalf("dashboard took %v with a hung oMLX", d)
	}
	body := rec.Body.String()
	tile := between(body, `class="kpi kpi-link`, `</a>`)
	if rec.Code != 200 || !strings.Contains(tile, "oMLX memory") || !strings.Contains(tile, "—") || !strings.Contains(tile, "Not answering") {
		t.Errorf("status %d, tile = %q", rec.Code, tile)
	}
	if !strings.Contains(tile, `href="/admin/engines"`) {
		t.Errorf("tile does not link to the Engines page: %q", tile)
	}
}

func TestOMLXTileKeyRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.Write([]byte(`{}`))
			return
		}
		w.WriteHeader(401)
	}))
	t.Cleanup(srv.Close)
	omlxEngines(t, srv)
	tile := testServer().buildOMLXTile(context.Background())
	if !tile.Alert || tile.Note != "Key rejected" {
		t.Errorf("rejected key: %+v, want Note \"Key rejected\"", tile)
	}
	omlxEngines(t, tileOMLX(t, 10*gb, 50*gb, 0, 0, 0, 0), srv)
	tile = testServer().buildOMLXTile(context.Background())
	if !strings.Contains(tile.Note, "1 key rejected") || strings.Contains(tile.Note, "not answering") {
		t.Errorf("one rejected of two: %q", tile.Note)
	}
}
