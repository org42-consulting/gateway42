package web

import (
	"cmp"
	"errors"
	"gateway42/internal/engine"
	"gateway42/internal/omlx"
	"log/slog"
	"net/http"
	"slices"
	"time"
)

// The Engines page's Usage tab (phase 3 of the oMLX control plane): oMLX's
// own usage figures, by model, next to what went through gateway42.

// UsageView is the Usage tab's data.
type UsageView struct {
	Engine       string // the engine's name, for the link to the Usage page
	Range        string
	Ranges       []string
	U            *omlx.Usage
	Rows         []UsageModelRow
	Heat         []HeatViewRow
	Daily        []DailyViewRow
	State        string // "" ok, "off", "unavailable", "down", "auth"
	Err          string // the error behind State "down"
	ViaAvailable bool   // the range maps to a gateway42 request-log window
	CachedPct    int
}

// UsageModelRow is one model in the leaderboard. Via is gateway42's own
// token count for it in the same window, or "—".
type UsageModelRow struct {
	ID       string
	Requests int
	Tokens   int64
	SharePct int64
	Via      string
}

// HeatViewRow is one day of the hourly heatmap.
type HeatViewRow struct {
	Date  string
	Cells []HeatCell
}

// HeatCell is one hour, shaded by Bucket (0-4).
type HeatCell struct {
	Hour   int
	Tokens int64
	Bucket int
}

// DailyViewRow is one day of history; BarPct is its tokens against the
// busiest day.
type DailyViewRow struct {
	Date      string
	Requests  int
	Tokens    int64
	CachedPct int
	BarPct    int64
}

// heatBucket shades v by its share of the peak hour: 0 for none, then 1-4
// by quarter (rounded up), so the busiest hour is always 4.
func heatBucket(v, peak int64) int {
	if v <= 0 || peak <= 0 {
		return 0
	}
	return int(min((v*4+peak-1)/peak, 4))
}

// usageSince is the start of range rng as the request log stores times
// (RFC 3339, UTC), in oMLX's timezone loc. ok is false for "yesterday": the
// request log query has a start but no end.
func usageSince(rng string, now time.Time, loc *time.Location) (string, bool) {
	now = now.In(loc)
	var t time.Time
	switch rng {
	case "today":
		t = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	case "7d", "30d", "90d":
		days := map[string]int{"7d": 7, "30d": 30, "90d": 90}[rng]
		t = now.Add(-time.Duration(days) * 24 * time.Hour)
	case "month":
		t = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, loc)
	default:
		return "", false
	}
	return t.UTC().Format(time.RFC3339), true
}

func (ws *Server) usageView(r *http.Request, a *engine.OpenAICompatAdapter, rng string) UsageView {
	v := UsageView{Range: rng, Ranges: omlx.UsageRanges}
	u, err := omlx.GetUsage(r.Context(), a, rng)
	var ue *engine.UpstreamStatusError
	switch {
	case errors.As(err, &ue) && (ue.Status == 401 || ue.Status == 403):
		v.State = "auth"
		return v
	case errors.As(err, &ue) && ue.Status == 404:
		v.State = "unavailable"
		return v
	case err != nil:
		v.State, v.Err = "down", omlxErrMessage(err)
		return v
	case !u.Enabled:
		v.State = "off"
		return v
	case !u.Available:
		v.State = "unavailable"
		return v
	}
	v.U = &u
	v.CachedPct = int(u.Totals.CacheEfficiency*100 + 0.5)

	// gateway42's own tokens per model, through this engine, for the same window.
	var via map[string]int64
	loc := time.Local
	if l, err := time.LoadLocation(u.Timezone); err == nil && u.Timezone != "" {
		loc = l
	}
	if since, ok := usageSince(rng, time.Now(), loc); ok {
		var err error
		if via, err = ws.store.TokensByModel(since, a.Name()); err != nil {
			slog.Error("tokensByModel", "err", err, "range", rng, "engine", a.Name())
		} else {
			v.ViaAvailable = true
		}
	}

	for _, m := range u.Models {
		row := UsageModelRow{ID: m.ModelID, Requests: m.Requests, Tokens: m.TotalTokens,
			SharePct: pctOf(m.TotalTokens, u.Totals.TotalTokens), Via: "—"}
		if v.ViaAvailable {
			row.Via = humanNum(int(via[m.ModelID]))
		}
		v.Rows = append(v.Rows, row)
	}
	slices.SortStableFunc(v.Rows, func(a, b UsageModelRow) int { return cmp.Compare(b.Tokens, a.Tokens) })

	var peak int64
	for _, h := range u.Heatmap {
		for _, n := range h.Tokens {
			peak = max(peak, n)
		}
	}
	for _, h := range u.Heatmap {
		row := HeatViewRow{Date: h.Date}
		for hour, n := range h.Tokens {
			row.Cells = append(row.Cells, HeatCell{Hour: hour, Tokens: n, Bucket: heatBucket(n, peak)})
		}
		v.Heat = append(v.Heat, row)
	}

	var busiest int64
	for _, d := range u.Daily {
		busiest = max(busiest, d.TotalTokens)
	}
	for _, d := range u.Daily {
		v.Daily = append(v.Daily, DailyViewRow{Date: d.Date, Requests: d.Requests, Tokens: d.TotalTokens,
			CachedPct: int(d.CacheEfficiency*100 + 0.5), BarPct: pctOf(d.TotalTokens, busiest)})
	}
	return v
}

func (ws *Server) handleUsageTab(w http.ResponseWriter, r *http.Request) {
	data, ok := ws.enginesPageData(w, r, "usage")
	if !ok {
		return
	}
	// The page is only the shell; its script loads the figures from
	// handleUsageFragment, so a slow oMLX never holds up the page.
	if data.Selected != 0 && ws.engines.OMLXEngine(data.Selected) != nil {
		data.Usage = &UsageView{Range: omlx.NormalizeRange(r.URL.Query().Get("range")), Ranges: omlx.UsageRanges}
		if a := ws.engineAdapter(data.Selected); a != nil {
			data.Usage.Engine = a.Config().Name
		}
	}
	// An image engine's figures are gateway42's own request log: quick to
	// read, so they come with the page.
	if a := ws.engineAdapter(data.Selected); a != nil && engine.KindOf(a.Config().Type).Reader == engine.ReaderImage {
		data.Renders = ws.renderUsage(a.Config().Name, time.Now())
	}
	ws.renderPage(w, "engines", data)
}

// handleUsageFragment renders engine {id}'s usage for ?range=.
func (ws *Server) handleUsageFragment(w http.ResponseWriter, r *http.Request) {
	_, a, ok := ws.omlxTarget(w, r)
	if !ok {
		return
	}
	v := ws.usageView(r, a, omlx.NormalizeRange(r.URL.Query().Get("range")))
	ws.renderFragment(w, "usage-body", &v)
}
