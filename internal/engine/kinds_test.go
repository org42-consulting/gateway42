package engine

import (
	"slices"
	"testing"
)

func TestKinds(t *testing.T) {
	for _, c := range []struct {
		typ, label, reader string
		tabs               []string
		critical, service  bool
	}{
		{TypeOMLX, "oMLX", ReaderOMLX, []string{"overview", "models", "usage", "service"}, true, true},
		{TypeMfluxible, "mfluxible (images)", ReaderImage, []string{"overview", "models", "usage", "service"}, false, true},
		{TypeOpenAICompat, "OpenAI-compatible", ReaderCompat, []string{"overview"}, false, false},
	} {
		k := KindOf(c.typ)
		if k.Type != c.typ || k.Label != c.label || k.Reader != c.reader || !slices.Equal(k.Tabs, c.tabs) ||
			k.CriticalWhenDown != c.critical || (k.Service != nil) != c.service {
			t.Errorf("KindOf(%q) = %+v", c.typ, k)
		}
	}
	if k := KindOf("ollama"); k.Label != "OpenAI-compatible" || k.Reader != ReaderCompat || k.Service != nil || k.CriticalWhenDown {
		t.Errorf("an unknown type = %+v, want it read as OpenAI-compatible", k)
	}
	var order []string
	for _, k := range Kinds() {
		order = append(order, k.Type)
	}
	if !slices.Equal(order, []string{TypeOMLX, TypeMfluxible, TypeOpenAICompat}) {
		t.Errorf("Kinds() = %v", order)
	}
	if s := KindOf(TypeOMLX).Service; s == nil || s.BrewFormula != "omlx" || !slices.Equal(s.Agents, []string{"com.omlx.serve"}) {
		t.Errorf("oMLX's service = %+v", s)
	}
}

func TestNewEngineTakesEveryKind(t *testing.T) {
	reg := New(Options{Concurrency: 2})
	for _, k := range Kinds() {
		a, err := reg.NewEngine(Config{Name: "x", Type: k.Type, BaseURL: "http://127.0.0.1:8420/v1"})
		if err != nil {
			t.Fatalf("NewEngine(%s): %v", k.Type, err)
		}
		// Metrics labels and request log rows keep their two values.
		if want := map[bool]string{true: TypeOMLX, false: TypeOpenAICompat}[k.Type == TypeOMLX]; a.Type() != want {
			t.Errorf("%s adapter Type() = %q, want %q", k.Type, a.Type(), want)
		}
	}
}
