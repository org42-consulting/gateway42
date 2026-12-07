package omlx

import (
	"context"
	"fmt"
	"gateway42/internal/engine"
	"net/http"
)

// The oMLX server-config calls behind the Engines page's Settings tab.

// GlobalSettings returns the server's whole settings object. It holds secrets
// (the API key, sub-keys): pass it through Normalize before showing or
// storing it.
func GlobalSettings(ctx context.Context, a *engine.OpenAICompatAdapter) (map[string]any, error) {
	ctx, cancel := bounded(ctx)
	defer cancel()
	var out map[string]any
	err := engine.OMLXJSON(ctx, a, http.MethodGet, "/admin/api/global-settings", nil, &out)
	return out, err
}

// UpdateGlobalSettings posts only the given fields (POST field names, see
// PostField) and returns oMLX's message, which names changes that need a
// restart. A reply with success false is an error carrying that message.
func UpdateGlobalSettings(ctx context.Context, a *engine.OpenAICompatAdapter, fields map[string]any) (string, error) {
	ctx, cancel := bounded(ctx)
	defer cancel()
	var resp struct {
		Success *bool  `json:"success"`
		Message string `json:"message"`
	}
	if err := engine.OMLXJSON(ctx, a, http.MethodPost, "/admin/api/global-settings", fields, &resp); err != nil {
		return "", err
	}
	if resp.Success != nil && !*resp.Success {
		return "", fmt.Errorf("oMLX refused the change: %s", resp.Message)
	}
	return resp.Message, nil
}

// SubKey is an extra API key oMLX accepts besides its main one.
type SubKey struct {
	Key       string `json:"key"`
	Name      string `json:"name"`
	CreatedAt string `json:"created_at"`
}

// SubKeys lists the sub-keys. They live in global-settings auth.sub_keys:
// GET on /admin/api/sub-keys is not allowed.
func SubKeys(ctx context.Context, a *engine.OpenAICompatAdapter) ([]SubKey, error) {
	ctx, cancel := bounded(ctx)
	defer cancel()
	var gs struct {
		Auth struct {
			SubKeys []SubKey `json:"sub_keys"`
		} `json:"auth"`
	}
	err := engine.OMLXJSON(ctx, a, http.MethodGet, "/admin/api/global-settings", nil, &gs)
	return gs.Auth.SubKeys, err
}

// SubKeysOf reads the sub-keys out of a global-settings answer already in
// hand (auth.sub_keys), so a page that needs both reads oMLX once.
func SubKeysOf(raw map[string]any) []SubKey {
	auth, _ := raw["auth"].(map[string]any)
	list, _ := auth["sub_keys"].([]any)
	out := make([]SubKey, 0, len(list))
	for _, it := range list {
		m, _ := it.(map[string]any)
		k := SubKey{}
		k.Key, _ = m["key"].(string)
		k.Name, _ = m["name"].(string)
		k.CreatedAt, _ = m["created_at"].(string)
		if k.Key != "" {
			out = append(out, k)
		}
	}
	return out
}

// CreateSubKey registers key under name; oMLX does not mint keys itself.
func CreateSubKey(ctx context.Context, a *engine.OpenAICompatAdapter, key, name string) error {
	ctx, cancel := bounded(ctx)
	defer cancel()
	return engine.OMLXJSON(ctx, a, http.MethodPost, "/admin/api/sub-keys", map[string]string{"key": key, "name": name}, nil)
}

// DeleteSubKey removes the sub-key key.
func DeleteSubKey(ctx context.Context, a *engine.OpenAICompatAdapter, key string) error {
	ctx, cancel := bounded(ctx)
	defer cancel()
	return engine.OMLXJSON(ctx, a, http.MethodDelete, "/admin/api/sub-keys", map[string]string{"key": key}, nil)
}

// ReloadModels makes oMLX rescan its model directories.
func ReloadModels(ctx context.Context, a *engine.OpenAICompatAdapter) error {
	ctx, cancel := bounded(ctx)
	defer cancel()
	return engine.OMLXJSON(ctx, a, http.MethodPost, "/admin/api/reload", nil, nil)
}

// ClearStats zeroes oMLX's live request and token counters.
func ClearStats(ctx context.Context, a *engine.OpenAICompatAdapter) error {
	ctx, cancel := bounded(ctx)
	defer cancel()
	return engine.OMLXJSON(ctx, a, http.MethodPost, "/admin/api/stats/clear", nil, nil)
}
