package store

import (
	"testing"
	"time"
)

// reqRow is one request_logs row for the usage tests; zero fields take the
// defaults seed gives them (POST, 200, /v1/chat/completions).
type reqRow struct {
	ts                                   time.Time
	path, user, served, requested        string
	engine, outcome, upstream, reqID     string
	status, in, out, ttft, dur, streamed int
}

func seed(t *testing.T, r reqRow) {
	t.Helper()
	if r.path == "" {
		r.path = "/v1/chat/completions"
	}
	if r.status == 0 {
		r.status = 200
	}
	_, err := db.Exec(`INSERT INTO request_logs(ts, method, path, client_ip, user_name, status_code,
			request_id, model_served, model_requested, engine_name, streamed, ttft_ms, duration_ms,
			in_tokens, out_tokens, outcome, upstream_error)
		VALUES(?,?,?,?,?,?, ?,?,?,?,?,?,?, ?,?,?,?)`,
		r.ts.UTC().Format(time.RFC3339), "POST", r.path, "10.0.0.1", r.user, r.status,
		r.reqID, r.served, r.requested, r.engine, r.streamed, r.ttft, r.dur,
		r.in, r.out, r.outcome, r.upstream)
	if err != nil {
		t.Fatalf("seed request log: %v", err)
	}
}

var hour9 = time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)

func TestUsageHoursClassifiesOutcomes(t *testing.T) {
	cases := []struct {
		name              string
		status            int
		outcome, upstream string
		want              string
	}{
		{"answered", 200, "", "", "completed"},
		{"client left", 200, "client disconnected", "", "cutshort"},
		{"engine down", 502, "", "dial tcp: refused", "failed"},
		{"engine refused the request", 400, "", "context too long", "failed"},
		{"over quota", 429, "", "", "quota"},
		{"engine rate limit", 429, "", "engine said slow down", "failed"},
		{"unknown model", 404, "", "", "rejected"},
		{"gateway panic", 500, "", "", "failed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			withTestDB(t)
			seed(t, reqRow{ts: hour9.Add(5 * time.Minute), user: "a", served: "m", engine: "e",
				status: c.status, outcome: c.outcome, upstream: c.upstream})
			rows, err := st.UsageHours(hour9, hour9.Add(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 {
				t.Fatalf("got %d rows, want 1", len(rows))
			}
			r := rows[0]
			got := map[string]int{"completed": r.Completed, "cutshort": r.CutShort, "failed": r.Failed,
				"quota": r.RefusedQuota, "rejected": r.Rejected}
			for k, v := range got {
				want := 0
				if k == c.want {
					want = 1
				}
				if v != want {
					t.Errorf("%s = %d, want %d (%+v)", k, v, want, r)
				}
			}
			if sum := r.Completed + r.CutShort + r.Failed + r.RefusedQuota + r.Rejected; sum != r.Requests {
				t.Errorf("outcomes add up to %d, requests %d", sum, r.Requests)
			}
		})
	}
}

func TestUsageHoursBucketsByUTCHourAndKey(t *testing.T) {
	withTestDB(t)
	seed(t, reqRow{ts: hour9.Add(5 * time.Minute), user: "a", served: "m", engine: "omlx", in: 10, out: 1})
	seed(t, reqRow{ts: hour9.Add(55 * time.Minute), user: "a", served: "m", engine: "omlx", in: 20, out: 2})
	seed(t, reqRow{ts: hour9.Add(30 * time.Minute), user: "a", served: "m", engine: "other", in: 5})
	seed(t, reqRow{ts: hour9, user: "a", served: "m", engine: "edge"})                         // at from: kept
	seed(t, reqRow{ts: hour9.Add(time.Hour), user: "a", served: "m", engine: "omlx", in: 999}) // at to: left out

	rows, err := st.UsageHours(hour9, hour9.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]UsageHour{}
	for _, r := range rows {
		if !r.Hour.Equal(hour9) {
			t.Errorf("hour = %v, want %v", r.Hour, hour9)
		}
		by[r.Engine] = r
	}
	if len(rows) != 3 {
		t.Fatalf("got %d rows, want 3 (omlx, other, edge): %+v", len(rows), rows)
	}
	if o := by["omlx"]; o.Requests != 2 || o.InTokens != 30 || o.OutTokens != 3 || o.Client != "a" || o.Model != "m" {
		t.Errorf("omlx = %+v, want 2 requests, 30 in, 3 out", o)
	}
	if by["other"].Requests != 1 || by["edge"].Requests != 1 {
		t.Errorf("other/edge = %+v / %+v", by["other"], by["edge"])
	}
}

func TestUsageHoursCountsOnlyModelWork(t *testing.T) {
	withTestDB(t)
	for _, p := range []string{"/v1/models", "/v1/whoami", "/v1/messages/count_tokens", "/v1/mcp/execute"} {
		seed(t, reqRow{ts: hour9, path: p, user: "a"})
	}
	seed(t, reqRow{ts: hour9, path: RenderPath, user: "a", served: "flux2-klein-4b", engine: "mfluxible"})
	rows, err := st.UsageHours(hour9, hour9.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Requests != 1 || rows[0].Renders != 1 || rows[0].Engine != "mfluxible" {
		t.Fatalf("rows = %+v, want only the render", rows)
	}
}

func TestUsageHoursUnreported(t *testing.T) {
	withTestDB(t)
	seed(t, reqRow{ts: hour9, user: "a", served: "m"})                                // answered, no counts
	seed(t, reqRow{ts: hour9, user: "a", served: "m", status: 502, upstream: "down"}) // failed: not unreported
	seed(t, reqRow{ts: hour9, user: "a", served: "m", path: RenderPath})              // renders carry no tokens
	seed(t, reqRow{ts: hour9, user: "a", served: "m", in: 3, out: 4})
	rows, err := st.UsageHours(hour9, hour9.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Unreported != 1 || rows[0].Requests != 4 {
		t.Fatalf("rows = %+v, want 4 requests and 1 unreported", rows)
	}
}

func TestUsageHoursModelFallback(t *testing.T) {
	withTestDB(t)
	seed(t, reqRow{ts: hour9, user: "a", served: "served", requested: "asked"})
	seed(t, reqRow{ts: hour9, user: "b", requested: "asked"})
	seed(t, reqRow{ts: hour9, user: "c"})
	rows, err := st.UsageHours(hour9, hour9.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"a": "served", "b": "asked", "c": "(unknown)"}
	for _, r := range rows {
		if r.Model != want[r.Client] {
			t.Errorf("%s: model %q, want %q", r.Client, r.Model, want[r.Client])
		}
	}
	if len(rows) != 3 {
		t.Fatalf("got %d rows, want 3", len(rows))
	}
}

func TestSpeedSamplesScope(t *testing.T) {
	withTestDB(t)
	seed(t, reqRow{ts: hour9, user: "a", served: "m1", engine: "omlx", streamed: 1, ttft: 100, dur: 1100, out: 50})
	seed(t, reqRow{ts: hour9, user: "b", requested: "m2", engine: "omlx", dur: 900, out: 10})
	seed(t, reqRow{ts: hour9, user: "a", served: "m1", engine: "other", path: "/v1/messages", dur: 500})
	// Left out: not completed, or not a chat path.
	seed(t, reqRow{ts: hour9, user: "a", served: "m1", engine: "omlx", outcome: "stream interrupted", dur: 50})
	seed(t, reqRow{ts: hour9, user: "a", served: "m1", engine: "omlx", status: 502, upstream: "x", dur: 50})
	seed(t, reqRow{ts: hour9, user: "a", served: "m1", engine: "omlx", path: "/v1/embeddings", dur: 50})
	seed(t, reqRow{ts: hour9, user: "a", served: "img", engine: "omlx", path: RenderPath, dur: 50})

	all, err := st.SpeedSamples(hour9, hour9.Add(time.Hour), UsageScope{})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("got %d samples, want 3: %+v", len(all), all)
	}
	for _, c := range []struct {
		scope UsageScope
		want  int
	}{
		{UsageScope{Client: "a"}, 2},
		{UsageScope{Model: "m2"}, 1},
		{UsageScope{Engine: "other"}, 1},
		{UsageScope{Client: "a", Engine: "omlx"}, 1},
	} {
		got, err := st.SpeedSamples(hour9, hour9.Add(time.Hour), c.scope)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != c.want {
			t.Errorf("%+v: %d samples, want %d", c.scope, len(got), c.want)
		}
	}
	got, _ := st.SpeedSamples(hour9, hour9.Add(time.Hour), UsageScope{Client: "a", Engine: "omlx"})
	if len(got) == 1 && (got[0] != SpeedSample{Model: "m1", TTFTMs: 100, DurationMs: 1100, OutTokens: 50, Streamed: true}) {
		t.Errorf("sample = %+v", got[0])
	}
}

func TestOldestRequestLog(t *testing.T) {
	withTestDB(t)
	if _, ok, err := st.OldestRequestLog(); err != nil || ok {
		t.Fatalf("empty log: ok=%v err=%v, want false", ok, err)
	}
	seed(t, reqRow{ts: hour9.Add(time.Hour)})
	seed(t, reqRow{ts: hour9})
	at, ok, err := st.OldestRequestLog()
	if err != nil || !ok || !at.Equal(hour9) {
		t.Fatalf("oldest = %v %v %v, want %v", at, ok, err, hour9)
	}
}

// A request refused before an engine was picked is logged with the model it
// asked for, but that name is only what the client typed: it must not become
// a model of its own in the usage figures.
func TestUsageLeavesOutNamesNoEngineHad(t *testing.T) {
	withTestDB(t)
	at := hour9.Add(5 * time.Minute)
	seed(t, reqRow{ts: at, user: "a", requested: "typo", status: 404})
	seed(t, reqRow{ts: at, user: "a", requested: "real", engine: "e", status: 502, upstream: "refused"})

	hours, err := st.UsageHours(hour9, hour9.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	clients, err := st.UsageByClient(hour9.Format(time.RFC3339))
	if err != nil {
		t.Fatal(err)
	}
	byHour, byClient := map[string]int{}, map[string]int{}
	for _, r := range hours {
		byHour[r.Model] += r.Requests
	}
	for _, r := range clients {
		byClient[r.Model] += r.Requests
	}
	for name, got := range map[string]map[string]int{"UsageHours": byHour, "UsageByClient": byClient} {
		if len(got) != 2 || got["(unknown)"] != 1 || got["real"] != 1 {
			t.Errorf("%s models = %v, want (unknown) and real once each", name, got)
		}
	}
}
