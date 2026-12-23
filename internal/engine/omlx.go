package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
)

// oMLX client helpers: the calls the admin console's model management makes
// to an oMLX engine beyond the OpenAI-compatible inference API, authenticated
// with the engine's API key (oMLX accepts its main API key as a Bearer token
// on its admin routes).

// OMLXRequest sends an authenticated request to an oMLX engine. path is
// relative to the engine's root (both /v1/… and /admin/… live there).
func OMLXRequest(ctx context.Context, a *OpenAICompatAdapter, method, path string, body interface{}) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.Upstream(path), rd)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if a.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+a.cfg.APIKey)
	}
	return CompletionClient.Do(req)
}

// OMLXJSON is OMLXRequest that decodes a 2xx JSON answer into out (when not
// nil) and turns any other status into an UpstreamStatusError.
func OMLXJSON(ctx context.Context, a *OpenAICompatAdapter, method, path string, body, out interface{}) error {
	resp, err := OMLXRequest(ctx, a, method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return NewUpstreamStatusError(resp)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// OMLXEngine returns the oMLX engine an admin action targets: the one with
// wantID, or — only when no ID was given — the first oMLX engine. A wrong ID
// never falls back: with several oMLX hosts, guessing would download to, or
// delete from, the wrong machine.
func (reg *Registry) OMLXEngine(wantID int) *OpenAICompatAdapter {
	for _, e := range reg.Configs() {
		if e.Type != TypeOMLX || (wantID != 0 && e.ID != wantID) {
			continue
		}
		if a, ok := reg.Adapter(e.ID).(*OpenAICompatAdapter); ok {
			return a
		}
	}
	return nil
}

// NoOMLXEngineError is the error an oMLX admin action shows when OMLXEngine
// found nothing. When no engine has type oMLX but an OpenAI-compatible one
// does, that engine is most likely oMLX saved with the wrong type (chat works
// either way, since both types share an adapter), so it is named, with the
// fix. Otherwise fallback is returned unchanged.
func (reg *Registry) NoOMLXEngineError(fallback string) string {
	var compat *Config
	for _, e := range reg.Configs() {
		switch e.Type {
		case TypeOMLX:
			return fallback // an oMLX engine exists; the ID was wrong
		case TypeOpenAICompat:
			if compat == nil {
				compat = &e
			}
		}
	}
	if compat == nil {
		return fallback
	}
	return fmt.Sprintf("No oMLX engine configured. Engine %q is set to OpenAI-Compatible: "+
		"if it is an oMLX server, change its type to oMLX in Settings → Engines to manage its models.", compat.Name)
}

type OMLXModelStatus struct {
	ID            string `json:"id"`
	Loaded        bool   `json:"loaded"`
	IsLoading     bool   `json:"is_loading"`
	EstimatedSize int64  `json:"estimated_size"`
	Alias         string `json:"model_alias"`
	Hidden        bool   `json:"is_hidden"`
	// Helper marks a model oMLX loads only to assist another one — a
	// speculative-decoding draft, for instance. /v1/models lists helpers as
	// ordinary models, but a helper asked for by name has no standalone
	// weights to load, so it is not a model clients can use.
	Helper bool `json:"is_helper"`
}

// OMLXModelStatuses reads which of an engine's models are loaded.
func OMLXModelStatuses(ctx context.Context, a *OpenAICompatAdapter) (map[string]OMLXModelStatus, error) {
	var body struct {
		Models []OMLXModelStatus `json:"models"`
	}
	if err := OMLXJSON(ctx, a, http.MethodGet, "/v1/models/status", nil, &body); err != nil {
		return nil, err
	}
	out := make(map[string]OMLXModelStatus, len(body.Models))
	for _, m := range body.Models {
		out[m.ID] = m
	}
	return out, nil
}

// omlxOwnIDs returns the own IDs of the models an oMLX engine lists under an
// alias. /v1/models names such a model by its alias alone, but oMLX answers to
// both, and its own ID is the name oMLX's settings and the admin console use,
// so a client may well ask for it. Models oMLX leaves out of its listing are
// left out here too, as are helpers: their alias belongs to the model they
// assist, which the listing already carries. Without a status answer there
// are none.
func omlxOwnIDs(ctx context.Context, a *OpenAICompatAdapter, listed []string) []string {
	statuses, err := OMLXModelStatuses(ctx, a)
	if err != nil {
		slog.Debug("routing: own IDs of aliased models unknown", "engine", a.Name(), "err", err)
		return nil
	}
	var ids []string
	for id, s := range statuses {
		if s.Alias != "" && !s.Hidden && !s.Helper && slices.Contains(listed, s.Alias) {
			ids = append(ids, id)
		}
	}
	return ids
}

// omlxStatusOverlay enriches an oMLX probe with one /v1/models/status call:
// it marks the details loaded and manageable (so the admin console's Models
// tab gets its tags and load/unload buttons) and leaves helpers out of the
// probe's model list. Helpers — speculative drafts, assistant models — have
// no standalone weights: /v1/models lists them as ordinary, but a client
// that picks one gets a failed load back, so they must not appear in the
// catalogue, the config exports or the route index.
func omlxStatusOverlay(ctx context.Context, a *OpenAICompatAdapter, pd ProbeData) ProbeData {
	statuses, err := OMLXModelStatuses(ctx, a)
	if err != nil {
		slog.Debug("omlx: model status overlay skipped", "engine", a.Name(), "err", err)
		return pd
	}
	details := make([]ModelDetail, len(pd.Details))
	copy(details, pd.Details)
	for j := range details {
		d := &details[j]
		d.Manageable = true
		if s, ok := statuses[d.Name]; ok {
			d.Loaded, d.Loading = s.Loaded, s.IsLoading
			if d.Size == "" && s.EstimatedSize > 0 {
				d.Size = FormatBytes(s.EstimatedSize)
			}
		}
	}
	pd.Details = details
	drop := make(map[string]bool)
	for n, s := range statuses {
		if s.Helper {
			drop[n] = true
		}
	}
	return filterModelNames(pd, drop)
}

// WithOMLXStatus marks each model detail of an oMLX engine as manageable and
// loaded or not, filling in a size the listing lacked. Without status (the
// engine did not answer in time) the details are returned unmarked.
func WithOMLXStatus(ctx context.Context, a *OpenAICompatAdapter, details []ModelDetail) []ModelDetail {
	statuses, err := OMLXModelStatuses(ctx, a)
	out := make([]ModelDetail, len(details))
	for i, d := range details {
		d.Manageable = true
		if err == nil {
			s := statuses[d.Name]
			d.Loaded, d.Loading = s.Loaded, s.IsLoading
			if d.Size == "" && s.EstimatedSize > 0 {
				d.Size = FormatBytes(s.EstimatedSize)
			}
		}
		out[i] = d
	}
	return out
}

func FormatBytes(n int64) string {
	switch {
	case n >= 1_000_000_000:
		return fmt.Sprintf("%.1f GB", float64(n)/1e9)
	case n >= 1_000_000:
		return fmt.Sprintf("%d MB", n/1_000_000)
	case n > 0:
		return fmt.Sprintf("%d KB", n/1_000)
	}
	return ""
}
