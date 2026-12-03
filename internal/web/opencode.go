package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"gateway42/internal/auth"
	"gateway42/internal/engine"
	"gateway42/internal/store"
	"gateway42/internal/wire"
)

// opencodeProviderID is the provider key in the generated config, and the
// prefix of its "model" value ("gateway42/<model>").
const opencodeProviderID = "gateway42"

// opencodeConfig is an OpenCode opencode.json that points OpenCode at this
// gateway, and at nothing else. Struct fields, not a map, so the file comes
// out in the order a person reads it: schema, default model, policies,
// provider.
type opencodeConfig struct {
	Schema    string                      `json:"$schema"`
	Model     string                      `json:"model,omitempty"`
	Policies  []opencodePolicy            `json:"policies"`
	Providers map[string]opencodeProvider `json:"providers"`
}

type opencodePolicy struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
}

type opencodeProvider struct {
	Name     string                   `json:"name"`
	Package  string                   `json:"package"`
	Settings opencodeProviderSettings `json:"settings"`
	Models   map[string]opencodeModel `json:"models"`
}

type opencodeProviderSettings struct {
	BaseURL string `json:"baseURL"`
	APIKey  string `json:"apiKey"`
}

type opencodeModel struct {
	Name         string               `json:"name"`
	Capabilities opencodeCapabilities `json:"capabilities"`
	Limit        *opencodeLimit       `json:"limit,omitempty"`
}

type opencodeCapabilities struct {
	Input  []string `json:"input"`
	Output []string `json:"output"`
}

type opencodeLimit struct {
	Context int `json:"context"`
	Output  int `json:"output"`
}

// handleOpenCodeConfig downloads an opencode.json for one registered client:
// this gateway as OpenCode's only provider, every model the reachable engines
// serve, and the client's own API key, read back from its encrypted copy.
func (ws *Server) handleOpenCodeConfig(w http.ResponseWriter, r *http.Request) {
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
			"The API key of %q was issued before Gateway42 kept keys, so it cannot go in a config. Click New API Key first, then generate the OpenCode config.", user.Name))
		http.Redirect(w, r, "/admin/panel", http.StatusFound)
		return
	case errors.Is(err, auth.ErrKeyDecrypt):
		slog.Error("opencode config: stored key does not decrypt", "uid", uid)
		ws.addFlash(w, r, "error", fmt.Sprintf(
			"The stored API key of %q could not be decrypted (the key encryption secret changed). Click New API Key to issue one under the current secret.", user.Name))
		http.Redirect(w, r, "/admin/panel", http.StatusFound)
		return
	case err != nil:
		slog.Error("opencode config: read stored key", "uid", uid, "err", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	models, order := ws.opencodeModels(r.Context())
	if len(models) == 0 {
		ws.addFlash(w, r, "error", "No engine is reachable, so there are no models to put in an OpenCode config. Check Settings → Engines and try again.")
		http.Redirect(w, r, "/admin/panel", http.StatusFound)
		return
	}

	cfg := opencodeConfig{
		Schema: "https://opencode.ai/config.json",
		Model:  opencodeProviderID + "/" + order[0],
		Policies: []opencodePolicy{
			{Action: "integration.use", Resource: "opencode", Effect: "deny"},
			{Action: "provider.use", Resource: "*", Effect: "deny"},
			{Action: "provider.use", Resource: opencodeProviderID, Effect: "allow"},
		},
		Providers: map[string]opencodeProvider{
			opencodeProviderID: {
				Name:    "Gateway42.",
				Package: "@opencode/ai/providers/openai-compatible",
				Settings: opencodeProviderSettings{
					BaseURL: ws.publicBaseURL(r) + "/v1",
					APIKey:  apiKey,
				},
				Models: models,
			},
		},
	}
	body, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		slog.Error("opencode config: marshal", "err", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	// The body holds a live API key: never cache it, anywhere.
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="opencode-%s.json"`, safeFilePart(user.Name)))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(append(body, '\n'))
	slog.Info("OpenCode config exported", "uid", uid, "models", len(models))
}

// opencodeModels returns every model the reachable engines serve, keyed by
// name, plus the names in engine order (the first is the config's default).
// It reads the probe cache like /v1/models does, paying one bounded warm-up
// only when nothing is cached yet.
func (ws *Server) opencodeModels(ctx context.Context) (map[string]opencodeModel, []string) {
	snap, stale := ws.engines.ProbeSnapshot()
	if len(snap) == 0 {
		warmCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		ws.engines.WarmProbes(warmCtx)
		cancel()
		snap, stale = ws.engines.ProbeSnapshot()
	}
	if stale {
		go ws.engines.WarmProbes(context.Background())
	}

	models := map[string]opencodeModel{}
	var order []string
	for _, e := range ws.engines.Configs() {
		pd, ok := snap[e.ID]
		if !ok || !pd.Status {
			continue
		}
		for _, m := range pd.Raw {
			name := engine.ModelName(m)
			if name == "" {
				continue
			}
			if _, dup := models[name]; dup {
				continue
			}
			models[name] = opencodeModel{
				Name:         name,
				Capabilities: opencodeCapabilities{Input: modelInputs(m), Output: []string{"text"}},
				Limit:        opencodeModelLimit(m),
			}
			order = append(order, name)
		}
	}
	return models, order
}

// opencodeModelLimit is the token limits OpenCode budgets a conversation by,
// or nil to leave them out when the engine does not report a context window
// (OpenCode then uses its own defaults rather than a made-up figure).
func opencodeModelLimit(m map[string]interface{}) *opencodeLimit {
	ctxWin := engine.ContextWindow(m)
	if ctxWin <= 0 {
		return nil
	}
	out := 0
	for _, key := range []string{"max_output_tokens", "max_completion_tokens", "max_tokens"} {
		if n := wire.ToInt(m[key]); n > 0 {
			out = n
			break
		}
	}
	if out <= 0 || out > ctxWin {
		// Unreported: a quarter of the window, capped at 64 Ki tokens, so a
		// long answer still leaves most of the window for the conversation.
		out = min(ctxWin/4, 65536)
	}
	return &opencodeLimit{Context: ctxWin, Output: out}
}

// modelInputs is the input modalities to declare for a model: text, plus
// image when the engine's listing says the model takes images. Engines
// that say nothing get text only, since claiming image input for a text
// model makes OpenCode send pictures the model cannot read.
func modelInputs(m map[string]interface{}) []string {
	if v, _ := m["vision"].(bool); v {
		return []string{"text", "image"}
	}
	// oMLX marks vision-language models with model_type "vlm".
	if t, _ := m["model_type"].(string); strings.EqualFold(t, "vlm") {
		return []string{"text", "image"}
	}
	for _, key := range []string{"input_modalities", "modalities"} {
		if list, ok := m[key].([]interface{}); ok {
			for _, x := range list {
				if s, _ := x.(string); s == "image" || s == "vision" {
					return []string{"text", "image"}
				}
			}
		}
	}
	return []string{"text"}
}

// publicBaseURL is the gateway's address as the admin's browser reached it,
// which is the address clients on the same network use too. Scheme comes from
// the connection or a proxy's X-Forwarded-Proto.
func (ws *Server) publicBaseURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil || ws.cfg.TLS() || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

var unsafeFileChars = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// safeFilePart makes a client name usable in a download filename.
func safeFilePart(name string) string {
	s := strings.Trim(unsafeFileChars.ReplaceAllString(name, "-"), "-.")
	if s == "" {
		return "client"
	}
	return s
}
