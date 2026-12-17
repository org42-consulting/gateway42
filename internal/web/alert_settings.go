package web

import (
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"gateway42/internal/alert"
	"gateway42/internal/monitor"
)

// alertSettingsPage is where the Alerts card lives.
const alertSettingsPage = "/admin/settings-page#alerts"

// AlertField is one threshold on the Alerts card: how it is shown and which
// values it takes.
type AlertField struct {
	Name, Label, Hint, Unit string
	Min, Max                float64
	Whole                   bool // whole numbers only
	Value                   float64
}

// Number is Value as the form shows it.
func (f AlertField) Number() string { return strconv.FormatFloat(f.Value, 'f', -1, 64) }

// allowed says which values f takes, for a refusal.
func (f AlertField) allowed() string {
	kind := "a number"
	if f.Whole {
		kind = "a whole number"
	}
	return fmt.Sprintf("%s from %g to %g", kind, f.Min, f.Max)
}

// parse reads what the form sent for f.
func (f AlertField) parse(s string) (float64, bool) {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(v) || v < f.Min || v > f.Max || (f.Whole && v != math.Trunc(v)) {
		return 0, false
	}
	return v, true
}

// alertFields is the card, in order, with t's values.
func alertFields(t alert.Thresholds) []AlertField {
	return []AlertField{
		{"mem_warn_pct", "Memory warning", "Warn when the Mac's memory is this full, until it is 2 points below.", "%", 1, 100, false, t.MemWarnPct},
		{"mem_crit_pct", "Memory critical", "At or above the warning.", "%", 1, 100, false, t.MemCritPct},
		{"disk_warn_pct", "Disk warning", "Warn when the startup disk is this full, until it is 2 points below.", "%", 1, 100, false, t.DiskWarnPct},
		{"quota_warn_pct", "Quota warning", "Warn when a client has used this much of its daily tokens.", "%", 1, 100, false, t.QuotaWarnPct},
		{"down_after_polls", "Checks before an engine is down", "More checks ignore short hiccups but report an outage later.", "checks", 1, 20, true, float64(t.DownAfter)},
		{"stall_after_polls", "Checks before a queue is stuck", "Requests are waiting and none finish for this many checks.", "checks", 1, 20, true, float64(t.StallAfter)},
		{"engine_crit_after_hours", "Hours until critical", "A down oMLX engine is always critical; this is for the others. 0 = never.", "hours", 0, 168, false, t.EngineCritAfterHours},
	}
}

// checkEvery is the monitor's interval in words, for the card.
func (ws *Server) checkEvery() string {
	every := 15 * time.Second
	if ws.monitor != nil {
		every = ws.monitor.Interval()
	}
	return fmt.Sprintf("%g s", every.Seconds())
}

// handleAlertSettings saves the Alerts card. One bad value refuses the whole
// form, so what is stored is always something the admin saw together.
func (ws *Server) handleAlertSettings(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if !ws.parseAdminForm(w, r, alertSettingsPage) {
		return
	}
	refuse := func(msg string) {
		ws.addFlash(w, r, "error", msg)
		http.Redirect(w, r, alertSettingsPage, http.StatusFound)
	}
	v := map[string]float64{}
	for _, f := range alertFields(alert.Thresholds{}) {
		n, ok := f.parse(r.PostFormValue(f.Name))
		if !ok {
			refuse(fmt.Sprintf("%s must be %s", f.Label, f.allowed()))
			return
		}
		v[f.Name] = n
	}
	if v["mem_crit_pct"] < v["mem_warn_pct"] {
		refuse("Memory critical must be at or above memory warning")
		return
	}
	t := alert.Thresholds{MemWarnPct: v["mem_warn_pct"], MemCritPct: v["mem_crit_pct"], DiskWarnPct: v["disk_warn_pct"],
		DownAfter: int(v["down_after_polls"]), StallAfter: int(v["stall_after_polls"]),
		EngineCritAfterHours: v["engine_crit_after_hours"], QuotaWarnPct: v["quota_warn_pct"]}
	if err := monitor.SaveThresholds(ws.store, t); err != nil {
		slog.Error("alert settings", "err", err)
		refuse("The alert settings could not be saved; the system log says why")
		return
	}
	slog.Info("alert settings", "mem_warn_pct", t.MemWarnPct, "mem_crit_pct", t.MemCritPct, "disk_warn_pct", t.DiskWarnPct,
		"down_after_polls", t.DownAfter, "stall_after_polls", t.StallAfter,
		"engine_crit_after_hours", t.EngineCritAfterHours, "quota_warn_pct", t.QuotaWarnPct)
	ws.addFlash(w, r, "success", "Alert settings saved")
	http.Redirect(w, r, alertSettingsPage, http.StatusFound)
}
