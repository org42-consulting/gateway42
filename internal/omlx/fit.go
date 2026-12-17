package omlx

import (
	"cmp"
	"slices"
)

// Fit is what loading a model would take, and cost.
type Fit struct {
	Need    int64    // bytes; 0 = unknown
	Free    int64    // bytes under the live ceiling; -1 = ceiling unknown
	Seconds float64  // 0 = unknown
	Evict   []Victim // what oMLX would likely unload, least recently used first; also when it fits, above the soft limit
	Enough  bool     // fits, or fits once Evict is gone; true when unknown
}

// Victim is a model oMLX would unload to make room, and what that frees.
type Victim struct {
	ID    string
	Bytes int64
}

// PlanLoad says whether target fits under oMLX's live ceiling and what goes
// first to make room. It follows oMLX's own rules (engine_pool.py): above the
// soft limit it unloads, never a pinned model and the one used longest ago
// first (_find_lru_victim); with nothing left to unload it still admits what
// fits under the ceiling. oMLX also spares a model that is answering, which ms
// does not say, so this is a likely outcome, not a promise.
func PlanLoad(target ModelStatus, ms ModelsStatus) Fit {
	f := Fit{Need: loadSize(target), Free: -1, Enough: true}
	f.Seconds = ReloadSeconds(f.Need, ms.LoadSecondsPerGb)
	if ms.FinalCeiling <= 0 {
		return f
	}
	f.Free = max(ms.FinalCeiling-ms.CurrentModelMemory, 0)
	roomTo := ms.FinalCeiling
	if ms.SoftLimit > 0 {
		roomTo = min(ms.SoftLimit, ms.FinalCeiling)
	}
	projected := ms.CurrentModelMemory + f.Need
	if f.Need == 0 || projected <= roomTo {
		return f
	}

	var loaded []ModelStatus
	for _, m := range ms.Models {
		if m.Loaded && !m.Pinned && m.SourceModelID == "" && m.ID != target.ID {
			loaded = append(loaded, m)
		}
	}
	slices.SortFunc(loaded, func(a, b ModelStatus) int {
		return cmp.Or(cmp.Compare(a.LastAccess, b.LastAccess), cmp.Compare(a.ID, b.ID))
	})
	for _, m := range loaded {
		v := Victim{ID: m.ID, Bytes: residentSize(m)}
		f.Evict = append(f.Evict, v)
		if projected -= v.Bytes; projected <= roomTo {
			return f
		}
	}
	if projected > ms.FinalCeiling {
		f.Evict, f.Enough = nil, false
	}
	return f
}

// loadSize is what target will hold in memory, the size oMLX admits a load by.
func loadSize(m ModelStatus) int64 {
	return cmp.Or(m.ResidentEstimated, m.EstimatedSize, m.ActualSize)
}

// ReloadSeconds is how long size bytes take to load at secPerGiB; 0 when
// either is unknown.
func ReloadSeconds(size int64, secPerGiB float64) float64 {
	return float64(size) / (1 << 30) * secPerGiB
}
