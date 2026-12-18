package web

// The Usage page and its CSV: traffic through gateway42, read from the request
// log on the reader pool. The figures are built in usage_page.go.

import (
	"encoding/csv"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"
)

// UsagePageData is the Usage page.
type UsagePageData struct {
	BaseData
	UsagePage
	Err string // the request log could not be read
}

// readUsage reads everything the page and the CSV are built from.
func (ws *Server) readUsage(f UsageFilter, now time.Time, loc *time.Location) (usageInput, error) {
	span := usageSpanFor(f.Period, now, loc)
	in := usageInput{Filter: f, Span: span, Loc: loc}
	var err error
	if in.Hours, err = ws.store.UsageHours(span.From, span.To); err != nil {
		return in, err
	}
	if in.PrevHours, err = ws.store.UsageHours(span.PrevFrom, span.PrevTo); err != nil {
		return in, err
	}
	// Refusals are counted per hour: read the hour the period starts in too.
	if in.Refused, err = ws.store.RateLimitedHours(span.From.Truncate(time.Hour), span.To); err != nil {
		return in, err
	}
	if in.Speed, err = ws.store.SpeedSamples(span.From, span.To, f.Scope); err != nil {
		return in, err
	}
	in.Oldest, in.HasOldest, err = ws.store.OldestRequestLog()
	return in, err
}

func (ws *Server) handleUsagePage(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if !ws.requirePasswordChanged(w, r) {
		return
	}
	f := usageFilterFrom(r.URL.Query())
	in, err := ws.readUsage(f, time.Now(), time.Local)
	d := UsagePageData{BaseData: ws.newBaseData(w, r)}
	if err != nil {
		slog.Error("usage page: reading the request log", "err", err)
		d.Err = "Cannot read the request log: " + err.Error()
		in = usageInput{Filter: f, Span: in.Span, Loc: time.Local}
	}
	d.UsagePage = buildUsagePage(in)
	ws.renderPage(w, "usage", d)
}

// usageCSVHeader is the CSV's first line.
var usageCSVHeader = []string{"day", "client", "model", "engine", "requests", "renders", "input_tokens",
	"output_tokens", "unreported", "failed", "refused_quota", "refused_rate_limit"}

// csvSafe keeps a spreadsheet from running a cell as a formula. Model names,
// User-Agents and prompts come from API callers, so a cell starting with =,
// +, -, @, a tab or a carriage return gets a leading apostrophe. Every CSV
// the console writes passes its text cells through it.
func csvSafe(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

func (ws *Server) handleUsageCSV(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	f := usageFilterFrom(r.URL.Query())
	now := time.Now()
	in, err := ws.readUsage(f, now, time.Local)
	if err != nil {
		slog.Error("usage CSV: reading the request log", "err", err)
		http.Error(w, "Cannot read the request log", http.StatusInternalServerError)
		return
	}

	type key struct{ day, client, model, engine string }
	// requests, renders, input, output, unreported, failed, quota, rate limit
	agg := map[key]*[8]int64{}
	row := func(k key) *[8]int64 {
		if agg[k] == nil {
			agg[k] = &[8]int64{}
		}
		return agg[k]
	}
	for _, h := range in.Hours {
		if !f.matches(h) {
			continue
		}
		v := row(key{h.Hour.In(time.Local).Format("2006-01-02"), h.Client, h.Model, h.Engine})
		v[0] += int64(h.Requests)
		v[1] += int64(h.Renders)
		v[2] += h.InTokens
		v[3] += h.OutTokens
		v[4] += int64(h.Unreported)
		v[5] += int64(h.Failed)
		v[6] += int64(h.RefusedQuota)
	}
	if f.Scope.Model == "" && f.Scope.Engine == "" {
		for _, rh := range in.Refused {
			if refusalInSpan(rh, in) {
				row(key{rh.Hour.In(time.Local).Format("2006-01-02"), rh.Client, "", ""})[7] += int64(rh.N)
			}
		}
	}
	keys := make([]key, 0, len(agg))
	for k := range agg {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.day != b.day {
			return a.day < b.day
		}
		if a.client != b.client {
			return a.client < b.client
		}
		if a.model != b.model {
			return a.model < b.model
		}
		return a.engine < b.engine
	})

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="gateway42-usage-%s-%s.csv"`,
		f.Period, now.In(time.Local).Format("20060102")))
	w.Header().Set("Cache-Control", "no-store")
	cw := csv.NewWriter(w)
	_ = cw.Write(usageCSVHeader)
	for _, k := range keys {
		v := agg[k]
		rec := []string{k.day, csvSafe(k.client), csvSafe(k.model), csvSafe(k.engine)}
		for _, n := range v {
			rec = append(rec, fmt.Sprint(n))
		}
		_ = cw.Write(rec)
	}
	cw.Flush()
}

// quotaResetLocal is the local clock time of midnight UTC, when a day's
// quota starts again.
func quotaResetLocal(now time.Time, loc *time.Location) string {
	next := now.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
	return next.In(loc).Format("15:04")
}
