package web

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"gateway42/internal/engine"
	"gateway42/internal/logging"
)

// logsJSON is the answer both log endpoints give.
type logsJSON struct {
	Logs   []map[string]any `json:"logs"`
	Total  int              `json:"total"`
	Page   int              `json:"page"`
	Pages  int              `json:"pages"`
	Levels []LevelCount     `json:"levels"`
}

func getLogsJSON(t *testing.T, r http.Handler, target string) logsJSON {
	t.Helper()
	rec := serve(r, adminGet(t, target))
	if rec.Code != 200 {
		t.Fatalf("GET %s: %d %s", target, rec.Code, rec.Body.String())
	}
	var got logsJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("GET %s: %v in %s", target, err, rec.Body.String())
	}
	return got
}

func TestLogsDataEndpoint(t *testing.T) {
	r := usageSetup(t)
	at := time.Now().Add(-2 * time.Hour)
	for i := 0; i < 60; i++ {
		seedUse(t, at.Add(time.Duration(i)*time.Second), "", "alice", "qwen3", "", "omlx", 404, 0, 0, "")
	}
	for i := 0; i < 10; i++ {
		seedUse(t, at.Add(time.Minute+time.Duration(i)*time.Second), "", "bob", "qwen3", "", "omlx", 200, 10, 10, "")
	}
	got := getLogsJSON(t, r, "/admin/logs/data?q=&level=warning&page=2")
	if got.Total != 60 || got.Page != 2 || got.Pages != 3 || len(got.Logs) != 25 {
		t.Errorf("problems, page 2: total %d page %d/%d with %d rows; want 60, 2/3, 25", got.Total, got.Page, got.Pages, len(got.Logs))
	}
	want := []LevelCount{
		{Key: "info", Label: "All", N: 70},
		{Key: "warning", Label: "Problems", N: 60, On: true},
		{Key: "error", Label: "Failed", N: 0},
	}
	if !slices.Equal(got.Levels, want) {
		t.Errorf("levels = %+v, want %+v", got.Levels, want)
	}
	if got := getLogsJSON(t, r, "/admin/logs/data"); got.Total != 70 || len(got.Levels) == 0 || !got.Levels[0].On {
		t.Errorf("no level: total %d, levels %+v; want every request, All on", got.Total, got.Levels)
	}
	if got := getLogsJSON(t, r, "/admin/logs/data?page=9"); got.Page != 3 || len(got.Logs) != 20 {
		t.Errorf("page past the end: page %d with %d rows, want the last page, 3, with 20", got.Page, len(got.Logs))
	}
	if got := getLogsJSON(t, r, "/admin/logs/data?q=bob+-alice"); got.Total != 10 {
		t.Errorf("q=bob -alice: total %d, want 10", got.Total)
	}
	for _, target := range []string{"/admin/logs/data", "/admin/logs/system"} {
		if rec := serve(r, requestWithSession(t, http.MethodGet, target, map[interface{}]interface{}{})); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without a session: %d, want 401", target, rec.Code)
		}
	}
}

func TestGatewayLogFilter(t *testing.T) {
	r := usageSetup(t)
	syslogBuf.Clear()
	t.Cleanup(syslogBuf.Clear)
	for i, e := range []struct{ level, msg string }{
		{"DEBUG", "cache probe"},
		{"INFO", "engine omlx ready"},
		{"INFO", "engine mfluxible ready"},
		{"WARN", "engine omlx slow"},
		{"ERROR", "engine omlx down"},
		{"INFO+2", "odd level"},
	} {
		syslogBuf.Add(logging.Entry{TS: fmt.Sprintf("2026-12-18T10:00:0%dZ", i), Level: e.level, Name: "gateway42", Msg: e.msg})
	}
	msgs := func(j logsJSON) []string {
		var out []string
		for _, l := range j.Logs {
			out = append(out, fmt.Sprint(l["msg"]))
		}
		return out
	}
	cases := []struct {
		query string
		want  []string
	}{
		{"", []string{"odd level", "engine omlx down", "engine omlx slow", "engine mfluxible ready", "engine omlx ready"}},
		{"q=OMLX&level=info", []string{"engine omlx down", "engine omlx slow", "engine omlx ready"}},
		{"q=engine+-omlx", []string{"engine mfluxible ready"}},
		{"level=warning", []string{"engine omlx down", "engine omlx slow"}},
		{"level=error", []string{"engine omlx down"}},
		{"level=debug", []string{"odd level", "engine omlx down", "engine omlx slow", "engine mfluxible ready", "engine omlx ready", "cache probe"}},
		{"level=bogus", []string{"odd level", "engine omlx down", "engine omlx slow", "engine mfluxible ready", "engine omlx ready"}},
	}
	for _, c := range cases {
		got := getLogsJSON(t, r, "/admin/logs/system?"+c.query)
		if m := msgs(got); !slices.Equal(m, c.want) || got.Total != len(c.want) {
			t.Errorf("%q: %q (total %d), want %q", c.query, m, got.Total, c.want)
		}
	}
	got := getLogsJSON(t, r, "/admin/logs/system?q=omlx")
	want := []LevelCount{
		{Key: "debug", Label: "All", N: 3},
		{Key: "info", Label: "Info and up", N: 3, On: true},
		{Key: "warning", Label: "Warnings and up", N: 2},
		{Key: "error", Label: "Errors", N: 1},
	}
	if !slices.Equal(got.Levels, want) {
		t.Errorf("levels for omlx = %+v, want %+v", got.Levels, want)
	}

	rec := serve(r, adminGet(t, "/admin/logs/system/export?q=omlx&level=warning"))
	if rec.Code != 200 {
		t.Fatalf("export: %d", rec.Code)
	}
	recs, err := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	var exported []string
	for _, row := range recs[1:] {
		exported = append(exported, row[3])
	}
	if !slices.Equal(exported, []string{"engine omlx down", "engine omlx slow"}) {
		t.Errorf("export of omlx, warnings and up: %q", exported)
	}

	syslogBuf.Clear()
	for i := 0; i < 30; i++ {
		syslogBuf.Add(logging.Entry{TS: "2026-12-18T10:00:00Z", Level: "INFO", Name: "gateway42", Msg: fmt.Sprint("line ", i)})
	}
	if got := getLogsJSON(t, r, "/admin/logs/system?page=2"); got.Pages != 2 || len(got.Logs) != 5 || got.Logs[0]["msg"] != "line 4" {
		t.Errorf("page 2 of 30: %d pages, %d rows, first %v; want 2, 5, line 4", got.Pages, len(got.Logs), got.Logs)
	}
}

// logsEngines serves the console with a local oMLX (1), a local mfluxible
// (2) and a remote OpenAI-compatible engine (3). Nothing here contacts them.
func logsEngines(t *testing.T) http.Handler {
	t.Helper()
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	cfgs := []engine.Config{
		{ID: 1, Name: "studio", Type: engine.TypeOMLX, BaseURL: "http://127.0.0.1:1"},
		{ID: 2, Name: "images", Type: engine.TypeMfluxible, BaseURL: "http://127.0.0.1:2/v1"},
		{ID: 3, Name: "cloud", Type: engine.TypeOpenAICompat, BaseURL: "http://192.168.1.20:9000/v1"},
	}
	adapters := map[int]engine.Engine{}
	for _, c := range cfgs {
		adapters[c.ID] = engine.NewAdapter(c, 2)
	}
	useEngines(t, cfgs, adapters)
	_, r := oneServer(t)
	return r
}

func TestLogsPageListsEverySource(t *testing.T) {
	r := logsEngines(t)
	body := usageGet(t, r, "/admin/logs")
	var at []int
	for _, want := range []string{
		`<a href="/admin/logs?source=requests" class="view-tab" data-source="requests" aria-current="page">Requests</a>`,
		`<a href="/admin/logs?source=gateway" class="view-tab" data-source="gateway">Gateway</a>`,
		`<a href="/admin/logs?source=engine-1" class="view-tab" data-source="engine-1">studio</a>`,
		`<a href="/admin/logs?source=engine-2" class="view-tab" data-source="engine-2">images</a>`,
	} {
		i := strings.Index(body, want)
		if i < 0 {
			t.Errorf("no source %s", want)
		}
		at = append(at, i)
	}
	if !slices.IsSorted(at) {
		t.Errorf("sources out of order (requests, gateway, then the engine list): %v", at)
	}
	if strings.Contains(body, "source=engine-3") || strings.Contains(body, `data-source="engine-3"`) {
		t.Error("the remote engine is offered: its log is not on this Mac")
	}
	for _, want := range []string{`id="logs" data-source="requests"`, `href="/admin/export-logs"`, `form="reset-system-form"`,
		`placeholder="Filter: words, -exclude"`, `id="logs-follow" checked`} {
		if !strings.Contains(body, want) {
			t.Errorf("requests: no %s", want)
		}
	}

	body = usageGet(t, r, "/admin/logs?source=gateway")
	for _, want := range []string{`data-source="gateway" aria-current="page">Gateway</a>`, `href="/admin/logs/system/export"`, `id="logs-clear"`} {
		if !strings.Contains(body, want) {
			t.Errorf("gateway: no %s", want)
		}
	}

	body = usageGet(t, r, "/admin/logs?source=engine-1")
	for _, want := range []string{
		`data-source="engine-1" aria-current="page">studio</a>`,
		`id="logs" data-source="engine-1" data-engine-id="1"`,
		`id="logs-group"`, `href="/admin/engines/1/service/log/download"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("engine source: no %s", want)
		}
	}
	if strings.Contains(body, `href="/admin/export-logs"`) || strings.Contains(body, `id="logs-clear"`) {
		t.Error("the engine source shows another source's tools")
	}
}

func TestLogsPageFallsBackForAnUnknownSource(t *testing.T) {
	r := logsEngines(t)
	const flash = "There is no log for that engine on this Mac."
	for _, target := range []string{"/admin/logs?source=engine-99", "/admin/logs?source=engine-3", "/admin/logs?source=bogus"} {
		body := usageGet(t, r, target)
		if !strings.Contains(body, `data-source="requests" aria-current="page">Requests</a>`) || !strings.Contains(body, flash) {
			t.Errorf("%s: want Requests with the flash", target)
		}
	}
	if body := usageGet(t, r, "/admin/logs"); strings.Contains(body, flash) {
		t.Error("no source asked for, yet the flash shows")
	}
}

func TestLogsPageKeepsTheSearch(t *testing.T) {
	r := logsEngines(t)
	body := usageGet(t, r, "/admin/logs?q=req_0123456789abcdef&level=warning")
	for _, want := range []string{`id="logs-q" value="req_0123456789abcdef"`, `data-start-level="warning"`} {
		if !strings.Contains(body, want) {
			t.Errorf("no %s", want)
		}
	}
	if body := usageGet(t, r, "/admin/logs?level=loud"); !strings.Contains(body, `data-start-level=""`) {
		t.Error("an unknown level is passed on to the script")
	}
}

// The body's click handler takes the nearest [data-level] as a level
// button. When the card itself carried data-level, every click in it (a
// page button, a request row) became a click on the starting level: pages
// snapped back to 1 and rows never opened.
func TestLogsCardDoesNotLookLikeALevelButton(t *testing.T) {
	body := usageGet(t, logsEngines(t), "/admin/logs?level=warning")
	i := strings.Index(body, `id="logs"`)
	if i < 0 {
		t.Fatal("no logs card")
	}
	start := strings.LastIndex(body[:i], "<")
	tag := body[start : start+strings.Index(body[start:], ">")]
	if strings.Contains(tag, "data-level=") {
		t.Errorf("the logs card carries data-level: %s", tag)
	}
}

// A search the level hides is not "nothing matches": the walk found
// "Nothing matches req_…" over an All count of 1.
func TestLogsPageSaysWhenTheLevelHidesTheMatches(t *testing.T) {
	body := usageGet(t, logsEngines(t), "/admin/logs?q=req_0123456789abcdef&level=warning")
	if !strings.Contains(body, "Nothing at this level matches ") {
		t.Error("the empty text does not say the level hides what the search found")
	}
}
