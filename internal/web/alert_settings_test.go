package web

import (
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"gateway42/internal/alert"
	"gateway42/internal/monitor"
)

// alertForm is the defaults as the form sends them, with changes.
func alertForm(changes map[string]string) url.Values {
	v := url.Values{"mem_warn_pct": {"90"}, "mem_crit_pct": {"95"}, "disk_warn_pct": {"95"}, "down_after_polls": {"2"},
		"stall_after_polls": {"3"}, "engine_crit_after_hours": {"0"}, "quota_warn_pct": {"90"}}
	for k, s := range changes {
		v.Set(k, s)
	}
	return v
}

func TestAlertSettingsCardShowsCurrentValues(t *testing.T) {
	_, r, _ := dashSetup(t, newMonBox())
	body := serve(r, adminGet(t, "/admin/settings-page")).Body.String()
	if !strings.Contains(body, `id="alerts"`) {
		t.Fatal("no Alerts card")
	}
	for name, v := range alertForm(nil) {
		if !regexp.MustCompile(`name="` + name + `"[^>]* value="` + v[0] + `"`).MatchString(body) {
			t.Errorf("%s does not show its default %s", name, v[0])
		}
	}
	if !strings.Contains(body, "every 15 s") {
		t.Error("the card does not say how often the box is checked")
	}
}

func TestAlertSettingsSaves(t *testing.T) {
	_, r, _ := dashSetup(t, newMonBox())
	rec := serve(r, adminPost(t, "/admin/alert-settings", alertForm(map[string]string{
		"mem_warn_pct": "80", "mem_crit_pct": "85.5", "down_after_polls": " 4 ", "engine_crit_after_hours": "1.5"})))
	if rec.Code != 302 || rec.Header().Get("Location") != "/admin/settings-page#alerts" {
		t.Errorf("%d to %q", rec.Code, rec.Header().Get("Location"))
	}
	if f := flashesFrom(t, rec); !strings.Contains(f, "Alert settings saved") {
		t.Errorf("flash = %q", f)
	}
	want := alert.Thresholds{MemWarnPct: 80, MemCritPct: 85.5, DiskWarnPct: 95, DownAfter: 4, StallAfter: 3, EngineCritAfterHours: 1.5, QuotaWarnPct: 90}
	if got := monitor.LoadThresholds(st); got != want {
		t.Errorf("stored %+v, want %+v", got, want)
	}
}

func TestAlertSettingsRejectsNonsense(t *testing.T) {
	_, r, _ := dashSetup(t, newMonBox())
	for _, tc := range []struct{ field, value, flash string }{
		{"mem_crit_pct", "80", "Memory critical must be at or above memory warning"},
		{"mem_warn_pct", "abc", "Memory warning must be"},
		{"mem_warn_pct", "NaN", "Memory warning must be"},
		{"mem_warn_pct", "", "Memory warning must be"},
		{"disk_warn_pct", "101", "Disk warning must be"},
		{"down_after_polls", "0", "Checks before an engine is down must be"},
		{"down_after_polls", "2.5", "Checks before an engine is down must be"},
		{"stall_after_polls", "21", "Checks before a queue is stuck must be"},
		{"engine_crit_after_hours", "200", "Hours until critical must be"},
		{"engine_crit_after_hours", "-1", "Hours until critical must be"},
		{"quota_warn_pct", "0", "Quota warning must be"},
	} {
		rec := serve(r, adminPost(t, "/admin/alert-settings", alertForm(map[string]string{tc.field: tc.value})))
		if f := flashesFrom(t, rec); !strings.Contains(f, tc.flash) {
			t.Errorf("%s=%q: flash = %q, want %q", tc.field, tc.value, f, tc.flash)
		}
		if _, ok, _ := st.Setting(monitor.ThresholdsKey); ok {
			t.Fatalf("%s=%q was stored", tc.field, tc.value)
		}
	}
}

func TestAlertSettingsNeedsCSRF(t *testing.T) {
	dashSetup(t, newMonBox())
	router := setupRouter()
	req := requestWithSession(t, http.MethodPost, "/admin/alert-settings", map[interface{}]interface{}{"admin": true, csrfSessionKey: testCSRF})
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Body = io.NopCloser(strings.NewReader(alertForm(nil).Encode()))
	if rec := serve(router, req); rec.Code != http.StatusForbidden {
		t.Errorf("no token: %d, want 403", rec.Code)
	}
	if rec := serve(router, func() *http.Request {
		r := adminPost(t, "/admin/alert-settings", alertForm(nil))
		r.Header.Del("Cookie")
		return r
	}()); rec.Code == 200 || strings.Contains(rec.Header().Get("Location"), "settings") {
		t.Errorf("anonymous: %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	if _, ok, _ := st.Setting(monitor.ThresholdsKey); ok {
		t.Error("a refused post was stored")
	}
}
