package host

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
)

// LogGroup is a set of log entries that say the same apart from numbers, ids
// and times: "GET /v1/models → 401: API key required" eighty times is one
// group with a count. Ported from omlx-manager's logtail.
type LogGroup struct {
	Level        int
	Name, Logger string // the level as written; which part of oMLX
	First, Last  string // times of the first and the last entry
	Example      string // the last entry's message, numbers intact
	Count        int
}

// shapeIDs are UUIDs, as oMLX names its requests, and other long hex ids.
var (
	shapeIDs    = regexp.MustCompile(`\b[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}\b|\b[0-9a-fA-F]{8,}\b`)
	shapeDigits = regexp.MustCompile(`\d+`)
)

// logShape is a message with its ids and numbers as "#".
func logShape(msg string) string {
	s := shapeDigits.ReplaceAllString(shapeIDs.ReplaceAllString(msg, "#"), "#")
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 160 {
		s = string(r[:160])
	}
	return s
}

// GroupLog collects the entries at or above minLevel into groups, most
// frequent first, then the newest. Entries come in the log's order. Mask them
// first (MaskSecrets): the examples are shown.
func GroupLog(entries []LogEntry, minLevel int) []LogGroup {
	type key struct{ name, logger, shape string }
	at := map[key]int{}
	var out []LogGroup
	for _, e := range entries {
		if e.Level < minLevel || e.Name == "" { // "" = the tail of an entry cut off
			continue
		}
		k := key{e.Name, e.Logger, logShape(e.Msg)}
		i, ok := at[k]
		if !ok {
			i = len(out)
			at[k] = i
			out = append(out, LogGroup{Level: e.Level, Name: e.Name, Logger: e.Logger, First: e.Time})
		}
		g := &out[i]
		g.Count++
		g.Last, g.Example = e.Time, e.Msg
	}
	slices.SortStableFunc(out, func(a, b LogGroup) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(b.Last, a.Last))
	})
	return out
}

// Span is when the group was seen, to the second; the date is said once when
// it began and ended on the same day.
func (g LogGroup) Span() string {
	const seconds = len("2026-11-07 20:34:31")
	cut := func(s string) string { return s[:min(len(s), seconds)] }
	first, last := cut(g.First), cut(g.Last)
	if first == last {
		return last
	}
	day, _, _ := strings.Cut(first, " ")
	return first + " – " + strings.TrimPrefix(last, day+" ")
}

// statusCode finds an HTTP status standing alone: not part of a longer number,
// nor of one with a fraction or thousands ("0.401s", "1,401").
var statusCode = func() map[string]*regexp.Regexp {
	m := map[string]*regexp.Regexp{}
	for _, code := range []string{"401", "403", "404"} {
		m[code] = regexp.MustCompile(`(^|[^\d.,])` + code + `($|[^\d.,]|[.,]($|\D))`)
	}
	return m
}()

// Hint is what a repeated message usually means, "" when it is not recognised.
func (g LogGroup) Hint() string {
	low := strings.ToLower(g.Example)
	has := func(parts ...string) bool {
		return slices.ContainsFunc(parts, func(p string) bool { return strings.Contains(low, p) })
	}
	again := g.Count >= 3 // once is no pattern
	status := func(code string) bool { return again && statusCode[code].MatchString(low) }
	switch {
	case has("huggingface", "hugging face", "modelscope"):
		return "" // a download site, not this oMLX or a model on it
	case status("401"):
		return "An app keeps calling oMLX without a valid key. Find it and give it a key: Settings, Sub-keys."
	case status("403"):
		return "An app's key is not allowed to do what it asks."
	case status("404") && has("model"):
		return "An app keeps asking for a model that is not on this server."
	case status("404"):
		return "An app keeps calling an address this oMLX does not have."
	case has("prefill above", "context too large"):
		return "Prompts this long do not fit in the memory available. Have the app send less, or load a smaller model."
	case has("out of memory", "memory pressure"):
		return "Memory is tight: unload a model you are not using on the Models tab."
	case again && has("timeout", "timed out"):
		return "Requests keep taking too long. The Overview's \"Why is it slow?\" says what may be the cause."
	case has("deprecat"):
		return "An app uses something oMLX plans to remove."
	}
	return ""
}
