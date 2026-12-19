package web

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// settingsBody serves the oMLX settings card with two models on the engine.
func settingsBody(t *testing.T) string {
	t.Helper()
	c, r := configSetup(t)
	c.mu.Lock()
	c.models = `{"models":[{"id":"a"},{"id":"b"}]}`
	c.mu.Unlock()
	rec := serve(r, adminGet(t, "/admin/engines/1/config"))
	if rec.Code != 200 {
		t.Fatalf("config body: %d", rec.Code)
	}
	return rec.Body.String()
}

// rowOf is the markup of path's row, up to the next row or the end of the
// card.
func rowOf(body, path string) string {
	row := between(body, `<div class="os-row" data-key="`+path+`"`, `</section>`)
	if row == "" {
		return ""
	}
	if i := strings.Index(row[1:], `<div class="os-row"`); i >= 0 {
		row = row[:i+1]
	}
	return row
}

func TestConfigSectionsAreDetails(t *testing.T) {
	body := settingsBody(t)
	for _, want := range []string{`<details class="os-sec" id="os-server" data-section="server">`, `<summary class="os-head">`,
		`<span class="os-title">Server</span>`, `<span class="os-desc">Address, port and log</span>`, `class="os-pill" hidden`} {
		if !strings.Contains(body, want) {
			t.Errorf("settings lack %q", want)
		}
	}
	if strings.Contains(body, `<details class="os-sec" id="os-server" data-section="server" open`) || strings.Contains(body, " open>") {
		t.Error("a section starts open")
	}
	if strings.Contains(body, `id="os-usage"`) {
		t.Error("Usage history shows with none of its settings")
	}
	if s := between(body, `id="os-server"`, `</summary>`); !strings.Contains(s, ">3 settings<") {
		t.Errorf("server summary: %s", s)
	}
}

func TestConfigRowShowsNameNotCode(t *testing.T) {
	row := rowOf(settingsBody(t), "server.port")
	for _, want := range []string{`>Port</label>`, "The engine&#39;s connection above must use the same port.", `data-find="port the engine`, "server.port"} {
		if !strings.Contains(row, want) {
			t.Errorf("port row lacks %q: %s", want, row)
		}
	}
	if strings.Contains(row, "<code>") {
		t.Error("the code name shows")
	}
}

func TestConfigSwitchIsCheckbox(t *testing.T) {
	row := rowOf(settingsBody(t), "cache.enabled")
	if !strings.Contains(row, `type="checkbox" role="switch"`) || !strings.Contains(row, " checked") || !strings.Contains(row, `for="os-f-cache-enabled"`) {
		t.Errorf("prompt cache row: %s", row)
	}
}

func TestConfigChoiceIsRadios(t *testing.T) {
	row := rowOf(settingsBody(t), "memory.memory_guard_tier")
	if !strings.Contains(row, `<fieldset class="os-seg" aria-labelledby="os-n-memory-memory_guard_tier"`) || !strings.Contains(row, `id="os-n-memory-memory_guard_tier"`) ||
		strings.Count(row, `type="radio"`) != 4 || !strings.Contains(row, `value="balanced" checked`) || !strings.Contains(row, `data-path="memory.memory_guard_tier"`) {
		t.Errorf("memory guard level row: %s", row)
	}
}

func TestConfigRestartTag(t *testing.T) {
	body := settingsBody(t)
	tag := `<span class="os-tag">Restart</span>`
	if !strings.Contains(rowOf(body, "server.port"), tag) || !strings.Contains(between(body, `id="os-server"`, `</summary>`), tag) {
		t.Error("port carries no Restart tag")
	}
	if strings.Contains(between(body, `id="os-sampling"`, `</summary>`), tag) || strings.Contains(body, "needs restart") {
		t.Error("a Restart tag where none is needed")
	}
}

func TestConfigNumberHasUnit(t *testing.T) {
	row := rowOf(settingsBody(t), "integrations.splash_max_memory_gb")
	if !strings.Contains(row, `<span class="os-unit">GB</span>`) || !strings.Contains(row, `placeholder="Auto"`) || !strings.Contains(row, `inputmode="decimal"`) {
		t.Errorf("splash memory row: %s", row)
	}
}

func TestConfigModelDropdown(t *testing.T) {
	row := rowOf(settingsBody(t), "claude_code.opus_model")
	if !strings.Contains(row, `<select class="select-md" id="os-f-claude_code-opus_model"`) {
		t.Fatalf("opus row: %s", row)
	}
	var vals []string
	for _, m := range regexp.MustCompile(`<option value="([^"]*)"`).FindAllStringSubmatch(row, -1) {
		vals = append(vals, m[1])
	}
	if strings.Join(vals, ",") != ",a,b" || !strings.Contains(row, `<option value="" selected>Not set</option>`) {
		t.Errorf("opus options %q: %s", vals, row)
	}
}

func TestConfigToolsAndSaveBar(t *testing.T) {
	body := settingsBody(t)
	for _, want := range []string{`id="os-find"`, `placeholder="Find a setting…"`, `data-osall="open"`, `data-osall="close"`, `class="os-save" hidden`,
		`data-cact="discard"`, `class="os-nomatch" hidden`, "Stored in oMLX itself."} {
		if !strings.Contains(body, want) {
			t.Errorf("settings lack %q", want)
		}
	}
	bar := between(body, `class="os-save"`, `</div>`)
	if strings.Count(body, `data-cact="save"`) != 1 || !strings.Contains(bar, `data-cact="save"`) {
		t.Error("Save is not only in the bar")
	}
}

func TestSettingsNavListsSections(t *testing.T) {
	enginesSetup(t)
	nav := between(serveEngines(t, adminGet(t, "/admin/engines/config?engine=1")).Body.String(), `class="set-nav"`, `</nav>`)
	if n := strings.Count(nav, "data-os-open="); n != 13 || !strings.Contains(nav, `<a href="#os-server" class="os-navsub" data-os-open="server">Server</a>`) ||
		!strings.Contains(nav, `href="#set-server"`) || !strings.Contains(nav, ">oMLX settings</a>") {
		t.Errorf("oMLX settings menu (%d links): %s", n, nav)
	}
	nav = between(serveEngines(t, adminGet(t, "/admin/engines/config?engine=2")).Body.String(), `class="set-nav"`, `</nav>`)
	if strings.Contains(nav, "data-os-open") {
		t.Errorf("an OpenAI-compatible engine lists oMLX sections: %s", nav)
	}
}

func TestConfigScriptSectionsAndFind(t *testing.T) {
	b, err := os.ReadFile("../../templates/engines.html")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	for _, want := range []string{"'gw42.omlx-open.'", "localStorage", "case 'discard'", "input:checked", "No setting matches", "'toggle'", "unsaved change", "data-os-open"} {
		if !strings.Contains(js, want) {
			t.Errorf("settings script lacks %q", want)
		}
	}
	if strings.Contains(js, "cfg-filter") {
		t.Error("the old filter is still there")
	}
}

func TestConfigSectionsCSS(t *testing.T) {
	b, err := os.ReadFile("../../static/gateway42.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(b)
	for _, want := range []string{".os-sec {", ".os-switch {", ".os-row[hidden]", ".os-segb:has(input:checked)", "prefers-reduced-motion"} {
		if !strings.Contains(css, want) {
			t.Errorf("css lacks %q", want)
		}
	}
	// gateway42's label rule is a block at hint size: a row's name must not be.
	if l := between(css, ".os-name label {", "}"); !strings.Contains(l, "display: inline") || !strings.Contains(l, "font: inherit") {
		t.Errorf("row names take the form label style: %q", l)
	}
	// .btn-danger fills the button; Delete SSD cache is an outline in the danger colour.
	if d := between(css, ".btn-outline.btn-danger {", "}"); !strings.Contains(d, "--btn-bg: transparent") {
		t.Errorf("an outline danger button is filled: %q", d)
	}
	// Small capitals would spell the brand OMLX.
	if l := between(css, ".set-nav a.os-navlabel {", "}"); strings.Contains(l, "uppercase") {
		t.Errorf("the menu label is in capitals: %q", l)
	}
	if save := between(css, ".os-save {", "}"); !strings.Contains(save, "position: sticky") {
		t.Errorf(".os-save is not sticky: %s", save)
	}
	if m := between(css, "@media (max-width: 760px) {\n    .os-row", "}"); !strings.Contains(m, "grid-template-columns: minmax(0, 1fr)") {
		t.Errorf("a narrow screen keeps two columns: %q", m)
	}
	// On a narrow screen the badges take a second line; the chevron stays on the first.
	if narrow := between(css, "@media (max-width: 760px) {\n    .os-row", "@media (prefers-reduced-motion"); !strings.Contains(between(narrow, ".os-chev {", "}"), "grid-row: 1") {
		t.Errorf("a narrow header puts the chevron on a line of its own: %q", narrow)
	}
	for _, gone := range []string{".cfg-grid", ".cfg-field", ".cfg-filter", ".cfg-badge", ".cfg-risky", ".cfg-section", ".cfg-label", ".cfg-actions"} {
		if strings.Contains(css, gone) {
			t.Errorf("css keeps %s", gone)
		}
	}
}

func TestHelpSaysSections(t *testing.T) {
	b, err := os.ReadFile("../../templates/help.html")
	if err != nil {
		t.Fatal(err)
	}
	if help := strings.Join(strings.Fields(string(b)), " "); !strings.Contains(help, "in oMLX's own sections") {
		t.Error("help does not say the settings are in oMLX's sections")
	}
}

// TestInitialKeepsAmpersand: the rendered data-initial of a URL with a query
// decodes to what JSON.stringify gives for the box's value.
func TestInitialKeepsAmpersand(t *testing.T) {
	c, r := configSetup(t)
	c.mu.Lock()
	c.settings = strings.Replace(c.settings, `"splash_max_memory_gb": null`, `"splash_max_memory_gb": null, "web_search_searxng_url": "http://searx.local/?a=1&b=2"`, 1)
	c.mu.Unlock()
	row := rowOf(serve(r, adminGet(t, "/admin/engines/1/config")).Body.String(), "integrations.web_search_searxng_url")
	if !strings.Contains(row, `data-initial="&#34;http://searx.local/?a=1&amp;b=2&#34;"`) {
		t.Errorf("SearXNG row: %s", row)
	}
}
