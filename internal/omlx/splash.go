package omlx

import (
	"context"
	"gateway42/internal/engine"
	"net/http"
)

// splashPath is where oMLX reports the Splash processes it runs.
const splashPath = "/admin/api/global-settings"

// Splash is the external engine oMLX runs by itself for some models.
type Splash struct {
	Version string        `json:"version"`
	Label   string        `json:"label"` // "Splash", or the build's own name ("Splash M1")
	Models  []SplashModel `json:"models"`
}

// SplashModel is a model Splash serves now.
type SplashModel struct {
	ID          string `json:"id"`
	MemoryBytes int64  `json:"memory_bytes"`        // 0 = not reported
	Budget      int64  `json:"memory_budget_bytes"` // 0 = not reported
}

// GetSplash reads what oMLX says of Splash, nil when that oMLX has none. It
// decodes only these fields: the rest of that answer holds keys.
func GetSplash(ctx context.Context, a *engine.OpenAICompatAdapter) (*Splash, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	var gs struct {
		External struct {
			Splash *Splash `json:"splash"`
		} `json:"external_engines"`
	}
	if err := engine.OMLXJSON(ctx, a, http.MethodGet, splashPath, nil, &gs); err != nil {
		return nil, err
	}
	return gs.External.Splash, nil
}
