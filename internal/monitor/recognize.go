package monitor

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"gateway42/internal/alert"
	"gateway42/internal/engine"
	"gateway42/internal/host"
	"gateway42/internal/omlx"
	"gateway42/internal/store"
)

// Boxes installed before mfluxible was a kind of its own have it saved as
// OpenAI-compatible. The monitor reads every engine anyway; when a local
// OpenAI-compatible one answers like mfluxible, it is switched to the
// mfluxible kind, once. The IDs switched are remembered, so an admin who
// sets the type back is not overruled. Routing does not change: every kind
// is served by the same adapter.

// recognisedKey is the setting holding the IDs of engines already switched.
const recognisedKey = "engines_recognized"

// recognize switches a local openai_compat engine that answered like mfluxible
// to the mfluxible kind, once per engine. It reports whether it did.
func recognize(reg *engine.Registry, st *store.Store, c engine.Config, o omlx.Overview, now time.Time) (bool, error) {
	if st == nil || c.Type != engine.TypeOpenAICompat || !host.IsLocalURL(c.BaseURL) || o.Server != "mfluxible" {
		return false, nil
	}
	var done []int
	raw, ok, err := st.Setting(recognisedKey)
	if err != nil {
		return false, err
	}
	if ok && raw != "" {
		if err := json.Unmarshal([]byte(raw), &done); err != nil {
			return false, fmt.Errorf("%s: %w", recognisedKey, err)
		}
	}
	if slices.Contains(done, c.ID) {
		return false, nil
	}
	saved, err := reg.Load()
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(saved, func(s engine.Config) bool { return s.ID == c.ID })
	if i < 0 || saved[i].Type != engine.TypeOpenAICompat {
		return false, nil // removed or changed since the tick began
	}
	saved[i].Type = engine.TypeMfluxible
	if err := reg.Save(saved); err != nil {
		return false, err
	}
	b, _ := json.Marshal(append(done, c.ID))
	if err := st.SetSetting(recognisedKey, string(b)); err != nil {
		return true, err
	}
	slog.Info("engine recognised", "engine", c.ID, "kind", engine.TypeMfluxible)
	text := "gateway42 recognised " + c.Name + " as the image engine (it was saved as OpenAI-compatible)"
	if err := st.AddTimelineNote("engine_recognised", alert.EngineSubject(c.ID), text, now); err != nil {
		return true, fmt.Errorf("timeline note for engine %d: %w", c.ID, err)
	}
	return true, nil
}
