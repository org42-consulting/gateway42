package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"gateway42/internal/httpx"
	"gateway42/internal/omlx"
	"log/slog"
	"math"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// Per-model settings on the Models tab: the everyday settings as typed
// fields, every other key oMLX returns behind "Advanced".

// SettingField is one setting in the panel. Kind is "number", "integer",
// "bool", "text" or "json" (read-only).
type SettingField struct {
	Key, Label, Kind string
	Value            any
	Min, Max, Step   string
}

// SettingsView is the settings panel for one model.
type SettingsView struct {
	EngineID int
	Model    string
	Everyday []SettingField
	Advanced []SettingField
	Err      string
}

// everydayKeys are the settings shown up front, in this order, with the
// limits the browser and the server both enforce.
var everydayKeys = []SettingField{
	{Key: "temperature", Label: "Temperature", Kind: "number", Min: "0", Max: "2", Step: "0.05"},
	{Key: "top_p", Label: "Top P", Kind: "number", Min: "0", Max: "1", Step: "0.01"},
	{Key: "top_k", Label: "Top K", Kind: "integer", Min: "0", Step: "1"},
	{Key: "repetition_penalty", Label: "Repetition penalty", Kind: "number", Min: "0.5", Max: "2", Step: "0.01"},
	{Key: "max_tokens", Label: "Max output tokens", Kind: "integer", Min: "1", Step: "1"},
	{Key: "max_context_window", Label: "Context window", Kind: "integer", Min: "1", Step: "1"},
	{Key: "is_default", Label: "Default model", Kind: "bool"},
}

// ownedKeys are written by the row actions (pin, favourite, hide), never by
// the settings panel.
var ownedKeys = map[string]bool{"is_pinned": true, "is_favorite": true, "is_hidden": true}

func everydayField(key string) (SettingField, bool) {
	for _, f := range everydayKeys {
		if f.Key == key {
			return f, true
		}
	}
	return SettingField{}, false
}

// kindOf is the input an advanced setting gets, from its current value.
func kindOf(v any) string {
	switch v.(type) {
	case bool:
		return "bool"
	case float64:
		return "number"
	case string, nil:
		return "text"
	}
	return "json"
}

func buildSettingsView(id int, model string, s map[string]any) SettingsView {
	v := SettingsView{EngineID: id, Model: model}
	for _, f := range everydayKeys {
		f.Value = s[f.Key]
		v.Everyday = append(v.Everyday, f)
	}
	for k, val := range s {
		if _, every := everydayField(k); every || ownedKeys[k] {
			continue
		}
		v.Advanced = append(v.Advanced, SettingField{Key: k, Label: k, Kind: kindOf(val), Value: val})
	}
	slices.SortFunc(v.Advanced, func(a, b SettingField) int { return strings.Compare(a.Key, b.Key) })
	return v
}

func toNumber(v any) (float64, error) {
	switch x := v.(type) {
	case float64:
		return x, nil
	case string:
		n, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
			return 0, fmt.Errorf("not a number")
		}
		return n, nil
	}
	return 0, fmt.Errorf("not a number")
}

func toBool(v any) (bool, error) {
	switch x := v.(type) {
	case bool:
		return x, nil
	case string:
		return strconv.ParseBool(x)
	}
	return false, fmt.Errorf("not true or false")
}

func checkRange(f SettingField, n float64) error {
	if f.Kind == "integer" && n != math.Trunc(n) {
		return fmt.Errorf("%s must be a whole number", f.Label)
	}
	if f.Min != "" {
		if lo, _ := strconv.ParseFloat(f.Min, 64); n < lo {
			return fmt.Errorf("%s must be at least %s", f.Label, f.Min)
		}
	}
	if f.Max != "" {
		if hi, _ := strconv.ParseFloat(f.Max, 64); n > hi {
			return fmt.Errorf("%s must be at most %s", f.Label, f.Max)
		}
	}
	return nil
}

// validateChanges checks changes against the model's current settings cur
// and returns them as oMLX should receive them: everyday values range-checked
// (empty → null, meaning oMLX's default), advanced values converted to the
// JSON type of their current value. Unknown, owned and read-only keys are
// refused.
func validateChanges(cur, changes map[string]any) (map[string]any, error) {
	out := make(map[string]any, len(changes))
	for k, v := range changes {
		if ownedKeys[k] {
			return nil, fmt.Errorf("%s is set from the model's menu", k)
		}
		if f, ok := everydayField(k); ok {
			if v == nil || v == "" {
				out[k] = nil
				continue
			}
			if f.Kind == "bool" {
				b, err := toBool(v)
				if err != nil {
					return nil, fmt.Errorf("%s: %v", f.Label, err)
				}
				out[k] = b
				continue
			}
			n, err := toNumber(v)
			if err != nil {
				return nil, fmt.Errorf("%s must be a number", f.Label)
			}
			if err := checkRange(f, n); err != nil {
				return nil, err
			}
			out[k] = n
			continue
		}
		c, known := cur[k]
		if !known {
			return nil, fmt.Errorf("unknown setting %s", k)
		}
		switch kindOf(c) {
		case "bool":
			b, err := toBool(v)
			if err != nil {
				return nil, fmt.Errorf("%s: %v", k, err)
			}
			out[k] = b
		case "number":
			if v == "" || v == nil {
				out[k] = nil
				continue
			}
			n, err := toNumber(v)
			if err != nil {
				return nil, fmt.Errorf("%s must be a number", k)
			}
			out[k] = n
		case "text":
			switch {
			case v == "" || v == nil:
				out[k] = nil
			case c == nil:
				out[k] = literal(fmt.Sprint(v))
			default:
				out[k] = fmt.Sprint(v)
			}
		default:
			return nil, fmt.Errorf("%s cannot be edited here", k)
		}
	}
	for k, next := range out {
		f, every := everydayField(k)
		if unchanged(cur[k], next, every && f.Kind == "bool") {
			delete(out, k)
		}
	}
	return out, nil
}

// literal reads what was typed for a setting that has no value yet: true,
// false or a number become that JSON value, anything else stays a string.
func literal(s string) any {
	t := strings.TrimSpace(s)
	if b, err := strconv.ParseBool(t); err == nil && (t == "true" || t == "false") {
		return b
	}
	if n, err := strconv.ParseFloat(t, 64); err == nil && !math.IsNaN(n) && !math.IsInf(n, 0) {
		return n
	}
	return s
}

// unchanged reports whether saving next would leave the setting as cur:
// an empty string is the same as unset, and for an everyday checkbox unset
// is the same as false (what the unticked box shows).
func unchanged(cur, next any, checkbox bool) bool {
	if cur == "" {
		cur = nil
	}
	if checkbox && cur == nil {
		cur = false
	}
	return reflect.DeepEqual(cur, next)
}

func (ws *Server) handleModelSettings(w http.ResponseWriter, r *http.Request) {
	id, a, ok := ws.omlxTarget(w, r)
	if !ok {
		return
	}
	model := r.URL.Query().Get("model")
	if model == "" {
		httpx.JSON(w, http.StatusBadRequest, actionResult{Message: "No model given"})
		return
	}
	v := SettingsView{EngineID: id, Model: model}
	if s, err := omlx.ModelSettings(r.Context(), a, model); err != nil {
		v.Err = omlxErrMessage(err)
	} else {
		v = buildSettingsView(id, model, s)
	}
	ws.renderFragment(w, "model-settings", &v)
}

func (ws *Server) handleSaveModelSettings(w http.ResponseWriter, r *http.Request) {
	id, a, ok := ws.omlxTarget(w, r)
	if !ok {
		return
	}
	model := r.FormValue("model")
	var changes map[string]any
	if model == "" || json.Unmarshal([]byte(r.FormValue("changes")), &changes) != nil {
		httpx.JSON(w, http.StatusBadRequest, actionResult{Message: "Bad request"})
		return
	}
	if len(changes) == 0 {
		httpx.JSON(w, http.StatusOK, actionResult{OK: true, Message: "Nothing changed"})
		return
	}
	cur, err := omlx.ModelSettings(r.Context(), a, model)
	if err != nil {
		httpx.JSON(w, http.StatusBadGateway, actionResult{Message: omlxErrMessage(err)})
		return
	}
	clean, err := validateChanges(cur, changes)
	if err != nil {
		httpx.JSON(w, http.StatusBadRequest, actionResult{Message: err.Error()})
		return
	}
	if len(clean) == 0 {
		httpx.JSON(w, http.StatusOK, actionResult{OK: true, Message: "Nothing changed"})
		return
	}
	err = omlx.SaveModelSettings(r.Context(), a, model, clean)
	slog.Info("omlx admin action", "engine", id, "action", "settings", "model", model, "ok", err == nil, "keys", len(clean))
	if err != nil {
		httpx.JSON(w, http.StatusBadGateway, actionResult{Message: omlxErrMessage(err)})
		return
	}
	ws.omlx.Invalidate(id)
	httpx.JSON(w, http.StatusOK, actionResult{OK: true, Message: fmt.Sprintf("Saved %d setting(s) for %s", len(clean), model)})
}

func (ws *Server) handleResetModelSettings(w http.ResponseWriter, r *http.Request) {
	id, a, ok := ws.omlxTarget(w, r)
	if !ok {
		return
	}
	model := r.FormValue("model")
	if model == "" {
		httpx.JSON(w, http.StatusBadRequest, actionResult{Message: "No model given"})
		return
	}
	err := omlx.ResetModelSettings(r.Context(), a, model)
	slog.Info("omlx admin action", "engine", id, "action", "settings-reset", "model", model, "ok", err == nil)
	if err != nil {
		httpx.JSON(w, http.StatusBadGateway, actionResult{Message: omlxErrMessage(err)})
		return
	}
	ws.omlx.Invalidate(id)
	httpx.JSON(w, http.StatusOK, actionResult{OK: true, Message: model + ": settings reset to defaults"})
}

// jsonAttr renders v as JSON, for a data- attribute the panel's script
// compares against ("null" for an unset setting). & < > stay as they are, as
// JSON.stringify leaves them; html/template escapes the attribute itself.
func jsonAttr(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "null"
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// fmtVal renders a setting's value for an input: "" when unset, numbers
// without exponent or trailing zeros.
func fmtVal(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}
