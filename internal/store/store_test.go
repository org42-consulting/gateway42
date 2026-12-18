package store

import (
	"database/sql"
	"gateway42/internal/reqlog"
	"path/filepath"
	"testing"
	"time"
)

func TestFlushRequestBatchWritesDetails(t *testing.T) {
	withTestDB(t)

	d := &reqlog.Detail{
		ID: "req_test1234", Start: time.Now().Add(-2 * time.Second),
		Duration: 1500 * time.Millisecond, TTFT: 400 * time.Millisecond,
		ModelRequested: "qwen3", ModelServed: "qwen3:8b",
		EngineName: "omlx", EngineType: "openai-compat",
		Streamed: true, StopReason: "stop", InTokens: 11, OutTokens: 5,
		Outcome: "client disconnected", UpstreamErr: "connection reset",
		UserAgent: "claude-cli/2.0",
	}
	st.flushRequestBatch([]requestLogEntry{{
		ts: time.Now().UTC().Format(time.RFC3339), method: "POST",
		path: "/v1/messages", clientIP: "127.0.0.1", userName: "u", status: 200,
		detail: d,
	}})
	// A nil-detail entry is the pre-collector shape; it must still insert.
	st.flushRequestBatch([]requestLogEntry{{
		ts: time.Now().UTC().Format(time.RFC3339), method: "GET",
		path: "/v1/models", clientIP: "127.0.0.1", userName: "u", status: 200,
	}})

	rows, err := dbRead.Query(`SELECT ` + requestLogColumns + ` FROM request_logs ORDER BY id`)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer rows.Close()
	var got []RequestLogRow
	for rows.Next() {
		var r RequestLogRow
		if err := rows.Scan(&r.ID, &r.TS, &r.Method, &r.Path, &r.ClientIP, &r.UserName, &r.StatusCode,
			&r.RequestID, &r.ModelRequested, &r.ModelServed, &r.EngineName, &r.EngineType,
			&r.Streamed, &r.TTFTMs, &r.DurationMs, &r.InTokens, &r.OutTokens,
			&r.StopReason, &r.Outcome, &r.UpstreamError, &r.UserAgent); err != nil {
			t.Fatalf("scan: %v", err)
		}
		got = append(got, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d rows, want 2", len(got))
	}
	r := got[0]
	if r.RequestID != "req_test1234" || r.ModelServed != "qwen3:8b" || r.EngineName != "omlx" {
		t.Errorf("detail columns = %+v", r)
	}
	if r.Streamed != 1 || r.TTFTMs != 400 || r.DurationMs != 1500 || r.InTokens != 11 || r.OutTokens != 5 {
		t.Errorf("numeric detail = %+v", r)
	}
	if r.StopReason != "stop" || r.Outcome != "client disconnected" ||
		r.UpstreamError != "connection reset" || r.UserAgent != "claude-cli/2.0" {
		t.Errorf("text detail = %+v", r)
	}
	if got[1].RequestID != "" || got[1].DurationMs != 0 {
		t.Errorf("nil-detail row = %+v, want zero values", got[1])
	}
}

// An existing database predates the detail columns; Open must add them and
// rebuild the contentless FTS table (which cannot gain columns in place) so
// model and engine search works on old rows too.
func TestRequestLogsMigrationAddsDetails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	for _, s := range []string{
		`CREATE TABLE request_logs(
			id INTEGER PRIMARY KEY AUTOINCREMENT, ts TEXT NOT NULL, method TEXT NOT NULL,
			path TEXT NOT NULL, client_ip TEXT NOT NULL, user_name TEXT NOT NULL DEFAULT '',
			status_code INTEGER NOT NULL)`,
		`INSERT INTO request_logs(ts, method, path, client_ip, user_name, status_code)
			VALUES('2026-01-01T00:00:00Z','POST','/v1/chat/completions','1.2.3.4','olduser',200)`,
	} {
		if _, err := raw.Exec(s); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	raw.Close()

	s, err := Open(Options{DBPath: path, MaxMsgLen: 262144})
	if err != nil {
		t.Fatalf("Open on old schema: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	dbRead := s.r

	for _, col := range []string{"request_id", "model_served", "engine_name", "duration_ms", "user_agent"} {
		var found int
		err := dbRead.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('request_logs') WHERE name=?`, col).Scan(&found)
		if err != nil || found != 1 {
			t.Errorf("column %s missing after migration (err=%v)", col, err)
		}
	}
	// The old row survives with defaults.
	var status int
	var requestID string
	if err := dbRead.QueryRow(
		`SELECT status_code, request_id FROM request_logs WHERE user_name='olduser'`).
		Scan(&status, &requestID); err != nil {
		t.Fatalf("old row unreadable: %v", err)
	}
	if status != 200 || requestID != "" {
		t.Errorf("old row = %d/%q, want 200/empty", status, requestID)
	}
	// FTS rebuilt with the new columns and backfilled: the old row is findable.
	if s.fts5 {
		var n int
		if err := dbRead.QueryRow(
			`SELECT COUNT(*) FROM request_logs_fts WHERE request_logs_fts MATCH 'olduser'`).Scan(&n); err != nil {
			t.Fatalf("fts query after migration: %v", err)
		}
		if n != 1 {
			t.Errorf("fts found %d rows for 'olduser', want 1 (backfill missed the old row)", n)
		}
	}
}

func TestMustChangePasswordFlag(t *testing.T) {
	withTestDB(t)

	// The bootstrapped admin row defaults the flag to 0: a fresh database
	// must not lock the admin out of the dashboard.
	if st.MustChangePassword() {
		t.Fatal("fresh database reports st.MustChangePassword() = true, want false")
	}

	st.SetMustChangePassword(true)
	if !st.MustChangePassword() {
		t.Fatal("st.MustChangePassword() = false after st.SetMustChangePassword(true)")
	}

	st.SetMustChangePassword(false)
	if st.MustChangePassword() {
		t.Fatal("st.MustChangePassword() = true after st.SetMustChangePassword(false)")
	}
}

func TestGetUsageByClient(t *testing.T) {
	withTestDB(t)

	if err := st.CreateUser("claude-code", "k1", 30); err != nil {
		t.Fatalf("createUser: %v", err)
	}
	if err := st.CreateUser("cursor", "k2", 10); err != nil {
		t.Fatalf("createUser: %v", err)
	}

	now := time.Now().UTC()
	recent := now.Add(-time.Hour).Format(time.RFC3339)
	old := now.Add(-48 * time.Hour).Format(time.RFC3339)
	cutoff := now.Add(-24 * time.Hour).Format(time.RFC3339)

	// In window.
	seedRequestLog(t, recent, "/v1/chat/completions", "claude-code", "qwen3:8b", "qwen3:8b", 1000, 200, 1)
	seedRequestLog(t, recent, "/v1/messages", "claude-code", "qwen3:8b", "qwen3:8b", 500, 100, 0)
	// Same client, different model — must land in its own bucket.
	seedRequestLog(t, recent, "/v1/chat/completions", "claude-code", "llama3.2", "llama3.2", 70, 30, 0)
	// Requested but never resolved to a served model.
	seedRequestLog(t, recent, "/v1/chat/completions", "cursor", "", "mystery", 10, 5, 0)
	// Both counts zero: usage the engine never reported.
	seedRequestLog(t, recent, "/v1/chat/completions", "cursor", "mystery", "mystery", 0, 0, 1)
	// Zero tokens because it failed: a request, but not unreported usage.
	if _, err := db.Exec(`INSERT INTO request_logs(ts, method, path, client_ip, user_name, status_code,
			model_served, upstream_error) VALUES(?,?,?,?,?,?,?,?)`,
		recent, "POST", "/v1/chat/completions", "10.0.0.1", "cursor", 502, "mystery", "engine down"); err != nil {
		t.Fatal(err)
	}

	// Excluded: outside the window.
	seedRequestLog(t, old, "/v1/chat/completions", "claude-code", "qwen3:8b", "qwen3:8b", 99_999, 99_999, 0)
	// Excluded: not a completion, and always zero tokens. Without the path
	// filter these inflate request counts and look like free usage.
	seedRequestLog(t, recent, "/v1/models", "claude-code", "", "", 0, 0, 0)
	seedRequestLog(t, recent, "/v1/messages/count_tokens", "claude-code", "", "", 0, 0, 0)
	// Excluded: a client deleted after the row was written still appears, but
	// unregistered.
	seedRequestLog(t, recent, "/v1/chat/completions", "legacy-bot", "qwen3:8b", "qwen3:8b", 0, 0, 0)

	rows, err := st.UsageByClient(cutoff)
	if err != nil {
		t.Fatalf("getUsageByClient: %v", err)
	}

	type key struct{ user, model string }
	got := map[key]UsageRow{}
	for _, r := range rows {
		got[key{r.UserName, r.Model}] = r
	}

	if _, ok := got[key{"claude-code", "qwen3:8b"}]; !ok {
		t.Fatal("missing the claude-code/qwen3:8b aggregate")
	}
	if cc := got[key{"claude-code", "qwen3:8b"}]; cc.Requests != 2 || cc.InTokens != 1500 ||
		cc.OutTokens != 300 || cc.Streamed != 1 || cc.Unreported != 0 {
		t.Errorf("claude-code/qwen3:8b = %+v, want 2 req / 1500 in / 300 out / 1 streamed / 0 unreported", cc)
	}
	// The 48h-old row's 99,999 tokens must not be in any bucket.
	for k, r := range got {
		if r.InTokens >= 99_999 {
			t.Errorf("bucket %v includes a row outside the window: %+v", k, r)
		}
	}

	if lm := got[key{"claude-code", "llama3.2"}]; lm.Requests != 1 || lm.InTokens != 70 {
		t.Errorf("claude-code/llama3.2 = %+v, want its own bucket of 1 req / 70 in", lm)
	}

	// Empty model_served falls back to model_requested.
	if m := got[key{"cursor", "mystery"}]; m.Requests != 3 || m.InTokens != 10 || m.OutTokens != 5 ||
		m.Unreported != 1 {
		t.Errorf("cursor/mystery = %+v, want 3 req / 10 in / 5 out / 1 unreported (the 502 is not)", m)
	}

	for _, r := range rows {
		if r.Model == "" {
			t.Error("a bucket kept an empty model name instead of the fallback")
		}
		if r.UserName == "ghost" {
			t.Error("ghost has no seeded rows")
		}
	}

	// The path filter: three /v1/models-or-count_tokens rows and one zero-token
	// completion. Request counts must exclude the former entirely.
	var modelsPathRepr bool
	for _, r := range rows {
		if r.UserName == "claude-code" && r.Model == "(unknown)" {
			modelsPathRepr = true
		}
	}
	if modelsPathRepr {
		t.Error("/v1/models rows were aggregated; the path filter is not holding")
	}

	// A deleted client's name survives the LEFT JOIN, unregistered.
	var legacy *UsageRow
	for i := range rows {
		if rows[i].UserName == "legacy-bot" {
			legacy = &rows[i]
		}
	}
	if legacy == nil {
		t.Fatal("a deleted client's history vanished from the aggregate")
	}
	if legacy.UserID.Valid {
		t.Error("a deleted client joined a users row anyway")
	}
	if legacy.Unreported != 1 {
		t.Errorf("legacy-bot unreported = %d, want 1 for a zero-token row", legacy.Unreported)
	}

	// Registered clients do join, and carry their status for the panel.
	if cc := got[key{"claude-code", "qwen3:8b"}]; !cc.UserID.Valid || cc.Status.String != "disabled" {
		t.Errorf("claude-code join = %v/%q, want a valid id and the stored 'disabled' status",
			cc.UserID, cc.Status.String)
	}

	// Ranked by total tokens, largest first.
	if len(rows) < 2 {
		t.Fatalf("got %d buckets, want several to rank", len(rows))
	}
	prev := 1 << 62
	for _, r := range rows {
		if total := r.InTokens + r.OutTokens; total > prev {
			t.Errorf("buckets not ordered by descending tokens: %d after %d", total, prev)
		} else {
			prev = total
		}
	}
}

// seedRequestLog writes one request_logs row straight through the writer pool,
// bypassing the async queue so the read below is not racing a background flush.
func seedRequestLog(t *testing.T, ts, path, userName, modelServed, modelRequested string, in, out, streamed int) {
	t.Helper()
	_, err := db.Exec(
		`INSERT INTO request_logs(ts, method, path, client_ip, user_name, status_code,
			model_served, model_requested, in_tokens, out_tokens, streamed)
		VALUES(?,?,?,?,?,?, ?,?,?,?,?)`,
		ts, "POST", path, "10.0.0.1", userName, 200,
		modelServed, modelRequested, in, out, streamed)
	if err != nil {
		t.Fatalf("seed request log: %v", err)
	}
}
