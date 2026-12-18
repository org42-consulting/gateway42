package web

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"gateway42/internal/alert"
	"gateway42/internal/diagnose"
	"gateway42/internal/engine"
	"gateway42/internal/host"
	"gateway42/internal/monitor"
	"gateway42/internal/store"
)

// The daily check is the top of the dashboard: what the customer's admin
// reads first every morning. It is built from the monitor's latest readings
// and the alert timeline only, so the page never waits on an engine.

// Figure is one big number.
type Figure struct {
	Label, Value, Note string
	Level              string // "", "warn", "crit"
}

// Action is the one thing that helps with an attention item: a link, or a
// Start button when StartEngineID > 0.
type Action struct {
	Label, Href   string
	StartEngineID int
}

// AttentionItem is an open alert, in plain words, with what to do.
type AttentionItem struct {
	Severity, Text, Evidence string
	Action                   Action
}

// TimelineItem is one alert event since the admin's last visit.
type TimelineItem struct{ When, Text, Severity string }

// SinceVisit is the timeline since the previous dashboard visit.
type SinceVisit struct {
	Label string
	Items []TimelineItem
	More  int // events beyond the ones listed
	// Unread: the history could not be read, which is not an empty one.
	Unread bool
}

// EngineCard is one engine at a glance.
type EngineCard struct {
	ID                                   int
	Name, State, StateText, Detail, Href string
}

// Brief is the card in one line, as the Engines page's chips say it: the state
// text, then the detail when there is one.
func (c EngineCard) Brief() string {
	if c.Detail == "" {
		return c.StateText
	}
	return c.StateText + " · " + c.Detail
}

// DailyCheck is everything the daily check shows.
type DailyCheck struct {
	Ready          bool // false before the monitor's first tick
	Headline, Lede string
	CheckedAt      string // when the readings are from; "" before the first
	StaleNote      string // set when the readings are older than two ticks
	VisitFrom      string // the previous visit (RFC 3339) the refresh sends back; "" on the first
	AlertCount     int    // open warnings and criticals, as the nav badge counts them
	AlertCritical  bool
	Figures        []Figure
	Attention      []AttentionItem
	Since          SinceVisit
	Engines        []EngineCard
}

type dailyInput struct {
	Snap       monitor.Snapshot
	Interval   time.Duration      // between two checks
	Events     []store.AlertEvent // AlertEvents{From: From, To: Now}, newest first
	EventsErr  bool
	From       time.Time // the previous visit, or Now−24h on the first
	FirstVisit bool
	Counts     store.DayCounts
	CountsOK   bool
	Now        time.Time
	Loc        *time.Location
	Thresholds alert.Thresholds         // for the memory figure's colour
	Speeds     map[int][]diagnose.Speed // each oMLX engine's models, by engine id
}

// The settings that remember the latest full dashboard load, and where the
// timeline of the visit it belongs to starts.
const (
	lastVisitKey  = "dashboard_last_visit"
	visitStartKey = "dashboard_visit_start"
)

// sinceLimit is how many timeline items the dashboard lists.
const sinceLimit = 20

// buildDailyCheck is pure: no store, no clock, no I/O.
func buildDailyCheck(in dailyInput) DailyCheck {
	if in.Loc == nil {
		in.Loc = time.Local
	}
	c := DailyCheck{Ready: !in.Snap.At.IsZero()}
	c.Since = sinceVisit(in)
	if !c.Ready {
		return c
	}
	c.CheckedAt = when(in.Snap.At, in.Now, in.Loc)
	c.StaleNote = staleNote(in.Snap.At, in.Interval, in.Now, in.Loc)
	engines := map[int]monitor.EngineStatus{}
	for _, e := range in.Snap.Engines {
		engines[e.Config.ID] = e
	}

	var open []store.AlertEvent
	for _, e := range in.Snap.Open {
		if alert.ParseSeverity(e.Severity) >= alert.Warning {
			open = append(open, e)
		}
	}
	sort.SliceStable(open, func(i, j int) bool {
		si, sj := alert.ParseSeverity(open[i].Severity), alert.ParseSeverity(open[j].Severity)
		if si != sj {
			return si > sj
		}
		return open[i].StartedAt.After(open[j].StartedAt)
	})
	c.AlertCount = len(open)
	c.AlertCritical = len(open) > 0 && open[0].Severity == alert.Critical.String()
	switch {
	case len(open) > 0:
		c.Headline = headline(open[0], in.Now, in.Loc)
	case c.StaleNote != "":
		c.Headline = "Nothing was checked since " + c.CheckedAt + "."
	default:
		c.Headline = allClear(in.Snap.Engines)
	}
	for _, e := range open {
		c.Attention = append(c.Attention, AttentionItem{
			Severity: e.Severity,
			Text:     e.Text,
			Evidence: "Since " + when(e.StartedAt, in.Now, in.Loc) + ". " + meaning(e.Key),
			Action:   actionFor(e, engines),
		})
	}
	// Below the alerts, and not counted as one.
	c.Attention = append(c.Attention, slowItems(in)...)

	c.Lede = lede(in.Snap.Engines)
	c.Figures = figures(in)
	for _, e := range in.Snap.Engines {
		c.Engines = append(c.Engines, engineCard(e, in.Now, in.Loc))
	}
	return c
}

// allClear is the headline while no alert is open. An engine can be silent
// before its alert fires, or not have been read: then not everything runs.
func allClear(engines []monitor.EngineStatus) string {
	if len(engines) == 0 {
		return "No engine is set up yet."
	}
	unread := ""
	for _, e := range engines {
		switch e.Reading.State {
		case "down":
			return e.Config.Name + " did not answer the last check."
		case "":
			unread = e.Config.Name
		}
	}
	if unread != "" {
		return unread + " could not be checked just now."
	}
	return "Everything is running."
}

// headline is the alert as a sentence, with the time it started unless its text
// already gives a time or ends in a clause the "since" would attach to.
func headline(e store.AlertEvent, now time.Time, loc *time.Location) string {
	text := strings.TrimSuffix(e.Text, ".")
	switch e.Key {
	case alert.KeyEngineStopped, alert.KeyEngineStarting, alert.KeySupervisors, alert.KeyForeignPort, alert.KeyQuota, monitor.KeyStorage:
		return text + "."
	}
	return text + " since " + when(e.StartedAt, now, loc) + "."
}

// meaning says, in plain words, what an alert means for the box.
func meaning(key string) string {
	switch key {
	case alert.KeyEngineDown:
		return "Requests routed to it fail until it answers again."
	case alert.KeyEngineStopped:
		return "It was stopped from this page; requests routed to it fail until it is started."
	case alert.KeyEngineStarting:
		return "It was started from this page. A first start downloads and prepares its model; requests routed to it fail until it answers."
	case alert.KeyEngineAuth:
		return "The API key gateway42 keeps for it is wrong or was changed on the engine."
	case alert.KeyPressure:
		return "It is short of memory for its models and may unload them; fewer or smaller models help."
	case alert.KeyStall:
		return "Requests are waiting and none finish; the engine may be stuck."
	case alert.KeySupervisors:
		return "Two services start the same engine; only one should."
	case alert.KeyForeignPort:
		return "A process no service started holds the port, so the service cannot start."
	case alert.KeyMemory:
		return "The Mac is short of memory; models may be slow or fail to load."
	case alert.KeyDisk:
		return "Little disk space is left; downloads and logs may fail."
	case alert.KeyThermal:
		return "The Mac is hot and slowing itself down; generation is slower."
	case alert.KeyQuota:
		return "Its requests are refused once the quota is used."
	case monitor.KeyStorage:
		return "Readings and alerts are not being kept; the page shows what is in memory."
	}
	return ""
}

func actionFor(e store.AlertEvent, engines map[int]monitor.EngineStatus) Action {
	id, isEngine := subjectEngineID(e.Subject)
	switch e.Key {
	case alert.KeyEngineDown, alert.KeyEngineStopped, alert.KeyEngineAuth:
		if !isEngine {
			return Action{}
		}
		es := engines[id]
		if e.Key != alert.KeyEngineAuth && startable(es) {
			return Action{Label: "Start " + es.Config.Name, StartEngineID: id}
		}
		return Action{Label: "Check its connection", Href: fmt.Sprintf("/admin/engines/config?engine=%d#set-connection", id)}
	case alert.KeyPressure, alert.KeyStall:
		return engineAction(id)
	case alert.KeyEngineStarting, alert.KeySupervisors, alert.KeyForeignPort:
		return Action{Label: "Open Host & logs", Href: fmt.Sprintf("/admin/engines/service?engine=%d", id)}
	case alert.KeyMemory, alert.KeyDisk, alert.KeyThermal:
		return Action{Label: "Open System", Href: "/admin/system"}
	case alert.KeyQuota:
		return Action{Label: "Open Clients", Href: "/admin/clients"}
	}
	return Action{}
}

func engineAction(id int) Action {
	return Action{Label: "Open the engine", Href: fmt.Sprintf("/admin/engines?engine=%d", id)}
}

// startable: an engine on this Mac, of a kind gateway42 runs, whose service
// the last probe found.
func startable(es monitor.EngineStatus) bool {
	return engine.KindOf(es.Config.Type).Service != nil && host.IsLocalURL(es.Config.BaseURL) &&
		es.Supervisor != nil && es.Supervisor.Active() != nil
}

func subjectEngineID(subject string) (int, bool) {
	rest, ok := strings.CutPrefix(subject, "engine:")
	if !ok {
		return 0, false
	}
	id, err := strconv.Atoi(rest)
	return id, err == nil
}

func gibs(b int64) string { return fmt.Sprintf("%.1f", float64(b)/float64(int64(1)<<30)) }

func lede(engines []monitor.EngineStatus) string {
	var have, running, unknown bool
	var models int
	var used, ceiling int64
	for _, e := range engines {
		if e.Config.Type != engine.TypeOMLX {
			continue
		}
		have = true
		r := e.Reading
		if r.State != "running" {
			continue
		}
		running = true
		if r.Models < 0 || r.MemUsed < 0 || r.MemCeiling <= 0 {
			unknown = true
			continue
		}
		models += r.Models
		used += r.MemUsed
		ceiling += r.MemCeiling
	}
	switch {
	case !have:
		return ""
	case !running:
		return "No oMLX engine is answering."
	case unknown:
		return "oMLX is answering; its model figures are not available."
	}
	noun := "models"
	if models == 1 {
		noun = "model"
	}
	return fmt.Sprintf("%d %s loaded, using %s GiB of oMLX's %s GiB.", models, noun, gibs(used), gibs(ceiling))
}

func figures(in dailyInput) []Figure {
	na := func(label string) Figure { return Figure{Label: label, Value: "—", Note: "not available"} }
	var out []Figure

	h := in.Snap.Host
	if !in.Snap.HasHost || h.MemUsed < 0 || h.MemTotal <= 0 {
		out = append(out, na("Mac memory"))
	} else {
		pct := float64(h.MemUsed) / float64(h.MemTotal) * 100
		f := Figure{Label: "Mac memory", Value: gibs(h.MemUsed) + " of " + gibs(h.MemTotal) + " GiB", Note: fmt.Sprintf("%.0f%% used", pct)}
		th := in.Thresholds.Resolve()
		switch {
		case pct >= th.MemCritPct:
			f.Level = "crit"
		case pct >= th.MemWarnPct:
			f.Level = "warn"
		}
		out = append(out, f)
	}

	count := func(label string, n int64) Figure {
		if !in.CountsOK {
			return na(label)
		}
		return Figure{Label: label, Value: compactCount(int(n)), Note: "since 00:00"}
	}
	out = append(out, count("Tokens today", in.Counts.Tokens))
	if in.CountsOK && in.Counts.RendersEver {
		out = append(out, count("Renders today", in.Counts.Renders))
	} else {
		out = append(out, count("Requests today", in.Counts.Requests))
	}
	return out
}

func sinceVisit(in dailyInput) SinceVisit {
	s := SinceVisit{Label: "In the last 24 hours", Unread: in.EventsErr}
	if !in.FirstVisit {
		s.Label = "Since your last visit (" + in.From.In(in.Loc).Format("Mon 2 Jan, 15:04") + ")"
	}
	listed := worst(in.Events, sinceLimit)
	s.More = len(in.Events) - len(listed)
	for _, e := range listed {
		s.Items = append(s.Items, timelineItem(e, in.Now, in.Loc))
	}
	return s
}

// worst is the n events that got worst, the newer first among equals, in the
// order they came: a run of warnings must not push an outage off the page.
func worst(events []store.AlertEvent, n int) []store.AlertEvent {
	if len(events) <= n {
		return events
	}
	order := make([]int, len(events))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool {
		return alert.ParseSeverity(events[order[i]].Peak) > alert.ParseSeverity(events[order[j]].Peak)
	})
	order = order[:n]
	sort.Ints(order)
	out := make([]store.AlertEvent, n)
	for i, k := range order {
		out[i] = events[k]
	}
	return out
}

// timelineItem is an event as the timelines list it: when it was, how bad it
// got, and what, with how it ended when that was not simply that it cleared.
func timelineItem(e store.AlertEvent, now time.Time, loc *time.Location) TimelineItem {
	it := TimelineItem{When: when(e.StartedAt, now, loc), Text: e.Text, Severity: e.Peak}
	if !e.ClearedAt.IsZero() {
		it.When = span(e.StartedAt, e.ClearedAt, now, loc)
		switch e.Ended {
		case store.EndedGatewayStopped:
			it.Text += " (until gateway42 stopped)"
		case store.EndedEngineRemoved:
			it.Text += " (until the engine was removed)"
		}
	}
	return it
}

func engineCard(e monitor.EngineStatus, now time.Time, loc *time.Location) EngineCard {
	c := EngineCard{ID: e.Config.ID, Name: e.Config.Name, Href: fmt.Sprintf("/admin/engines?engine=%d", e.Config.ID)}
	r := e.Reading
	switch {
	case !e.StartingSince.IsZero() && r.State != "running":
		c.State, c.StateText = "starting", "Starting since "+when(e.StartingSince, now, loc)
	case !e.StoppedAt.IsZero() && r.State != "running":
		c.State, c.StateText = "stopped", "Stopped by the admin"
	case r.State == "running":
		c.State, c.StateText = "running", "Running"
		switch {
		case e.Config.Type == engine.TypeOMLX && r.Models >= 0 && r.MemUsed >= 0:
			c.Detail = fmt.Sprintf("%d models · %s GiB", r.Models, gibs(r.MemUsed))
		case engine.KindOf(e.Config.Type).Reader == engine.ReaderImage && r.Models == 0:
			c.Detail = "loading the model"
		case engine.KindOf(e.Config.Type).Reader == engine.ReaderImage:
			c.Detail = r.ImageModel
		}
	case r.State == "down":
		c.State, c.StateText = "down", "Not answering"
		if !e.DownSince.IsZero() {
			c.StateText += " since " + when(e.DownSince, now, loc)
		}
	case r.State == "auth":
		c.State, c.StateText = "auth", "Key rejected"
	default:
		c.State, c.StateText = "unknown", "Checking…"
	}
	return c
}

// when is a time as the timeline says it: "15:04" today, "Mon 15:04" in the
// last six days, "2 Jan 15:04" before that.
func when(t, now time.Time, loc *time.Location) string {
	t, now = t.In(loc), now.In(loc)
	ty, tm, td := t.Date()
	ny, nm, nd := now.Date()
	if ty == ny && tm == nm && td == nd {
		return t.Format("15:04")
	}
	today := time.Date(ny, nm, nd, 0, 0, 0, 0, loc)
	if !t.Before(today.AddDate(0, 0, -6)) {
		return t.Format("Mon 15:04")
	}
	return t.Format("2 Jan 15:04")
}

// span is a closed event's time: its start as when says it, then its end's
// clock time on the same day, or the end as when says it on another. An event
// that came and went within a minute shows that one time.
func span(start, end, now time.Time, loc *time.Location) string {
	s, e := start.In(loc), end.In(loc)
	if s.Truncate(time.Minute).Equal(e.Truncate(time.Minute)) {
		return when(start, now, loc)
	}
	sy, sm, sd := s.Date()
	ey, em, ed := e.Date()
	if sy == ey && sm == em && sd == ed {
		return when(start, now, loc) + "–" + e.Format("15:04")
	}
	return when(start, now, loc) + "–" + when(end, now, loc)
}

// compactCount formats a count for a key figure: exact with thousands
// separators below 100,000, then rounded to k, then to M with three
// significant digits (1.84M, 12.4M).
func compactCount(n int) string {
	switch {
	case n <= 0:
		return "0"
	case n < 100_000:
		return groupThousands(n)
	case n < 1_000_000:
		return fmt.Sprintf("%dk", (n+500)/1000)
	default:
		m := float64(n) / 1e6
		prec := 2
		if m >= 100 {
			prec = 0
		} else if m >= 10 {
			prec = 1
		}
		out := strconv.FormatFloat(m, 'f', prec, 64)
		if strings.Contains(out, ".") {
			out = strings.TrimRight(strings.TrimRight(out, "0"), ".")
		}
		return out + "M"
	}
}

func groupThousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
