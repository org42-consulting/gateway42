package store

import (
	"testing"
	"time"
)

func TestRenderStats(t *testing.T) {
	withTestDB(t)
	img := "/v1/images/generations"
	if got, err := st.RenderStats("mfluxible", monBase); err != nil || got != (RenderStats{AvgMS: -1}) {
		t.Fatalf("empty = %+v, %v; want none and no average", got, err)
	}
	insertRequestLog(t, monBase.Add(-time.Hour), img, "mfluxible", 200, 0, 0, 5000, 0, 0) // yesterday, say
	insertRequestLog(t, monBase.Add(time.Minute), img, "mfluxible", 200, 0, 0, 9000, 0, 0)
	insertRequestLog(t, monBase.Add(2*time.Minute), img, "mfluxible", 200, 0, 0, 10600, 0, 0)
	insertRequestLog(t, monBase.Add(3*time.Minute), img, "mfluxible", 502, 0, 0, 300, 0, 0) // failed
	insertRequestLog(t, monBase.Add(4*time.Minute), img, "flux-two", 200, 0, 0, 1000, 0, 0) // another engine
	insertRequestLog(t, monBase.Add(5*time.Minute), "/v1/chat/completions", "mfluxible", 200, 1, 10, 100, 1, 1)
	got, err := st.RenderStats("mfluxible", monBase)
	if want := (RenderStats{Renders: 3, Failed: 1, AvgMS: 9800}); err != nil || got != want {
		t.Errorf("RenderStats = %+v, %v; want %+v", got, err, want)
	}

	insertRequestLog(t, monBase.Add(time.Minute), img, "broken", 500, 0, 0, 100, 0, 0)
	if got, err := st.RenderStats("broken", monBase); err != nil || got != (RenderStats{Renders: 1, Failed: 1, AvgMS: -1}) {
		t.Errorf("only failures = %+v, %v; want no average", got, err)
	}
}

func insertRender(t *testing.T, at time.Time, engine, user string, status, ms int) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO request_logs(ts, method, path, client_ip, user_name, status_code, engine_name, duration_ms)
		VALUES (?,?,?,?,?,?,?,?)`, at.UTC().Format(time.RFC3339), "POST", "/v1/images/generations", "10.0.0.1", user, status, engine, ms); err != nil {
		t.Fatalf("insert request_logs: %v", err)
	}
}

func TestRenderDays(t *testing.T) {
	withTestDB(t)
	ams, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		t.Skip("no time zone data:", err)
	}
	// 23:30 and 00:30 in Amsterdam (UTC+1) are one day in UTC, two here.
	insertRender(t, time.Date(2027, 1, 14, 23, 30, 0, 0, ams), "mfluxible", "a", 200, 8000)
	insertRender(t, time.Date(2027, 1, 15, 0, 30, 0, 0, ams), "mfluxible", "a", 200, 10000)
	insertRender(t, time.Date(2027, 1, 15, 9, 0, 0, 0, ams), "mfluxible", "a", 500, 200)
	insertRender(t, time.Date(2027, 1, 15, 9, 0, 0, 0, ams), "flux-two", "a", 200, 1000)
	insertRender(t, time.Date(2026, 12, 31, 12, 0, 0, 0, ams), "mfluxible", "a", 200, 1000) // before since
	insertRequestLog(t, time.Date(2027, 1, 15, 9, 0, 0, 0, ams), "/v1/chat/completions", "mfluxible", 200, 1, 10, 100, 1, 1)

	got, err := st.RenderDays("mfluxible", time.Date(2027, 1, 1, 0, 0, 0, 0, ams), ams)
	if err != nil {
		t.Fatal(err)
	}
	want := []RenderDay{
		{Day: time.Date(2027, 1, 15, 0, 0, 0, 0, ams), Renders: 2, Failed: 1, AvgMS: 10000},
		{Day: time.Date(2027, 1, 14, 0, 0, 0, 0, ams), Renders: 1, Failed: 0, AvgMS: 8000},
	}
	if len(got) != len(want) {
		t.Fatalf("RenderDays = %+v, want %+v", got, want)
	}
	for i := range want {
		g, w := got[i], want[i]
		if !g.Day.Equal(w.Day) || g.Renders != w.Renders || g.Failed != w.Failed || g.AvgMS != w.AvgMS {
			t.Errorf("day %d = %+v, want %+v", i, g, w)
		}
	}
}

func TestRenderClients(t *testing.T) {
	withTestDB(t)
	at := monBase.Add(time.Minute)
	insertRender(t, at, "mfluxible", "", 200, 6000)
	insertRender(t, at, "mfluxible", "bob", 200, 4000)
	insertRender(t, at, "mfluxible", "bob", 502, 100)
	insertRender(t, at, "mfluxible", "alice", 200, 9000)
	insertRender(t, at, "mfluxible", "alice", 200, 9000)
	insertRender(t, at, "flux-two", "carol", 200, 1000)
	insertRender(t, monBase.Add(-time.Hour), "mfluxible", "carol", 200, 1000) // before since
	got, err := st.RenderClients("mfluxible", monBase)
	if err != nil {
		t.Fatal(err)
	}
	want := []RenderClient{{"alice", 2, 0, 9000}, {"bob", 2, 1, 4000}, {"", 1, 0, 6000}}
	if len(got) != len(want) {
		t.Fatalf("RenderClients = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("client %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}
