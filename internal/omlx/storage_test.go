package omlx

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

var storageNow = time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)

// used is a usage answer naming models, recorded from firstDay days ago.
func used(firstDay int, models ...string) *Usage {
	u := &Usage{Enabled: true, Available: true}
	for _, id := range models {
		u.Models = append(u.Models, UsageModel{ModelID: id, UsageTotals: UsageTotals{Requests: 3}})
	}
	for d := 89; d >= 0; d-- {
		row := DailyRow{Date: storageNow.AddDate(0, 0, -d).Format(time.DateOnly)}
		if d == firstDay {
			row.Requests = 3
		}
		u.Daily = append(u.Daily, row)
	}
	return u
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
	s := BuildStorage(ms, map[string]int64{"mid": 20}, used(80), used(80), storageNow)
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
			s := BuildStorage(ModelsStatus{Models: []ModelStatus{c.m}}, nil, used(80, c.u30...), used(80, c.u90...), storageNow)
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
	s := BuildStorage(ms, nil, used(80, names...), used(80, names...), storageNow)
	if s.Suggested != 0 || len(s.Rows) != 4 {
		t.Errorf("storage = %+v, want four rows and no suggestion", s)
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
			s := BuildStorage(ms, nil, c.u30, c.u90, storageNow)
			if s.Known || s.Suggested != 0 || s.Reclaim != 0 || s.WhyUnknown != c.why {
				t.Errorf("storage = %+v", s)
			}
			if r := s.Rows[0]; r.Unused || r.Use != "not known" {
				t.Errorf("row = %+v", r)
			}
		})
	}
	if s := BuildStorage(ModelsStatus{}, nil, used(30), used(30), storageNow); !s.Known {
		t.Error("30 days of history is enough")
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
