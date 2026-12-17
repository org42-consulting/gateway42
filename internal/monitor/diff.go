package monitor

import (
	"strconv"
	"strings"
	"time"

	"gateway42/internal/alert"
	"gateway42/internal/store"
)

type family struct{ key, subject string }

// diffAlerts turns one tick's rule result into changes to the open events:
// an alert with no open event opens one; an open event whose severity or text
// changed is updated (its peak only rises); an open event with no alert is
// kept when the tick could not decide it, closed as engine-removed when its
// engine is gone, and otherwise closed as cleared.
func diffAlerts(open []store.AlertEvent, res alert.Result, engineIDs map[int]bool, now time.Time) store.AlertDiff {
	firing := make(map[family]alert.Alert, len(res.Alerts))
	for _, a := range res.Alerts {
		firing[family{a.Key, a.Subject}] = a
	}
	seen := make(map[family]bool, len(open))
	var d store.AlertDiff
	for _, e := range open {
		f := family{e.Key, e.Subject}
		if seen[f] {
			// Two open events for one family should not happen; keep the
			// oldest and end the rest rather than carry the mistake forward.
			d.Closed = append(d.Closed, ended(e, now, store.EndedCleared))
			continue
		}
		seen[f] = true
		if id, ok := engineID(e.Subject); ok && !engineIDs[id] {
			d.Closed = append(d.Closed, ended(e, now, store.EndedEngineRemoved))
			continue
		}
		a, ok := firing[f]
		if !ok {
			if !res.IsUnknown(e.Key, e.Subject) {
				d.Closed = append(d.Closed, ended(e, now, store.EndedCleared))
			}
			continue
		}
		sev := a.Severity.String()
		if sev == e.Severity && a.Text == e.Text {
			continue
		}
		u := e
		u.Severity, u.Text = sev, a.Text
		if a.Severity > alert.ParseSeverity(e.Peak) {
			u.Peak = sev
		}
		d.Updated = append(d.Updated, u)
	}
	for _, a := range res.Alerts {
		if seen[family{a.Key, a.Subject}] {
			continue
		}
		d.Opened = append(d.Opened, opened(a, now))
	}
	return d
}

func opened(a alert.Alert, now time.Time) store.AlertEvent {
	sev := a.Severity.String()
	return store.AlertEvent{Key: a.Key, Subject: a.Subject, Severity: sev, Peak: sev, Text: a.Text, StartedAt: now}
}

func ended(e store.AlertEvent, at time.Time, how string) store.AlertEvent {
	e.ClearedAt, e.Ended = at, how
	return e
}

// engineID reads N from an "engine:N" subject.
func engineID(subject string) (int, bool) {
	rest, ok := strings.CutPrefix(subject, "engine:")
	if !ok {
		return 0, false
	}
	id, err := strconv.Atoi(rest)
	return id, err == nil
}

// applyDiff is the open list after a diff, for the page's view when the diff
// could not be saved.
func applyDiff(open []store.AlertEvent, d store.AlertDiff) []store.AlertEvent {
	gone := map[int64]bool{}
	for _, e := range d.Closed {
		gone[e.ID] = true
	}
	updated := map[int64]store.AlertEvent{}
	for _, e := range d.Updated {
		updated[e.ID] = e
	}
	var out []store.AlertEvent
	for _, e := range open {
		if gone[e.ID] {
			continue
		}
		if u, ok := updated[e.ID]; ok {
			e = u
		}
		out = append(out, e)
	}
	for _, e := range d.Opened {
		if e.ClearedAt.IsZero() {
			out = append(out, e)
		}
	}
	return out
}
