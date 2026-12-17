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
	Evict   []Victim // what oMLX would likely unload, least recently used first
	Enough  bool     // fits, or fits once Evict is gone; true when unknown
}

// Victim is a model oMLX would unload to make room, and what that frees.
type Victim struct {
	ID    string
	Bytes int64
}

// PlanLoad says whether target fits under oMLX's live ceiling and, when it
// does not, what goes first. The choice follows oMLX's own rule
// (engine_pool.py, _find_lru_victim): never a pinned model, the one used
// longest ago first. oMLX also spares a model that is answering, which ms
// does not say, so this is a likely outcome, not a promise.
func PlanLoad(target ModelStatus, ms ModelsStatus) Fit {
	f := Fit{Need: loadSize(target), Free: -1, Enough: true}
	f.Seconds = ReloadSeconds(f.Need, ms.LoadSecondsPerGb)
	if ms.FinalCeiling <= 0 {
		return f
	}
	headroom := ms.FinalCeiling - ms.CurrentModelMemory
	f.Free = max(headroom, 0)
	short := f.Need - headroom
	if f.Need == 0 || short <= 0 {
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
		if short -= v.Bytes; short <= 0 {
			return f
		}
	}
	f.Evict, f.Enough = nil, false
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
