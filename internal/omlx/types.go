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
}

// DeviceInfo is GET /admin/api/device-info.
type DeviceInfo struct {
	ChipName    string `json:"chip_name"`
	ChipVariant string `json:"chip_variant"`
	MemoryGB    int    `json:"memory_gb"`
	GPUCores    int    `json:"gpu_cores"`
}

// ActivityModel is one model's live request state in GET /admin/api/activity.
// Prefilling/Generating entries carry request detail oMLX does not document;
// they are kept raw and only counted.
type ActivityModel struct {
	ID              string           `json:"id"`
	ActiveRequests  int              `json:"active_requests"`
	WaitingRequests int              `json:"waiting_requests"`
	IdleSeconds     float64          `json:"idle_seconds"`
	Prefilling      []map[string]any `json:"prefilling"`
	Generating      []map[string]any `json:"generating"`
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
