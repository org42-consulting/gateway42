package web

// The Usage page's figures, built from the store's hourly aggregates. Nothing
// here reads the store or the clock: the handler passes the rows and the time
// in, so every figure is testable with fixed input (usage_page_test.go).

import (
	"fmt"
	"gateway42/internal/store"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// usagePeriods are the page's periods, in the order the selector shows them.
var usagePeriods = []struct{ Key, Label string }{
	{"today", "Today"}, {"24h", "24 hours"}, {"7d", "7 days"}, {"30d", "30 days"},
}

const usagePeriodDefault = "7d"

// usageLeaderRows is how many rows a leaderboard shows before folding the rest
// into one "Other" row.
const usageLeaderRows = 20

// usageP95Min is the fewest values a p95 is shown from: below it the 95th
// percentile is one of the last few requests, not a tail.
const usageP95Min = 20

// UsageFilter is what the page shows: a period and an optional scope.
type UsageFilter struct {
	Period string // "today", "24h", "7d" or "30d"
	Scope  store.UsageScope
}

func usageFilterFrom(q url.Values) UsageFilter {
	f := UsageFilter{Period: usagePeriodDefault, Scope: store.UsageScope{
		Client: strings.TrimSpace(q.Get("client")),
		Model:  strings.TrimSpace(q.Get("model")),
		Engine: strings.TrimSpace(q.Get("engine")),
	}}
	for _, p := range usagePeriods {
		if q.Get("period") == p.Key {
			f.Period = p.Key
		}
	}
	return f
}

// query is the filter as URL parameters, with period overridden when set.
func (f UsageFilter) query(period string) string {
	v := url.Values{}
	if period == "" {
		period = f.Period
	}
	v.Set("period", period)
	if f.Scope.Client != "" {
		v.Set("client", f.Scope.Client)
	}
	if f.Scope.Model != "" {
		v.Set("model", f.Scope.Model)
	}
	if f.Scope.Engine != "" {
		v.Set("engine", f.Scope.Engine)
	}
	return v.Encode()
}

// usageSpan is a period in time: the span shown, the span it is compared with,
// and the local days the heatmap has a row for.
type usageSpan struct {
	From, To, PrevFrom, PrevTo time.Time
	Days                       []time.Time // local midnights, oldest first
}

func localMidnight(t time.Time, loc *time.Location) time.Time {
	t = t.In(loc)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
}

// usageSpanFor places a period at now. Days start at local midnight; 7 and 30
// days are calendar days including today, and each earlier span is the same
// span one period back, so a part day compares with the same part day.
func usageSpanFor(period string, now time.Time, loc *time.Location) usageSpan {
	now = now.In(loc)
	midnight := localMidnight(now, loc)
	var s usageSpan
	switch period {
	case "today":
		s = usageSpan{From: midnight, To: now, PrevFrom: midnight.AddDate(0, 0, -1), PrevTo: now.AddDate(0, 0, -1)}
	case "24h":
		s = usageSpan{From: now.Add(-24 * time.Hour), To: now, PrevFrom: now.Add(-48 * time.Hour), PrevTo: now.Add(-24 * time.Hour)}
	case "30d":
		from := midnight.AddDate(0, 0, -29)
		s = usageSpan{From: from, To: now, PrevFrom: from.AddDate(0, 0, -30), PrevTo: now.AddDate(0, 0, -30)}
	default: // 7d
		from := midnight.AddDate(0, 0, -6)
		s = usageSpan{From: from, To: now, PrevFrom: from.AddDate(0, 0, -7), PrevTo: now.AddDate(0, 0, -7)}
	}
	for d := localMidnight(s.From, loc); !d.After(midnight); d = d.AddDate(0, 0, 1) {
		s.Days = append(s.Days, d)
	}
	return s
}

// usageInput is everything the page is built from.
type usageInput struct {
	Filter    UsageFilter
	Span      usageSpan
	Loc       *time.Location
	Hours     []store.UsageHour   // [From, To), every scope
	PrevHours []store.UsageHour   // [PrevFrom, PrevTo), every scope
	Refused   []store.RefusalHour // the hours overlapping [From, To)
	Speed     []store.SpeedSample // [From, To), scoped
	Oldest    time.Time
	HasOldest bool
}

// UsagePage is what the template shows.
type UsagePage struct {
	Filter                      UsageFilter
	Periods                     []PeriodLink
	CSVHref                     string
	Range                       string // "Sat 12 Dec 00:00 – now"
	Compare                     string // what the changes compare with, or why none is shown
	Clients, Models, Engines    []string
	Tiles                       []UsageTile
	Heat                        UsageHeatmap
	ByClient, ByModel, ByEngine []Leader
	Speed                       []SpeedRow
	Outcomes                    []OutcomeRow
	Empty                       bool
}

// PeriodLink is one choice in the period selector.
type PeriodLink struct {
	Key, Label, Href string
	Current          bool
}

// UsageTile is one total; Change is empty when no comparison is shown.
type UsageTile struct{ Label, Value, Change, Hint string }

// UsageHeatmap is the hour-by-day chart, on a log scale.
type UsageHeatmap struct {
	Measure string // "tokens" or "requests"
	Hours   []string
	Rows    []UsageHeatRow
	Legend  string
}

// UsageHeatRow is one local day.
type UsageHeatRow struct {
	Day   string // "Thu 18"
	Cells []UsageHeatCell
}

// UsageHeatCell is one local hour; Class is hm-0..hm-7, or hm-out outside the
// period (and for the hour a clock change skips).
type UsageHeatCell struct{ Class, Title string }

// Leader is one row of a leaderboard.
type Leader struct {
	Name                                           string
	Requests, Renders, Failed, Refused, Unreported int
	In, Out                                        int64
	Bar                                            string
}

// SpeedRow is one model's speed; every figure is preformatted, "—" when the
// period has too few requests for it.
type SpeedRow struct{ Model, N, TTFT50, TTFT95, TPS50, Dur50, Dur95 string }

// OutcomeRow is one way requests ended.
type OutcomeRow struct{ Label, N, Share, Note string }

func (f UsageFilter) matches(h store.UsageHour) bool {
	return (f.Scope.Client == "" || h.Client == f.Scope.Client) &&
		(f.Scope.Model == "" || h.Model == f.Scope.Model) &&
		(f.Scope.Engine == "" || h.Engine == f.Scope.Engine)
}

// usageSum is a scope's totals over a span.
type usageSum struct {
	Requests, Renders, Unreported                       int
	Completed, CutShort, Failed, RefusedQuota, Rejected int
	In, Out                                             int64
}

func (u *usageSum) add(h store.UsageHour) {
	u.Requests += h.Requests
	u.Renders += h.Renders
	u.Unreported += h.Unreported
	u.Completed += h.Completed
	u.CutShort += h.CutShort
	u.Failed += h.Failed
	u.RefusedQuota += h.RefusedQuota
	u.Rejected += h.Rejected
	u.In += h.InTokens
	u.Out += h.OutTokens
}

func buildUsagePage(in usageInput) UsagePage {
	f, span := in.Filter, in.Span
	p := UsagePage{Filter: f, CSVHref: "/admin/usage.csv?" + f.query("")}
	for _, per := range usagePeriods {
		p.Periods = append(p.Periods, PeriodLink{Key: per.Key, Label: per.Label,
			Href: "/admin/usage?" + f.query(per.Key), Current: per.Key == f.Period})
	}
	p.Range = span.From.In(in.Loc).Format("Mon 2 Jan 15:04") + " – now"
	p.Clients, p.Models, p.Engines = usageOptions(in)

	var cur, prev usageSum
	var scoped []store.UsageHour
	for _, h := range in.Hours {
		if f.matches(h) {
			cur.add(h)
			scoped = append(scoped, h)
		}
	}
	for _, h := range in.PrevHours {
		if f.matches(h) {
			prev.add(h)
		}
	}
	rateLimited := usageRefusals(in)
	perModel := f.Scope.Model != "" || f.Scope.Engine != ""

	comparable := in.HasOldest && !in.Oldest.After(span.PrevFrom)
	prevRange := span.PrevFrom.In(in.Loc).Format("Mon 2 Jan 15:04") + " – " + span.PrevTo.In(in.Loc).Format("Mon 2 Jan 15:04")
	if comparable {
		p.Compare = "Changes compare with " + prevRange + "."
	} else {
		p.Compare = "No change is shown: the request log does not reach back to " +
			span.PrevFrom.In(in.Loc).Format("Mon 2 Jan 15:04") + "."
	}
	change := func(c, b int64) string { return usageChange(c, b, comparable) }
	p.Tiles = []UsageTile{
		{Label: "Requests", Value: humanNum(cur.Requests), Change: change(int64(cur.Requests), int64(prev.Requests))},
		{Label: "Input tokens", Value: humanNum64(cur.In), Change: change(cur.In, prev.In)},
		{Label: "Output tokens", Value: humanNum64(cur.Out), Change: change(cur.Out, prev.Out)},
		{Label: "Renders", Value: humanNum(cur.Renders), Change: change(int64(cur.Renders), int64(prev.Renders))},
		{Label: "Failed", Value: humanNum(cur.Failed), Change: change(int64(cur.Failed), int64(prev.Failed))},
		{Label: "Unreported", Value: humanNum(cur.Unreported), Change: change(int64(cur.Unreported), int64(prev.Unreported)),
			Hint: "answered without token counts"},
	}

	measure := "tokens"
	if cur.In+cur.Out == 0 && cur.Requests > 0 {
		measure = "requests"
	}
	p.Heat = usageHeatmap(scoped, span, in.Loc, measure)

	quotaOnly := func(string) int { return 0 }
	p.ByClient = usageLeaders(scoped, measure, func(h store.UsageHour) string { return h.Client }, func(name string) int {
		if perModel {
			return 0
		}
		return rateLimited[name]
	}, rateLimited, perModel)
	p.ByModel = usageLeaders(scoped, measure, func(h store.UsageHour) string { return h.Model }, quotaOnly, nil, true)
	p.ByEngine = usageLeaders(scoped, measure, func(h store.UsageHour) string { return h.Engine }, quotaOnly, nil, true)
	p.Speed = usageSpeed(in.Speed)

	share := func(n int) string {
		if cur.Requests == 0 {
			return ""
		}
		return fmt.Sprintf("%.0f%%", float64(n)*100/float64(cur.Requests))
	}
	p.Outcomes = []OutcomeRow{
		{Label: "Completed", N: strconv.Itoa(cur.Completed), Share: share(cur.Completed)},
		{Label: "Cut short", N: strconv.Itoa(cur.CutShort), Share: share(cur.CutShort), Note: "the client left or the stream broke"},
		{Label: "Failed", N: strconv.Itoa(cur.Failed), Share: share(cur.Failed), Note: "engine or gateway error"},
		{Label: "Refused: daily quota", N: strconv.Itoa(cur.RefusedQuota), Share: share(cur.RefusedQuota)},
		{Label: "Rejected", N: strconv.Itoa(cur.Rejected), Share: share(cur.Rejected), Note: "bad request or unknown model"},
	}
	totalLimited := 0
	for _, n := range rateLimited {
		totalLimited += n
	}
	if perModel {
		p.Outcomes = append(p.Outcomes, OutcomeRow{Label: "Refused: rate limit", N: "not known per model or engine"})
	} else {
		p.Outcomes = append(p.Outcomes, OutcomeRow{Label: "Refused: rate limit", N: strconv.Itoa(totalLimited),
			Note: "turned away before the request log, so not in Requests"})
	}
	p.Empty = cur.Requests == 0 && (perModel || totalLimited == 0)
	return p
}

// usageRefusals sums the rate-limit refusals per client for the hours that
// overlap the period, within the client scope.
func usageRefusals(in usageInput) map[string]int {
	out := map[string]int{}
	for _, r := range in.Refused {
		if refusalInSpan(r, in) {
			out[r.Client] += r.N
		}
	}
	return out
}

// refusalInSpan says whether a refusal hour overlaps the period and is within
// the client scope.
func refusalInSpan(r store.RefusalHour, in usageInput) bool {
	if !r.Hour.Add(time.Hour).After(in.Span.From) || !r.Hour.Before(in.Span.To) {
		return false
	}
	return in.Filter.Scope.Client == "" || r.Client == in.Filter.Scope.Client
}

// usageOptions lists the clients, models and engines seen in either span, with
// the selected value kept even when it was not seen.
func usageOptions(in usageInput) (clients, models, engines []string) {
	cs, ms, es := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, hs := range [][]store.UsageHour{in.Hours, in.PrevHours} {
		for _, h := range hs {
			cs[h.Client], ms[h.Model], es[h.Engine] = true, true, true
		}
	}
	for _, r := range in.Refused {
		cs[r.Client] = true
	}
	sc := in.Filter.Scope
	return sortedKeys(cs, sc.Client), sortedKeys(ms, sc.Model), sortedKeys(es, sc.Engine)
}

func sortedKeys(m map[string]bool, keep string) []string {
	if keep != "" {
		m[keep] = true
	}
	var out []string
	for k := range m {
		if k != "" {
			out = append(out, k)
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i]) < strings.ToLower(out[j]) })
	return out
}

// usageChange is a figure against the same span one period earlier.
func usageChange(cur, prev int64, comparable bool) string {
	if !comparable {
		return ""
	}
	if prev == 0 {
		if cur == 0 {
			return ""
		}
		return "new"
	}
	pct := int64(math.Round(float64(cur-prev) * 100 / float64(prev)))
	switch {
	case pct > 0:
		return fmt.Sprintf("+%d%%", pct)
	case pct < 0:
		return fmt.Sprintf("−%d%%", -pct)
	}
	return "±0%"
}

func humanNum64(n int64) string {
	if n > math.MaxInt {
		n = math.MaxInt
	}
	return humanNum(int(n))
}

func measured(h store.UsageHour, measure string) int64 {
	if measure == "requests" {
		return int64(h.Requests)
	}
	return h.InTokens + h.OutTokens
}

func plural(n int64, word string) string {
	if n == 1 {
		return "1 " + strings.TrimSuffix(word, "s")
	}
	return humanNum64(n) + " " + word
}

// usageHeatmap places each UTC hour in the local day and hour it falls in.
// On the day clocks go back two UTC hours share a local hour and are summed;
// on the day they go forward one local hour never happens and reads hm-out.
func usageHeatmap(hours []store.UsageHour, span usageSpan, loc *time.Location, measure string) UsageHeatmap {
	hm := UsageHeatmap{Measure: measure}
	for h := 0; h < 24; h++ {
		hm.Hours = append(hm.Hours, fmt.Sprintf("%02d", h))
	}
	rowOf := map[string]int{}
	grid := make([][24]int64, len(span.Days))
	unreported := make([][24]int, len(span.Days)) // said in the tooltip, never read as 0 tokens
	for i, d := range span.Days {
		rowOf[d.Format("2006-01-02")] = i
	}
	var max int64
	for _, h := range hours {
		lt := h.Hour.In(loc)
		i, ok := rowOf[lt.Format("2006-01-02")]
		if !ok {
			continue
		}
		grid[i][lt.Hour()] += measured(h, measure)
		unreported[i][lt.Hour()] += h.Unreported
		if grid[i][lt.Hour()] > max {
			max = grid[i][lt.Hour()]
		}
	}
	for i, d := range span.Days {
		// The first instant of each local hour that day; a skipped hour has none.
		var starts [24]time.Time
		next := d.AddDate(0, 0, 1)
		for t := d; t.Before(next); t = t.Add(time.Hour) {
			if l := t.In(loc); starts[l.Hour()].IsZero() {
				starts[l.Hour()] = t
			}
		}
		row := UsageHeatRow{Day: d.Format("Mon 2")}
		for c := 0; c < 24; c++ {
			start := starts[c]
			if start.IsZero() || !start.Before(span.To) || !start.Add(time.Hour).After(span.From) {
				row.Cells = append(row.Cells, UsageHeatCell{Class: "hm-out"})
				continue
			}
			v := grid[i][c]
			title := start.In(loc).Format("Mon 2 Jan, 15:04") + " · " + plural(v, measure)
			if n := unreported[i][c]; n > 0 && measure == "tokens" {
				title += " · " + humanNum(n) + " unreported"
			}
			row.Cells = append(row.Cells, UsageHeatCell{Class: "hm-" + strconv.Itoa(heatLevel(v, max)), Title: title})
		}
		hm.Rows = append(hm.Rows, row)
	}
	if max > 0 {
		hm.Legend = "log scale · 1 to " + humanNum64(max) + " " + measure
	}
	return hm
}

// heatLevel puts v on a log scale of seven steps up to max; 0 is its own step,
// so an hour with one request never looks empty.
func heatLevel(v, max int64) int {
	switch {
	case v <= 0:
		return 0
	case max <= 1:
		return 7
	}
	l := 1 + int(6*math.Log(float64(v))/math.Log(float64(max)))
	if l > 7 {
		l = 7
	}
	return l
}

// usageLeaders ranks one dimension. extra adds refusals the hours do not hold
// (the rate limit, for clients); limited lists clients refused without a
// logged request, who still get a row unless skip is set.
func usageLeaders(hours []store.UsageHour, measure string, key func(store.UsageHour) string,
	extra func(string) int, limited map[string]int, skip bool) []Leader {
	by := map[string]*Leader{}
	val := map[string]int64{}
	get := func(name string) *Leader {
		l, ok := by[name]
		if !ok {
			l = &Leader{Name: name}
			by[name] = l
		}
		return l
	}
	for _, h := range hours {
		l := get(key(h))
		l.Requests += h.Requests
		l.Renders += h.Renders
		l.Failed += h.Failed
		l.Refused += h.RefusedQuota
		l.Unreported += h.Unreported
		l.In += h.InTokens
		l.Out += h.OutTokens
		val[l.Name] += measured(h, measure)
	}
	if !skip {
		for name := range limited {
			get(name)
		}
	}
	var out []Leader
	for name, l := range by {
		l.Refused += extra(name)
		out = append(out, *l)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if val[a.Name] != val[b.Name] {
			return val[a.Name] > val[b.Name]
		}
		if a.Requests != b.Requests {
			return a.Requests > b.Requests
		}
		return a.Name < b.Name
	})
	if len(out) > usageLeaderRows {
		rest := out[usageLeaderRows:]
		other := Leader{Name: fmt.Sprintf("Other (%d)", len(rest))}
		var v int64
		for _, l := range rest {
			other.Requests += l.Requests
			other.Renders += l.Renders
			other.Failed += l.Failed
			other.Refused += l.Refused
			other.Unreported += l.Unreported
			other.In += l.In
			other.Out += l.Out
			v += val[l.Name]
		}
		val[other.Name] = v
		out = append(out[:usageLeaderRows:usageLeaderRows], other)
	}
	var max int64
	for _, l := range out {
		if val[l.Name] > max {
			max = val[l.Name]
		}
	}
	for i := range out {
		out[i].Bar = usageBarClass(int(min(val[out[i].Name], math.MaxInt32)), int(min(max, math.MaxInt32)))
		if out[i].Name == "" {
			out[i].Name = "(none)" // refused before an engine was picked
		}
	}
	return out
}

// usageSpeed is each model's speed, most requests first.
func usageSpeed(samples []store.SpeedSample) []SpeedRow {
	type acc struct{ ttft, tps, dur []float64 }
	by := map[string]*acc{}
	var order []string
	for _, s := range samples {
		a, ok := by[s.Model]
		if !ok {
			a = &acc{}
			by[s.Model] = a
			order = append(order, s.Model)
		}
		if s.DurationMs > 0 {
			a.dur = append(a.dur, float64(s.DurationMs))
		}
		if s.Streamed && s.TTFTMs > 0 {
			a.ttft = append(a.ttft, float64(s.TTFTMs))
			if s.DurationMs > s.TTFTMs && s.OutTokens > 0 {
				a.tps = append(a.tps, float64(s.OutTokens)*1000/float64(s.DurationMs-s.TTFTMs))
			}
		}
	}
	n := func(m string) int { return len(by[m].dur) }
	sort.SliceStable(order, func(i, j int) bool {
		if n(order[i]) != n(order[j]) {
			return n(order[i]) > n(order[j])
		}
		return order[i] < order[j]
	})
	var out []SpeedRow
	for _, m := range order {
		a := by[m]
		out = append(out, SpeedRow{Model: m, N: strconv.Itoa(len(a.dur)),
			TTFT50: fmtPct(a.ttft, 0.50, 1, fmtMs), TTFT95: fmtPct(a.ttft, 0.95, usageP95Min, fmtMs),
			TPS50: fmtPct(a.tps, 0.50, 1, func(v float64) string { return fmt.Sprintf("%.1f", v) }),
			Dur50: fmtPct(a.dur, 0.50, 1, fmtMs), Dur95: fmtPct(a.dur, 0.95, usageP95Min, fmtMs)})
	}
	return out
}

// fmtPct is the nearest-rank percentile p of vs, or "—" with fewer than need
// values.
func fmtPct(vs []float64, p float64, need int, format func(float64) string) string {
	if len(vs) < need || len(vs) == 0 {
		return "—"
	}
	s := append([]float64(nil), vs...)
	sort.Float64s(s)
	i := int(math.Ceil(p*float64(len(s)))) - 1
	if i < 0 {
		i = 0
	}
	return format(s[i])
}

func fmtMs(ms float64) string {
	if ms < 1000 {
		return fmt.Sprintf("%.0f ms", ms)
	}
	return fmt.Sprintf("%.1f s", ms/1000)
}
