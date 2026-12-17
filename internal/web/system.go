package web

import (
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"gateway42/internal/alert"
	"gateway42/internal/host"
	"gateway42/internal/monitor"
	"gateway42/internal/store"
)

// The System page: the Mac's readings now, their history, and the alerts. All
// of it comes from the monitor and its tables; opening the page reads nothing
// from the Mac or an engine.

// SystemData is the System page.
type SystemData struct {
	BaseData
	Now       []SystemTile
	CheckedAt string // when the readings are from; "" before the first
	StaleNote string

	Range      string // "24h" or "7d"
	HistoryErr bool
	Host       []template.HTML
	Engines    []EngineCharts

	Open              []AlertRow
	Alerts            []AlertRow
	AlertsErr         bool
	More              bool // the history has more than alertRows events
	Subjects          []SubjectOption
	Subject, Severity string // the filters in force; "" = all
}

// SystemTile is one reading. Pct < 0 draws no meter.
type SystemTile struct {
	Label, Value, Unit, Note string
	Level                    string // "", "warn" or "crit": its alert would fire
	Pct                      float64
}

// EngineCharts is one engine's charts.
type EngineCharts struct {
	Name   string
	Charts []template.HTML
}

// AlertRow is one event in the alert lists.
type AlertRow struct {
	When, Severity, About, Text string
	Open                        bool
}

// SubjectOption is one entry of the alert history's subject filter.
type SubjectOption struct{ Value, Label string }

// alertRows is how many events the history lists.
const alertRows = 200

// systemRanges are the history's periods and the width of a chart point.
var systemRanges = map[string]struct{ period, bucket time.Duration }{
	"24h": {24 * time.Hour, 5 * time.Minute},
	"7d":  {7 * 24 * time.Hour, 30 * time.Minute},
}

func (ws *Server) handleSystemPage(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if !ws.requirePasswordChanged(w, r) {
		return
	}
	now := time.Now()
	var snap monitor.Snapshot
	var interval time.Duration
	if ws.monitor != nil {
		snap, interval = ws.monitor.Latest(), ws.monitor.Interval()
	}

	d := SystemData{
		BaseData:  ws.newBaseData(w, r),
		Now:       systemNow(snap, monitor.LoadThresholds(ws.store)),
		StaleNote: staleNote(snap.At, interval, now, time.Local),
		Range:     r.URL.Query().Get("range"),
		Subjects:  []SubjectOption{{alert.SubjectHost, "This Mac"}, {alert.SubjectGateway, "gateway42"}},
	}
	if !snap.At.IsZero() {
		d.CheckedAt = when(snap.At, now, time.Local)
	}
	if _, ok := systemRanges[d.Range]; !ok {
		d.Range = "24h"
	}
	for _, c := range ws.engines.Configs() {
		d.Subjects = append(d.Subjects, SubjectOption{alert.EngineSubject(c.ID), c.Name})
	}
	ws.systemHistory(&d, now, interval)

	// A filter this page did not offer is no filter.
	names := map[string]string{}
	for _, s := range d.Subjects {
		names[s.Value] = s.Label
	}
	if s := r.URL.Query().Get("subject"); names[s] != "" {
		d.Subject = s
	}
	switch s := r.URL.Query().Get("severity"); s {
	case alert.Info.String(), alert.Warning.String(), alert.Critical.String():
		d.Severity = s
	}
	for _, e := range snap.Open {
		d.Open = append(d.Open, alertRow(e, e.Severity, names, now))
	}
	events, err := ws.store.AlertEvents(store.AlertQuery{From: now.AddDate(0, 0, -monitor.EventDays),
		Subject: d.Subject, Severity: d.Severity, Limit: alertRows + 1})
	if err != nil {
		slog.Error("system page: alert events", "err", err)
		d.AlertsErr = true
	}
	if len(events) > alertRows {
		events, d.More = events[:alertRows], true
	}
	for _, e := range events {
		d.Alerts = append(d.Alerts, alertRow(e, e.Peak, names, now))
	}
	ws.renderPage(w, "system", d)
}

// alertRow is an event as the lists show it. The history passes the peak as
// severity: it is what the filter matches and how bad it got.
func alertRow(e store.AlertEvent, severity string, names map[string]string, now time.Time) AlertRow {
	it := timelineItem(e, now, time.Local)
	about := names[e.Subject]
	if about == "" {
		if client, ok := strings.CutPrefix(e.Subject, alert.ClientSubject("")); ok {
			about = client
		} else if _, ok := subjectEngineID(e.Subject); ok {
			about = "A removed engine"
		} else {
			about = e.Subject
		}
	}
	return AlertRow{When: it.When, Severity: severity, About: about, Text: it.Text, Open: e.ClearedAt.IsZero()}
}

// systemNow is the latest reading of the Mac. A figure nobody could read says
// so; it is never a zero.
func systemNow(snap monitor.Snapshot, th alert.Thresholds) []SystemTile {
	h := snap.Host
	if !snap.HasHost {
		h = host.Reading{CPUPct: -1, GPUPct: -1, MemUsed: -1, DiskUsed: -1}
	}
	th = th.Resolve()
	pctTile := func(label string, pct float64, note, level string) SystemTile {
		if pct < 0 {
			return SystemTile{Label: label, Note: "not available", Pct: -1}
		}
		return SystemTile{Label: label, Value: fmt.Sprintf("%.0f", pct), Unit: "%", Note: note, Level: level, Pct: pct}
	}
	share := func(used, total int64) float64 {
		if used < 0 || total <= 0 {
			return -1
		}
		return float64(used) / float64(total) * 100
	}

	mem, disk := share(h.MemUsed, h.MemTotal), share(h.DiskUsed, h.DiskTotal)
	memLevel, diskLevel := "", ""
	switch {
	case mem >= th.MemCritPct:
		memLevel = "crit"
	case mem >= th.MemWarnPct:
		memLevel = "warn"
	}
	if disk >= th.DiskWarnPct {
		diskLevel = "warn"
	}
	thermal := SystemTile{Label: "Thermal state", Note: "not available", Pct: -1}
	switch h.Thermal {
	case "":
	case "warning":
		thermal.Value, thermal.Note, thermal.Level = "Throttling", "macOS is slowing the Mac down to cool it", "crit"
	default:
		thermal.Value, thermal.Note = "Normal", "macOS reports no throttling"
	}
	return []SystemTile{
		pctTile("Processor", h.CPUPct, "of all cores", ""),
		pctTile("Graphics", h.GPUPct, "of the graphics cores", ""),
		pctTile("Memory", mem, gibs(h.MemUsed)+" of "+gibs(h.MemTotal)+" GiB", memLevel),
		pctTile("Disk", disk, gibs(h.DiskUsed)+" of "+gibs(h.DiskTotal)+" GiB, startup disk", diskLevel),
		thermal,
	}
}

// systemHistory fills in the charts of d.Range. Readings are interval apart,
// so two points can be that much more than a bucket apart with nothing
// missing between them.
func (ws *Server) systemHistory(d *SystemData, now time.Time, interval time.Duration) {
	rg := systemRanges[d.Range]
	from := now.Add(-rg.period)
	opts := func(title, of, unit string, top float64) ChartOpts {
		return ChartOpts{Title: title, Of: of, Unit: unit, Max: top, From: from, To: now, Step: rg.bucket + interval}
	}
	fail := func(what string, err error) {
		slog.Error("system page: "+what, "err", err)
		d.HistoryErr = true
	}

	hp, err := ws.store.HostSeries(from, rg.bucket)
	if err != nil {
		fail("host history", err)
		return
	}
	hostChart := func(title string, v func(store.HostPoint) float64) {
		s := ChartSeries{Name: title}
		for _, p := range hp {
			s.Points = append(s.Points, ChartPoint{p.At, v(p)})
		}
		d.Host = append(d.Host, lineChart(opts(title, "", "%", 100), s))
	}
	hostChart("Processor", func(p store.HostPoint) float64 { return p.CPUPct })
	hostChart("Graphics", func(p store.HostPoint) float64 { return p.GPUPct })
	hostChart("Memory", func(p store.HostPoint) float64 { return p.MemPct })
	hostChart("Disk", func(p store.HostPoint) float64 { return p.DiskPct })

	asGiB := func(b int64) float64 {
		if b < 0 {
			return -1
		}
		return float64(b) / float64(int64(1)<<30)
	}
	for _, c := range ws.engines.Configs() {
		ep, err := ws.store.EngineSeries(c.ID, from, rg.bucket)
		if err != nil {
			fail("engine history", err)
			return
		}
		sp, err := ws.store.SpeedSeries(c.Name, from, rg.bucket)
		if err != nil {
			fail("speed history", err)
			return
		}
		active, used := ChartSeries{Name: "Active requests"}, ChartSeries{Name: "Used"}
		ceiling, speed := ChartSeries{Name: "Ceiling", Class: "is-ref"}, ChartSeries{Name: "Generation speed"}
		for _, p := range ep {
			active.Points = append(active.Points, ChartPoint{p.At, p.Active})
			used.Points = append(used.Points, ChartPoint{p.At, asGiB(p.MemUsed)})
			ceiling.Points = append(ceiling.Points, ChartPoint{p.At, asGiB(p.MemCeiling)})
		}
		for _, p := range sp {
			speed.Points = append(speed.Points, ChartPoint{p.At, p.OutTPS})
		}
		d.Engines = append(d.Engines, EngineCharts{Name: c.Name, Charts: []template.HTML{
			lineChart(opts("Active requests", c.Name, "", 0), active),
			lineChart(opts("Model memory", c.Name, " GiB", 0), used, ceiling),
			lineChart(opts("Generation speed", c.Name, " tok/s", 0), speed),
		}})
	}
}
