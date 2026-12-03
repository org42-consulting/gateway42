package host

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sampleLog = `2026-11-07 20:10:05,298 - omlx.server - WARNING - GET /v1/models → 401: API key required
2026-11-07 20:21:00,001 - omlx.engine - INFO - Loading model 'Qwen3'
2026-11-07 20:21:09,500 - omlx.engine - ERROR - Load failed for 'Qwen3'
Traceback (most recent call last):
  File "engine.py", line 10, in load
RuntimeError: [metal::malloc] out of memory
2026-11-07 20:21:10,000 - omlx.server - INFO - request 7f3a done
2026-11-07 20:21:11,000 - omlx.server - DEBUG - cache probe
`

func parsed() []LogEntry { return parseLog(strings.Split(strings.TrimRight(sampleLog, "\n"), "\n")) }

func TestParseGroupsTracebackWithItsError(t *testing.T) {
	es := parsed()
	if len(es) != 5 {
		t.Fatalf("want 5 entries, got %d: %+v", len(es), es)
	}
	e := es[2]
	if e.Level != LevelError || e.Logger != "omlx.engine" || e.Time != "2026-11-07 20:21:09,500" {
		t.Errorf("header not parsed: %+v", e)
	}
	if len(e.Cont) != 3 || !strings.Contains(e.Cont[2], "out of memory") {
		t.Errorf("the traceback must stay with its ERROR: %+v", e.Cont)
	}
	if es[0].Level != LevelWarning || es[4].Level != LevelDebug {
		t.Errorf("levels wrong: %v %v", es[0].Level, es[4].Level)
	}
}

func TestParseTailStartingMidTraceback(t *testing.T) {
	es := parseLog([]string{"  File \"x.py\", line 3", "ValueError: boom", "2026-11-07 20:00:00,000 - a - INFO - fine"})
	if len(es) != 2 || es[0].Name != "" || es[0].Msg == "" || es[1].Name != "INFO" {
		t.Fatalf("orphan lines should become one unparsed entry, got %+v", es)
	}
}

func TestParseOddInput(t *testing.T) {
	for _, in := range [][]string{nil, {""}, {"", "   "}} {
		if got := parseLog(in); len(got) > 1 {
			t.Errorf("parseLog(%q) = %+v", in, got)
		}
	}
	e := parseLog([]string{"2026-11-07 20:00:00 - a - WARN - w"})[0]
	if e.Level != LevelWarning || e.Name != "WARN" {
		t.Errorf("WARN is a warning: %+v", e)
	}
	if parseLog([]string{"2026-11-07 20:00:00,1 - a - CRITICAL - c"})[0].Level != LevelError {
		t.Error("CRITICAL ranks as an error")
	}
}

func TestFilterByLevel(t *testing.T) {
	es := parsed()
	if got := FilterLog(es, LevelDebug, ""); len(got) != 5 {
		t.Errorf("all: %d", len(got))
	}
	if got := FilterLog(es, LevelInfo, ""); len(got) != 4 {
		t.Errorf("info+: %d", len(got))
	}
	if got := FilterLog(es, LevelWarning, ""); len(got) != 2 {
		t.Errorf("warning+: %d", len(got))
	}
	if got := FilterLog(es, LevelError, ""); len(got) != 1 || got[0].Level != LevelError {
		t.Errorf("error: %+v", got)
	}
}

func TestFilterByText(t *testing.T) {
	es := parsed()
	if got := FilterLog(es, LevelDebug, "QWEN3"); len(got) != 2 {
		t.Errorf("case-insensitive match on the message: %d", len(got))
	}
	// Searching reaches into the traceback, so the ERROR that explains it is kept.
	if got := FilterLog(es, LevelDebug, "metal::malloc"); len(got) != 1 || got[0].Level != LevelError {
		t.Errorf("a term inside the traceback should find its entry: %+v", got)
	}
	if got := FilterLog(es, LevelDebug, "qwen3 failed"); len(got) != 1 {
		t.Errorf("terms are ANDed: %d", len(got))
	}
	if got := FilterLog(es, LevelDebug, "omlx.server -request"); len(got) != 2 { // WARNING + DEBUG, not the request line
		t.Errorf("a leading - excludes: %d %+v", len(got), got)
	}
	if got := FilterLog(es, LevelWarning, "qwen3"); len(got) != 1 {
		t.Errorf("level and text combine: %d", len(got))
	}
	if got := FilterLog(es, LevelDebug, "-"); len(got) != 0 && len(got) != 5 {
		t.Errorf("a lone - is a plain term, not an empty exclusion")
	}
	if got := FilterLog(es, LevelDebug, "zzz-not-there"); len(got) != 0 {
		t.Errorf("no match should be empty, got %d", len(got))
	}
}

func TestReadOnlyTheEndOfALargeFile(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 20000; i++ {
		fmt.Fprintf(&b, "2026-11-07 20:00:00,%03d - omlx.x - INFO - line number %d\n", i%1000, i)
	}
	path := filepath.Join(t.TempDir(), "big.log")
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	es, err := ReadLog(path, 4096)
	if err != nil {
		t.Fatal(err)
	}
	if len(es) == 0 || len(es) > 100 {
		t.Fatalf("should read only the tail, got %d entries", len(es))
	}
	last := es[len(es)-1]
	if !strings.HasSuffix(last.Msg, "line number 19999") {
		t.Errorf("the newest line must be last: %q", last.Msg)
	}
	// The partial line at the seek point is dropped, not shown mangled.
	if first := es[0]; first.Name != "INFO" || !strings.HasPrefix(first.Msg, "line number ") {
		t.Errorf("the first entry must be whole: %+v", first)
	}
}

func TestReadSmallFileAndErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.log")
	os.WriteFile(path, []byte(sampleLog), 0o600)
	es, err := ReadLog(path, 1<<20)
	if err != nil || len(es) != 5 {
		t.Fatalf("whole small file: %d entries, %v", len(es), err)
	}
	if _, err := ReadLog(filepath.Join(t.TempDir(), "missing.log"), 100); err == nil {
		t.Error("a missing file is an error")
	}
	empty := filepath.Join(t.TempDir(), "e.log")
	os.WriteFile(empty, nil, 0o600)
	if es, err := ReadLog(empty, 100); err != nil || len(es) != 0 {
		t.Errorf("empty file: %v %v", es, err)
	}
}

func TestMaskHidesCredentials(t *testing.T) {
	cases := map[string]string{
		"Authorization: Bearer sk-omlx-abcdef0123456789":       "Authorization: Bearer ••••",
		"key sk-omlx-FAKEFAKEFAKE0123456789 used":              "key sk-•••• used",
		"sub-key omlx-0123456789abcdef created":                "sub-key omlx-•••• created",
		"nothing sensitive: model omlx-core loaded, 8000 port": "nothing sensitive: model omlx-core loaded, 8000 port",
		"short sk-abc stays":                                   "short sk-abc stays",
	}
	for in, want := range cases {
		if got := MaskSecrets(in); got != want {
			t.Errorf("MaskSecrets(%q)\n got  %q\n want %q", in, got, want)
		}
	}
}

func TestLevelName(t *testing.T) {
	for i, want := range []string{"all", "info+", "warning+", "error"} {
		if LevelName(i) != want {
			t.Errorf("LevelName(%d) = %q", i, LevelName(i))
		}
	}
}
