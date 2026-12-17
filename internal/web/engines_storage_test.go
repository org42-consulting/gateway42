package web

import (
	"fmt"
	"gateway42/internal/omlx"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// storageOMLX is an oMLX with three models on disk and usage answering for
// its history.
func storageOMLX(t *testing.T, usage string) {
	t.Helper()
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	withLiveEngines(t, omlxAnswers(t, map[string]string{
		"/v1/models/status": `{"models":[
			{"id":"busy-one","model_type":"llm","loaded":true,"estimated_size":60000000000},
			{"id":"old-one","model_type":"llm","estimated_size":31000000000},
			{"id":"pinned-one","model_type":"llm","pinned":true,"estimated_size":10000000000}]}`,
		"/admin/api/hf/models": `{"models":[{"name":"old-one","size":30000000000}]}`,
		"/admin/api/models":    `{"models":[{"id":"busy-one","is_helper":false},{"id":"old-one","is_helper":false},{"id":"pinned-one","is_helper":false}]}`,
		"/admin/api/usage":     usage,
	}))
}

func longHistory() string {
	var days []string
	for ago := 60; ago >= 0; ago-- {
		days = append(days, fmt.Sprintf(`{"date":"%s","requests":4}`, time.Now().AddDate(0, 0, -ago).Format(time.DateOnly)))
	}
	return `{"enabled":true,"available":true,"models":[],"daily":[` + strings.Join(days, ",") + `]}`
}

// A model that gateway42 had an answer from is in use, whatever oMLX recorded.
func TestStorageFragmentReadsTheRequestLog(t *testing.T) {
	storageOMLX(t, longHistory())
	if _, err := db.Exec(`INSERT INTO request_logs(ts, method, path, client_ip, status_code, engine_name, model_requested)
		VALUES (?, 'POST', '/v1/chat/completions', '10.0.0.1', 200, 'studio', 'old-one')`, time.Now().AddDate(0, 0, -20).UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	text := plain(serveEngines(t, adminGet(t, "/admin/engines/1/models/storage")).Body.String())
	if want := "old-one 30.0 GB · 30% in the last 30 days"; !strings.Contains(text, want) || strings.Contains(text, "deleting") {
		t.Errorf("storage lacks %q, or suggests a deletion, in: %s", want, text)
	}
}

func TestStorageFragment(t *testing.T) {
	storageOMLX(t, longHistory())
	if rec := serveEngines(t, httptest.NewRequest(http.MethodGet, "/admin/engines/1/models/storage", nil)); rec.Code != 401 {
		t.Errorf("without a session: status %d, want 401", rec.Code)
	}
	if rec := serveEngines(t, adminGet(t, "/admin/engines/2/models/storage")); rec.Code != 404 {
		t.Errorf("not an oMLX engine: status %d, want 404", rec.Code)
	}
	body := serveEngines(t, adminGet(t, "/admin/engines/1/models/storage")).Body.String()
	text := plain(body)
	for _, want := range []string{"3 models take 100.0 GB. 1 was not used in the last 30 days: deleting it frees 30.0 GB.",
		"busy-one loaded 60.0 GB · 60% in memory now", "old-one unused 30.0 GB · 30% not in the 60 days on record",
		"pinned-one pinned 10.0 GB · 10% not in the 60 days on record"} {
		if !strings.Contains(text, want) {
			t.Errorf("storage lacks %q in: %s", want, text)
		}
	}
	row := func(id string) string { return between(body, `data-model="`+id+`"`, "</li>") }
	if strings.Contains(row("busy-one"), "predelete") {
		t.Error("a Delete button on a loaded model")
	}
	// The list's own handler asks first, in the row's .ml-confirm.
	for _, id := range []string{"old-one", "pinned-one"} {
		if r := row(id); !strings.Contains(r, `data-act="predelete"`) || !strings.Contains(r, `class="ml-confirm"`) {
			t.Errorf("%s cannot be deleted from here: %s", id, r)
		}
	}
}

func TestStorageFragmentWithoutHistory(t *testing.T) {
	storageOMLX(t, `{"enabled":false,"available":false}`)
	text := plain(serveEngines(t, adminGet(t, "/admin/engines/1/models/storage")).Body.String())
	if want := "3 models take 100.0 GB. oMLX's usage history is turned off or could not be read, so gateway42 cannot tell which models are unused."; !strings.Contains(text, want) {
		t.Errorf("storage lacks %q in: %s", want, text)
	}
	if strings.Contains(text, " unused 30.0") {
		t.Errorf("a model called unused without proof: %s", text)
	}
}

// The total would be wrong by what is missing, so a list that cannot be read
// shows why instead of a partial answer.
func TestStorageFragmentWhenModelsCannotBeRead(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	withLiveEngines(t, omlxAnswers(t, nil))
	body := serveEngines(t, adminGet(t, "/admin/engines/1/models/storage")).Body.String()
	if !strings.Contains(body, "ml-err") || strings.Contains(body, "ml-row") {
		t.Errorf("fragment = %s", body)
	}
}

func TestStorageSentence(t *testing.T) {
	rows := func(n int) []omlx.StorageRow { return make([]omlx.StorageRow, n) }
	for want, s := range map[string]omlx.Storage{
		"9 models take 412.6 GB. 3 were not used in the last 30 days: deleting them frees 96.1 GB.":       {Rows: rows(9), Total: 412.6e9, Known: true, Suggested: 3, Reclaim: 96.1e9},
		"9 models take 412.6 GB. Every model was used in the last 30 days or is kept for another reason.": {Rows: rows(9), Total: 412.6e9, Known: true},
		"1 model takes 4.0 GB. It was not used in the last 30 days: deleting it frees 4.0 GB.":            {Rows: rows(1), Total: 4e9, Known: true, Suggested: 1, Reclaim: 4e9},
		"1 model takes 4.0 GB. It was used in the last 30 days or is kept for another reason.":            {Rows: rows(1), Total: 4e9, Known: true},
		"2 models take 4.0 GB. why not": {Rows: rows(2), Total: 4e9, WhyUnknown: "why not"},
		"No model on this server yet.":  {},
	} {
		if got := storageSentence(s); got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
}

func TestModelsTabOffersDiskSpace(t *testing.T) {
	withTestDB(t)
	withSessionStore(t)
	initTemplates()
	withModelsEngine(t, newModelsOMLX(t))
	page := serveEngines(t, adminGet(t, "/admin/engines/models?engine=1")).Body.String()
	for _, want := range []string{`data-mview="list" aria-pressed="true"`, `data-mview="disk" aria-pressed="false"`, `id="models-storage" hidden`} {
		if !strings.Contains(page, want) {
			t.Errorf("Models tab lacks %s", want)
		}
	}
}
