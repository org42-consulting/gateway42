package omlx

import (
	"net/http"
	"testing"
)

const usageJSON = `{"range":"30d","start":"2026-11-03","end":"2026-12-03","timezone":"Europe/Amsterdam","retention_days":30,
	"enabled":true,"available":true,
	"totals":{"requests":433,"prompt_tokens":74532431,"completion_tokens":88089,"cached_tokens":73827251,"total_tokens":74620520,
		"cache_efficiency":0.99,"generation_tps":52.8,"prefill_tps":266.2,"average_request_seconds":9.97},
	"models":[{"model_id":"Inkling","requests":420,"total_tokens":74610370},{"model_id":"gemma","requests":13,"total_tokens":10150}],
	"heatmap":[{"date":"2026-12-03","tokens":[0,0,0,0,0,0,0,0,0,10,0,0,0,0,0,0,0,0,0,0,0,0,0,0]}],
	"daily":[{"date":"2026-11-27"},{"date":"2026-11-28"},{"date":"2026-11-29"},{"date":"2026-11-30"},{"date":"2026-12-01"},{"date":"2026-12-02"},{"date":"2026-12-03","requests":5}]}`

func TestGetUsage(t *testing.T) {
	f := newFake(t)
	var query string
	f.override["/admin/api/usage"] = func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		w.Write([]byte(usageJSON))
	}
	u, err := GetUsage(t.Context(), adapter(f, testKey), "30d")
	if err != nil {
		t.Fatal(err)
	}
	if query != "include_details=true&range=30d" && query != "range=30d&include_details=true" {
		t.Errorf("query = %q", query)
	}
	if u.Totals.CacheEfficiency != 0.99 || u.Totals.Requests != 433 || len(u.Models) != 2 || len(u.Daily) != 7 || u.RetentionDays != 30 {
		t.Errorf("usage = %+v", u)
	}
	if !u.Enabled || !u.Available || u.Models[0].ModelID != "Inkling" || len(u.Heatmap[0].Tokens) != 24 {
		t.Errorf("usage flags/models = %+v", u)
	}
}

func TestGetUsageEnabledDefault(t *testing.T) {
	for body, want := range map[string]bool{`{"available":true}`: true, `{"enabled":false,"available":true}`: false} {
		f := newFake(t)
		f.override["/admin/api/usage"] = func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(body)) }
		u, err := GetUsage(t.Context(), adapter(f, testKey), "7d")
		if err != nil || u.Enabled != want {
			t.Errorf("%s: Enabled = %v (err %v), want %v", body, u.Enabled, err, want)
		}
	}
}

func TestNormalizeRange(t *testing.T) {
	for in, want := range map[string]string{"30d": "30d", "today": "today", "month": "month", "": "7d", "1y": "7d"} {
		if got := NormalizeRange(in); got != want {
			t.Errorf("NormalizeRange(%q) = %q, want %q", in, got, want)
		}
	}
}
