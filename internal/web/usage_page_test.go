package web

import (
	"fmt"
	"gateway42/internal/store"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

func amsterdam(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// uh is one completed hour of traffic.
func uh(at time.Time, client, model, engine string, requests int, in, out int64) store.UsageHour {
	return store.UsageHour{Hour: at.UTC().Truncate(time.Hour), Client: client, Model: model, Engine: engine,
		Requests: requests, Completed: requests, InTokens: in, OutTokens: out}
}

func usageTileOf(t *testing.T, p UsagePage, label string) UsageTile {
	t.Helper()
	for _, x := range p.Tiles {
		if x.Label == label {
			return x
		}
	}
	t.Fatalf("no %q tile in %+v", label, p.Tiles)
	return UsageTile{}
}

func TestUsageFilterFrom(t *testing.T) {
	f := usageFilterFrom(url.Values{"period": {"3d"}, "client": {" a "}, "model": {" m "}, "engine": {" e "}})
	if f.Period != "7d" || f.Scope != (store.UsageScope{Client: "a", Model: "m", Engine: "e"}) {
		t.Fatalf("filter = %+v", f)
	}
	for _, p := range []string{"today", "24h", "7d", "30d"} {
		if got := usageFilterFrom(url.Values{"period": {p}}).Period; got != p {
			t.Errorf("period %s read as %s", p, got)
		}
	}
}

func TestUsageSpans(t *testing.T) {
	loc := amsterdam(t)
	at := func(y int, m time.Month, d, h, min int) time.Time { return time.Date(y, m, d, h, min, 0, 0, loc) }
	now := at(2026, 12, 18, 10, 30)
	cases := []struct {
		period                     string
		from, to, prevFrom, prevTo time.Time
		days                       int
	}{
		{"today", at(2026, 12, 18, 0, 0), now, at(2026, 12, 17, 0, 0), at(2026, 12, 17, 10, 30), 1},
		{"24h", at(2026, 12, 17, 10, 30), now, at(2026, 12, 16, 10, 30), at(2026, 12, 17, 10, 30), 2},
		{"7d", at(2026, 12, 12, 0, 0), now, at(2026, 12, 5, 0, 0), at(2026, 12, 11, 10, 30), 7},
		{"30d", at(2026, 11, 19, 0, 0), now, at(2026, 10, 20, 0, 0), at(2026, 11, 18, 10, 30), 30},
	}
	for _, c := range cases {
		s := usageSpanFor(c.period, now, loc)
		if !s.From.Equal(c.from) || !s.To.Equal(c.to) || !s.PrevFrom.Equal(c.prevFrom) || !s.PrevTo.Equal(c.prevTo) {
			t.Errorf("%s: span %v–%v, before %v–%v; want %v–%v, before %v–%v", c.period,
				s.From, s.To, s.PrevFrom, s.PrevTo, c.from, c.to, c.prevFrom, c.prevTo)
		}
		if len(s.Days) != c.days {
			t.Errorf("%s: %d days, want %d", c.period, len(s.Days), c.days)
		}
	}
}

func TestUsageSpanAcrossDST(t *testing.T) {
	loc := amsterdam(t)
	s := usageSpanFor("7d", time.Date(2026, 10, 28, 10, 0, 0, 0, loc), loc)
	if want := time.Date(2026, 10, 22, 0, 0, 0, 0, loc); !s.From.Equal(want) || len(s.Days) != 7 {
		t.Errorf("7d: from %v with %d days, want %v and 7", s.From, len(s.Days), want)
	}
	for i, d := range s.Days {
		if l := d.In(loc); l.Hour() != 0 || l.Minute() != 0 {
			t.Errorf("day %d starts at %v, not local midnight", i, l)
		}
	}
	s = usageSpanFor("today", time.Date(2026, 10, 25, 23, 30, 0, 0, loc), loc)
	if want := time.Date(2026, 10, 25, 0, 0, 0, 0, loc); !s.From.Equal(want) || s.To.Sub(s.From) != 24*time.Hour+30*time.Minute {
		t.Errorf("today on the 25-hour day: from %v, %v long; want %v and 24h30m", s.From, s.To.Sub(s.From), want)
	}
}

func TestChangeNeedsAFullPreviousPeriod(t *testing.T) {
	loc := amsterdam(t)
	now := time.Date(2026, 12, 18, 10, 30, 0, 0, loc)
	build := func(period string, prevReq, curReq int, oldest time.Time, has bool) UsagePage {
		span := usageSpanFor(period, now, loc)
		in := usageInput{Filter: UsageFilter{Period: period}, Span: span, Loc: loc, Oldest: oldest, HasOldest: has}
		if curReq > 0 {
			in.Hours = []store.UsageHour{uh(span.From.Add(time.Hour), "a", "m", "e", curReq, 10, 10)}
		}
		if prevReq > 0 {
			in.PrevHours = []store.UsageHour{uh(span.PrevFrom.Add(time.Hour), "a", "m", "e", prevReq, 10, 10)}
		}
		return buildUsagePage(in)
	}
	span := usageSpanFor("7d", now, loc)
	for name, p := range map[string]UsagePage{
		"log starts after the earlier span":    build("7d", 100, 112, span.PrevFrom.Add(time.Minute), true),
		"30 days, earlier span past retention": build("30d", 100, 112, now.AddDate(0, 0, -30), true),
		"empty log":                            build("7d", 0, 0, time.Time{}, false),
	} {
		for _, x := range p.Tiles {
			if x.Change != "" {
				t.Errorf("%s: %s shows change %q", name, x.Label, x.Change)
			}
		}
		if p.Compare == "" {
			t.Errorf("%s: no line saying why no change is shown", name)
		}
	}
	full := span.PrevFrom.Add(-time.Hour)
	if got := usageTileOf(t, build("7d", 100, 112, full, true), "Requests").Change; got != "+12%" {
		t.Errorf("100 then 112: %q, want +12%%", got)
	}
	if got := usageTileOf(t, build("7d", 100, 92, full, true), "Requests").Change; got != "−8%" {
		t.Errorf("100 then 92: %q, want −8%%", got)
	}
	if got := usageTileOf(t, build("7d", 0, 5, full, true), "Requests").Change; got != "new" {
		t.Errorf("0 then 5: %q, want new", got)
	}
	if got := usageTileOf(t, build("7d", 0, 0, full, true), "Requests").Change; got != "" {
		t.Errorf("0 then 0: %q, want nothing", got)
	}
}

func TestUsageTilesAndScope(t *testing.T) {
	loc := amsterdam(t)
	now := time.Date(2026, 12, 18, 10, 30, 0, 0, loc)
	span := usageSpanFor("today", now, loc)
	at := span.From.Add(time.Hour)
	a := uh(at, "a", "m", "omlx", 4, 1000, 200)
	a.Unreported = 1
	render := store.UsageHour{Hour: at.UTC().Truncate(time.Hour), Client: "a", Model: "flux", Engine: "mfluxible",
		Requests: 2, Renders: 2, Completed: 1, Failed: 1}
	b := uh(at, "b", "m", "omlx", 7, 5000, 5000)
	p := buildUsagePage(usageInput{Filter: UsageFilter{Period: "today", Scope: store.UsageScope{Client: "a"}},
		Span: span, Loc: loc, Hours: []store.UsageHour{a, render, b}})
	want := map[string]string{"Requests": "6", "Input tokens": "1.00K", "Output tokens": "200", "Renders": "2",
		"Failed": "1", "Unreported": "1"}
	for label, v := range want {
		if got := usageTileOf(t, p, label).Value; got != v {
			t.Errorf("%s = %q, want %q", label, got, v)
		}
	}
	var labels []string
	for _, x := range p.Tiles {
		labels = append(labels, x.Label)
	}
	if got := strings.Join(labels, ","); got != "Requests,Input tokens,Output tokens,Renders,Failed,Unreported" {
		t.Errorf("tile order = %s", got)
	}
	if h := usageTileOf(t, p, "Unreported").Hint; h != "answered without token counts" {
		t.Errorf("unreported hint = %q", h)
	}
	if strings.Join(p.Clients, ",") != "a,b" || strings.Join(p.Engines, ",") != "mfluxible,omlx" {
		t.Errorf("options: clients %v engines %v", p.Clients, p.Engines)
	}
}

func TestHeatmapLevelsAndTitles(t *testing.T) {
	loc := amsterdam(t)
	now := time.Date(2026, 12, 18, 15, 30, 0, 0, loc)
	span := usageSpanFor("today", now, loc)
	local := func(h int) time.Time { return time.Date(2026, 12, 18, h, 0, 0, 0, loc) }
	p := buildUsagePage(usageInput{Filter: UsageFilter{Period: "today"}, Span: span, Loc: loc, Hours: []store.UsageHour{
		uh(local(9), "a", "m", "e", 1, 1, 0),
		uh(local(10), "a", "m", "e", 1, 600, 400),
	}})
	if p.Heat.Measure != "tokens" || len(p.Heat.Rows) != 1 || len(p.Heat.Rows[0].Cells) != 24 || len(p.Heat.Hours) != 24 {
		t.Fatalf("heatmap = %+v", p.Heat)
	}
	cells := p.Heat.Rows[0].Cells
	for col, want := range map[int]string{9: "hm-1", 10: "hm-7", 11: "hm-0", 15: "hm-0", 16: "hm-out", 23: "hm-out"} {
		if cells[col].Class != want {
			t.Errorf("column %02d = %s, want %s", col, cells[col].Class, want)
		}
	}
	if got := cells[10].Title; got != "Fri 18 Dec, 10:00 · 1.00K tokens" {
		t.Errorf("title = %q", got)
	}
	if cells[16].Title != "" {
		t.Errorf("an hour outside the period has a title: %q", cells[16].Title)
	}
	if p.Heat.Rows[0].Day != "Fri 18" || p.Heat.Hours[0] != "00" || p.Heat.Hours[23] != "23" {
		t.Errorf("labels: day %q, hours %q..%q", p.Heat.Rows[0].Day, p.Heat.Hours[0], p.Heat.Hours[23])
	}
	if p.Heat.Legend != "log scale · 1 to 1.00K tokens" {
		t.Errorf("legend = %q", p.Heat.Legend)
	}
}

func TestHeatmapOnA25HourDay(t *testing.T) {
	loc := amsterdam(t)
	span := usageSpanFor("today", time.Date(2026, 10, 25, 23, 0, 0, 0, loc), loc)
	p := buildUsagePage(usageInput{Filter: UsageFilter{Period: "today"}, Span: span, Loc: loc, Hours: []store.UsageHour{
		uh(time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC), "a", "m", "e", 1, 10, 0), // 02:00 summer time
		uh(time.Date(2026, 10, 25, 1, 0, 0, 0, time.UTC), "a", "m", "e", 1, 20, 0), // 02:00 winter time
	}})
	if got := p.Heat.Rows[0].Cells[2].Title; got != "Sun 25 Oct, 02:00 · 30 tokens" {
		t.Errorf("the doubled hour = %q, want both summed", got)
	}

	span = usageSpanFor("today", time.Date(2026, 3, 29, 12, 0, 0, 0, loc), loc)
	p = buildUsagePage(usageInput{Filter: UsageFilter{Period: "today"}, Span: span, Loc: loc})
	if c := p.Heat.Rows[0].Cells[2]; c.Class != "hm-out" || c.Title != "" {
		t.Errorf("the skipped hour = %+v, want hm-out without a title", c)
	}
	if c := p.Heat.Rows[0].Cells[3]; c.Class != "hm-0" {
		t.Errorf("03:00 on the 23-hour day = %+v, want hm-0", c)
	}
}

func TestHeatmapMeasuresRequestsForImages(t *testing.T) {
	loc := amsterdam(t)
	span := usageSpanFor("today", time.Date(2026, 12, 18, 15, 0, 0, 0, loc), loc)
	r := store.UsageHour{Hour: span.From.Add(9 * time.Hour).UTC(), Client: "a", Model: "flux", Engine: "mfluxible",
		Requests: 3, Renders: 3, Completed: 3}
	p := buildUsagePage(usageInput{Filter: UsageFilter{Period: "today", Scope: store.UsageScope{Engine: "mfluxible"}},
		Span: span, Loc: loc, Hours: []store.UsageHour{r, uh(span.From.Add(9*time.Hour), "a", "m", "omlx", 1, 50, 50)}})
	if p.Heat.Measure != "requests" || !strings.HasSuffix(p.Heat.Rows[0].Cells[9].Title, "· 3 requests") {
		t.Errorf("measure %q, cell %q", p.Heat.Measure, p.Heat.Rows[0].Cells[9].Title)
	}
}

func TestLeadersRankAndFold(t *testing.T) {
	loc := amsterdam(t)
	span := usageSpanFor("today", time.Date(2026, 12, 18, 15, 0, 0, 0, loc), loc)
	at := span.From.Add(time.Hour)
	var hours []store.UsageHour
	for i := 1; i <= 23; i++ {
		hours = append(hours, uh(at, fmt.Sprintf("c%02d", i), "m", "e", 1, int64(1000-i), 0))
	}
	hours[0].RefusedQuota, hours[0].Requests = 2, 3
	p := buildUsagePage(usageInput{Filter: UsageFilter{Period: "today"}, Span: span, Loc: loc, Hours: hours,
		Refused: []store.RefusalHour{{Hour: at.UTC(), Client: "c01", N: 3}}})
	if len(p.ByClient) != 21 || p.ByClient[0].Name != "c01" || p.ByClient[19].Name != "c20" || p.ByClient[20].Name != "Other (3)" {
		var names []string
		for _, l := range p.ByClient {
			names = append(names, l.Name)
		}
		t.Fatalf("clients = %v", names)
	}
	if p.ByClient[0].Refused != 5 {
		t.Errorf("c01 refused = %d, want 2 by quota + 3 by the rate limit", p.ByClient[0].Refused)
	}
	if o := p.ByClient[20]; o.Requests != 3 || o.In != int64(1000-21+1000-22+1000-23) {
		t.Errorf("Other = %+v", o)
	}
	if len(p.ByModel) != 1 || p.ByModel[0].Refused != 2 || len(p.ByEngine) != 1 {
		t.Errorf("models %+v engines %+v (refused by model is the quota alone)", p.ByModel, p.ByEngine)
	}
}

func TestSpeedPercentiles(t *testing.T) {
	loc := amsterdam(t)
	span := usageSpanFor("today", time.Date(2026, 12, 18, 15, 0, 0, 0, loc), loc)
	var ten []store.SpeedSample
	for i := 1; i <= 10; i++ {
		ten = append(ten, store.SpeedSample{Model: "m", TTFTMs: i * 100, DurationMs: i*100 + 1000, OutTokens: 50, Streamed: true})
	}
	eleven := append(append([]store.SpeedSample{}, ten...), store.SpeedSample{Model: "m", DurationMs: 3000, OutTokens: 10})
	p := buildUsagePage(usageInput{Filter: UsageFilter{Period: "today"}, Span: span, Loc: loc, Speed: eleven})
	want := SpeedRow{Model: "m", N: "11", TTFT50: "500 ms", TTFT95: "—", TPS50: "50.0", Dur50: "1.6 s", Dur95: "—"}
	if len(p.Speed) != 1 || p.Speed[0] != want {
		t.Fatalf("speed = %+v, want %+v", p.Speed, want)
	}

	var twenty []store.SpeedSample
	for i := 1; i <= 20; i++ {
		twenty = append(twenty, store.SpeedSample{Model: "m", TTFTMs: i * 100, DurationMs: i*100 + 1000, OutTokens: 50, Streamed: true})
	}
	p = buildUsagePage(usageInput{Filter: UsageFilter{Period: "today"}, Span: span, Loc: loc, Speed: twenty})
	if r := p.Speed[0]; r.TTFT50 != "1.0 s" || r.TTFT95 != "1.9 s" || r.Dur95 != "2.9 s" {
		t.Errorf("twenty samples = %+v", r)
	}
}

func TestOutcomesAddUp(t *testing.T) {
	loc := amsterdam(t)
	span := usageSpanFor("today", time.Date(2026, 12, 18, 15, 0, 0, 0, loc), loc)
	h := store.UsageHour{Hour: span.From.Add(time.Hour).UTC(), Client: "a", Model: "m", Engine: "e", Requests: 100,
		Completed: 50, CutShort: 20, Failed: 15, RefusedQuota: 10, Rejected: 5}
	refused := []store.RefusalHour{{Hour: span.From.Add(2 * time.Hour).UTC(), Client: "a", N: 7}}
	p := buildUsagePage(usageInput{Filter: UsageFilter{Period: "today"}, Span: span, Loc: loc,
		Hours: []store.UsageHour{h}, Refused: refused})
	want := []OutcomeRow{
		{Label: "Completed", N: "50", Share: "50%"},
		{Label: "Cut short", N: "20", Share: "20%", Note: "the client left or the stream broke"},
		{Label: "Failed", N: "15", Share: "15%", Note: "engine or gateway error"},
		{Label: "Refused: daily quota", N: "10", Share: "10%"},
		{Label: "Rejected", N: "5", Share: "5%", Note: "bad request or unknown model"},
		{Label: "Refused: rate limit", N: "7", Note: "turned away before the request log, so not in Requests"},
	}
	if len(p.Outcomes) != len(want) {
		t.Fatalf("outcomes = %+v", p.Outcomes)
	}
	for i := range want {
		if p.Outcomes[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, p.Outcomes[i], want[i])
		}
	}
	p = buildUsagePage(usageInput{Filter: UsageFilter{Period: "today", Scope: store.UsageScope{Model: "m"}}, Span: span,
		Loc: loc, Hours: []store.UsageHour{h}, Refused: refused})
	if last := p.Outcomes[len(p.Outcomes)-1]; last.N != "not known per model or engine" || last.Note != "" {
		t.Errorf("rate limit with a model scope = %+v", last)
	}
}

func TestLeadersNameTheRequestsWithoutAnEngine(t *testing.T) {
	loc := amsterdam(t)
	now := time.Date(2026, 12, 18, 15, 30, 0, 0, loc)
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, loc)
	p := buildUsagePage(usageInput{Filter: UsageFilter{Period: "today"}, Span: usageSpanFor("today", now, loc), Loc: loc, Hours: []store.UsageHour{
		uh(at, "a", "qwen3", "studio", 3, 10, 10),
		uh(at, "a", "gpt-4o", "", 2, 0, 0),
	}})
	var names []string
	for _, l := range p.ByEngine {
		names = append(names, l.Name)
	}
	if !slices.Equal(names, []string{"studio", "(none)"}) {
		t.Errorf("engines board = %q, want studio and (none) for the requests refused before an engine was picked", names)
	}
}

// An hour of requests the engine answered without token counts is not an
// hour of "0 tokens": its tooltip says how many went unreported.
func TestHeatmapNamesUnreportedHours(t *testing.T) {
	loc := amsterdam(t)
	span := usageSpanFor("today", time.Date(2026, 12, 18, 23, 0, 0, 0, loc), loc)
	h := uh(time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC), "a", "m", "e", 3, 0, 0) // 10:00 local
	h.Unreported = 3
	// Another hour has tokens, so the map measures tokens (with none at all it counts requests).
	other := uh(time.Date(2026, 12, 18, 11, 0, 0, 0, time.UTC), "a", "m", "e", 1, 10, 0)
	p := buildUsagePage(usageInput{Filter: UsageFilter{Period: "today"}, Span: span, Loc: loc, Hours: []store.UsageHour{h, other}})
	if got := p.Heat.Rows[0].Cells[10].Title; got != "Fri 18 Dec, 10:00 · 0 tokens · 3 unreported" {
		t.Errorf("the unreported hour = %q", got)
	}
}
