package omlx

import (
	"cmp"
	"context"
	"fmt"
	"gateway42/internal/engine"
	"net/http"
	"slices"
	"time"
)

// unusedDays is how long a model goes without a request before it is
// suggested for deletion.
const unusedDays = 30

// countedTypes are the model types of which oMLX's usage history counts every
// request. Speech models also work over live connections it may not count.
var countedTypes = []string{"llm", "vlm", "embedding", "reranker"}

// StorageRow is one model on disk.
type StorageRow struct {
	ID       string
	Size     int64
	SharePct int    // of all models together
	Use      string // "in memory now", "in the last 30 days", …, "not known"
	Keep     string // why it is not suggested for deletion, "" for no reason
	Unused   bool   // proven unused, and nothing keeps it
}

// Storage is what the models take on disk and what could go.
type Storage struct {
	Rows       []StorageRow // largest first
	Total      int64
	Reclaim    int64 // what the unused ones take
	Suggested  int   // how many they are
	Known      bool  // the history goes back far enough to prove use
	WhyUnknown string
}

// BuildStorage lists the models by size and marks those that were not used in
// 30 days. disk is what each takes (see DiskSizes); a model it lacks counts
// with oMLX's own estimate. u30 and u90 are the usage of 30 and 90 days, nil
// when they could not be read.
//
// oMLX's last_access is no help here: it is cleared whenever a model leaves
// memory. Without a history that proves it, no model is called unused.
func BuildStorage(ms ModelsStatus, disk map[string]int64, u30, u90 *Usage, now time.Time) Storage {
	s := Storage{}
	days, readable := 0, usable(u30) && usable(u90)
	if readable {
		days = recordedDays(u90, now)
	}
	switch s.Known = days >= unusedDays; {
	case !readable:
		s.WhyUnknown = "oMLX's usage history is turned off or could not be read, so gateway42 cannot tell which models are unused."
	case !s.Known:
		s.WhyUnknown = "oMLX's usage history is shorter than 30 days, so gateway42 cannot tell which models are unused."
	}

	month, quarter := usedModels(ms, u30), usedModels(ms, u90)
	for _, m := range ms.Models {
		size := cmp.Or(disk[m.ID], m.EstimatedSize, m.ActualSize)
		if size <= 0 || m.SourceModelID != "" {
			continue
		}
		r := StorageRow{ID: m.ID, Size: size, Keep: keepReason(m), Use: "not known"}
		proven := s.Known && !m.IsHelper && slices.Contains(countedTypes, m.ModelType)
		switch {
		case m.Loaded || m.IsLoading:
			r.Use = "in memory now"
		case month[m.ID]:
			r.Use = "in the last 30 days"
		case !proven:
		case quarter[m.ID]:
			r.Use, r.Unused = "30 to 90 days ago", r.Keep == ""
		default:
			r.Use, r.Unused = fmt.Sprintf("not in the %d days on record", days), r.Keep == ""
		}
		s.Total += size
		if r.Unused {
			s.Suggested++
			s.Reclaim += size
		}
		s.Rows = append(s.Rows, r)
	}
	for i := range s.Rows {
		s.Rows[i].SharePct = int(s.Rows[i].Size * 100 / s.Total)
	}
	slices.SortStableFunc(s.Rows, func(a, b StorageRow) int {
		return cmp.Or(cmp.Compare(b.Size, a.Size), cmp.Compare(a.ID, b.ID))
	})
	return s
}

func usable(u *Usage) bool { return u != nil && u.Enabled && u.Available }

// recordedDays is how many days ago the first day with a request was, 0 when
// there is none.
func recordedDays(u *Usage, now time.Time) int {
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	days := 0
	for _, d := range u.Daily {
		if day, err := time.Parse(time.DateOnly, d.Date); err == nil && d.Requests > 0 {
			days = max(days, int(today.Sub(day).Hours()/24))
		}
	}
	return days
}

// usedModels are the models u has requests for, whatever name they came in
// under: the model's own, its alias, or a profile's.
func usedModels(ms ModelsStatus, u *Usage) map[string]bool {
	if !usable(u) {
		return nil
	}
	names := map[string]string{}
	for _, m := range ms.Models {
		id := cmp.Or(m.SourceModelID, m.ID)
		names[m.ID] = id
		if m.ModelAlias != "" {
			names[m.ModelAlias] = id
		}
	}
	used := map[string]bool{}
	for _, m := range u.Models {
		if m.Requests > 0 {
			used[cmp.Or(names[m.ModelID], m.ModelID)] = true
		}
	}
	return used
}

// keepReason is why a model stays whatever its use, "" for none.
func keepReason(m ModelStatus) string {
	switch {
	case m.Loaded:
		return "loaded"
	case m.IsLoading:
		return "loading"
	case m.Pinned:
		return "pinned"
	case m.IsFavorite:
		return "favourite"
	case m.IsHelper:
		return "draft model"
	}
	return ""
}

// DiskSizes is what each model's folder takes, by model name.
func DiskSizes(ctx context.Context, a *engine.OpenAICompatAdapter) (map[string]int64, error) {
	ctx, cancel := bounded(ctx)
	defer cancel()
	var out struct {
		Models []struct {
			Name string `json:"name"`
			Size int64  `json:"size"`
		} `json:"models"`
	}
	if err := engine.OMLXJSON(ctx, a, http.MethodGet, "/admin/api/hf/models", nil, &out); err != nil {
		return nil, err
	}
	sizes := make(map[string]int64, len(out.Models))
	for _, m := range out.Models {
		sizes[m.Name] = m.Size
	}
	return sizes, nil
}
