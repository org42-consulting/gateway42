package web

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"gateway42/internal/alert"
	"gateway42/internal/engine"
	"gateway42/internal/host"
	"gateway42/internal/monitor"
	"gateway42/internal/store"
)

func TestCompactCount(t *testing.T) {
	for _, tc := range []struct {
		n    int
		want string
	}{
		{0, "0"},
		{999, "999"},
		{1000, "1,000"},
		{4812, "4,812"},
		{99_999, "99,999"},
		{100_000, "100k"},
		{454_800, "455k"},
		{1_840_000, "1.84M"},
		{12_400_000, "12.4M"},
		{-5, "0"},
	} {
		if got := compactCount(tc.n); got != tc.want {
			t.Errorf("compactCount(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
}

// The box's clock for these tests: Friday 15 January 2027, 10:30 CET.
var (
	dcLoc = time.FixedZone("CET", 3600)
	dcNow = time.Date(2027, 1, 15, 10, 30, 0, 0, dcLoc)
)

const gib = int64(1) << 30

func at(day, hour, min int) time.Time { return time.Date(2027, 1, day, hour, min, 0, 0, dcLoc) }

var (
	localOMLX  = engine.Config{ID: 1, Name: "oMLX", Type: engine.TypeOMLX, BaseURL: "http://127.0.0.1:8000/v1"}
	remoteOMLX = engine.Config{ID: 2, Name: "Studio", Type: engine.TypeOMLX, BaseURL: "http://10.0.0.5:8000/v1"}
	brewLoaded = &host.Service{Brew: host.Supervisor{Kind: "brew", Loaded: true, Installed: true}}
)

func runningOMLX() monitor.EngineStatus {
	return monitor.EngineStatus{Config: localOMLX, Supervisor: brewLoaded,
		Reading: monitor.EngineReading{State: "running", Models: 2, MemUsed: 38 * gib, MemCeiling: 96 * gib, Active: 0, Waiting: 0}}
}

func downStatus(c engine.Config, since time.Time, sup *host.Service) monitor.EngineStatus {
	return monitor.EngineStatus{Config: c, Supervisor: sup, DownSince: since,
		Reading: monitor.EngineReading{State: "down", Active: -1, Waiting: -1, MemUsed: -1, MemCeiling: -1, Models: -1}}
}

func event(key, subject, sev, text string, started, cleared time.Time) store.AlertEvent {
	e := store.AlertEvent{Key: key, Subject: subject, Severity: sev, Peak: sev, Text: text, StartedAt: started, ClearedAt: cleared}
	if !cleared.IsZero() {
		e.Ended = store.EndedCleared
	}
	return e
}

// healthy is a box with everything running and nothing open.
func healthy() dailyInput {
	return dailyInput{
		Snap: monitor.Snapshot{At: dcNow, HasHost: true,
			Host:    host.Reading{CPUPct: 10, GPUPct: 5, MemUsed: 40 * gib, MemTotal: 100 * gib, DiskUsed: 1, DiskTotal: 4, Thermal: "nominal"},
			Engines: []monitor.EngineStatus{runningOMLX()}},
		From: at(14, 17, 40), Counts: store.DayCounts{Requests: 120, Tokens: 1_280_000}, CountsOK: true,
		Now: dcNow, Loc: dcLoc, Thresholds: alert.Defaults(),
	}
}

func figure(c DailyCheck, label string) Figure {
	for _, f := range c.Figures {
		if f.Label == label {
			return f
		}
	}
	return Figure{Label: "missing " + label}
}

func TestDailyCheckEverythingRunning(t *testing.T) {
	c := buildDailyCheck(healthy())
	if !c.Ready || c.Headline != "Everything is running." {
		t.Errorf("Ready %v, Headline %q", c.Ready, c.Headline)
	}
	if c.Lede != "2 models loaded, using 38.0 GiB of oMLX's 96.0 GiB." {
		t.Errorf("Lede = %q", c.Lede)
	}
	if f := figure(c, "Mac memory"); f.Value != "40.0 of 100.0 GiB" || f.Level != "" || f.Note != "40% used" {
		t.Errorf("Mac memory = %+v", f)
	}
	if f := figure(c, "Tokens today"); f.Value != "1.28M" || f.Note != "since 00:00" {
		t.Errorf("Tokens today = %+v", f)
	}
	if len(c.Attention) != 0 {
		t.Errorf("Attention = %+v, want none", c.Attention)
	}
}

func TestDailyCheckMemoryFigureLevel(t *testing.T) {
	in := healthy()
	in.Snap.Host.MemUsed = 92 * gib
	if f := figure(buildDailyCheck(in), "Mac memory"); f.Level != "warn" {
		t.Errorf("92%% memory level = %q, want warn", f.Level)
	}
	in.Snap.Host.MemUsed = 96 * gib
	if f := figure(buildDailyCheck(in), "Mac memory"); f.Level != "crit" {
		t.Errorf("96%% memory level = %q, want crit", f.Level)
	}
}

// Some alerts already say when, or end in a clause of their own; a "since"
// after those reads as part of the clause. Their start time is in the evidence.
func TestDailyCheckHeadlineLeavesOutSinceWhereItMisreads(t *testing.T) {
	for _, tc := range []struct{ key, subject, text string }{
		{"foreign-port", "engine:1", "Port 8000 is held by Python (pid 52867), which no service started"},
		{"supervisors", "engine:1", "oMLX is run by two services (Homebrew and the launchd agent); they fight over the port"},
		{"engine-stopped", "engine:1", "oMLX is stopped (by the admin, 10:02)"},
		{"quota", "client:acme", "acme has used its daily token quota and is refused until 00:00 UTC"},
	} {
		in := healthy()
		in.Snap.Open = []store.AlertEvent{event(tc.key, tc.subject, "warning", tc.text, at(15, 10, 2), time.Time{})}
		c := buildDailyCheck(in)
		if c.Headline != tc.text+"." {
			t.Errorf("%s: Headline = %q, want %q", tc.key, c.Headline, tc.text+".")
		}
		if len(c.Attention) != 1 || !strings.HasPrefix(c.Attention[0].Evidence, "Since 10:02.") {
			t.Errorf("%s: Attention = %+v, want the start time in its evidence", tc.key, c.Attention)
		}
	}
}

func TestDailyCheckHeadlineIsWorstOpenAlert(t *testing.T) {
	in := healthy()
	in.Snap.Engines = []monitor.EngineStatus{downStatus(localOMLX, at(15, 10, 1), brewLoaded)}
	in.Snap.Open = []store.AlertEvent{
		event("disk", "host", "warning", "Disk 96% full", at(15, 9, 0), time.Time{}),
		event("engine-down", "engine:1", "critical", "oMLX is not answering", at(15, 10, 2), time.Time{}),
		event("gap", "gateway42", "info", "gateway42 was not running", at(15, 9, 30), time.Time{}),
	}
	c := buildDailyCheck(in)
	if c.Headline != "oMLX is not answering since 10:02." {
		t.Errorf("Headline = %q", c.Headline)
	}
	if c.Lede != "No oMLX engine is answering." {
		t.Errorf("Lede = %q", c.Lede)
	}
	if len(c.Attention) != 2 || c.Attention[0].Text != "oMLX is not answering" || c.Attention[1].Text != "Disk 96% full" {
		t.Fatalf("Attention = %+v, want engine-down then disk, no info", c.Attention)
	}
	if a := c.Attention[1].Action; a.Label != "Open System" || a.Href != "/admin/system" {
		t.Errorf("disk action = %+v", a)
	}
	if !strings.HasPrefix(c.Attention[0].Evidence, "Since 10:02.") {
		t.Errorf("evidence = %q, want it to start with the start time", c.Attention[0].Evidence)
	}

	// An alert from an earlier day names the day.
	in.Snap.Open = []store.AlertEvent{event("disk", "host", "warning", "Disk 96% full", at(11, 23, 5), time.Time{})}
	if got := buildDailyCheck(in).Headline; got != "Disk 96% full since Mon 23:05." {
		t.Errorf("Headline for Monday's alert = %q", got)
	}
}

func TestDailyCheckStartOnlyForLocalOMLX(t *testing.T) {
	in := healthy()
	in.Snap.Engines = []monitor.EngineStatus{downStatus(localOMLX, at(15, 10, 1), brewLoaded), downStatus(remoteOMLX, at(15, 10, 1), nil)}
	in.Snap.Open = []store.AlertEvent{
		event("engine-down", "engine:1", "critical", "oMLX is not answering", at(15, 10, 2), time.Time{}),
		event("engine-down", "engine:2", "critical", "Studio is not answering", at(15, 10, 1), time.Time{}),
	}
	c := buildDailyCheck(in)
	if len(c.Attention) != 2 {
		t.Fatalf("Attention = %+v", c.Attention)
	}
	if a := c.Attention[0].Action; a.StartEngineID != 1 || a.Label != "Start oMLX" {
		t.Errorf("local oMLX action = %+v, want Start", a)
	}
	if a := c.Attention[1].Action; a.StartEngineID != 0 || a.Href != "/admin/engines/config?engine=2#set-connection" || a.Label != "Check its connection" {
		t.Errorf("remote oMLX action = %+v, want the connection link", a)
	}
	// A local oMLX whose supervisor was never found gets no Start either.
	in.Snap.Engines[0].Supervisor = nil
	if a := buildDailyCheck(in).Attention[0].Action; a.StartEngineID != 0 {
		t.Errorf("no supervisor, still a Start: %+v", a)
	}
}

func TestDailyCheckActionsByKey(t *testing.T) {
	cases := map[string]Action{
		"pressure":     {Label: "Open the engine", Href: "/admin/engines?engine=1"},
		"stall":        {Label: "Open the engine", Href: "/admin/engines?engine=1"},
		"supervisors":  {Label: "Open Host & logs", Href: "/admin/engines/service?engine=1"},
		"foreign-port": {Label: "Open Host & logs", Href: "/admin/engines/service?engine=1"},
		"engine-auth":  {Label: "Check its connection", Href: "/admin/engines/config?engine=1#set-connection"},
		"memory":       {Label: "Open System", Href: "/admin/system"},
		"thermal":      {Label: "Open System", Href: "/admin/system"},
		"quota":        {Label: "Open Clients", Href: "/admin/clients"},
	}
	for key, want := range cases {
		in := healthy()
		subject := "engine:1"
		switch key {
		case "memory", "thermal":
			subject = "host"
		case "quota":
			subject = "client:alice"
		}
		in.Snap.Open = []store.AlertEvent{event(key, subject, "warning", key, at(15, 9, 0), time.Time{})}
		got := buildDailyCheck(in).Attention
		if len(got) != 1 || got[0].Action != want {
			t.Errorf("%s: action = %+v, want %+v", key, got, want)
		}
		if got[0].Evidence == "Since 09:00." {
			t.Errorf("%s: evidence says only when, not what it means", key)
		}
	}
	// A stopped engine is started from the dashboard too.
	in := healthy()
	stopped := downStatus(localOMLX, at(15, 9, 0), brewLoaded)
	stopped.StoppedAt = at(15, 9, 0)
	in.Snap.Engines = []monitor.EngineStatus{stopped}
	in.Snap.Open = []store.AlertEvent{event("engine-stopped", "engine:1", "warning", "oMLX is stopped (by the admin, 09:00)", at(15, 9, 0), time.Time{})}
	if a := buildDailyCheck(in).Attention[0].Action; a.StartEngineID != 1 {
		t.Errorf("stopped engine action = %+v, want Start", a)
	}
}

func TestDailyCheckFirstVisitShowsLast24Hours(t *testing.T) {
	in := healthy()
	in.FirstVisit, in.From = true, dcNow.Add(-24*time.Hour)
	if got := buildDailyCheck(in).Since.Label; got != "In the last 24 hours" {
		t.Errorf("first visit label = %q", got)
	}
	in.FirstVisit, in.From = false, at(14, 17, 40)
	if got := buildDailyCheck(in).Since.Label; got != "Since your last visit (Thu 14 Jan, 17:40)" {
		t.Errorf("return visit label = %q", got)
	}
}

func TestDailyCheckTimelineSpansAndCollapse(t *testing.T) {
	in := healthy()
	in.Events = []store.AlertEvent{
		event("engine-down", "engine:1", "critical", "oMLX is not answering", at(15, 10, 2), time.Time{}),
		event("gap", "gateway42", "info", "gateway42 was not running", at(15, 2, 10), at(15, 2, 14)),
		event("memory", "host", "warning", "System memory 91% used", at(11, 23, 5), at(11, 23, 17)),
		event("disk", "host", "warning", "Disk 96% full", at(2, 15, 4), time.Time{}),
	}
	stopped := event("engine-down", "engine:1", "critical", "oMLX is not answering", at(14, 22, 0), at(14, 23, 0))
	stopped.Ended = store.EndedGatewayStopped
	in.Events = append(in.Events, stopped)
	c := buildDailyCheck(in)
	want := []TimelineItem{
		{When: "10:02", Text: "oMLX is not answering", Severity: "critical"},
		{When: "02:10–02:14", Text: "gateway42 was not running", Severity: "info"},
		{When: "Mon 23:05–23:17", Text: "System memory 91% used", Severity: "warning"},
		{When: "2 Jan 15:04", Text: "Disk 96% full", Severity: "warning"},
		{When: "Thu 22:00–23:00", Text: "oMLX is not answering (until gateway42 stopped)", Severity: "critical"},
	}
	if len(c.Since.Items) != len(want) {
		t.Fatalf("items = %+v", c.Since.Items)
	}
	for i := range want {
		if c.Since.Items[i] != want[i] {
			t.Errorf("item %d = %+v, want %+v", i, c.Since.Items[i], want[i])
		}
	}

	in.Events = nil
	for i := 0; i < 25; i++ {
		in.Events = append(in.Events, event("memory", "host", "warning", fmt.Sprintf("m%d", i), dcNow.Add(-time.Duration(i)*time.Minute), time.Time{}))
	}
	c = buildDailyCheck(in)
	if len(c.Since.Items) != 20 || c.Since.More != 5 || c.Since.Items[0].Text != "m0" {
		t.Errorf("25 events → %d items, More %d, first %q; want 20, 5, m0", len(c.Since.Items), c.Since.More, c.Since.Items[0].Text)
	}
}

func TestDailyCheckNotReadyBeforeFirstTick(t *testing.T) {
	in := healthy()
	in.Snap = monitor.Snapshot{}
	if c := buildDailyCheck(in); c.Ready {
		t.Errorf("Ready before the first tick: %+v", c)
	}
}

func TestDailyCheckUnknownFiguresSayNotAvailable(t *testing.T) {
	in := healthy()
	in.Snap.HasHost = false
	in.CountsOK = false
	c := buildDailyCheck(in)
	for _, label := range []string{"Mac memory", "Tokens today", "Requests today"} {
		if f := figure(c, label); f.Value != "—" || f.Note != "not available" {
			t.Errorf("%s = %+v, want — / not available", label, f)
		}
	}
	in = healthy()
	in.Snap.Host.MemUsed = -1
	if f := figure(buildDailyCheck(in), "Mac memory"); f.Value != "—" || f.Note != "not available" {
		t.Errorf("unread memory = %+v", f)
	}
	in = healthy()
	in.Snap.Engines[0].Reading.Models = -1
	if got := buildDailyCheck(in).Lede; strings.Contains(got, "-1") {
		t.Errorf("Lede shows an unread figure: %q", got)
	}
}

func TestDailyCheckRendersOnlyWhenEverRendered(t *testing.T) {
	in := healthy()
	if f := figure(buildDailyCheck(in), "Requests today"); f.Value != "120" {
		t.Errorf("Requests today = %+v", f)
	}
	in.Counts.RendersEver, in.Counts.Renders = true, 42
	c := buildDailyCheck(in)
	if f := figure(c, "Renders today"); f.Value != "42" || f.Note != "since 00:00" {
		t.Errorf("Renders today = %+v", f)
	}
	if f := figure(c, "Requests today"); f.Label != "missing Requests today" {
		t.Errorf("both renders and requests shown: %+v", c.Figures)
	}
}

func TestDailyCheckEngineCards(t *testing.T) {
	in := healthy()
	stopped := downStatus(remoteOMLX, at(15, 9, 0), nil)
	stopped.StoppedAt = at(15, 9, 0)
	auth := monitor.EngineStatus{Config: engine.Config{ID: 4, Name: "Cloud", Type: engine.TypeOpenAICompat}, Reading: monitor.EngineReading{State: "auth"}}
	checking := monitor.EngineStatus{Config: engine.Config{ID: 5, Name: "New", Type: engine.TypeOpenAICompat}}
	in.Snap.Engines = append(in.Snap.Engines, downStatus(engine.Config{ID: 3, Name: "mfluxible", Type: engine.TypeOpenAICompat}, at(15, 10, 2), nil),
		stopped, auth, checking)
	cards := buildDailyCheck(in).Engines
	want := []EngineCard{
		{ID: 1, Name: "oMLX", State: "running", StateText: "Running", Detail: "2 models · 38.0 GiB", Href: "/admin/engines?engine=1"},
		{ID: 3, Name: "mfluxible", State: "down", StateText: "Not answering since 10:02", Href: "/admin/engines?engine=3"},
		{ID: 2, Name: "Studio", State: "stopped", StateText: "Stopped by the admin", Href: "/admin/engines?engine=2"},
		{ID: 4, Name: "Cloud", State: "auth", StateText: "Key rejected", Href: "/admin/engines?engine=4"},
		{ID: 5, Name: "New", State: "unknown", StateText: "Checking…", Href: "/admin/engines?engine=5"},
	}
	if len(cards) != len(want) {
		t.Fatalf("cards = %+v", cards)
	}
	for i := range want {
		if cards[i] != want[i] {
			t.Errorf("card %d = %+v, want %+v", i, cards[i], want[i])
		}
	}
}

func TestSpanWithinOneMinuteShowsOneTime(t *testing.T) {
	start := at(15, 10, 2)
	if got := span(start, start.Add(20*time.Second), dcNow, dcLoc); got != "10:02" {
		t.Errorf("same minute: %q, want 10:02", got)
	}
	if got := span(start, start.Add(time.Minute), dcNow, dcLoc); got != "10:02–10:03" {
		t.Errorf("a minute later: %q, want 10:02–10:03", got)
	}
}

// Before an alert fires, or when the engine could not be read, the headline
// must not say that everything runs above a line that says it does not.
func TestDailyCheckHeadlineNeedsEveryEngineRunning(t *testing.T) {
	unread := runningOMLX()
	unread.Reading.State = ""
	for _, c := range []struct {
		name    string
		engines []monitor.EngineStatus
		want    string
	}{
		{"one failed check", []monitor.EngineStatus{downStatus(localOMLX, at(15, 10, 1), brewLoaded)}, "oMLX did not answer the last check."},
		{"not read", []monitor.EngineStatus{unread}, "oMLX could not be checked just now."},
		{"down before unread", []monitor.EngineStatus{unread, downStatus(localOMLX, at(15, 10, 1), brewLoaded)}, "oMLX did not answer the last check."},
		{"none set up", nil, "No engine is set up yet."},
	} {
		in := healthy()
		in.Snap.Engines = c.engines
		if got := buildDailyCheck(in).Headline; got != c.want {
			t.Errorf("%s: Headline = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestDailyCheckIsNoAllClearWhenTheReadingsAreOld(t *testing.T) {
	in := healthy()
	in.Interval = 15 * time.Second
	in.Snap.At = dcNow.Add(-10 * time.Minute)
	c := buildDailyCheck(in)
	if want := "Nothing was checked since " + in.Snap.At.In(dcLoc).Format("15:04") + "."; c.Headline != want {
		t.Errorf("Headline = %q, want %q", c.Headline, want)
	}
	if c.StaleNote == "" {
		t.Error("no note that the figures are old")
	}
	in.Snap.Open = []store.AlertEvent{event("disk", "host", "warning", "Disk 96% full", at(15, 10, 0), time.Time{})}
	if c := buildDailyCheck(in); c.Headline != "Disk 96% full since 10:00." || c.StaleNote == "" {
		t.Errorf("with an alert open: Headline %q, StaleNote %q; want the alert and the note", c.Headline, c.StaleNote)
	}
}

// An event that eased before it ended is listed as bad as it got.
func TestDailyCheckTimelineShowsThePeak(t *testing.T) {
	in := healthy()
	e := event("memory", "host", "warning", "System memory 91% used", at(15, 9, 0), at(15, 9, 30))
	e.Peak = "critical"
	in.Events = []store.AlertEvent{e}
	if got := buildDailyCheck(in).Since.Items[0].Severity; got != "critical" {
		t.Errorf("severity = %q, want the peak, critical", got)
	}
}

func TestDailyCheckCutTimelineKeepsTheWorst(t *testing.T) {
	in := healthy()
	for i := 0; i < 25; i++ {
		in.Events = append(in.Events, event("pressure", "engine:1", "warning", fmt.Sprintf("w%d", i), dcNow.Add(-time.Duration(i)*time.Minute), dcNow))
	}
	in.Events = append(in.Events, event("engine-down", "engine:1", "critical", "oMLX is not answering", dcNow.Add(-time.Hour), dcNow.Add(-50*time.Minute)))
	s := buildDailyCheck(in).Since
	if len(s.Items) != 20 || s.More != 6 {
		t.Fatalf("%d items, %d more; want 20 and 6", len(s.Items), s.More)
	}
	if s.Items[19].Text != "oMLX is not answering" {
		t.Errorf("the outage was cut: the last item is %+v", s.Items[19])
	}
	if s.Items[0].Text != "w0" || s.Items[18].Text != "w18" {
		t.Errorf("items run from %q to %q, want the newest first", s.Items[0].Text, s.Items[18].Text)
	}
}

func TestDailyCheckUnreadTimelineSaysSo(t *testing.T) {
	in := healthy()
	in.EventsErr = true
	if !buildDailyCheck(in).Since.Unread {
		t.Error("a timeline that could not be read passes for an empty one")
	}
}

func TestImageEngineCard(t *testing.T) {
	cfg := engine.Config{ID: 3, Name: "mfluxible", Type: engine.TypeMfluxible, BaseURL: "http://127.0.0.1:8420/v1"}
	card := func(models int) EngineCard {
		in := healthy()
		in.Snap.Engines = []monitor.EngineStatus{{Config: cfg, Reading: monitor.EngineReading{State: "running", Active: -1, Waiting: -1,
			TotalRequests: -1, MemUsed: 4900000000, MemCeiling: -1, Models: models, ImageModel: "FLUX.2-klein-4B"}}}
		return buildDailyCheck(in).Engines[0]
	}
	if c := card(1); c.State != "running" || c.StateText != "Running" || c.Detail != "FLUX.2-klein-4B" {
		t.Errorf("loaded card = %+v", c)
	}
	if c := card(0); c.Detail != "loading the model" {
		t.Errorf("loading card = %+v", c)
	}
}

func TestStartingCard(t *testing.T) {
	cfg := engine.Config{ID: 3, Name: "mfluxible", Type: engine.TypeMfluxible, BaseURL: "http://127.0.0.1:8420/v1"}
	in := healthy()
	in.Snap.Engines = []monitor.EngineStatus{{Config: cfg, Reading: monitor.EngineReading{State: "down", Active: -1, Waiting: -1,
		TotalRequests: -1, MemUsed: -1, MemCeiling: -1, Models: -1}, DownSince: at(15, 10, 2), StartingSince: at(15, 10, 2)}}
	if c := buildDailyCheck(in).Engines[0]; c.State != "starting" || c.StateText != "Starting since 10:02" {
		t.Errorf("card = %+v", c)
	}
	in.Snap.Open = []store.AlertEvent{{Key: alert.KeyEngineStarting, Subject: "engine:3", Severity: "warning", Peak: "warning",
		Text: "mfluxible is starting (since 10:02)", StartedAt: at(15, 10, 2)}}
	c := buildDailyCheck(in)
	if c.Headline != "mfluxible is starting (since 10:02)." {
		t.Errorf("headline = %q", c.Headline)
	}
	if a := c.Attention[0]; a.Action.Href != "/admin/engines/service?engine=3" || !strings.Contains(a.Evidence, "first start") {
		t.Errorf("attention = %+v", a)
	}
}

// TestEngineCardBrief: the engine chips' status line is the card's state text,
// then its detail when there is one.
func TestEngineCardBrief(t *testing.T) {
	for _, c := range []struct {
		card EngineCard
		want string
	}{
		{EngineCard{StateText: "Running", Detail: "2 models · 38.0 GiB"}, "Running · 2 models · 38.0 GiB"},
		{EngineCard{StateText: "Running", Detail: "flux2-klein-4b"}, "Running · flux2-klein-4b"},
		{EngineCard{StateText: "Not answering since 10:02"}, "Not answering since 10:02"},
	} {
		if got := c.card.Brief(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.card, got, c.want)
		}
	}
}
