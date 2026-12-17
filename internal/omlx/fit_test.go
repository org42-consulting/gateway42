package omlx

import (
	"slices"
	"testing"
)

func TestPlanLoad(t *testing.T) {
	loaded := func(id string, size int64, last float64) ModelStatus {
		return ModelStatus{ID: id, Loaded: true, ActualSize: size, LastAccess: last}
	}
	pin := func(m ModelStatus) ModelStatus { m.Pinned = true; return m }
	copyOf := func(m ModelStatus, id string) ModelStatus { m.SourceModelID, m.ID = m.ID, id; return m }
	target := ModelStatus{ID: "new", EstimatedSize: 20}
	for name, c := range map[string]struct {
		ceiling, used int64
		target        ModelStatus
		others        []ModelStatus
		free          int64
		evict         []string
		enough        bool
	}{
		"fits":                  {100, 60, target, []ModelStatus{loaded("a", 60, 1)}, 40, nil, true},
		"fits exactly":          {100, 80, target, []ModelStatus{loaded("a", 80, 1)}, 20, nil, true},
		"oldest, not largest":   {100, 90, target, []ModelStatus{loaded("big", 60, 9), loaded("old", 30, 1)}, 10, []string{"old"}, true},
		"two":                   {100, 95, target, []ModelStatus{loaded("c", 75, 9), loaded("b", 10, 2), loaded("a", 10, 1)}, 5, []string{"a", "b"}, true},
		"never used goes first": {100, 90, target, []ModelStatus{loaded("a", 45, 1), loaded("b", 45, 0)}, 10, []string{"b"}, true},
		"pinned stays":          {100, 90, target, []ModelStatus{pin(loaded("old", 45, 1)), loaded("new-ish", 45, 5)}, 10, []string{"new-ish"}, true},
		"a profile is no model": {100, 90, target, []ModelStatus{copyOf(loaded("a", 5, 1), "a:fast"), loaded("a", 5, 1), loaded("b", 80, 2)}, 10, []string{"a", "b"}, true},
		"not enough":            {100, 90, target, []ModelStatus{pin(loaded("a", 85, 1)), loaded("b", 5, 2)}, 10, nil, false},
		"over the ceiling":      {100, 110, target, []ModelStatus{loaded("a", 25, 1), loaded("b", 85, 2)}, 0, []string{"a", "b"}, true},
		"no ceiling":            {0, 90, target, []ModelStatus{loaded("a", 90, 1)}, -1, nil, true},
		"size unknown":          {100, 99, ModelStatus{ID: "new"}, []ModelStatus{loaded("a", 99, 1)}, 1, nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := PlanLoad(c.target, ModelsStatus{FinalCeiling: c.ceiling, CurrentModelMemory: c.used, Models: append(c.others, c.target)})
			var ids []string
			for _, e := range f.Evict {
				ids = append(ids, e.ID)
			}
			if f.Free != c.free || !slices.Equal(ids, c.evict) || f.Enough != c.enough {
				t.Errorf("free %d evict %v enough %v, want %d %v %v", f.Free, ids, f.Enough, c.free, c.evict, c.enough)
			}
		})
	}
}

// oMLX admits a load by what stays in memory, which is less than the files of
// a model that keeps part of itself on disk.
func TestPlanLoadNeedsTheResidentSize(t *testing.T) {
	ms := ModelsStatus{FinalCeiling: 100 << 30, LoadSecondsPerGb: 2}
	f := PlanLoad(ModelStatus{ID: "a", EstimatedSize: 90 << 30, ResidentEstimated: 30 << 30}, ms)
	if f.Need != 30<<30 || f.Seconds != 60 {
		t.Errorf("need %d, %v s", f.Need, f.Seconds)
	}
}

func TestPlanLoadWithoutEstimate(t *testing.T) {
	if f := PlanLoad(ModelStatus{ID: "a", EstimatedSize: 4 << 30}, ModelsStatus{FinalCeiling: 100 << 30}); f.Seconds != 0 {
		t.Errorf("seconds = %v, want 0", f.Seconds)
	}
}

func TestReloadSecondsIsPerGiB(t *testing.T) {
	if s := ReloadSeconds(4<<30, 2.0); s != 8 {
		t.Errorf("4 GiB at 2 s/GiB = %v s, want 8", s)
	}
	if ReloadSeconds(0, 2) != 0 || ReloadSeconds(4<<30, 0) != 0 {
		t.Error("an unknown size or speed must give 0")
	}
}
