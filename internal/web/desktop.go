package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"gateway42/internal/auth"
	"gateway42/internal/engine"
	"gateway42/internal/store"
	"time"
)

// desktopRoute names a local model under a Claude-shaped route ID: Claude
// Desktop drops every inferenceModels entry whose name references no
// Anthropic model, so a local model gets a route that carries its Claude
// tier — gw42-sonnet-qwen4 — and the local model ID rides along as the
// entry's labelOverride, so the picker still shows the local name. The
// route must also stay distinct per local model.
func desktopRoute(name, tier string) string {
	return "gw42-" + tier + "-" + name
}

// desktopModel is one entry of inferenceModels in a Claude Desktop 3P config.
type desktopModel struct {
	// Name is the route the gateway expects: Claude-shaped (the app
	// rejects anything else) and stable across the app's own name checks.
	Name string `json:"name"`
	// BehavesAs names the Claude model behind the route so the picker gets
	// that model's effort controls and context window.
	BehavesAs string `json:"behavesAs"`
	// LabelOverride is the local model ID the picker shows: without it the
	// app labels the route after the Claude model it names, and the picker
	// would claim to serve Claude when it serves a local model.
	LabelOverride string `json:"labelOverride,omitempty"`
}

// desktopConfig is the JSON form Claude Desktop 3P takes: the export of the
// configuration window on Linux (/etc/claude-desktop/managed-settings.json)
// and what Import configuration… loads on every platform. Struct fields so the
// file comes out in the order a person reads it.
//
// inferenceModels is listed rather than discovered: the picker fills itself
// from GET /v1/models only with Claude-recognizable IDs, and these local model
// IDs are not — the app drops an entry whose name references no Anthropic
// model outright — so every local model gets a Claude-shaped route that
// carries its tier (gw42-sonnet-qwen4), the local ID shows through as the
// entry's labelOverride, and behavesAs names the Claude model whose effort
// controls and context window the entry borrows: the family the engine
// declared, and failing that the tier of the largest context window on the
// gateway.
type desktopConfig struct {
	InferenceProvider       string         `json:"inferenceProvider"`
	InferenceGatewayBaseURL string         `json:"inferenceGatewayBaseUrl"`
	InferenceGatewayApiKey  string         `json:"inferenceGatewayApiKey"`
	InferenceModels         []desktopModel `json:"inferenceModels"`
}

// handleDesktopConfig downloads a Claude Desktop 3P configuration for one
// registered client: this gateway as the inference provider, the client's own
// API key, and inferenceModels built the same way opencodeModels is — every
// model the reachable engines serve. The key is read back from its encrypted
// copy, with the same two friendly failure paths as handleOpenCodeConfig.
func (ws *Server) handleDesktopConfig(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	uid := uidFromVars(r)
	user, err := ws.store.UserByID(uid)
	if err != nil || user == nil {
		http.Error(w, "User not found", http.StatusNotFound)
		return
	}

	apiKey, err := ws.store.StoredAPIKey(uid)
	switch {
	case errors.Is(err, store.ErrNoStoredKey):
		ws.addFlash(w, r, "error", fmt.Sprintf(
			"The API key of %q was issued before Gateway42 kept keys, so it cannot go in a config. Click New API Key first, then generate the Claude Desktop config.", user.Name))
		http.Redirect(w, r, clientsPage, http.StatusFound)
		return
	case errors.Is(err, auth.ErrKeyDecrypt):
		slog.Error("desktop config: stored key does not decrypt", "uid", uid)
		ws.addFlash(w, r, "error", fmt.Sprintf(
			"The stored API key of %q could not be decrypted (the key encryption secret changed). Click New API Key to issue one under the current secret.", user.Name))
		http.Redirect(w, r, clientsPage, http.StatusFound)
		return
	case err != nil:
		slog.Error("desktop config: read stored key", "uid", uid, "err", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	// The same walk opencodeModels does: the probe cache, with one bounded
	// warm-up when nothing is cached yet. The models come back as their raw
	// engine entries here — the desktop mapping reads tier and context window
	// from them — rather than the already-shaped output opencodeModels returns.
	names, raws := ws.engineModelRaws(r.Context())
	if len(names) == 0 {
		ws.addFlash(w, r, "error", "No engine is reachable, so there are no models to put in a Claude Desktop config. Check Settings → Engines and try again.")
		http.Redirect(w, r, clientsPage, http.StatusFound)
		return
	}

	models := make([]desktopModel, 0, len(names))
	for i, name := range names {
		behaves := desktopBehavesAs(raws[i])
		// Tier from the behavesAs ID (claude-sonnet-5 → sonnet): the route
		// carries the tier so the app's label derives from it, and the
		// local model ID rides along as the picker label.
		tier := strings.TrimSuffix(strings.TrimPrefix(behaves, "claude-"), "-5")
		models = append(models, desktopModel{
			Name:          desktopRoute(name, tier),
			BehavesAs:     behaves,
			LabelOverride: name,
		})
	}

	cfg := desktopConfig{
		InferenceProvider:       "gateway",
		InferenceGatewayBaseURL: ws.publicBaseURL(r),
		InferenceGatewayApiKey:  apiKey,
		InferenceModels:         models,
	}
	body, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		slog.Error("desktop config: marshal", "err", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	// The body holds a live API key: never cache it, anywhere.
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="claude-desktop-%s.json"`, safeFilePart(user.Name)))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(append(body, '\n'))
	slog.Info("Claude Desktop config exported", "uid", uid, "models", len(models))
}

// engineModelRaws returns every model the reachable engines serve, as names in
// engine order (the first becomes the config's default model) and the raw
// engine listings beside each, for the caller to read tier and context window
// from. First engine wins a name offered by two, matching /v1/models.
func (ws *Server) engineModelRaws(ctx context.Context) ([]string, []map[string]interface{}) {
	snap, stale := ws.engines.ProbeSnapshot()
	if len(snap) == 0 {
		// Nothing cached at all (cold start): pay one bounded wait so the
		// first export after a restart lists models rather than erroring.
		warmCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		ws.engines.WarmProbes(warmCtx)
		cancel()
		snap, stale = ws.engines.ProbeSnapshot()
	}
	if stale {
		go ws.engines.WarmProbes(context.Background())
	}

	var names []string
	var raws []map[string]interface{}
	seen := map[string]bool{}
	for _, e := range ws.engines.Configs() {
		pd, ok := snap[e.ID]
		if !ok || !pd.Status {
			continue
		}
		for _, m := range pd.Raw {
			name := engine.ModelName(m)
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			names = append(names, name)
			raws = append(raws, m)
		}
	}
	return names, raws
}

// tierField is a string field of an engine's model listing entry, "" when it
// is absent or not a string.
func tierField(m map[string]interface{}, key string) string {
	s, _ := m[key].(string)
	return s
}

// desktopBehavesAs names the Claude model a local model ID behaves as. The
// picker offers only Claude-recognizable IDs, so a gateway listing needs this
// mapping for every entry: the family the engine declared for the model (oMLX
// labels its Claude Desktop aliases with the tier they stand in for), and
// failing that the tier of the largest context window on the gateway — a big
// local model is a Sonnet-class one, a small model a Haiku-class one, and
// 200K is the window the app already assumes for an unmapped ID, so anything
// smaller still gets the mapping's effort controls.
func desktopBehavesAs(raw map[string]interface{}) string {
	if tier := strings.ToLower(strings.TrimSpace(tierField(raw, "anthropic_family_tier"))); tier != "" {
		switch tier {
		case "opus", "sonnet", "haiku":
			return "claude-" + tier + "-5"
		}
	}
	if engine.ContextWindow(raw) >= 200000 {
		return "claude-sonnet-5"
	}
	return "claude-haiku-5"
}
