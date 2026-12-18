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
