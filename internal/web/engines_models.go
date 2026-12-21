package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"gateway42/internal/engine"
	"gateway42/internal/httpx"
	"gateway42/internal/omlx"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/mux"
)

// The Engines page's Models tab (phase 2 of the oMLX control plane,
// docs/superpowers/specs/2026-12-03-omlx-models-usage-design.md).

// loadTimeout bounds a model load: big models take minutes.
const loadTimeout = 10 * time.Minute

// ModelRow is one model on the Models tab.
type ModelRow struct {
	ID, Size, Context, LastUsed, LoadErr, LoadingFor  string
	Alias                                             string // the name clients see instead of ID; "" = ID itself
	Loaded, Loading, Pinned, Favorite, Hidden, Helper bool
	LoadText, LoadWarn                                string // what the Load button asks first; "" once loaded
}

// ModelsView is the Models tab's list.
type ModelsView struct {
	EngineID    int
	Rows        []ModelRow
	HiddenCount int
	ShowHidden  bool
	MemUsed     int64
	MemCeiling  int64
	SecPerGiB   float64
	AnyLoading  bool
	Err         string
}

// contextLabel renders a context length as "128k".
func contextLabel(n int) string {
	switch {
	case n >= 1024:
		return strconv.Itoa(n/1024) + "k"
	case n > 0:
		return strconv.Itoa(n)
	}
	return ""
}

// buildModelsView orders the models favourites first, then loaded or
// loading, then by name, leaving hidden ones out unless showHidden.
func buildModelsView(engineID int, ms omlx.ModelsStatus, showHidden bool, loadErrs map[string]string, now time.Time) ModelsView {
	v := ModelsView{EngineID: engineID, ShowHidden: showHidden, MemUsed: ms.CurrentModelMemory,
		MemCeiling: ms.FinalCeiling, SecPerGiB: ms.LoadSecondsPerGb}
	nowSec := float64(now.UnixNano()) / 1e9
	for _, m := range ms.Models {
		if m.IsHidden {
			v.HiddenCount++
			if !showHidden {
				continue
			}
		}
		size := m.EstimatedSize
		if size == 0 {
			size = max(m.ActualSize, m.ResidentEstimated)
		}
		row := ModelRow{ID: m.ID, Alias: m.ModelAlias, Size: engine.FormatBytes(size),
			Context: contextLabel(cmp.Or(m.MaxContextWindow, m.ModelContextLength)),
			Loaded:  m.Loaded, Loading: m.IsLoading, Pinned: m.Pinned, Favorite: m.IsFavorite,
			Hidden: m.IsHidden, Helper: m.IsHelper, LoadErr: loadErrs[m.ID]}
		if !m.Loaded && !m.IsLoading {
			fit := omlx.PlanLoad(m, ms)
			row.LoadText, row.LoadWarn = loadText(fit), loadWarn(fit)
		}
		if m.LastAccess > 0 {
			row.LastUsed = "used " + humanDuration(nowSec-m.LastAccess)
		}
		if m.IsLoading {
			v.AnyLoading = true
			if m.LoadingStartedAt != nil {
				row.LoadingFor = humanDuration(nowSec - *m.LoadingStartedAt)
			}
		}
		v.Rows = append(v.Rows, row)
	}
	rank := func(r ModelRow) int {
		switch {
		case r.Favorite:
			return 0
		case r.Loaded || r.Loading:
			return 1
		}
		return 2
	}
	slices.SortStableFunc(v.Rows, func(a, b ModelRow) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(strings.ToLower(a.ID), strings.ToLower(b.ID)))
	})
	return v
}

// loadText is what a load takes, leaving out what oMLX did not say.
func loadText(f omlx.Fit) string {
	free := "nothing"
	if f.Free > 0 {
		free = engine.FormatBytes(f.Free)
	}
	var parts []string
	switch {
	case f.Need > 0 && f.Free >= 0:
		parts = append(parts, fmt.Sprintf("Needs about %s; %s is free.", engine.FormatBytes(f.Need), free))
	case f.Need > 0:
		parts = append(parts, fmt.Sprintf("Needs about %s.", engine.FormatBytes(f.Need)))
	case f.Free >= 0:
		parts = append(parts, strings.ToUpper(free[:1])+free[1:]+" is free.")
	default:
		return "oMLX does not say how much memory this needs."
	}
	if f.Seconds > 0 {
		parts = append(parts, "Loading takes about "+roughTime(f.Seconds)+".")
	}
	return strings.Join(parts, " ")
}

// loadWarn is what a load costs the models already in memory, "" for nothing.
func loadWarn(f omlx.Fit) string {
	if !f.Enough {
		return "It does not fit, even with every model that is not pinned unloaded. oMLX will probably refuse it."
	}
	if len(f.Evict) == 0 {
		return ""
	}
	names := make([]string, len(f.Evict))
	for i, v := range f.Evict {
		names[i] = fmt.Sprintf("%s (%s)", v.ID, engine.FormatBytes(v.Bytes))
	}
	was := "it was"
	if len(names) > 1 {
		was = "they were"
	}
	why := "It does not fit beside what is loaded."
	if f.Need <= f.Free {
		why = "It fits, but close to oMLX's memory limit."
	}
	return why + " oMLX will probably unload " + listed(names) + " first: " + was + " used longest ago."
}

// listed joins names as a sentence does: "a, b and c".
func listed(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	last := len(names) - 1
	return strings.Join(names[:last], ", ") + " and " + names[last]
}

// roughTime is an estimate in seconds as "7 s", or "3 min" from two minutes.
func roughTime(sec float64) string {
	if sec < 120 {
		return fmt.Sprintf("%.0f s", max(sec, 1))
	}
	return fmt.Sprintf("%.0f min", math.Round(sec/60))
}

// loadTracker runs model loads in the background, one at a time per engine
// and model, and remembers the ones that failed until dismissed.
type loadTracker struct {
	mu       sync.Mutex
	inflight map[string]bool
	errs     map[int]map[string]string
}

func newLoadTracker() *loadTracker {
	return &loadTracker{inflight: map[string]bool{}, errs: map[int]map[string]string{}}
}

func loadKey(id int, model string) string { return strconv.Itoa(id) + "\x00" + model }

// Start runs run in the background with its own loadTimeout context — not
// the request's, so leaving the page does not cancel the load. It returns
// false, running nothing, when that model's load is already in flight.
func (lt *loadTracker) Start(id int, model string, run func(context.Context) error) bool {
	k := loadKey(id, model)
	lt.mu.Lock()
	if lt.inflight[k] {
		lt.mu.Unlock()
		return false
	}
	lt.inflight[k] = true
	delete(lt.errs[id], model)
	lt.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
		defer cancel()
		err := run(ctx)
		lt.mu.Lock()
		defer lt.mu.Unlock()
		delete(lt.inflight, k)
		if err != nil {
			if lt.errs[id] == nil {
				lt.errs[id] = map[string]string{}
			}
			lt.errs[id][model] = omlxErrMessage(err)
		}
	}()
	return true
}

// Errors returns a copy of engine id's failed loads, by model.
func (lt *loadTracker) Errors(id int) map[string]string {
	lt.mu.Lock()
	defer lt.mu.Unlock()
	out := make(map[string]string, len(lt.errs[id]))
	for k, v := range lt.errs[id] {
		out[k] = v
	}
	return out
}

// Dismiss forgets a failed load.
func (lt *loadTracker) Dismiss(id int, model string) {
	lt.mu.Lock()
	delete(lt.errs[id], model)
	lt.mu.Unlock()
}

// modelsView reads engine id's models for the tab. The limit from which oMLX
// makes room comes from the Overview the engine's header keeps fresh; the list
// does not wait long for it.
func (ws *Server) modelsView(ctx context.Context, id int, a *engine.OpenAICompatAdapter, showHidden bool) ModelsView {
	var (
		o  omlx.Overview
		wg sync.WaitGroup
	)
	wg.Go(func() {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		o = ws.omlx.Get(ctx, id, a.Name(), a)
	})
	ms, err := omlx.Models(ctx, a)
	if err != nil {
		return ModelsView{EngineID: id, ShowHidden: showHidden, Err: omlxErrMessage(err)}
	}
	wg.Wait()
	if o.PressureEnabled {
		ms.SoftLimit = o.SoftBytes
	}
	v := buildModelsView(id, ms, showHidden, ws.loads.Errors(id), time.Now())
	markInflight(&v, ws.loads.Inflight(id))
	return v
}

func (ws *Server) handleModelsTab(w http.ResponseWriter, r *http.Request) {
	data, ok := ws.enginesPageData(w, r, "models")
	if !ok {
		return
	}
	// The list arrives from handleModelsFragment once the page has loaded, so
	// a slow oMLX never holds up the page. An image engine's list is short
	// and read from the overview cache: it comes with the page.
	if a := ws.engineAdapter(data.Selected); a != nil && engine.KindOf(a.Config().Type).Reader == engine.ReaderImage {
		data.ImageModels = ws.imageModelsView(r.Context(), data.Selected, a)
	}
	ws.renderPage(w, "engines", data)
}

// omlxTarget resolves the {id} of a Models route to its oMLX engine,
// answering 401 or 404 itself when it cannot.
func (ws *Server) omlxTarget(w http.ResponseWriter, r *http.Request) (int, *engine.OpenAICompatAdapter, bool) {
	if !ws.IsAdmin(r) {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized"})
		return 0, nil, false
	}
	id, _ := strconv.Atoi(mux.Vars(r)["id"])
	var a *engine.OpenAICompatAdapter
	if id > 0 {
		a = ws.engines.OMLXEngine(id)
	}
	if a == nil {
		httpx.JSON(w, http.StatusNotFound, map[string]string{"error": "not an oMLX engine"})
		return 0, nil, false
	}
	return id, a, true
}

func (ws *Server) handleModelsFragment(w http.ResponseWriter, r *http.Request) {
	id, a, ok := ws.omlxTarget(w, r)
	if !ok {
		return
	}
	v := ws.modelsView(r.Context(), id, a, r.URL.Query().Get("hidden") == "1")
	ws.renderFragment(w, "models-list", &v)
}

type actionResult struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
	Usage   string `json:"usage,omitempty"` // the SSD cache figure after a delete
}

// handleModelAction runs one model action: load (in the background, 202),
// dismiss (forget a failed load), or a synchronous unload, delete or flag.
func (ws *Server) handleModelAction(w http.ResponseWriter, r *http.Request) {
	id, a, ok := ws.omlxTarget(w, r)
	if !ok {
		return
	}
	model, action := r.FormValue("model"), r.FormValue("action")
	if model == "" {
		httpx.JSON(w, http.StatusBadRequest, actionResult{Message: "No model given"})
		return
	}
	logAction := func(ok bool) {
		slog.Info("omlx admin action", "engine", id, "action", action, "model", model, "ok", ok)
	}
	switch action {
	case "dismiss":
		ws.loads.Dismiss(id, model)
		httpx.JSON(w, http.StatusOK, actionResult{OK: true})
		return
	case "load":
		started := ws.loads.Start(id, model, func(ctx context.Context) error {
			err := omlx.ModelAction(ctx, a, "load", model)
			ws.omlx.Invalidate(id)
			logAction(err == nil)
			return err
		})
		if !started {
			httpx.JSON(w, http.StatusConflict, actionResult{Message: model + " is already loading"})
			return
		}
		httpx.JSON(w, http.StatusAccepted, actionResult{OK: true, Message: "Loading " + model + "…"})
		return
	}
	err := omlx.ModelAction(r.Context(), a, action, model)
	switch {
	case errors.Is(err, omlx.ErrUnknownAction):
		httpx.JSON(w, http.StatusBadRequest, actionResult{Message: "Unknown model action"})
		return
	case err != nil:
		logAction(false)
		httpx.JSON(w, http.StatusBadGateway, actionResult{Message: omlxErrMessage(err)})
		return
	}
	ws.omlx.Invalidate(id)
	logAction(true)
	httpx.JSON(w, http.StatusOK, actionResult{OK: true, Message: fmt.Sprintf("%s: %s done", model, action)})
}

// Inflight returns the models of engine id whose load is running.
func (lt *loadTracker) Inflight(id int) map[string]bool {
	prefix := loadKey(id, "")
	lt.mu.Lock()
	defer lt.mu.Unlock()
	out := map[string]bool{}
	for k := range lt.inflight {
		if model, ok := strings.CutPrefix(k, prefix); ok {
			out[model] = true
		}
	}
	return out
}

// markInflight shows a load the gateway started as loading until it ends,
// covering the moments before oMLX reports is_loading and after it stops,
// so the list keeps polling and a failure shows up.
func markInflight(v *ModelsView, inflight map[string]bool) {
	for i := range v.Rows {
		if r := &v.Rows[i]; inflight[r.ID] && !r.Loaded {
			r.Loading, v.AnyLoading = true, true
		}
	}
}

// StorageView is the Models tab's "Disk space" body.
type StorageView struct {
	Err, Sentence string
	omlx.Storage
}

// handleModelsStorage answers what each model takes on disk. The list must be
// readable; without the folder sizes or a source that can show use it says less.
func (ws *Server) handleModelsStorage(w http.ResponseWriter, r *http.Request) {
	_, a, ok := ws.omlxTarget(w, r)
	if !ok {
		return
	}
	var (
		ms    omlx.ModelsStatus
		err   error
		facts omlx.StorageFacts
		wg    sync.WaitGroup
		now   = time.Now()
	)
	usage := func(rng string) *omlx.Usage {
		u, err := omlx.GetUsage(r.Context(), a, rng)
		if err != nil {
			return nil
		}
		return &u
	}
	wg.Go(func() { ms, err = omlx.Models(r.Context(), a) })
	wg.Go(func() { facts.Disk, _ = omlx.DiskSizes(r.Context(), a) })
	wg.Go(func() { facts.Drafts, _ = omlx.Drafts(r.Context(), a) })
	wg.Go(func() { facts.U30 = usage("30d") })
	wg.Go(func() { facts.U90 = usage("90d") })
	wg.Go(func() {
		var err error
		if facts.Relayed, err = ws.store.ModelsAnswered(a.Name(), now.AddDate(0, 0, -30)); err != nil {
			slog.Error("models answered", "engine", a.Name(), "err", err)
			facts.Relayed = nil
		}
	})
	wg.Wait()

	v := StorageView{}
	if err != nil {
		v.Err = omlxErrMessage(err)
	} else {
		v.Storage = omlx.BuildStorage(ms, facts, now)
		v.Sentence = storageSentence(v.Storage)
	}
	ws.renderFragment(w, "models-storage", &v)
}

// storageSentence sums the view up: what the models take and what could go.
func storageSentence(s omlx.Storage) string {
	n := len(s.Rows)
	if n == 0 {
		return "No model on this server yet."
	}
	total := fmt.Sprintf("%d models take %s. ", n, engine.FormatBytes(s.Total))
	every := "Every model"
	if n == 1 {
		total, every = fmt.Sprintf("1 model takes %s. ", engine.FormatBytes(s.Total)), "It"
	}
	switch {
	case !s.Known:
		return total + s.WhyUnknown
	case s.Suggested == 0:
		return total + every + " was used in the last 30 days or is kept for another reason."
	case s.Suggested == 1:
		one := "1"
		if n == 1 {
			one = "It"
		}
		return total + fmt.Sprintf("%s was not used in the last 30 days: deleting it frees %s.", one, engine.FormatBytes(s.Reclaim))
	}
	return total + fmt.Sprintf("%d were not used in the last 30 days: deleting them frees %s.", s.Suggested, engine.FormatBytes(s.Reclaim))
}
