package api

import (
	"gateway42/internal/store"
	"slices"
	"testing"
)

// The Usage page counts store.UsagePaths; a path the gateway relays but the
// list misses would be traffic the page never shows.
func TestUsageCountsEveryRelayedPath(t *testing.T) {
	for _, p := range append([]string{"/v1/chat/completions", "/v1/messages", "/v1/embeddings"}, passthroughPaths...) {
		if !slices.Contains(store.UsagePaths, p) {
			t.Errorf("%s is relayed but not in store.UsagePaths", p)
		}
	}
}
