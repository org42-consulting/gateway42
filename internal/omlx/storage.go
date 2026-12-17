package omlx

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"gateway42/internal/engine"
	"net/http"
	"slices"
	"time"
)

// unusedDays is how long a model goes without a request before it is
// suggested for deletion.
const unusedDays = 30

// quietDays is the longest time without any request that still counts as
// quiet. A longer one may mean that oMLX's history was switched off.
const quietDays = 7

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

// StorageFacts is what BuildStorage goes by besides the models. All but Disk
// can prove that a model is in use, so while one of them was not read no model
// is called unused.
type StorageFacts struct {
	Disk     map[string]int64 // see DiskSizes; a model it lacks counts with oMLX's own estimate
	Drafts   map[string]bool  // see Drafts; nil = not read
	Relayed  []string         // the models gateway42 had answers from in the last 30 days; nil = not read
	U30, U90 *Usage           // oMLX's usage of 30 and 90 days; nil = not read
}

// BuildStorage lists the models by size and marks those that were not used in
// 30 days.
//
// oMLX's last_access is no help here: it is cleared whenever a model leaves
// memory. Without a history that proves it, no model is called unused.
func BuildStorage(ms ModelsStatus, facts StorageFacts, now time.Time) Storage {
	s := Storage{}
	days, gap, readable := 0, 0, usable(facts.U30) && usable(facts.U90)
	if readable {
		days, gap = recordedDays(facts.U90, now)
	}
	switch {
	case !readable:
		s.WhyUnknown = "oMLX's usage history is turned off or could not be read, so gateway42 cannot tell which models are unused."
	case days < unusedDays:
		s.WhyUnknown = "oMLX's usage history is shorter than 30 days, so gateway42 cannot tell which models are unused."
	case gap > quietDays:
		s.WhyUnknown = fmt.Sprintf("oMLX's usage history has a gap of %d days, so gateway42 cannot tell which models are unused.", gap)
	case facts.Drafts == nil:
		s.WhyUnknown = "oMLX did not say which models serve as the draft of another one, so gateway42 cannot tell which models are unused."
	case facts.Relayed == nil:
		s.WhyUnknown = "gateway42's own request log could not be read, so it cannot tell which models are unused."
	}
	s.Known = s.WhyUnknown == ""

	own := ownNames(ms)
	month, quarter := usedModels(own, facts.U30), usedModels(own, facts.U90)
	for _, name := range facts.Relayed {
		month[cmp.Or(own[name], name)] = true
	}
	for _, m := range ms.Models {
		size := cmp.Or(facts.Disk[m.ID], m.EstimatedSize, m.ActualSize)
		if size <= 0 || m.SourceModelID != "" {
			continue
		}
		draft, told := facts.Drafts[m.ID]
		draft = draft || m.IsHelper
		r := StorageRow{ID: m.ID, Size: size, Keep: keepReason(m, draft), Use: "not known"}
		proven := s.Known && told && !draft && slices.Contains(countedTypes, m.ModelType)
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
// there is none, and the longest run of days without one that reaches into the
// last 30.
func recordedDays(u *Usage, now time.Time) (days, gap int) {
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	var ago []int
	for _, d := range u.Daily {
		if day, err := time.Parse(time.DateOnly, d.Date); err == nil && d.Requests > 0 {
			ago = append(ago, int(today.Sub(day).Hours()/24))
		}
	}
	slices.Sort(ago)
	last := -1 // the day before the run, counted back from tomorrow
	for _, d := range ago {
		if last < unusedDays {
			gap = max(gap, d-last-1)
		}
		last = d
	}
	return max(last, 0), gap
}

// ownNames gives for every name a model answers to (its own, its alias, a
// profile's) the model it belongs to.
func ownNames(ms ModelsStatus) map[string]string {
	names := map[string]string{}
	for _, m := range ms.Models {
		id := cmp.Or(m.SourceModelID, m.ID)
		names[m.ID] = id
		if m.ModelAlias != "" {
			names[m.ModelAlias] = id
		}
	}
	return names
}

// usedModels are the models u has requests for; own is ownNames.
func usedModels(own map[string]string, u *Usage) map[string]bool {
	used := map[string]bool{}
	if !usable(u) {
		return used
	}
	for _, m := range u.Models {
		if m.Requests > 0 {
			used[cmp.Or(own[m.ModelID], m.ModelID)] = true
		}
	}
	return used
}

// keepReason is why a model stays whatever its use, "" for none.
func keepReason(m ModelStatus, draft bool) string {
	switch {
	case m.Loaded:
		return "loaded"
	case m.IsLoading:
		return "loading"
	case m.Pinned:
		return "pinned"
	case m.IsFavorite:
		return "favourite"
	case draft:
		return "draft model"
	}
	return ""
}

// Drafts says of each model whether it serves as the draft of another one. Only
// oMLX's admin list knows: /v1/models/status marks the models made to be a
// draft, not an ordinary one that another model's settings name as its draft.
// It is an error when oMLX says it of none of its models, as an older one does.
func Drafts(ctx context.Context, a *engine.OpenAICompatAdapter) (map[string]bool, error) {
	ctx, cancel := bounded(ctx)
	defer cancel()
	var out struct {
		Models []struct {
			ID       string `json:"id"`
			IsHelper *bool  `json:"is_helper"`
		} `json:"models"`
	}
	if err := engine.OMLXJSON(ctx, a, http.MethodGet, "/admin/api/models", nil, &out); err != nil {
		return nil, err
	}
	drafts := make(map[string]bool, len(out.Models))
	for _, m := range out.Models {
		if m.IsHelper != nil {
			drafts[m.ID] = *m.IsHelper
		}
	}
	if len(drafts) == 0 && len(out.Models) > 0 {
		return nil, errors.New("oMLX does not say which models are drafts")
	}
	return drafts, nil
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
