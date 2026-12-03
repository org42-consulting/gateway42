package omlx

import (
	"context"
	"errors"
	"gateway42/internal/engine"
	"net/http"
	"net/url"
	"time"
)

// Model management on an oMLX engine: the Engines page's Models tab.

// ErrUnknownAction is returned by ModelAction for an action it does not know;
// nothing is sent to oMLX.
var ErrUnknownAction = errors.New("unknown model action")

// shortTimeout bounds a management call whose ctx has no deadline. Load is
// the exception: its caller sets a long deadline (a load can take minutes).
const shortTimeout = 15 * time.Second

func bounded(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, shortTimeout)
}

func modelPath(id string) string { return url.PathEscape(id) }

// Models lists every model the engine knows, loaded or not.
func Models(ctx context.Context, a *engine.OpenAICompatAdapter) (ModelsStatus, error) {
	ctx, cancel := bounded(ctx)
	defer cancel()
	var ms ModelsStatus
	err := engine.OMLXJSON(ctx, a, http.MethodGet, "/v1/models/status", nil, &ms)
	return ms, err
}

// flagActions are the actions that set one settings flag.
var flagActions = map[string]struct {
	key string
	val bool
}{
	"pin": {"is_pinned", true}, "unpin": {"is_pinned", false},
	"favorite": {"is_favorite", true}, "unfavorite": {"is_favorite", false},
	"hide": {"is_hidden", true}, "unhide": {"is_hidden", false},
}

// ModelAction runs action on model id: load, unload, delete (weights off
// disk), or one of pin/unpin, favorite/unfavorite, hide/unhide. Load is not
// bounded here; the caller's ctx decides how long it may take.
func ModelAction(ctx context.Context, a *engine.OpenAICompatAdapter, action, id string) error {
	switch action {
	case "load":
		return engine.OMLXJSON(ctx, a, http.MethodPost, "/v1/models/"+modelPath(id)+"/load", nil, nil)
	case "unload", "delete":
		ctx, cancel := bounded(ctx)
		defer cancel()
		if action == "unload" {
			return engine.OMLXJSON(ctx, a, http.MethodPost, "/v1/models/"+modelPath(id)+"/unload", nil, nil)
		}
		return engine.OMLXJSON(ctx, a, http.MethodDelete, "/admin/api/hf/models/"+modelPath(id), nil, nil)
	}
	f, ok := flagActions[action]
	if !ok {
		return ErrUnknownAction
	}
	return SaveModelSettings(ctx, a, id, map[string]any{f.key: f.val})
}

// ModelSettings reads a model's settings. oMLX has no GET for them: a PUT of
// an empty patch changes nothing and answers with the merged settings.
func ModelSettings(ctx context.Context, a *engine.OpenAICompatAdapter, id string) (map[string]any, error) {
	ctx, cancel := bounded(ctx)
	defer cancel()
	var out struct {
		Settings map[string]any `json:"settings"`
	}
	err := engine.OMLXJSON(ctx, a, http.MethodPut, "/admin/api/models/"+modelPath(id)+"/settings", map[string]any{}, &out)
	return out.Settings, err
}

// SaveModelSettings writes changes (only the keys given; a nil value resets
// that key to oMLX's default).
func SaveModelSettings(ctx context.Context, a *engine.OpenAICompatAdapter, id string, changes map[string]any) error {
	ctx, cancel := bounded(ctx)
	defer cancel()
	return engine.OMLXJSON(ctx, a, http.MethodPut, "/admin/api/models/"+modelPath(id)+"/settings", changes, nil)
}

// ResetModelSettings restores a model's default settings.
func ResetModelSettings(ctx context.Context, a *engine.OpenAICompatAdapter, id string) error {
	ctx, cancel := bounded(ctx)
	defer cancel()
	return engine.OMLXJSON(ctx, a, http.MethodPost, "/admin/api/models/"+modelPath(id)+"/settings/reset", nil, nil)
}
