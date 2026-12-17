package host

import (
	"fmt"
	"strings"
	"testing"
)

func logEntry(level int, name, logger, msg, at string) LogEntry {
	return LogEntry{Time: at, Logger: logger, Level: level, Name: name, Msg: msg}
}

func TestNormalizeGroupKeepsTheShape(t *testing.T) {
	for in, want := range map[string]string{
		"GET /v1/models → 401: API key required":                               "GET /v#/models → #: API key required",
		"request 7f3a9c2e1b done in 1234 ms":                                   "request # done in # ms",
		"  lots   of   space  ":                                                "lots of space",
		"Preflight rejected (request_id=3f2b8c1e-9a4d-4e7f-b6c5-0d1e2f3a4b5c)": "Preflight rejected (request_id=#)",
		"abort 3F2B8C1E-9A4D-4E7F-B6C5-0D1E2F3A4B5C after 12 s":                "abort # after # s",
		"Updated settings for model 'Qwen3-8B-4bit'":                           "Updated settings for model 'Qwen#-#B-#bit'",
	} {
		if got := logShape(in); got != want {
			t.Errorf("logShape(%q) = %q, want %q", in, got, want)
		}
	}
	if long := logShape(strings.Repeat("wörd ", 100)); len([]rune(long)) > 160 {
		t.Errorf("long messages are cut: %d", len([]rune(long)))
	}
}

func TestGroupLogCountsAndOrders(t *testing.T) {
	var es []LogEntry
	for i := range 5 {
		es = append(es, logEntry(LevelWarning, "WARNING", "omlx.server", "GET /v1/models → 401: API key required", fmt.Sprintf("2026-11-07 20:%02d:00,001", i)))
	}
	es = append(es,
		logEntry(LevelError, "ERROR", "omlx.engine", "Load failed for model 7", "2026-11-07 20:10:00,001"),
		logEntry(LevelError, "ERROR", "omlx.engine", "Load failed for model 9", "2026-11-07 20:11:00,001"), // the same, apart from a number
		logEntry(LevelInfo, "INFO", "omlx.server", "request done", "2026-11-07 20:12:00,001"),
		logEntry(LevelWarning, "WARNING", "omlx.server", "older oddity", "2026-11-07 20:13:00,001"),
		logEntry(LevelWarning, "WARNING", "omlx.server", "newer oddity", "2026-11-07 20:14:00,001"),
		LogEntry{Level: LevelInfo, Msg: "the end of a traceback"}, // no header: not an entry of its own
	)
	gs := GroupLog(es, LevelWarning)
	if len(gs) != 4 {
		t.Fatalf("groups = %+v, want the 401s, the load failures and two oddities", gs)
	}
	if gs[0].Count != 5 || !strings.Contains(gs[0].Example, "401") {
		t.Errorf("most frequent first: %+v", gs[0])
	}
	if g := gs[1]; g.Count != 2 || g.Name != "ERROR" || g.Level != LevelError || g.Logger != "omlx.engine" ||
		g.First != "2026-11-07 20:10:00,001" || g.Last != "2026-11-07 20:11:00,001" || g.Example != "Load failed for model 9" {
		t.Errorf("load failures = %+v", g)
	}
	if gs[2].Example != "newer oddity" {
		t.Errorf("equal counts: the newest first, got %q", gs[2].Example)
	}
	if all := GroupLog(es, LevelDebug); len(all) != 5 {
		t.Errorf("with the info line: %d groups, want 5", len(all))
	}
}

// oMLX names a request by a UUID. Its short middle parts mix letters and
// digits in a different way each time.
func TestGroupLogSeesThroughRequestIDs(t *testing.T) {
	var es []LogEntry
	for _, id := range []string{"3f2b8c1e-9a4d-4e7f-b6c5-0d1e2f3a4b5c", "a1b2c3d4-e5f6-4a7b-8c9d-e0f1a2b3c4d5", "00000000-1111-4222-9333-444444444444"} {
		es = append(es, logEntry(LevelWarning, "WARNING", "omlx.scheduler", "Preflight rejected: 103.8GB > 103.6GB (request_id="+id+")", "t"))
	}
	if gs := GroupLog(es, LevelWarning); len(gs) != 1 || gs[0].Count != 3 {
		t.Errorf("groups = %+v, want one of 3", gs)
	}
}

func TestGroupLogKeepsLevelsAndLoggersApart(t *testing.T) {
	es := []LogEntry{
		logEntry(LevelWarning, "WARNING", "a", "disk slow", "t1"),
		logEntry(LevelError, "ERROR", "a", "disk slow", "t2"),
		logEntry(LevelWarning, "WARNING", "b", "disk slow", "t3"),
	}
	if gs := GroupLog(es, LevelDebug); len(gs) != 3 {
		t.Errorf("groups = %+v, want 3", gs)
	}
}

func TestGroupHint(t *testing.T) {
	for _, c := range []struct {
		msg   string
		count int
		want  string
	}{
		{"GET /v1/models → 401: API key required", 5, "without a valid key"},
		{"GET /v1/models → 401: API key required", 1, ""}, // once is no pattern
		{"POST /v1/chat → 403: forbidden", 4, "not allowed"},
		{"POST /v1/chat → 404: model 'x' not found", 3, "not on this server"},
		{"GET /v2/thing → 404: not found", 3, "does not have"},
		{"Prefill above max_bytes at 163840 tokens: 103.8GB > 103.6GB (ceiling: 109.0GB)", 41, "do not fit in the memory"},
		{"[guard:external] context too large at progress=6144 kv_len=100352", 1, "do not fit in the memory"},
		{"Metal out of memory allocating", 1, "Memory is tight"},
		{"Memory pressure level: ok -> soft", 1, "Memory is tight"},
		{"request timed out after 30s", 4, "taking too long"},
		{"this API is deprecated", 1, "plans to remove"},
		{"something ordinary happened", 9, ""},
		{"HuggingFace API request timed out", 9, ""}, // not a request to a model
		{"HEAD https://huggingface.co/api/models/x → 401: Unauthorized", 9, ""},
		{"prefilled 14012 tokens", 9, ""}, // a 401 inside a longer number is not a 401
		{"done in 0.401s", 9, ""},
		{"read 1,401 tokens", 9, ""},
	} {
		got := LogGroup{Example: c.msg, Count: c.count}.Hint()
		if c.want == "" && got != "" || !strings.Contains(got, c.want) {
			t.Errorf("Hint(%q ×%d) = %q, want it to contain %q", c.msg, c.count, got, c.want)
		}
	}
}

func TestGroupSpan(t *testing.T) {
	for want, g := range map[string]LogGroup{
		"2026-11-07 20:10:00":                       {First: "2026-11-07 20:10:00,001", Last: "2026-11-07 20:10:00,900"},
		"2026-11-07 20:10:00 – 21:11:00":            {First: "2026-11-07 20:10:00,001", Last: "2026-11-07 21:11:00,001"},
		"2026-11-06 20:10:00 – 2026-11-07 08:00:00": {First: "2026-11-06 20:10:00", Last: "2026-11-07 08:00:00"},
	} {
		if got := g.Span(); got != want {
			t.Errorf("Span = %q, want %q", got, want)
		}
	}
}
