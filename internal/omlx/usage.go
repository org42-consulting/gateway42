package omlx

import (
	"context"
	"encoding/json"
	"gateway42/internal/engine"
	"net/http"
	"net/url"
	"slices"
)

// UsageRanges are the ranges /admin/api/usage accepts, in display order.
var UsageRanges = []string{"today", "yesterday", "7d", "30d", "90d", "month"}

// NormalizeRange returns r when oMLX accepts it, else "7d".
func NormalizeRange(r string) string {
	if slices.Contains(UsageRanges, r) {
		return r
	}
	return "7d"
}

// GetUsage reads oMLX's usage statistics for range rng (see UsageRanges).
func GetUsage(ctx context.Context, a *engine.OpenAICompatAdapter, rng string) (Usage, error) {
	ctx, cancel := bounded(ctx)
	defer cancel()
	// include_details must be a real boolean: an empty value is a 422.
	q := url.Values{"range": {NormalizeRange(rng)}, "include_details": {"true"}}
	var u Usage
	err := engine.OMLXJSON(ctx, a, http.MethodGet, "/admin/api/usage?"+q.Encode(), nil, &u)
	return u, err
}

// UnmarshalJSON defaults Enabled to true: an oMLX that predates the field
// always collected usage.
func (u *Usage) UnmarshalJSON(b []byte) error {
	type plain Usage
	aux := struct {
		*plain
		Enabled *bool `json:"enabled"`
	}{plain: (*plain)(u)}
	if err := json.Unmarshal(b, &aux); err != nil {
		return err
	}
	u.Enabled = aux.Enabled == nil || *aux.Enabled
	return nil
}
