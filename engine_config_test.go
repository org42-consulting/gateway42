package main

import (
	"gateway42/internal/engine"
	"testing"
)

// The dashboard's endpoint column must agree with what the adapter dials.
func TestEngineEndpointMatchesAdapter(t *testing.T) {
	cf := engine.Config{Type: engine.TypeOMLX, BaseURL: "http://10.0.0.5:8000"}
	if got, want := engineEndpoint(cf), engine.NewAdapter(cf, 0).BaseURL(); got != want {
		t.Errorf("dashboard shows %q, adapter dials %q", got, want)
	}
}

func TestApplyEngineEditKeepsAPIKeyWhenBlank(t *testing.T) {
	// The edit form never renders the stored key, so it always arrives blank
	// unless the admin is replacing it. Blank must mean "keep".
	e := engine.Config{ID: 2, Name: "lmstudio", Type: engine.TypeOpenAICompat, BaseURL: "http://a", APIKey: "sk-secret"}
	applyEngineEdit(&e, engine.TypeOpenAICompat, "", "http://b", 0, "")

	if e.APIKey != "sk-secret" {
		t.Errorf("APIKey = %q, an unrelated edit must not strip the stored key", e.APIKey)
	}
	if e.Name != "lmstudio" {
		t.Errorf("Name = %q, a blank name must keep the old one", e.Name)
	}
	if e.BaseURL != "http://b" {
		t.Errorf("BaseURL = %q, want the edited value", e.BaseURL)
	}
}

func TestApplyEngineEditReplacesAPIKey(t *testing.T) {
	e := engine.Config{Type: engine.TypeOpenAICompat, APIKey: "old"}
	applyEngineEdit(&e, engine.TypeOpenAICompat, "", "http://a", 0, "new")
	if e.APIKey != "new" {
		t.Errorf("APIKey = %q, want \"new\"", e.APIKey)
	}
}

func TestApplyEngineEditTypeSwitchKeepsKey(t *testing.T) {
	// Both engine types take an API key and carry the port in the base URL.
	e := engine.Config{Type: engine.TypeOpenAICompat, APIKey: "sk-secret", Port: 11434}
	applyEngineEdit(&e, engine.TypeOMLX, "", "http://a:8000", 0, "")
	if e.Type != engine.TypeOMLX || e.APIKey != "sk-secret" || e.Port != 0 {
		t.Errorf("after switching to oMLX: %+v", e)
	}
}
