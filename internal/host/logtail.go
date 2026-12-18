package host

// The oMLX server log: read its end, group continuation lines with their
// entry, filter by level and text, and mask anything shaped like a key.
// Ported from omlx-manager's logtail. The log is plain text, one entry per
// line in the form
//
//	2026-11-07 20:34:31,334 - omlx.model_settings - INFO - message
//
// with tracebacks following their entry as continuation lines.

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"regexp"
	"strings"
)

// Levels in increasing severity. Unknown or missing levels rank as Info.
const (
	LevelDebug = iota
	LevelInfo
	LevelWarning
	LevelError
)

// LogEntry is one log record.
type LogEntry struct {
	Time   string // "2026-11-07 20:34:31,334"
	Logger string // "omlx.model_settings"
	Level  int
	Name   string // the level as written, upper case ("" for unparsed text)
	Msg    string
	Cont   []string // continuation lines (traceback, wrapped payload)
}

// Raw is the whole record as text, for searching.
func (e LogEntry) Raw() string {
	if len(e.Cont) == 0 {
		return e.Time + " " + e.Logger + " " + e.Name + " " + e.Msg
	}
	return e.Time + " " + e.Logger + " " + e.Name + " " + e.Msg + "\n" + strings.Join(e.Cont, "\n")
}

var header = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}(?:[,.]\d+)?) - (\S+) - (DEBUG|INFO|WARNING|WARN|ERROR|CRITICAL|FATAL) - (.*)$`)

// uvicornHeader is a line of uvicorn's own logger, as mfluxible writes it:
// a level and the message, no time.
var uvicornHeader = regexp.MustCompile(`^(DEBUG|INFO|WARNING|ERROR|CRITICAL):\s+(.*)$`)

func levelOf(name string) int {
	switch name {
	case "DEBUG":
		return LevelDebug
	case "WARNING", "WARN":
		return LevelWarning
	case "ERROR", "CRITICAL", "FATAL":
		return LevelError
	}
	return LevelInfo
}

// parseLog groups raw lines into entries. A line that is not a header belongs to
// the entry before it; lines before the first header (the tail may start
// mid-traceback) become one unparsed entry.
func parseLog(lines []string) []LogEntry {
	var out []LogEntry
	for _, l := range lines {
		l = strings.TrimRight(l, "\r")
		if m := header.FindStringSubmatch(l); m != nil {
			out = append(out, LogEntry{Time: m[1], Logger: m[2], Level: levelOf(m[3]), Name: m[3], Msg: m[4]})
			continue
		}
		if m := uvicornHeader.FindStringSubmatch(l); m != nil {
			out = append(out, LogEntry{Level: levelOf(m[1]), Name: m[1], Msg: m[2]})
			continue
		}
		if l == "" {
			continue
		}
		if len(out) == 0 {
			out = append(out, LogEntry{Level: LevelInfo, Msg: l})
			continue
		}
		last := &out[len(out)-1]
		last.Cont = append(last.Cont, l)
	}
	return out
}

// ReadLog returns the entries in the last maxBytes of the file, newest last. It
// never reads the whole file: the server log grows without bound.
func ReadLog(path string, maxBytes int64) ([]LogEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	start := int64(0)
	if st.Size() > maxBytes {
		start = st.Size() - maxBytes
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	if start > 0 {
		// We landed mid-line: drop the partial first line.
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			data = data[i+1:]
		}
	}
	var lines []string
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20) // a single very long line is fine
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	return parseLog(lines), sc.Err()
}

// Terms splits a log search into the words every match must hold (pos) and
// the ones it must not (neg). Words are space separated and lower-cased; a
// leading '-' excludes the rest of the word, and a lone '-' is a word. Every
// log search on the console reads its query through here.
func Terms(q string) (pos, neg []string) {
	for _, t := range strings.Fields(strings.ToLower(q)) {
		if strings.HasPrefix(t, "-") && len(t) > 1 {
			neg = append(neg, t[1:])
		} else {
			pos = append(pos, t)
		}
	}
	return pos, neg
}

// Matches reports whether text holds every word in pos and none in neg,
// ignoring case. The words are Terms' lower-cased ones.
func Matches(text string, pos, neg []string) bool {
	low := strings.ToLower(text)
	for _, t := range pos {
		if !strings.Contains(low, t) {
			return false
		}
	}
	for _, t := range neg {
		if strings.Contains(low, t) {
			return false
		}
	}
	return true
}

// FilterLog keeps the entries at or above minLevel that match every positive term
// and none of the negative ones (see Terms). Searching covers continuation
// lines too.
func FilterLog(entries []LogEntry, minLevel int, query string) []LogEntry {
	pos, neg := Terms(query)
	if minLevel <= LevelDebug && len(pos) == 0 && len(neg) == 0 {
		return entries
	}
	var out []LogEntry
	for _, e := range entries {
		if e.Level < minLevel {
			continue
		}
		if len(pos)+len(neg) > 0 && !Matches(e.Raw(), pos, neg) {
			continue
		}
		out = append(out, e)
	}
	return out
}

var keyLike = regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._~+/=-]{8,}|\bsk-[A-Za-z0-9_-]{8,}|\bomlx-[0-9a-f]{12,}`)

// MaskSecrets hides anything shaped like an API key or bearer token. Logs are shown
// and screenshotted; a credential that slipped into one should not travel.
func MaskSecrets(s string) string {
	return keyLike.ReplaceAllStringFunc(s, func(m string) string {
		low := strings.ToLower(m)
		if strings.HasPrefix(low, "bearer") {
			return m[:strings.IndexAny(m, " \t")+1] + "••••"
		}
		if i := strings.Index(m, "-"); i >= 0 {
			return m[:i+1] + "••••"
		}
		return "••••"
	})
}

// LevelName is the label for a minimum-level setting.
func LevelName(min int) string {
	return [...]string{"all", "info+", "warning+", "error"}[min]
}

// DropQuiet leaves out the info entries whose message quiet matches and that
// carry no lines of their own (a progress bar under a status check stays), and
// counts them. A nil quiet keeps everything.
func DropQuiet(entries []LogEntry, quiet *regexp.Regexp) ([]LogEntry, int) {
	if quiet == nil {
		return entries, 0
	}
	kept := entries[:0:0]
	for _, e := range entries {
		if e.Level == LevelInfo && len(e.Cont) == 0 && quiet.MatchString(e.Msg) {
			continue
		}
		kept = append(kept, e)
	}
	return kept, len(entries) - len(kept)
}
