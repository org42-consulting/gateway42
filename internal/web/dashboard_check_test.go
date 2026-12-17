package web

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"gateway42/internal/engine"
	"gateway42/internal/host"
	"gateway42/internal/monitor"
	"gateway42/internal/store"
)

// monBox is a fake box for a real monitor over the test store: its engines,
// what each answers, the Mac, and a clock the test moves.
type monBox struct {
	mu       sync.Mutex
	cfgs     []engine.Config
	readings map[int]monitor.EngineReading
	host     host.Reading
	now      time.Time
}

func newMonBox() *monBox {
	return &monBox{
		cfgs:     []engine.Config{localOMLX},
		readings: map[int]monitor.EngineReading{1: {State: "running", Models: 2, MemUsed: 38 * gib, MemCeiling: 96 * gib, Pressure: "ok"}},
		host:     host.Reading{CPUPct: 12, GPUPct: 3, MemUsed: 40 * gib, MemTotal: 100 * gib, DiskUsed: 1, DiskTotal: 4, Thermal: "nominal"},
		now:      time.Now().Add(-20 * time.Second),
	}
}

func (b *monBox) monitor() *monitor.Monitor {
	return monitor.New(monitor.Options{
		Store: st, Interval: 15 * time.Second, SampleDays: 7,
		Now: func() time.Time { b.mu.Lock(); defer b.mu.Unlock(); return b.now },
		Sources: monitor.Sources{
			Engines: func() []engine.Config { b.mu.Lock(); defer b.mu.Unlock(); return b.cfgs },
			ReadEngine: func(_ context.Context, c engine.Config) monitor.EngineReading {
				b.mu.Lock()
				defer b.mu.Unlock()
				return b.readings[c.ID]
			},
			ReadHost: func(context.Context) host.Reading { b.mu.Lock(); defer b.mu.Unlock(); return b.host },
			ProbeSupervisor: func(_ context.Context, c engine.Config) *host.Service {
				if c.Type == engine.TypeOMLX && host.IsLocalURL(c.BaseURL) {
					return brewLoaded
				}
				return nil
			},
		},
	})
}

// tick runs n ticks, 15 s apart.
func (b *monBox) tick(m *monitor.Monitor, n int) {
	for i := 0; i < n; i++ {
		m.Tick(context.Background())
		b.mu.Lock()
		b.now = b.now.Add(15 * time.Second)
		b.mu.Unlock()
	}
}

// dashSetup is an admin console over a fresh database with b's monitor.
func dashSetup(t *testing.T, b *monBox) (*Server, http.Handler, *monitor.Monitor) {
	t.Helper()
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	ws, r := oneServer(t)
	m := b.monitor()
	ws.monitor = m
	return ws, r, m
}

func TestDashboardShowsDailyCheck(t *testing.T) {
	b := newMonBox()
	_, r, m := dashSetup(t, b)
	b.tick(m, 1)
	body := serve(r, adminGet(t, "/admin/panel")).Body.String()
	for _, want := range []string{`id="daily-check"`, "Everything is running.", "In the last 24 hours", "Mac memory", "40.0 of 100.0 GiB", "Nothing needs attention."} {
		if !strings.Contains(body, want) {
			t.Errorf("first visit: dashboard lacks %q", want)
		}
	}
	setVisit(t, time.Now().Add(-time.Hour))
	body = serve(r, adminGet(t, "/admin/panel")).Body.String()
	if !strings.Contains(body, "Since your last visit (") {
		t.Error("second visit: no \"Since your last visit\"")
	}
}

// setVisit makes at the last time the dashboard was loaded.
func setVisit(t *testing.T, at time.Time) {
	t.Helper()
	if err := st.SetSetting(lastVisitKey, at.Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
}

// A reload or a click on the usage table's "7 days" is the same visit: the
// timeline the admin is reading must still be there.
func TestDashboardReloadIsTheSameVisit(t *testing.T) {
	b := newMonBox()
	_, r, m := dashSetup(t, b)
	b.tick(m, 1)
	before := time.Now().Add(-15 * time.Hour)
	setVisit(t, before)
	label := "Since your last visit (" + before.Format("Mon 2 Jan, 15:04") + ")"
	for i, q := range []string{"", "?usage=7d", ""} {
		if body := serve(r, adminGet(t, "/admin/panel"+q)).Body.String(); !strings.Contains(body, label) {
			t.Errorf("load %d (%q) does not say %q", i+1, q, label)
		}
	}
	// Back after lunch: the timeline starts where the morning's visit ended.
	lunch := time.Now().Add(-visitGap - time.Minute)
	setVisit(t, lunch)
	label = "Since your last visit (" + lunch.Format("Mon 2 Jan, 15:04") + ")"
	if body := serve(r, adminGet(t, "/admin/panel")).Body.String(); !strings.Contains(body, label) {
		t.Errorf("the next visit does not say %q", label)
	}
}

func TestDashboardSaysWhenTheTimelineIsUnread(t *testing.T) {
	b := newMonBox()
	_, r, m := dashSetup(t, b)
	b.tick(m, 1)
	if _, err := st.DB().Exec("DROP TABLE alert_events"); err != nil {
		t.Fatal(err)
	}
	body := serve(r, adminGet(t, "/admin/panel")).Body.String()
	if strings.Contains(body, "No new alerts.") || !strings.Contains(body, "The alert history could not be read") {
		t.Error("an unreadable history is shown as \"No new alerts.\"")
	}
}

func TestDashboardMovesLastVisitOnlyOnFullLoad(t *testing.T) {
	b := newMonBox()
	_, r, m := dashSetup(t, b)
	b.tick(m, 1)
	if rec := serve(r, adminGet(t, "/admin/panel/live")); rec.Code != 200 || !strings.Contains(rec.Body.String(), `id="daily-check"`) {
		t.Fatalf("live fragment: %d %s", rec.Code, rec.Body)
	}
	if v, ok, _ := st.Setting(lastVisitKey); ok {
		t.Fatalf("the live refresh set the last visit: %q", v)
	}
	serve(r, adminGet(t, "/admin/panel"))
	first, ok, _ := st.Setting(lastVisitKey)
	if !ok || first == "" {
		t.Fatal("a full load did not set the last visit")
	}
	serve(r, adminGet(t, "/admin/panel/live?since="+url.QueryEscape(first)))
	if v, _, _ := st.Setting(lastVisitKey); v != first {
		t.Errorf("the live refresh moved the last visit from %q to %q", first, v)
	}
}

// The full load stores "now" as the last visit, so a refresh that read the
// stored value would empty the timeline 30 s after the admin opened the page.
func TestDashboardRefreshKeepsThePagesOwnTimeline(t *testing.T) {
	b := newMonBox()
	_, r, m := dashSetup(t, b)
	b.tick(m, 1)
	visit := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	if err := st.SetSetting(lastVisitKey, visit.Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	e := event("disk", "host", "warning", "Disk 96% full", time.Now().Add(-time.Hour), time.Now().Add(-50*time.Minute))
	if err := st.SaveTick(nil, nil, store.AlertDiff{Opened: []store.AlertEvent{e}}); err != nil {
		t.Fatal(err)
	}

	page := serve(r, adminGet(t, "/admin/panel")).Body.String()
	label := "Since your last visit (" + visit.Format("Mon 2 Jan, 15:04") + ")"
	if !strings.Contains(page, label) || !strings.Contains(page, "Disk 96% full") {
		t.Fatalf("the page lacks %q or the disk event", label)
	}
	got := regexp.MustCompile(`data-since="([^"]*)"`).FindStringSubmatch(page)
	if got == nil {
		t.Fatal("the page does not say where its timeline starts (data-since)")
	}
	live := serve(r, adminGet(t, "/admin/panel/live?since="+url.QueryEscape(html.UnescapeString(got[1])))).Body.String()
	if !strings.Contains(live, label) || !strings.Contains(live, "Disk 96% full") {
		t.Error("the refresh dropped the timeline the page opened with")
	}
	if !strings.Contains(live, got[0]) {
		t.Errorf("the refresh does not carry %s on to the next one", got[0])
	}

	// Without a usable start the refresh covers the last day, as a first visit does.
	for _, q := range []string{"", "?since=", "?since=yesterday", "?since=" + url.QueryEscape(time.Now().Add(time.Hour).Format(time.RFC3339))} {
		if live := serve(r, adminGet(t, "/admin/panel/live"+q)).Body.String(); !strings.Contains(live, "In the last 24 hours") {
			t.Errorf("live%s does not fall back to the last 24 hours", q)
		}
	}
}

// An alert that is still open from before the last visit is listed under
// Needs attention, so the empty timeline must not say there are no alerts.
func TestDashboardEmptyTimelineSaysNoNewAlerts(t *testing.T) {
	b := newMonBox()
	_, r, m := dashSetup(t, b)
	b.tick(m, 1)
	if body := serve(r, adminGet(t, "/admin/panel")).Body.String(); !strings.Contains(body, "No new alerts.") {
		t.Error("the empty timeline does not say \"No new alerts.\"")
	}
}

func TestDashboardLiveRequiresAdmin(t *testing.T) {
	b := newMonBox()
	_, r, m := dashSetup(t, b)
	b.tick(m, 1)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/panel/live", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("anonymous live refresh = %d, want 401", rec.Code)
	}
}

func TestDashboardStartButtonForLocalOMLXDown(t *testing.T) {
	b := newMonBox()
	b.readings[1] = monitor.EngineReading{State: "down", Active: -1, Waiting: -1, TotalRequests: -1, MemUsed: -1, MemCeiling: -1, Models: -1}
	_, r, m := dashSetup(t, b)
	b.tick(m, 2)
	body := serve(r, adminGet(t, "/admin/panel")).Body.String()
	if !strings.Contains(body, `data-start="1"`) || !strings.Contains(body, "Start oMLX") {
		t.Error("no Start button for a local oMLX that is down")
	}
	if !strings.Contains(body, "oMLX is not answering since ") {
		t.Error("the headline does not name the outage")
	}
	if !strings.Contains(body, "X-CSRF-Token") || !strings.Contains(body, "/service/start") {
		t.Error("the page script does not start engines with the CSRF header")
	}
}

func TestDashboardReadingTheBoxBeforeFirstTick(t *testing.T) {
	b := newMonBox()
	_, r, _ := dashSetup(t, b)
	body := serve(r, adminGet(t, "/admin/panel")).Body.String()
	if !strings.Contains(body, "Reading the box…") || strings.Contains(body, "Everything is running.") {
		t.Error("before the first tick the dashboard must say it is still reading")
	}
}

func TestNavShowsOpenAlertCount(t *testing.T) {
	b := newMonBox()
	_, r, m := dashSetup(t, b)
	b.tick(m, 1)
	badge := func() string {
		body := serve(r, adminGet(t, "/admin/clients")).Body.String()
		i := strings.Index(body, `id="nav-alerts"`)
		if i < 0 {
			t.Fatal("the nav has no alert badge element")
		}
		return body[i : i+strings.Index(body[i:], "</span>")]
	}
	if got := badge(); !strings.Contains(got, " hidden") {
		t.Errorf("badge with nothing open = %q, want it hidden", got)
	}
	b.mu.Lock()
	b.host.MemUsed, b.host.DiskUsed, b.host.DiskTotal = 92*gib, 96, 100
	b.mu.Unlock()
	b.tick(m, 1)
	if got := badge(); strings.Contains(got, " hidden") || !strings.HasSuffix(got, ">2") {
		t.Errorf("badge with two open warnings = %q, want 2", got)
	}
}

func TestOldDashboardPartsAreGone(t *testing.T) {
	b := newMonBox()
	_, r, m := dashSetup(t, b)
	b.tick(m, 1)
	body := serve(r, adminGet(t, "/admin/panel")).Body.String()
	for _, old := range []string{"kpi-grid", `id="engine-status"`, "/admin/panel/engines"} {
		if strings.Contains(body, old) {
			t.Errorf("the dashboard still has %q", old)
		}
	}
	if rec := serve(r, adminGet(t, "/admin/panel/engines")); rec.Code != 404 && rec.Code != 405 {
		t.Errorf("/admin/panel/engines = %d, want gone", rec.Code)
	}
	// What stays: the token tables and the way to Clients.
	if !strings.Contains(body, "Token usage by client") || !strings.Contains(body, "/admin/clients#register-client") {
		t.Error("the token usage panel or the Register client link went missing")
	}
}

// When gateway42 itself is gone the open page says so, with the time its
// figures are from; the text is in the page, the script only shows it.
func TestPagesCarryTheGatewayLostNote(t *testing.T) {
	b := newMonBox()
	_, r, m := dashSetup(t, b)
	b.tick(m, 1)
	from := "What you see here is from " + when(m.Latest().At, time.Now(), time.Local) + ".</p>"
	for p, want := range map[string]string{
		"/admin/panel":      from, // the script changes the headline as well
		"/admin/panel/live": from,
		"/admin/system":     "gateway42 does not answer. " + from,
	} {
		want = `<p class="dc-stale gateway-lost" role="status" hidden>` + want
		if body := serve(r, adminGet(t, p)).Body.String(); !strings.Contains(body, want) {
			t.Errorf("%s lacks %s", p, want)
		}
	}
}

func TestDashboardSaysWhenReadingsAreOld(t *testing.T) {
	b := newMonBox()
	b.now = time.Now().Add(-10 * time.Minute)
	_, r, m := dashSetup(t, b)
	b.tick(m, 1)
	if body := serve(r, adminGet(t, "/admin/panel")).Body.String(); !strings.Contains(body, "These readings are from ") {
		t.Error("ten-minute-old readings are shown as if they were current")
	}
}
