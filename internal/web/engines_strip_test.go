package web

import (
	"io/fs"
	"strings"
	"testing"

	"gateway42/internal/engine"
	"gateway42/internal/monitor"
)

// engineStrip is the row of engine chips at the top of the engine card.
func engineStrip(body string) string { return between(body, `class="eng-strip"`, `</nav>`) }

// TestEngineStripKeepsTheTab: the strip has every engine, marks the selected
// one, and links each engine to the current tab when it has that tab.
func TestEngineStripKeepsTheTab(t *testing.T) {
	enginesSetup(t)
	for _, c := range []struct{ path, selected, studio, cloud string }{
		{"/admin/engines", "1", "/admin/engines?engine=1", "/admin/engines?engine=2"},
		{"/admin/engines?engine=2", "2", "/admin/engines?engine=1", "/admin/engines?engine=2"},
		{"/admin/engines/models?engine=1", "1", "/admin/engines/models?engine=1", "/admin/engines?engine=2"},
		{"/admin/engines/config?engine=2", "2", "/admin/engines/config?engine=1", "/admin/engines/config?engine=2"},
		{"/admin/engines/service?engine=1", "1", "/admin/engines/service?engine=1", "/admin/engines?engine=2"},
		{"/admin/engines/add", "", "/admin/engines?engine=1", "/admin/engines?engine=2"},
	} {
		strip := engineStrip(serveEngines(t, adminGet(t, c.path)).Body.String())
		for _, want := range []string{`href="` + c.studio + `"`, `href="` + c.cloud + `"`, "studio", "cloud", "oMLX", "OpenAI-compatible"} {
			if !strings.Contains(strip, want) {
				t.Errorf("%s: strip lacks %s: %s", c.path, want, strip)
			}
		}
		selected := ""
		for _, item := range strings.Split(strip, "<a ")[1:] {
			if strings.Contains(item, `aria-current="true"`) {
				selected += between(item, `data-engine="`, `" data-state`)
			}
		}
		if !strings.HasSuffix(selected, c.selected) || (c.selected == "") != (selected == "") {
			t.Errorf("%s: selected %q, want %q", c.path, selected, c.selected)
		}
		add := `href="/admin/engines/add" class="btn btn-outline btn-small" aria-current="page"`
		if strings.Contains(strip, add) != (c.path == "/admin/engines/add") {
			t.Errorf("%s: Add engine marked current = %v", c.path, !strings.Contains(strip, add))
		}
	}
}

// TestEngineStripSitsInTheEngineCard: the chips are the engine card's first
// row, and the column that held the list is gone.
func TestEngineStripSitsInTheEngineCard(t *testing.T) {
	enginesSetup(t)
	for _, path := range []string{"/admin/engines?engine=1", "/admin/engines/config?engine=2"} {
		body := serveEngines(t, adminGet(t, path)).Body.String()
		if !strings.Contains(between(body, `<section class="card eng-head"`, `class="eng-head-top"`), `class="eng-strip"`) {
			t.Errorf("%s: the strip is not the engine card's first row", path)
		}
		for _, gone := range []string{"eng-layout", "eng-side", "eng-list", "eng-item"} {
			if strings.Contains(body, gone) {
				t.Errorf("%s: the page still has %s", path, gone)
			}
		}
	}
}

// TestEngineStripOnTheAddPage: adding an engine keeps the chips where they
// always are, with no engine marked.
func TestEngineStripOnTheAddPage(t *testing.T) {
	enginesSetup(t)
	body := serveEngines(t, adminGet(t, "/admin/engines/add")).Body.String()
	at, h := strings.Index(body, `class="eng-strip"`), strings.Index(body, `Add an engine</h1>`)
	if at < 0 || h < 0 || at > h {
		t.Fatalf("the strip is not above the add form (strip at %d, heading at %d)", at, h)
	}
	if strings.Contains(engineStrip(body), `aria-current="true"`) {
		t.Error("an engine is marked while adding one")
	}
}

// TestEngineStripHasNoRemoveButtons: an engine is removed on its Settings
// tab, not from the strip.
func TestEngineStripHasNoRemoveButtons(t *testing.T) {
	enginesSetup(t)
	for _, path := range []string{"/admin/engines?engine=2", "/admin/engines/add"} {
		strip := engineStrip(serveEngines(t, adminGet(t, path)).Body.String())
		if !strings.Contains(strip, `class="eng-chip"`) {
			t.Fatalf("%s: no engine chips", path)
		}
		for _, gone := range []string{"engine-remove", `name="selected"`} {
			if strings.Contains(strip, gone) {
				t.Errorf("%s: the strip has %s", path, gone)
			}
		}
	}
}

// TestEngineStripShowsEachBrief: each chip says how its engine is, in the
// Dashboard's words, from the monitor's latest check.
func TestEngineStripShowsEachBrief(t *testing.T) {
	enginesSetup(t)
	ws, r := oneServer(t)
	b := newMonBox()
	b.cfgs = engineReg.Configs()
	b.readings = map[int]monitor.EngineReading{
		1: {State: "running", Models: 2, MemUsed: 38 * gib, MemCeiling: 96 * gib, Pressure: "ok"},
		2: {State: "down", Active: -1, Waiting: -1, MemUsed: -1, MemCeiling: -1, Models: -1},
	}
	m := b.monitor()
	ws.monitor = m
	b.tick(m, 1)
	strip := engineStrip(serve(r, adminGet(t, "/admin/engines")).Body.String())
	for _, want := range []string{
		`data-engine="1" data-state="running"`, `studio <small>oMLX</small>`, `>Running · 2 models · 38.0 GiB</span>`,
		`data-engine="2" data-state="down"`, `cloud <small>OpenAI-compatible</small>`, `>Not answering since `,
	} {
		if !strings.Contains(strip, want) {
			t.Errorf("strip lacks %s: %s", want, strip)
		}
	}
}

// TestEngineStripBeforeFirstCheck: an engine the monitor has not read yet is
// being checked, never blank or "Not answering".
func TestEngineStripBeforeFirstCheck(t *testing.T) {
	enginesSetup(t)
	strip := engineStrip(serveEngines(t, adminGet(t, "/admin/engines")).Body.String())
	if n := strings.Count(strip, `data-state="unknown"`); n != 2 {
		t.Errorf("%d unknown chips, want 2: %s", n, strip)
	}
	if n := strings.Count(strip, `>Checking…</span>`); n != 2 {
		t.Errorf("%d chips say Checking…, want 2: %s", n, strip)
	}
}

// TestUnusableEngineKeepsTheStrip: an engine gateway42 cannot use still shows
// the strip, with itself marked.
func TestUnusableEngineKeepsTheStrip(t *testing.T) {
	enginesSetup(t)
	useEngines(t, []engine.Config{{ID: 3, Name: "old", Type: "gone", BaseURL: "http://127.0.0.1:1"}}, map[int]engine.Engine{})
	strip := engineStrip(serveEngines(t, adminGet(t, "/admin/engines/config?engine=3")).Body.String())
	if !strings.Contains(strip, `>old <small>`) {
		t.Errorf("the strip lacks the engine: %s", strip)
	}
	marked := false
	for _, item := range strings.Split(strip, "<a ")[1:] {
		marked = marked || (strings.Contains(item, `data-engine="3"`) && strings.Contains(item, `aria-current="true"`))
	}
	if !marked {
		t.Errorf("the unusable engine is not marked: %s", strip)
	}
}

// TestEngineStripCSS: the strip wraps, a chip never gets wider than the card
// and its name and status line wrap inside it, the focus ring is not clipped,
// and the list's rules are gone.
func TestEngineStripCSS(t *testing.T) {
	b, err := fs.ReadFile(staticFS, "static/gateway42.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(b)
	for _, sel := range []string{".eng-strip", ".eng-chip", ".eng-chip-brief", ".eng-chip:focus-visible"} {
		if !strings.Contains(css, sel+" {") {
			t.Errorf("no %s rule", sel)
		}
	}
	for sel, want := range map[string]string{
		".eng-strip":              "flex-wrap: wrap",
		".eng-chip":               "max-width: 100%",
		".eng-chip-text":          "overflow-wrap: anywhere",
		".eng-chip:focus-visible": "outline-offset: 2px",
	} {
		if !strings.Contains(between(css, sel+" {", "}"), want) {
			t.Errorf("%s lacks %s", sel, want)
		}
	}
	for _, gone := range []string{".eng-layout", ".eng-side", ".eng-list", ".eng-row", ".eng-item", ".eng-remove"} {
		if strings.Contains(css, gone) {
			t.Errorf("the stylesheet still has %s", gone)
		}
	}
}

// TestEnginePageScriptUpdatesChips: the header refresh writes into the chips.
func TestEnginePageScriptUpdatesChips(t *testing.T) {
	enginesSetup(t)
	body := serveEngines(t, adminGet(t, "/admin/engines?engine=1")).Body.String()
	for _, want := range []string{`.eng-chip[data-engine="`, `.eng-chip-brief`} {
		if !strings.Contains(body, want) {
			t.Errorf("the page script lacks %s", want)
		}
	}
	if strings.Contains(body, ".eng-item") {
		t.Error("the page script still writes into .eng-item")
	}
}

// TestHelpSaysChips: Help describes the engine chips, not a list beside the
// engine.
func TestHelpSaysChips(t *testing.T) {
	enginesSetup(t)
	// One space for every run of white space: the source wraps its lines.
	body := strings.Join(strings.Fields(serveEngines(t, adminGet(t, "/admin/help")).Body.String()), " ")
	if !strings.Contains(body, "as a chip across the top of the engine card") {
		t.Error("Help does not describe the engine chips")
	}
	if strings.Contains(body, "beside the list") {
		t.Error("Help still describes a list beside the engine")
	}
}
