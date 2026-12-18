package omlx

import (
	"context"
	"encoding/json"
	"gateway42/internal/engine"
	"strconv"
	"strings"
	"time"
)

// mfluxible, the image engine. It renders images, not tokens, and keeps no
// counters: what gateway42 can read is its /health, which says what it runs,
// what it supports and what memory MLX holds. Every number in it may be null
// (missing means "not reported", never 0), and older releases send quantize
// as a name ("4bit") where 0.9.x sends the bits (4).

// KindImage is the Overview.Kind of ImageSnapshot.
const KindImage = "mfluxible"

// ImageInfo is mfluxible's /health. Missing numbers stay nil.
type ImageInfo struct {
	Version     string       `json:"version"`
	ModelLoaded bool         `json:"model_loaded"`
	Available   []string     `json:"available"` // every model mfluxible supports
	Model       *ImageModel  `json:"model"`     // what it runs; nil when not reported
	VLM         *ImageVLM    `json:"vlm"`       // the vision worker; nil when not reported
	Memory      *ImageMemory `json:"memory"`
}

// ImageModel is the model mfluxible runs and what requests it takes. A
// Supports field that is nil was not reported: let the server decide.
type ImageModel struct {
	Name               string   `json:"name"`
	Label              string   `json:"label"`
	Repo               string   `json:"repo"`
	Quantize           string   `json:"quantize"` // "4" (bits) or a name such as "4bit"
	DefaultSteps       *int     `json:"default_steps"`
	SupportsGuidance   *bool    `json:"supports_guidance"`
	DefaultGuidance    *float64 `json:"default_guidance"`
	SupportsNegative   *bool    `json:"supports_negative_prompt"`
	SupportsFractional *bool    `json:"supports_fractional_start"`
	SupportsMask       *bool    `json:"supports_mask"`
	SupportsImageInput *bool    `json:"supports_image"`
	SupportsLoRA       *bool    `json:"supports_lora"`
	SupportsPreview    *bool    `json:"supports_preview"`
}

// UnmarshalJSON takes quantize as a number or as text; a number keeps its
// decimal spelling, anything else its raw text.
func (m *ImageModel) UnmarshalJSON(data []byte) error {
	type plain ImageModel
	var probe struct {
		plain
		Quantize json.RawMessage `json:"quantize"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return err
	}
	*m = ImageModel(probe.plain)
	m.Quantize = ""
	if q := probe.Quantize; len(q) > 0 && string(q) != "null" {
		var n float64
		var s string
		switch {
		case json.Unmarshal(q, &n) == nil:
			m.Quantize = strconv.FormatFloat(n, 'f', -1, 64)
		case json.Unmarshal(q, &s) == nil:
			m.Quantize = s
		default:
			m.Quantize = string(q)
		}
	}
	return nil
}

// Title names the model: its label, else its key.
func (m *ImageModel) Title() string {
	if m == nil {
		return ""
	}
	if l := strings.TrimSpace(m.Label); l != "" {
		return l
	}
	return strings.TrimSpace(m.Name)
}

// ImageVLM is the vision worker that finds objects in an image.
type ImageVLM struct {
	Enabled        bool   `json:"enabled"`
	Backend        string `json:"backend"`
	WorkerAttached bool   `json:"worker_attached"`
	ModelLoaded    bool   `json:"model_loaded"`
}

// ImageMemory is what MLX holds: in use, freed but kept for reuse, and the
// most since start. Each is nil when not reported.
type ImageMemory struct {
	Active *int64 `json:"active_bytes"`
	Cache  *int64 `json:"cache_bytes"`
	Peak   *int64 `json:"peak_bytes"`
}

// LooksLikeImageHealth reports a /health body of mfluxible's shape: a JSON
// object with a boolean model_loaded, a model object carrying quantize or
// supports_guidance, and a memory object.
func LooksLikeImageHealth(body []byte) bool {
	var h struct {
		ModelLoaded json.RawMessage            `json:"model_loaded"`
		Model       map[string]json.RawMessage `json:"model"`
		Memory      map[string]json.RawMessage `json:"memory"`
	}
	if json.Unmarshal(body, &h) != nil || h.Model == nil || h.Memory == nil {
		return false
	}
	var loaded bool
	if json.Unmarshal(h.ModelLoaded, &loaded) != nil {
		return false
	}
	_, q := h.Model["quantize"]
	_, g := h.Model["supports_guidance"]
	return q || g
}

// ImageSnapshot reads mfluxible's live state: GET /health only, so the
// engine's log carries one status line per read.
func ImageSnapshot(ctx context.Context, id int, name string, a *engine.OpenAICompatAdapter) Overview {
	c, body := fetchRaw(ctx, a, "/health")
	o := Overview{EngineID: id, EngineName: name, Kind: KindImage, Server: "mfluxible", FetchedAt: time.Now(),
		MemUsed: -1, Errors: map[string]string{}, Checks: []Check{c.check("/health")}}
	var h ImageInfo
	switch {
	case c.rejected():
		o.State = StateAuth
	case c.err != nil:
		o.State = StateDown
		o.Errors["status"] = c.message()
	case json.Unmarshal(body, &h) != nil:
		o.State = StateDown
		o.Errors["status"] = "unreadable /health"
	default:
		o.State = StateRunning
		o.Image, o.Version = &h, h.Version
		if h.ModelLoaded && h.Model != nil && h.Model.Name != "" {
			o.Models = []LoadedModel{{ID: h.Model.Name, IdleSeconds: -1, LiveTPS: -1, PrefillPct: -1}}
		}
		if m := h.Memory; m != nil && m.Active != nil && m.Cache != nil {
			o.MemUsed = *m.Active + *m.Cache
		}
	}
	if len(o.Errors) == 0 {
		o.Errors = nil
	}
	return o
}
