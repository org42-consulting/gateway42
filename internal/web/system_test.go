package web

import (
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gateway42/internal/monitor"
	"gateway42/internal/store"
)

// systemSetup is an admin console after one tick over b; the result gets a
// System page.
func systemSetup(t *testing.T, b *monBox) func(query string) string {
	t.Helper()
	ws, r, m := dashSetup(t, b)
	ws.engines = useEngines(t, b.cfgs, nil)
	b.tick(m, 1)
	return func(query string) string {
		rec := serve(r, adminGet(t, "/admin/system"+query))
		if rec.Code != 200 {
			t.Fatalf("GET /admin/system%s: %d", query, rec.Code)
		}
		return rec.Body.String()
	}
}

// tile is the Now section's tile with that label.
func tile(t *testing.T, body, label string) string {
	t.Helper()
	m := regexp.MustCompile(`(?s)<div class="hl-tile[^"]*"[^>]*><span class="ov-label">` + label + `</span>.*?</div>`).FindString(body)
	if m == "" {
		t.Fatalf("no %s tile", label)
	}
	return m
}

func TestSystemPageShowsNotAvailable(t *testing.T) {
	b := newMonBox()
	b.host.GPUPct = -1
	body := systemSetup(t, b)("")
	if g := tile(t, body, "Graphics"); !strings.Contains(g, "not available") {
		t.Errorf("Graphics = %s, want not available", g)
	}
	if m := tile(t, body, "Memory"); !strings.Contains(m, "40%") || !strings.Contains(m, "40.0 of 100.0 GiB") {
		t.Errorf("Memory = %s", m)
	}
}

func TestSystemPageColoursWhatWouldAlert(t *testing.T) {
	b := newMonBox()
	b.host.MemUsed, b.host.DiskUsed, b.host.DiskTotal = 96*gib, 96, 100
	b.host.Thermal = "warning"
	body := systemSetup(t, b)("")
	for label, class := range map[string]string{"Processor": "", "Memory": "is-crit", "Disk": "is-warn", "Thermal state": "is-crit"} {
		got := tile(t, body, label)
		if has := strings.Contains(got, "is-crit") || strings.Contains(got, "is-warn"); has != (class != "") || !strings.Contains(got, class) {
			t.Errorf("%s = %s, want class %q", label, got, class)
		}
	}
}

func TestSystemPageBeforeFirstTick(t *testing.T) {
	_, r, _ := dashSetup(t, newMonBox())
	body := serve(r, adminGet(t, "/admin/system")).Body.String()
	if m := tile(t, body, "Memory"); !strings.Contains(m, "not available") {
		t.Errorf("before any reading: %s", m)
	}
}

func TestSystemPageRangeAndFilters(t *testing.T) {
	get := systemSetup(t, newMonBox())
	now := time.Now()
	if err := st.SaveTick(nil, nil, store.AlertDiff{Opened: []store.AlertEvent{
		event("disk", "host", "warning", "Disk 96% full", now.Add(-3*time.Hour), now.Add(-2*time.Hour)),
		event("engine-down", "engine:1", "critical", "oMLX went away", now.Add(-5*time.Hour), now.Add(-4*time.Hour)),
		event("gap", "gateway42", "info", "gateway42 was not running", now.Add(-7*time.Hour), now.Add(-6*time.Hour)),
		event("disk", "host", "warning", "Too old to list", now.AddDate(0, 0, -91), now.AddDate(0, 0, -91)),
	}}); err != nil {
		t.Fatal(err)
	}

	current := regexp.MustCompile(`aria-current="true"[^>]*>([^<]*)<`)
	for q, want := range map[string]string{"": "24 hours", "?range=7d": "7 days", "?range=x": "24 hours"} {
		if m := current.FindStringSubmatch(get(q)); m == nil || m[1] != want {
			t.Errorf("range %q: current = %v, want %s", q, m, want)
		}
	}

	all := []string{"Disk 96% full", "oMLX went away", "gateway42 was not running"}
	for q, want := range map[string][]string{
		"":                                all,
		"?severity=bogus":                 all,
		"?subject=engine:99":              all,
		"?subject=nonsense":               all,
		"?severity=critical":              {"oMLX went away"},
		"?subject=host":                   {"Disk 96% full"},
		"?subject=engine:1":               {"oMLX went away"},
		"?subject=gateway42":              {"gateway42 was not running"},
		"?subject=host&severity=critical": nil,
	} {
		body := get(q)
		for _, text := range all {
			if has := strings.Contains(body, text); has != slices.Contains(want, text) {
				t.Errorf("filter %q: lists %q = %v, want %v", q, text, has, !has)
			}
		}
		if strings.Contains(body, "Too old to list") {
			t.Errorf("filter %q: lists an event older than 90 days", q)
		}
	}
	// The filter form keeps the range.
	if body := get("?range=7d"); !strings.Contains(body, `name="range" value="7d"`) {
		t.Error("filtering would drop the chosen range")
	}
}

// The refresh swaps in the open alerts beside the badge that counts them; the
// filter form is not part of that.
func TestSystemPageRefreshesOpenAlerts(t *testing.T) {
	b := newMonBox()
	b.host.MemUsed = 92 * gib
	body := systemSetup(t, b)("")
	open := regexp.MustCompile(`(?s)<div id="sys-open">.*?</div>`).FindString(body)
	if !strings.Contains(open, "System memory 92% used") {
		t.Errorf("the open alerts are not in #sys-open: %q", open)
	}
	if strings.Contains(open, "<form") {
		t.Error("the filter form would be swapped away while in use")
	}
	if !strings.Contains(body, "'sys-live', 'sys-open', 'nav-alerts'") {
		t.Error("the refresh does not swap #sys-open")
	}
}

func TestSystemPageNavAndAdminOnly(t *testing.T) {
	_, r, _ := dashSetup(t, newMonBox())
	body := serve(r, adminGet(t, "/admin/system")).Body.String()
	if !regexp.MustCompile(`href="/admin/system" class="active" aria-current="page"`).MatchString(body) {
		t.Error("System is not the current page in the sidebar")
	}
	rec := serve(r, httptest.NewRequest("GET", "/admin/system", nil))
	if rec.Code != 302 || rec.Header().Get("Location") != "/" {
		t.Errorf("anonymous: %d to %q, want a redirect to /", rec.Code, rec.Header().Get("Location"))
	}
}

// One engine's charts are its own, under its own name.
func TestSystemPageChartsEachEngine(t *testing.T) {
	b := newMonBox()
	b.cfgs = append(b.cfgs, remoteOMLX)
	b.readings[2] = b.readings[1]
	body := systemSetup(t, b)("")
	for _, want := range []string{">oMLX<", ">Studio<", `aria-label="Processor"`, `aria-label="Memory"`, `aria-label="Disk"`, `aria-label="Active requests, oMLX"`, `aria-label="Model memory, Studio"`} {
		if !strings.Contains(body, want) {
			t.Errorf("no %s", want)
		}
	}
}

// With checks further apart than a chart point is wide, some points have no
// reading of their own; that is not a hole in the history.
func TestSystemPageJoinsSlowReadings(t *testing.T) {
	b := newMonBox()
	ws, r, _ := dashSetup(t, b)
	ws.monitor = monitor.New(monitor.Options{Store: st, Interval: 10 * time.Minute})
	for i := 0; i < 6; i++ {
		h := store.HostSample{At: time.Now().Add(-time.Duration(60-10*i) * time.Minute), CPUPct: 20, GPUPct: -1, MemUsed: -1, MemTotal: -1, DiskUsed: -1, DiskTotal: -1}
		if err := st.SaveTick(&h, nil, store.AlertDiff{}); err != nil {
			t.Fatal(err)
		}
	}
	if d := linePath(t, serve(r, adminGet(t, "/admin/system")).Body.String()); strings.Count(d, "M") != 1 {
		t.Errorf("path %q, want one line through readings ten minutes apart", d)
	}
}

func TestHostAndLogsTabPointsToSystem(t *testing.T) {
	var up atomic.Bool
	up.Store(true)
	_, r := serviceSetup(t, svcOMLX(t, &up).URL, &svcRunner{}, "")
	page := serve(r, adminGet(t, "/admin/engines/service?engine=1")).Body.String()
	if strings.Contains(page, "svc-host") || strings.Contains(page, ">This Mac</h2>") {
		t.Error("the Host & logs tab still has the This Mac card")
	}
	if !strings.Contains(page, `<a href="/admin/system">System page</a>`) {
		t.Error("the Host & logs tab does not point to the System page")
	}
	if rec := serve(r, adminGet(t, "/admin/engines/1/service/host")); rec.Code == 200 {
		t.Error("the old host fragment is still served")
	}
}
