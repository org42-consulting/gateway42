package omlx

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

var storageNow = time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)

// used is a usage answer naming models, with requests on every day from
// firstDay days ago.
func used(firstDay int, models ...string) *Usage {
	return usedOn(func(ago int) bool { return ago <= firstDay }, models...)
}

// usedOn is a usage answer naming models, with requests on the days busy says.
func usedOn(busy func(daysAgo int) bool, models ...string) *Usage {
	u := &Usage{Enabled: true, Available: true}
	for _, id := range models {
		u.Models = append(u.Models, UsageModel{ModelID: id, UsageTotals: UsageTotals{Requests: 3}})
	}
	for d := 89; d >= 0; d-- {
		row := DailyRow{Date: storageNow.AddDate(0, 0, -d).Format(time.DateOnly)}
		if busy(d) {
			row.Requests = 3
		}
		u.Daily = append(u.Daily, row)
	}
	return u
}

// facts is everything read: the usage, no model a draft, nothing relayed.
func facts(ms ModelsStatus, u30, u90 *Usage) StorageFacts {
	f := StorageFacts{Drafts: map[string]bool{}, Relayed: []string{}, U30: u30, U90: u90}
	for _, m := range ms.Models {
		f.Drafts[m.ID] = false
	}
	return f
}

func rowOf(t *testing.T, s Storage, id string) StorageRow {
	t.Helper()
	for _, r := range s.Rows {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("no row for %s in %+v", id, s.Rows)
	return StorageRow{}
}

func TestStorageOrdersAndSums(t *testing.T) {
	ms := ModelsStatus{Models: []ModelStatus{
		{ID: "small", ModelType: "llm", EstimatedSize: 10},
		{ID: "big", ModelType: "llm", EstimatedSize: 70},
		{ID: "big:fast", SourceModelID: "big", ModelType: "llm", EstimatedSize: 70},
		{ID: "mid", ModelType: "llm", EstimatedSize: 21},
		{ID: "built-in", ModelType: "llm"},
	}}
	s := BuildStorage(ms, StorageFacts{Disk: map[string]int64{"mid": 20}}, storageNow)
	var ids []string
	for _, r := range s.Rows {
		ids = append(ids, r.ID)
	}
	if strings.Join(ids, " ") != "big mid small" || s.Total != 100 {
		t.Fatalf("rows %v, total %d", ids, s.Total)
	}
	// What the files take, when oMLX says so, else its own estimate.
	if s.Rows[0].SharePct != 70 || s.Rows[1].Size != 20 || s.Rows[2].SharePct != 10 {
		t.Errorf("rows = %+v", s.Rows)
	}
}

func TestStorageSuggestsOnlyTheUnused(t *testing.T) {
	for name, c := range map[string]struct {
		m      ModelStatus
		u30    []string
		u90    []string
		use    string
		keep   string
		unused bool
	}{
		"unused":            {ModelStatus{ModelType: "llm"}, nil, nil, "not in the 80 days on record", "", true},
		"used a while ago":  {ModelStatus{ModelType: "embedding"}, nil, []string{"m"}, "30 to 90 days ago", "", true},
		"used recently":     {ModelStatus{ModelType: "llm"}, []string{"m"}, []string{"m"}, "in the last 30 days", "", false},
		"loaded":            {ModelStatus{ModelType: "llm", Loaded: true}, nil, nil, "in memory now", "loaded", false},
		"loading":           {ModelStatus{ModelType: "llm", IsLoading: true}, nil, nil, "in memory now", "loading", false},
		"pinned":            {ModelStatus{ModelType: "vlm", Pinned: true}, nil, nil, "not in the 80 days on record", "pinned", false},
		"favourite":         {ModelStatus{ModelType: "llm", IsFavorite: true}, nil, nil, "not in the 80 days on record", "favourite", false},
		"draft":             {ModelStatus{ModelType: "llm", IsHelper: true}, nil, nil, "not known", "draft model", false},
		"speech":            {ModelStatus{ModelType: "audio_stt"}, nil, nil, "not known", "", false},
		"speech, recently":  {ModelStatus{ModelType: "audio_stt"}, []string{"m"}, []string{"m"}, "in the last 30 days", "", false},
		"a type not listed": {ModelStatus{}, nil, nil, "not known", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			c.m.ID, c.m.EstimatedSize = "m", 50
			ms := ModelsStatus{Models: []ModelStatus{c.m}}
			s := BuildStorage(ms, facts(ms, used(80, c.u30...), used(80, c.u90...)), storageNow)
			r := rowOf(t, s, "m")
			if r.Use != c.use || r.Keep != c.keep || r.Unused != c.unused {
				t.Errorf("row = %+v, want %q %q %v", r, c.use, c.keep, c.unused)
			}
			want := Storage{Known: true}
			if c.unused {
				want.Suggested, want.Reclaim = 1, 50
			}
			if s.Known != want.Known || s.Suggested != want.Suggested || s.Reclaim != want.Reclaim {
				t.Errorf("known %v, suggested %d, reclaim %d", s.Known, s.Suggested, s.Reclaim)
			}
		})
	}
}

// Use under another name is use of the model.
func TestStorageCountsAliasesProfilesAndDrafts(t *testing.T) {
	ms := ModelsStatus{Models: []ModelStatus{
		{ID: "aliased", ModelAlias: "chat", ModelType: "llm", EstimatedSize: 1},
		{ID: "profiled", ModelType: "llm", EstimatedSize: 1},
		{ID: "profiled:fast", SourceModelID: "profiled", ModelType: "llm", EstimatedSize: 1},
		{ID: "renamed", ModelType: "llm", EstimatedSize: 1},
		{ID: "renamed:deep", SourceModelID: "renamed", ModelAlias: "deep", ModelType: "llm", EstimatedSize: 1},
		{ID: "draft", IsHelper: true, ModelType: "llm", EstimatedSize: 1},
	}}
	names := []string{"chat", "profiled:fast", "deep"}
	s := BuildStorage(ms, facts(ms, used(80, names...), used(80, names...)), storageNow)
	if s.Suggested != 0 || len(s.Rows) != 4 {
		t.Errorf("storage = %+v, want four rows and no suggestion", s)
	}
}

// An ordinary chat model can be the draft of another one. /v1/models/status
// does not mark it, it is loaded by its path, and its work is counted for the
// other model: only Drafts tells.
func TestStorageKeepsAnOrdinaryModelUsedAsADraft(t *testing.T) {
	ms := ModelsStatus{Models: []ModelStatus{
		{ID: "big", ModelType: "llm", Loaded: true, EstimatedSize: 60},
		{ID: "small", ModelType: "llm", EstimatedSize: 1},
		{ID: "unlisted", ModelType: "llm", EstimatedSize: 1},
		{ID: "old", ModelType: "llm", EstimatedSize: 1},
	}}
	f := facts(ms, used(80, "big"), used(80, "big"))
	f.Drafts["small"] = true
	delete(f.Drafts, "unlisted")
	s := BuildStorage(ms, f, storageNow)
	if r := rowOf(t, s, "small"); r.Unused || r.Keep != "draft model" || r.Use != "not known" {
		t.Errorf("the draft = %+v", r)
	}
	if r := rowOf(t, s, "unlisted"); r.Unused || r.Use != "not known" {
		t.Errorf("a model oMLX said nothing about = %+v", r)
	}
	if r := rowOf(t, s, "old"); !r.Unused || s.Suggested != 1 {
		t.Errorf("the unused one = %+v of %d", r, s.Suggested)
	}
}

// gateway42's own log covers days on which oMLX kept no history.
func TestStorageCountsWhatTheGatewayRelayed(t *testing.T) {
	ms := ModelsStatus{Models: []ModelStatus{{ID: "a", ModelAlias: "chat", ModelType: "llm", EstimatedSize: 1}}}
	f := facts(ms, used(80), used(80))
	f.Relayed = []string{"chat"}
	if r := rowOf(t, BuildStorage(ms, f, storageNow), "a"); r.Unused || r.Use != "in the last 30 days" {
		t.Errorf("row = %+v", r)
	}
}

// A history that was switched off for a while proves nothing about that time.
func TestStorageHistoryWithAGap(t *testing.T) {
	for name, c := range map[string]struct {
		busy func(int) bool
		why  string
	}{
		"off for a month":      {func(d int) bool { return d == 0 || d >= 36 }, "oMLX's usage history has a gap of 35 days, so gateway42 cannot tell which models are unused."},
		"off until today":      {func(d int) bool { return d >= 20 }, "oMLX's usage history has a gap of 20 days, so gateway42 cannot tell which models are unused."},
		"begins in the window": {func(d int) bool { return d <= 3 || d >= 12 }, "oMLX's usage history has a gap of 8 days, so gateway42 cannot tell which models are unused."},
		"a quiet week":         {func(d int) bool { return d <= 3 || d >= 11 }, ""},
		"long ago":             {func(d int) bool { return d <= 31 || d >= 60 }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			ms := ModelsStatus{Models: []ModelStatus{{ID: "m", ModelType: "llm", EstimatedSize: 5}}}
			s := BuildStorage(ms, facts(ms, usedOn(c.busy), usedOn(c.busy)), storageNow)
			if s.WhyUnknown != c.why || s.Known != (c.why == "") || (s.Suggested == 1) != (c.why == "") {
				t.Errorf("storage = %+v", s)
			}
		})
	}
}

func TestStorageWithoutEnoughHistorySuggestsNothing(t *testing.T) {
	const short = "oMLX's usage history is shorter than 30 days, so gateway42 cannot tell which models are unused."
	const off = "oMLX's usage history is turned off or could not be read, so gateway42 cannot tell which models are unused."
	disabled, unavailable := used(80), used(80)
	disabled.Enabled, unavailable.Available = false, false
	for name, c := range map[string]struct {
		u30, u90 *Usage
		why      string
	}{
		"unread":         {nil, nil, off},
		"30 days unread": {nil, used(80), off},
		"90 days unread": {used(80), nil, off},
		"disabled":       {disabled, disabled, off},
		"unavailable":    {unavailable, unavailable, off},
		"12 days":        {used(12), used(12), short},
		"29 days":        {used(29), used(29), short},
		"empty":          {used(-1), used(-1), short},
	} {
		t.Run(name, func(t *testing.T) {
			ms := ModelsStatus{Models: []ModelStatus{{ID: "m", ModelType: "llm", EstimatedSize: 5}}}
			s := BuildStorage(ms, facts(ms, c.u30, c.u90), storageNow)
			if s.Known || s.Suggested != 0 || s.Reclaim != 0 || s.WhyUnknown != c.why {
				t.Errorf("storage = %+v", s)
			}
			if r := s.Rows[0]; r.Unused || r.Use != "not known" {
				t.Errorf("row = %+v", r)
			}
		})
	}
	ms := ModelsStatus{Models: []ModelStatus{{ID: "m", ModelType: "llm", EstimatedSize: 5}}}
	if s := BuildStorage(ms, facts(ms, used(30), used(30)), storageNow); !s.Known || s.Suggested != 1 {
		t.Errorf("30 days of history is enough: %+v", s)
	}
	for why, unread := range map[string]func(*StorageFacts){
		"oMLX did not say which models serve as the draft of another one, so gateway42 cannot tell which models are unused.": func(f *StorageFacts) { f.Drafts = nil },
		"gateway42's own request log could not be read, so it cannot tell which models are unused.":                          func(f *StorageFacts) { f.Relayed = nil },
	} {
		f := facts(ms, used(80), used(80))
		unread(&f)
		if s := BuildStorage(ms, f, storageNow); s.Known || s.Suggested != 0 || s.WhyUnknown != why || s.Rows[0].Use != "not known" {
			t.Errorf("storage = %+v, want %q", s, why)
		}
	}
}

func TestDrafts(t *testing.T) {
	f := newFake(t)
	answer := func(body string) {
		f.override["/admin/api/models"] = func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(body)) }
	}
	answer(`{"models":[{"id":"a","is_helper":true},{"id":"b","is_helper":false},{"id":"c"}]}`)
	got, err := Drafts(t.Context(), adapter(f, testKey))
	if _, ok := got["c"]; err != nil || !got["a"] || got["b"] || ok || len(got) != 2 {
		t.Errorf("drafts = %v, %v", got, err)
	}
	// An older oMLX lists its models without saying it of any.
	answer(`{"models":[{"id":"a"},{"id":"b"}]}`)
	if got, err := Drafts(t.Context(), adapter(f, testKey)); got != nil || err == nil {
		t.Errorf("drafts = %v, %v, want an error", got, err)
	}
	answer(`{"models":[]}`)
	if got, err := Drafts(t.Context(), adapter(f, testKey)); got == nil || err != nil {
		t.Errorf("no models: drafts = %v, %v", got, err)
	}
}

func TestDiskSizes(t *testing.T) {
	f := newFake(t)
	f.override["/admin/api/hf/models"] = func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"models":[{"name":"a","path":"/m/a","size":4000000000},{"name":"lora","size":5}]}`))
	}
	got, err := DiskSizes(t.Context(), adapter(f, testKey))
	if err != nil || got["a"] != 4e9 || len(got) != 2 {
		t.Errorf("sizes = %v, %v", got, err)
	}
}
