package web

import "strings"

// errorHints turn an engine's error into what to do about it. The first match
// wins, so the specific ones stand above the general: a lack of memory that
// arrives as a 500 is a lack of memory. Ported from omlx-manager.
var errorHints = []struct {
	any  []string // one of these, in lower case
	all  string   // and this; "" = nothing more
	hint string
}{
	{any: []string{"out of memory", "insufficient memory", "not enough memory", "memory limit", "failed to allocate",
		"cannot allocate", "kiogpu", "metal heap", "out of gpu memory"},
		hint: "The Mac is out of memory for models: unload another one, or load a smaller one."},
	{any: []string{"context length", "context_length", "maximum context", "context window", "too many tokens", "prompt is too long", "exceeds the model"},
		hint: "The prompt is longer than the model's context window: shorten it, or use a model with a larger one."},
	{any: []string{"model not found", "unknown model", "no such model", "model_not_found"}, hint: noSuchModel},
	{any: []string{"http 404"}, all: "model", hint: noSuchModel},
	// Above "timeout": a dial that times out is an unreachable server, not a
	// slow request.
	{any: []string{"connection refused", "no such host", "dial tcp", "network is unreachable", "connection reset", "broken pipe", "unexpected eof"},
		hint: "See at the top of the page whether it runs, and in Settings whether its address is right."},
	{any: []string{"timeout", "timed out", "deadline exceeded"},
		hint: "The request took too long. Loading a large model can take minutes; try again, or use a smaller one."},
	{any: []string{"http 500", "http 502", "http 503", "http 504", "internal server error"},
		hint: "oMLX failed on its side; its log says more (Host & logs, when it runs on this Mac)."},
}

const noSuchModel = "oMLX has no model with that name. Reload the page to see the ones it has."

// errorHint is what to do about an engine's error, "" when it is not
// recognised: no hint rather than a wrong one. A status counts as "http 500".
func errorHint(msg string) string {
	low := strings.ToLower(msg)
	for _, r := range errorHints {
		if !strings.Contains(low, r.all) {
			continue
		}
		for _, a := range r.any {
			if strings.Contains(low, a) {
				return r.hint
			}
		}
	}
	return ""
}

// saysWhatToDo: the error already ends in advice of its own.
func saysWhatToDo(msg string) bool {
	low := strings.ToLower(msg)
	return strings.Contains(low, "unload") || strings.Contains(low, "smaller model")
}
