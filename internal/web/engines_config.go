package web

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"gateway42/internal/engine"
	"gateway42/internal/httpx"
	"gateway42/internal/omlx"
	"gateway42/internal/store"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/mux"
)

// The Engines page's Settings tab (phase 4 of the oMLX control plane): oMLX's
// global settings, snapshots of them kept in gateway42's database, sub-keys,
// and the reload and clear-stats actions.

// ConfigOption is one choice of a choice, select or model row; On marks the
// current value.
type ConfigOption struct {
	Value, Label string
	On           bool
}

// ConfigField is one setting in the editor. Kind is "bool", "number",
// "list", "enum", "text" or "secret" (a redacted value: an empty box leaves
// it unchanged): how the script reads it. Control is how it shows: "switch",
// "choice", "select", "model", "number", "text" or "secret".
type ConfigField struct {
	Path, ID, Label, Kind, Control string
	Hint, Unit, Placeholder        string
	Value                          string // as the input shows it
	Initial                        string // JSON the script compares against
	Options                        []ConfigOption
	Restart                        bool
	Risky                          string
	Set                            bool   // a secret that has a value (never shown)
	Find                           string // what the find box matches, lowercased
}

// ConfigSection is one section of the oMLX settings card (omlxLayout).
type ConfigSection struct {
	ID, Title, Desc, Icon string
	Fields                []ConfigField
	Restart               bool // a setting in it takes effect after a restart
}

// SSDRow is the Cache section's "SSD cache in use" row: the figure, the
// delete button's confirm text, or that the folder is not available.
type SSDRow struct {
	Text, Confirm string
	Unavailable   bool
}

// ssdRow words u for the row; !ok means oMLX's figures could not be read.
func ssdRow(u omlx.CacheUsage, ok bool) SSDRow {
	switch {
	case !ok:
		return SSDRow{Text: "Size unknown", Confirm: "Really delete?"}
	case u.Unavailable:
		return SSDRow{Text: "The SSD cache folder is not available.", Unavailable: true}
	case u.SizeBytes == 0 && u.Files == 0:
		return SSDRow{Text: "Empty", Confirm: "Really delete?"}
	}
	size := engine.FormatBytes(u.SizeBytes)
	if size == "" {
		size = "0 KB"
	}
	text := size
	if u.MaxBytes > 0 {
		text += " of " + engine.FormatBytes(u.MaxBytes)
	}
	return SSDRow{Text: text + " · " + plural(int64(u.Files), "files"), Confirm: "Delete " + size + "?"}
}

// ConfigView is the Settings tab's body for one engine.
type ConfigView struct {
	EngineID  int
	SSD       SSDRow
	Sections  []ConfigSection
	Snapshots []store.ConfigSnapshot
	SubKeys   []SubKeyRow
	SubKeyErr string // set when the list could not be read
	Err       string
}

func fieldKind(path string, v any) string {
	switch {
	case v == omlx.Redacted:
		return "secret"
	case omlx.IsSecretPath(path) && (v == nil || v == ""):
		return "secret" // unset, but what is typed into it is still a secret
	case omlx.Enum(path) != nil:
		return "enum"
	}
	switch v.(type) {
	case bool:
		return "bool"
	case float64:
		return "number"
	case []any:
		return "list"
	}
	return "text"
}

func fieldValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case []any:
		parts := make([]string, len(x))
		for i, p := range x {
			parts[i] = fmt.Sprint(p)
		}
		return strings.Join(parts, ", ")
	case string:
		if x == omlx.Redacted {
			return ""
		}
	}
	return fmt.Sprint(v)
}

// editablePath reports whether path may be written from the editor: an
// editable setting, or a redacted secret oMLX accepts a new value for.
func editablePath(flat omlx.Flat, path string) bool {
	v, ok := flat[path]
	if !ok {
		return false
	}
	if v == omlx.Redacted {
		_, ok := omlx.PostField(path)
		return ok
	}
	return slices.Contains(omlx.Editable(flat), path)
}

// buildConfigSections lays the editable settings in flat out by omlxLayout.
// Editable settings the table does not name go last in Advanced; sections
// with nothing to show are left out. models are the engine's model IDs for
// the model rows, which are text boxes when !modelsOK.
func buildConfigSections(flat omlx.Flat, models []string, modelsOK bool) []ConfigSection {
	named := map[string]bool{}
	for _, s := range omlxLayout {
		for _, r := range s.Rows {
			named[r.Path] = true
		}
	}
	var rest []string
	for p := range flat {
		if !named[p] && !omlxHidden[p] && editablePath(flat, p) {
			rest = append(rest, p)
		}
	}
	slices.Sort(rest)
	var out []ConfigSection
	for i, spec := range omlxLayout {
		rows := spec.Rows
		if i == len(omlxLayout)-1 {
			rows = slices.Clone(rows)
			for _, p := range rest {
				rows = append(rows, settingSpec{Path: p, Label: tidyLabel(p)})
			}
		}
		sec := ConfigSection{ID: spec.ID, Title: spec.Title, Desc: spec.Desc, Icon: spec.Icon}
		for _, r := range rows {
			if !editablePath(flat, r.Path) {
				continue
			}
			f := configField(flat, r, spec.Title, models, modelsOK)
			sec.Restart = sec.Restart || f.Restart
			sec.Fields = append(sec.Fields, f)
		}
		if len(sec.Fields) > 0 {
			out = append(out, sec)
		}
	}
	return out
}

// configField builds the editor row for r from its live value.
func configField(flat omlx.Flat, r settingSpec, section string, models []string, modelsOK bool) ConfigField {
	v := flat[r.Path]
	f := ConfigField{Path: r.Path, ID: strings.ReplaceAll(r.Path, ".", "-"), Label: r.Label, Hint: r.Hint, Unit: r.Unit,
		Placeholder: r.Placeholder, Kind: fieldKind(r.Path, v), Value: fieldValue(v), Set: v == omlx.Redacted,
		Restart: omlx.NeedsRestart(r.Path), Risky: omlx.Risky(r.Path)}
	f.Control = controlOf(r, f.Kind, modelsOK)
	switch f.Control {
	case "select", "choice":
		opts := r.Options
		if opts == nil {
			opts = same(omlx.Enum(r.Path)...)
		}
		other := f.Value
		if r.Path == "idle_timeout.idle_timeout_seconds" && f.Value != "" {
			other = f.Value + " seconds"
		}
		f.Options = withCurrent(opts, f.Value, other)
	case "model":
		opts := append([]ConfigOption{{Value: "", Label: "Not set"}}, same(models...)...)
		f.Options = withCurrent(opts, f.Value, f.Value+" (not on this server)")
	}
	if f.Kind != "secret" {
		f.Initial = jsonAttr(f.Value)
		if f.Kind == "bool" {
			f.Initial = jsonAttr(v)
		}
	}
	f.Find = strings.ToLower(strings.Join([]string{f.Label, f.Hint, f.Path, section}, " "))
	return f
}

// controlOf picks how a row shows: a redacted value is always a password box,
// a true/false value always a switch and only it, a model row without a model
// list a text box; otherwise the table's control, else one from the value.
func controlOf(r settingSpec, kind string, modelsOK bool) string {
	switch kind {
	case "secret":
		return "secret"
	case "bool":
		return "switch" // any other control would read it as false
	}
	c := r.Control
	switch {
	case c == "model" && !modelsOK:
		return "text"
	case c == "switch" && kind != "bool":
		c = ""
	}
	if c != "" {
		return c
	}
	switch kind {
	case "bool":
		return "switch"
	case "number":
		return "number"
	case "enum":
		return "select"
	}
	return "text"
}

// withCurrent returns a copy of opts with the current value marked. A value
// none of them has is added as one more option, labelled other ("Not set"
// when the value is empty), so a save of another setting never changes it.
func withCurrent(opts []ConfigOption, cur, other string) []ConfigOption {
	out := slices.Clone(opts)
	for i := range out {
		if out[i].Value == cur {
			out[i].On = true
			return out
		}
	}
	if cur == "" {
		other = "Not set"
	}
	return append(out, ConfigOption{Value: cur, Label: other, On: true})
}

// liveConfig reads engine a's settings, flattened and redacted.
func liveConfig(r *http.Request, a *engine.OpenAICompatAdapter) (omlx.Flat, error) {
	raw, err := omlx.GlobalSettings(r.Context(), a)
	if err != nil {
		return nil, err
	}
	return omlx.Normalize(raw), nil
}

func (ws *Server) configView(r *http.Request, id int, a *engine.OpenAICompatAdapter) ConfigView {
	v := ConfigView{EngineID: id}
	// The three reads of oMLX run at once, so the tab waits for the slowest.
	// One settings read serves both the settings and the sub-key list; the
	// model rows offer the engine's own models.
	var (
		wg         sync.WaitGroup
		raw        map[string]any
		ms         omlx.ModelsStatus
		u          omlx.CacheUsage
		err        error
		merr, uerr error
	)
	wg.Go(func() { raw, err = omlx.GlobalSettings(r.Context(), a) })
	wg.Go(func() { ms, merr = omlx.Models(r.Context(), a) })
	wg.Go(func() { u, uerr = omlx.SSDCacheUsage(r.Context(), a) })
	wg.Wait()
	if err != nil {
		v.Err = omlxErrMessage(err)
		v.SubKeyErr = v.Err
	} else {
		var ids []string
		for _, m := range ms.Models {
			ids = append(ids, m.ID)
		}
		v.Sections = buildConfigSections(omlx.Normalize(raw), ids, merr == nil)
		v.SSD = ssdRow(u, uerr == nil)
		v.SubKeys = subKeyRowsOf(omlx.SubKeysOf(raw))
	}
	v.Snapshots, err = ws.store.ListConfigSnapshots(id)
	if err != nil {
		slog.Error("listConfigSnapshots", "err", err, "engine", id)
	}
	return v
}

func (ws *Server) handleConfigTab(w http.ResponseWriter, r *http.Request) {
	data, ok := ws.enginesPageData(w, r, "config")
	if !ok {
		return
	}
	// Shell only: the body loads from handleConfigFragment.
	ws.renderPage(w, "engines", data)
}

func (ws *Server) handleConfigFragment(w http.ResponseWriter, r *http.Request) {
	id, a, ok := ws.omlxTarget(w, r)
	if !ok {
		return
	}
	v := ws.configView(r, id, a)
	ws.renderFragment(w, "config-body", &v)
}

// configChanges turns the editor's changes into the POST body, against the
// live settings flat. It refuses anything that is not editable or does not
// parse, and leaves out values that would not change.
func configChanges(flat omlx.Flat, changes map[string]any) (body map[string]any, paths []string, err error) {
	body = map[string]any{}
	for path, in := range changes {
		name := settingLabel(path)
		if !editablePath(flat, path) {
			return nil, nil, fmt.Errorf("%s cannot be changed here", name)
		}
		cur := flat[path]
		typed := fmt.Sprint(in)
		if in == nil {
			typed = ""
		}
		if omlx.Clearable(path) && strings.TrimSpace(typed) == "" {
			if cur != nil {
				field, _ := omlx.PostField(path)
				body[field] = nil // oMLX unsets these when sent null
				paths = append(paths, path)
			}
			continue
		}
		var val any
		if cur == omlx.Redacted {
			if typed == "" {
				continue // an empty secret box leaves the secret as it is
			}
			val = typed
		} else {
			if val, err = omlx.ParseSetting(path, cur, typed); err != nil {
				// The card shows names, not code paths.
				if strings.TrimSpace(typed) == "" {
					return nil, nil, fmt.Errorf("%s cannot be left empty", name)
				}
				return nil, nil, errors.New(strings.Replace(err.Error(), path, name, 1))
			}
			if reflect.DeepEqual(val, cur) {
				continue
			}
		}
		field, _ := omlx.PostField(path)
		body[field] = val
		paths = append(paths, path)
	}
	slices.Sort(paths)
	return body, paths, nil
}

// snapshot stores flat as a snapshot of engine a.
func (ws *Server) snapshot(a *engine.OpenAICompatAdapter, flat omlx.Flat, kind, label string) (int64, error) {
	b, err := json.Marshal(flat)
	if err != nil {
		return 0, err
	}
	version := ""
	if o, ok := ws.omlx.Peek(ws.engineIDOf(a)); ok {
		version = o.Version
	}
	return ws.store.SaveConfigSnapshot(store.ConfigSnapshot{EngineID: ws.engineIDOf(a), EngineName: a.Name(), Label: label, Kind: kind,
		Version: version, TakenAt: time.Now(), Settings: string(b)})
}

func (ws *Server) engineIDOf(a *engine.OpenAICompatAdapter) int { return a.Config().ID }

func (ws *Server) handleSaveConfig(w http.ResponseWriter, r *http.Request) {
	id, a, ok := ws.omlxTarget(w, r)
	if !ok {
		return
	}
	var changes map[string]any
	if json.Unmarshal([]byte(r.FormValue("changes")), &changes) != nil {
		httpx.JSON(w, http.StatusBadRequest, actionResult{Message: "Bad request"})
		return
	}
	flat, err := liveConfig(r, a)
	if err != nil {
		httpx.JSON(w, http.StatusBadGateway, actionResult{Message: omlxErrMessage(err)})
		return
	}
	body, paths, err := configChanges(flat, changes)
	if err != nil {
		httpx.JSON(w, http.StatusBadRequest, actionResult{Message: err.Error()})
		return
	}
	if len(body) == 0 {
		httpx.JSON(w, http.StatusOK, actionResult{OK: true, Message: "Nothing changed"})
		return
	}
	if _, err := ws.snapshot(a, flat, "auto", "before save"); err != nil {
		slog.Error("saveConfigSnapshot", "err", err, "engine", id)
		httpx.JSON(w, http.StatusInternalServerError, actionResult{Message: "Could not take the snapshot before saving; nothing was changed"})
		return
	}
	msg, err := omlx.UpdateGlobalSettings(r.Context(), a, body)
	slog.Info("omlx admin action", "engine", id, "action", "config-save", "target", strings.Join(paths, ","), "ok", err == nil)
	if err != nil {
		httpx.JSON(w, http.StatusBadGateway, actionResult{Message: omlxErrMessage(err)})
		return
	}
	ws.omlx.Invalidate(id)
	out := "Saved " + plural(int64(len(paths)), "settings")
	var restart []string
	for _, p := range paths {
		if omlx.NeedsRestart(p) {
			restart = append(restart, settingLabel(p))
		}
	}
	switch len(restart) {
	case 0:
	case 1:
		out += " · " + restart[0] + " takes effect after a restart"
	default:
		out += " · " + strings.Join(restart, ", ") + " take effect after a restart"
	}
	if msg != "" {
		out += " · oMLX: " + msg
	}
	httpx.JSON(w, http.StatusOK, actionResult{OK: true, Message: out})
}

func (ws *Server) handleTakeSnapshot(w http.ResponseWriter, r *http.Request) {
	id, a, ok := ws.omlxTarget(w, r)
	if !ok {
		return
	}
	label := strings.TrimSpace(r.FormValue("label"))
	if label == "" {
		label = "snapshot"
	}
	if r := []rune(label); len(r) > 80 {
		label = string(r[:80]) // characters, not bytes: never cut one in half
	}
	flat, err := liveConfig(r, a)
	if err != nil {
		httpx.JSON(w, http.StatusBadGateway, actionResult{Message: omlxErrMessage(err)})
		return
	}
	_, err = ws.snapshot(a, flat, "manual", label)
	slog.Info("omlx admin action", "engine", id, "action", "config-snapshot", "target", label, "ok", err == nil)
	if err != nil {
		httpx.JSON(w, http.StatusInternalServerError, actionResult{Message: "Could not store the snapshot"})
		return
	}
	httpx.JSON(w, http.StatusOK, actionResult{OK: true, Message: "Snapshot “" + label + "” taken"})
}

// snapshotTarget resolves {sid} to a snapshot of engine a, answering 404
// itself when there is none.
func (ws *Server) snapshotTarget(w http.ResponseWriter, r *http.Request, a *engine.OpenAICompatAdapter) (store.ConfigSnapshot, omlx.Flat, bool) {
	sid, _ := strconv.ParseInt(mux.Vars(r)["sid"], 10, 64)
	cs, err := ws.store.GetConfigSnapshot(sid)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && cs.EngineID != a.Config().ID) {
		httpx.JSON(w, http.StatusNotFound, actionResult{Message: "No such snapshot for this engine"})
		return cs, nil, false
	}
	if err != nil {
		httpx.JSON(w, http.StatusInternalServerError, actionResult{Message: "Could not read the snapshot"})
		return cs, nil, false
	}
	var flat omlx.Flat
	if err := json.Unmarshal([]byte(cs.Settings), &flat); err != nil {
		httpx.JSON(w, http.StatusInternalServerError, actionResult{Message: "The snapshot is unreadable"})
		return cs, nil, false
	}
	return cs, flat, true
}

// RestoreView is what restoring a snapshot would do.
type RestoreView struct {
	EngineID int
	Snapshot store.ConfigSnapshot
	Apply    []RestoreRow
	Skipped  []omlx.Skip
	Err      string
}

// RestoreRow is one setting a restore would put back.
type RestoreRow struct{ Path, Now, Then string }

func (ws *Server) handleSnapshotDiff(w http.ResponseWriter, r *http.Request) {
	id, a, ok := ws.omlxTarget(w, r)
	if !ok {
		return
	}
	cs, snap, ok := ws.snapshotTarget(w, r, a)
	if !ok {
		return
	}
	v := RestoreView{EngineID: id, Snapshot: cs}
	live, err := liveConfig(r, a)
	if err != nil {
		v.Err = omlxErrMessage(err)
	} else {
		_, apply, skipped := omlx.RestorePlan(snap, live)
		for _, c := range apply {
			v.Apply = append(v.Apply, RestoreRow{Path: c.Path, Now: fieldValue(c.Old), Then: fieldValue(c.New)})
		}
		v.Skipped = skipped
	}
	ws.renderFragment(w, "config-restore", &v)
}

func (ws *Server) handleSnapshotRestore(w http.ResponseWriter, r *http.Request) {
	id, a, ok := ws.omlxTarget(w, r)
	if !ok {
		return
	}
	cs, snap, ok := ws.snapshotTarget(w, r, a)
	if !ok {
		return
	}
	live, err := liveConfig(r, a)
	if err != nil {
		httpx.JSON(w, http.StatusBadGateway, actionResult{Message: omlxErrMessage(err)})
		return
	}
	body, apply, _ := omlx.RestorePlan(snap, live)
	if len(body) == 0 {
		httpx.JSON(w, http.StatusOK, actionResult{OK: true, Message: "The settings already match this snapshot"})
		return
	}
	if _, err := ws.snapshot(a, live, "auto", "before restore"); err != nil {
		slog.Error("saveConfigSnapshot", "err", err, "engine", id)
		httpx.JSON(w, http.StatusInternalServerError, actionResult{Message: "Could not take the snapshot before restoring; nothing was changed"})
		return
	}
	_, err = omlx.UpdateGlobalSettings(r.Context(), a, body)
	slog.Info("omlx admin action", "engine", id, "action", "config-restore", "target", cs.ID, "ok", err == nil, "settings", len(apply))
	if err != nil {
		httpx.JSON(w, http.StatusBadGateway, actionResult{Message: omlxErrMessage(err)})
		return
	}
	ws.omlx.Invalidate(id)
	httpx.JSON(w, http.StatusOK, actionResult{OK: true, Message: fmt.Sprintf("Restored %d setting(s) from “%s”", len(apply), cs.Label)})
}

func (ws *Server) handleSnapshotDelete(w http.ResponseWriter, r *http.Request) {
	id, a, ok := ws.omlxTarget(w, r)
	if !ok {
		return
	}
	cs, _, ok := ws.snapshotTarget(w, r, a)
	if !ok {
		return
	}
	err := ws.store.DeleteConfigSnapshot(cs.ID)
	slog.Info("omlx admin action", "engine", id, "action", "config-snapshot-delete", "target", cs.ID, "ok", err == nil)
	if err != nil {
		httpx.JSON(w, http.StatusInternalServerError, actionResult{Message: "Could not delete the snapshot"})
		return
	}
	httpx.JSON(w, http.StatusOK, actionResult{OK: true, Message: "Snapshot deleted"})
}

// handleConfigAction runs reload or clear-stats.
func (ws *Server) handleConfigAction(w http.ResponseWriter, r *http.Request) {
	id, a, ok := ws.omlxTarget(w, r)
	if !ok {
		return
	}
	act := mux.Vars(r)["act"]
	var err error
	var done string
	switch act {
	case "reload":
		err, done = omlx.ReloadModels(r.Context(), a), "Model list reloaded"
	case "clear-stats":
		err, done = omlx.ClearStats(r.Context(), a), "Live stats cleared"
	case "clear-ssd-cache":
		var n int
		n, err = omlx.ClearSSDCache(r.Context(), a)
		done = "Deleted " + plural(int64(n), "SSD cache files")
	default:
		httpx.JSON(w, http.StatusBadRequest, actionResult{Message: "Unknown action"})
		return
	}
	slog.Info("omlx admin action", "engine", id, "action", act, "ok", err == nil)
	if err != nil {
		httpx.JSON(w, http.StatusBadGateway, actionResult{Message: omlxErrMessage(err)})
		return
	}
	ws.omlx.Invalidate(id)
	res := actionResult{OK: true, Message: done}
	if act == "clear-ssd-cache" {
		// The page puts the new figure in the row without reloading the
		// card, so unsaved edits stay.
		u, uerr := omlx.SSDCacheUsage(r.Context(), a)
		res.Usage = ssdRow(u, uerr == nil).Text
	}
	httpx.JSON(w, http.StatusOK, res)
}
