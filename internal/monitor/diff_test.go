package monitor

import (
	"testing"
	"time"

	"gateway42/internal/alert"
	"gateway42/internal/store"
)

func TestDiffOpensUpdatesAndClears(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	t0 := now.Add(-time.Hour)
	memWarn := store.AlertEvent{ID: 1, Key: "memory", Subject: "host", Severity: "warning", Peak: "warning", Text: "System memory 91% used", StartedAt: t0}
	memCrit := store.AlertEvent{ID: 1, Key: "memory", Subject: "host", Severity: "critical", Peak: "critical", Text: "System memory 96% used", StartedAt: t0}
	down7 := store.AlertEvent{ID: 2, Key: "engine-down", Subject: "engine:7", Severity: "warning", Peak: "warning", Text: "Box is not answering", StartedAt: t0}
	fire := func(sev alert.Severity, text string) alert.Result {
		return alert.Result{Alerts: []alert.Alert{{Key: "memory", Subject: "host", Severity: sev, Text: text}}}
	}
	ids := map[int]bool{1: true}

	cases := []struct {
		name string
		open []store.AlertEvent
		res  alert.Result
		want store.AlertDiff
	}{
		{"new alert opens", nil, fire(alert.Warning, "System memory 91% used"),
			store.AlertDiff{Opened: []store.AlertEvent{{Key: "memory", Subject: "host", Severity: "warning", Peak: "warning", Text: "System memory 91% used", StartedAt: now}}}},
		{"same alert, nothing to write", []store.AlertEvent{memWarn}, fire(alert.Warning, "System memory 91% used"), store.AlertDiff{}},
		{"severity rises", []store.AlertEvent{memWarn}, fire(alert.Critical, "System memory 96% used"),
			store.AlertDiff{Updated: []store.AlertEvent{{ID: 1, Key: "memory", Subject: "host", Severity: "critical", Peak: "critical", Text: "System memory 96% used", StartedAt: t0}}}},
		{"severity eases, peak stays", []store.AlertEvent{memCrit}, fire(alert.Warning, "System memory 92% used"),
			store.AlertDiff{Updated: []store.AlertEvent{{ID: 1, Key: "memory", Subject: "host", Severity: "warning", Peak: "critical", Text: "System memory 92% used", StartedAt: t0}}}},
		{"text changes", []store.AlertEvent{memWarn}, fire(alert.Warning, "System memory 93% used"),
			store.AlertDiff{Updated: []store.AlertEvent{{ID: 1, Key: "memory", Subject: "host", Severity: "warning", Peak: "warning", Text: "System memory 93% used", StartedAt: t0}}}},
		{"gone clears", []store.AlertEvent{memWarn}, alert.Result{},
			store.AlertDiff{Closed: []store.AlertEvent{withEnd(memWarn, now, store.EndedCleared)}}},
		{"removed engine", []store.AlertEvent{down7}, alert.Result{},
			store.AlertDiff{Closed: []store.AlertEvent{withEnd(down7, now, store.EndedEngineRemoved)}}},
	}
	for _, c := range cases {
		got := diffAlerts(c.open, c.res, ids, now)
		if !sameDiff(got, c.want) {
			t.Errorf("%s:\n got  %+v\n want %+v", c.name, got, c.want)
		}
	}
}

func TestDiffKeepsUnknownFamiliesOpen(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	open := []store.AlertEvent{
		{ID: 1, Key: "memory", Subject: "host", Severity: "warning", Peak: "warning", Text: "m", StartedAt: now.Add(-time.Hour)},
		{ID: 2, Key: "quota", Subject: "client:alice", Severity: "warning", Peak: "warning", Text: "q", StartedAt: now.Add(-time.Hour)},
	}
	res := alert.Result{Unknown: []alert.Family{{Key: "memory", Subject: "host"}, {Key: "quota", Subject: "*"}}}
	if d := diffAlerts(open, res, nil, now); !d.Empty() {
		t.Errorf("unknown families changed: %+v", d)
	}
}

func withEnd(e store.AlertEvent, at time.Time, ended string) store.AlertEvent {
	e.ClearedAt, e.Ended = at, ended
	return e
}

func sameEvents(a, b []store.AlertEvent) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		if x.ID != y.ID || x.Key != y.Key || x.Subject != y.Subject || x.Severity != y.Severity || x.Peak != y.Peak ||
			x.Text != y.Text || !x.StartedAt.Equal(y.StartedAt) || !x.ClearedAt.Equal(y.ClearedAt) || x.Ended != y.Ended {
			return false
		}
	}
	return true
}

func sameDiff(a, b store.AlertDiff) bool {
	return sameEvents(a.Opened, b.Opened) && sameEvents(a.Updated, b.Updated) && sameEvents(a.Closed, b.Closed)
}
