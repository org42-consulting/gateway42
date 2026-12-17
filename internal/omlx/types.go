// Package omlx reads an oMLX server's live state — load, memory, loaded
// models, device — for the admin console's Engines page.
//
// The response types below are copied from omlx-manager
// (github.com/org42-consulting/oxml-manager, client/types.go), whose shapes
// were captured from live oMLX 0.7.3. Field names are verbatim from the API.
// They are copied rather than imported so gateway42 does not follow a
// terminal app's release cycle; keep them in step when oMLX changes.
package omlx

// RuntimeStatus is GET /api/status. CacheEfficiency here is already a
// percentage (0-100), unlike /admin/api/usage where it is a 0-1 fraction.
type RuntimeStatus struct {
	Status           string  `json:"status"`
	Version          string  `json:"version"`
	UptimeSeconds    float64 `json:"uptime_seconds"`
	ModelsDiscovered int     `json:"models_discovered"`
	ModelsLoaded     int     `json:"models_loaded"`
	ModelsLoading    int     `json:"models_loading"`
	DefaultModel     string  `json:"default_model"`
	TotalRequests    int     `json:"total_requests"`
	ActiveRequests   int     `json:"active_requests"`
	WaitingRequests  int     `json:"waiting_requests"`
	CacheEfficiency  float64 `json:"cache_efficiency"` // percent
	AvgPrefillTPS    float64 `json:"avg_prefill_tps"`
	AvgGenerationTPS float64 `json:"avg_generation_tps"`
	ModelMemoryUsed  int64   `json:"model_memory_used"`
	ModelMemoryMax   int64   `json:"model_memory_max"`
}

// ModelStatus is one entry of GET /v1/models/status.
type ModelStatus struct {
	ID                 string   `json:"id"`
	ModelPath          string   `json:"model_path"`
	Loaded             bool     `json:"loaded"`
	IsLoading          bool     `json:"is_loading"`
	LoadingStartedAt   *float64 `json:"loading_started_at"`
	EstimatedSize      int64    `json:"estimated_size"`
	ResidentEstimated  int64    `json:"resident_estimated_size"`
	ActualSize         int64    `json:"actual_size"`
	Pinned             bool     `json:"pinned"`
	EngineType         string   `json:"engine_type"`
	ModelType          string   `json:"model_type"`
	ModelContextLength int      `json:"model_context_length"`
	IsHelper           bool     `json:"is_helper"`
	LastAccess         float64  `json:"last_access"`
	MaxContextWindow   int      `json:"max_context_window"`
	IsFavorite         bool     `json:"is_favorite"`
	IsHidden           bool     `json:"is_hidden"`
	MaxTokens          int      `json:"max_tokens"`
	ModelAlias         string   `json:"model_alias"`
	// SourceModelID is set on an exposed profile: a second name for that
	// model, listed with a copy of its figures.
	SourceModelID string `json:"source_model_id"`
	// ExternalEngine is "splash" while Splash serves the model for oMLX.
	ExternalEngine string `json:"external_engine"`
}

// ModelsStatus is GET /v1/models/status.
type ModelsStatus struct {
	FinalCeiling         int64         `json:"final_ceiling"`
	CurrentModelMemory   int64         `json:"current_model_memory"`
	ModelCount           int           `json:"model_count"`
	LoadedCount          int           `json:"loaded_count"`
	LoadSecondsPerGb     float64       `json:"load_seconds_per_gb_estimate"`
	LoadTimeObservations int           `json:"load_time_observations"`
	Models               []ModelStatus `json:"models"`

	// SoftLimit is where oMLX starts unloading to make room, below the ceiling
	// at which it refuses. This answer lacks it: whoever has an Overview fills
	// it in from there. 0 = unknown.
	SoftLimit int64 `json:"-"`
}

// DeviceInfo is GET /admin/api/device-info.
type DeviceInfo struct {
	ChipName    string `json:"chip_name"`
	ChipVariant string `json:"chip_variant"`
	MemoryGB    int    `json:"memory_gb"`
	GPUCores    int    `json:"gpu_cores"`
}

// ActivityModel is one model's live request state in GET /admin/api/activity.
// Prefilling/Generating hold a row per request; an older oMLX sends them
// without the figures, which then stay nil.
type ActivityModel struct {
	ID              string          `json:"id"`
	ActiveRequests  int             `json:"active_requests"`
	WaitingRequests int             `json:"waiting_requests"`
	IdleSeconds     float64         `json:"idle_seconds"`
	Prefilling      []PrefillRow    `json:"prefilling"`
	Generating      []GenerationRow `json:"generating"`
}

// PrefillRow is how far one request's prompt has been read, in tokens.
type PrefillRow struct {
	Processed *float64 `json:"processed"`
	Total     *float64 `json:"total"`
}

// GenerationRow is one request being answered, at its speed just now.
type GenerationRow struct {
	TokensPerSecond *float64 `json:"tokens_per_second"`
}

// MemoryPressure is oMLX's memory guard: thresholds and the current level.
type MemoryPressure struct {
	Enabled       bool   `json:"enabled"`
	CurrentBytes  int64  `json:"current_bytes"`
	SoftBytes     int64  `json:"soft_bytes"`
	HardBytes     int64  `json:"hard_bytes"`
	PressureLevel string `json:"pressure_level"`
}

// ActivityPool is the active_models object of GET /admin/api/activity.
type ActivityPool struct {
	Models          []ActivityModel `json:"models"`
	ModelMemoryUsed int64           `json:"model_memory_used"`
	ModelMemoryMax  int64           `json:"model_memory_max"`
	MemoryPressure  MemoryPressure  `json:"memory_pressure"`
	TotalActive     int             `json:"total_active_requests"`
	TotalWaiting    int             `json:"total_waiting_requests"`
}

// Activity is GET /admin/api/activity.
type Activity struct {
	ActiveModels ActivityPool `json:"active_models"`
}

// UsageTotals is the token/request shape of GET /admin/api/usage. Its
// CacheEfficiency is a 0-1 fraction (unlike /api/status, a percent).
type UsageTotals struct {
	Requests              int     `json:"requests"`
	PromptTokens          int64   `json:"prompt_tokens"`
	CompletionTokens      int64   `json:"completion_tokens"`
	CachedTokens          int64   `json:"cached_tokens"`
	TotalTokens           int64   `json:"total_tokens"`
	CacheEfficiency       float64 `json:"cache_efficiency"` // 0-1 fraction
	GenerationTPS         float64 `json:"generation_tps"`
	PrefillTPS            float64 `json:"prefill_tps"`
	AverageRequestSeconds float64 `json:"average_request_seconds"`
}

// UsageModel is one model's usage in the range.
type UsageModel struct {
	ModelID string `json:"model_id"`
	UsageTotals
}

// HeatRow is one day of tokens in 24 hourly buckets.
type HeatRow struct {
	Date   string  `json:"date"`
	Tokens []int64 `json:"tokens"`
}

// DailyRow is one day of usage.
type DailyRow struct {
	Date string `json:"date"`
	UsageTotals
}

// Usage is GET /admin/api/usage. Enabled is true when the field is absent
// (see UnmarshalJSON).
type Usage struct {
	Range         string       `json:"range"`
	Start         string       `json:"start"`
	End           string       `json:"end"`
	Timezone      string       `json:"timezone"`
	RetentionDays int          `json:"retention_days"`
	Enabled       bool         `json:"-"`
	Available     bool         `json:"available"`
	Totals        UsageTotals  `json:"totals"`
	Models        []UsageModel `json:"models"`
	Heatmap       []HeatRow    `json:"heatmap"`
	Daily         []DailyRow   `json:"daily"`
}
