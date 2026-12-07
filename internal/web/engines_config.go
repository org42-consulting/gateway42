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
	"time"

	"github.com/gorilla/mux"
)

// The Engines page's Settings tab (phase 4 of the oMLX control plane): oMLX's
// global settings, snapshots of them kept in gateway42's database, sub-keys,
// and the reload and clear-stats actions.

// ConfigField is one setting in the editor. Kind is "bool", "number",
// "list", "enum", "text" or "secret" (a redacted value: an empty box leaves
// it unchanged).
type ConfigField struct {
	Path, Label, Kind string
	Value             string // as the input shows it
	Initial           string // JSON the script compares against
	Enum              []string
	Restart           bool
	Risky             string
	Set               bool // a secret that has a value (never shown)
}

// ConfigSection is the editor's fields under one top-level key.
type ConfigSection struct {
	Name   string
	Fields []ConfigField
}

// ConfigView is the Settings tab's body for one engine.
type ConfigView struct {
	EngineID  int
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

func buildConfigSections(flat omlx.Flat) []ConfigSection {
	var paths []string
	for p := range flat {
		if editablePath(flat, p) {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	var out []ConfigSection
	for _, p := range paths {
		sec, leaf, _ := strings.Cut(p, ".")
		if len(out) == 0 || out[len(out)-1].Name != sec {
			out = append(out, ConfigSection{Name: sec})
		}
		v := flat[p]
		f := ConfigField{Path: p, Label: leaf, Kind: fieldKind(p, v), Value: fieldValue(v), Set: v == omlx.Redacted, Enum: omlx.Enum(p),
			Restart: omlx.NeedsRestart(p), Risky: omlx.Risky(p)}
		if f.Kind != "secret" {
			f.Initial = jsonAttr(f.Value)
			if f.Kind == "bool" {
				f.Initial = jsonAttr(v)
			}
		}
		out[len(out)-1].Fields = append(out[len(out)-1].Fields, f)
	}
	return out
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
	// One read serves both the settings and the sub-key list.
	raw, err := omlx.GlobalSettings(r.Context(), a)
	if err != nil {
		v.Err = omlxErrMessage(err)
		v.SubKeyErr = v.Err
	} else {
		v.Sections = buildConfigSections(omlx.Normalize(raw))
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
		if !editablePath(flat, path) {
			return nil, nil, fmt.Errorf("%s cannot be changed here", path)
		}
		cur := flat[path]
		typed := fmt.Sprint(in)
		if in == nil {
			typed = ""
		}
		var val any
		if cur == omlx.Redacted {
			if typed == "" {
				continue // an empty secret box leaves the secret as it is
			}
			val = typed
		} else {
			if val, err = omlx.ParseSetting(path, cur, typed); err != nil {
				return nil, nil, err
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
	out := fmt.Sprintf("Saved %d setting(s)", len(paths))
	var restart []string
	for _, p := range paths {
		if omlx.NeedsRestart(p) {
			restart = append(restart, p)
		}
	}
	if len(restart) > 0 {
		out += " · " + strings.Join(restart, ", ") + " takes effect after a restart"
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
	httpx.JSON(w, http.StatusOK, actionResult{OK: true, Message: done})
}
