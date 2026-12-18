package engine

import "gateway42/internal/host"

// TypeMfluxible is mfluxible, the image engine: OpenAI-compatible for its
// model list and /v1/images/generations, with its own /health.
const TypeMfluxible = "mfluxible"

// How an engine's live state is read (see omlx.Cache).
const (
	ReaderOMLX   = "omlx"   // oMLX's admin API
	ReaderImage  = "image"  // mfluxible's /health
	ReaderCompat = "compat" // /health, /v1/models and /metrics, read leniently
)

// Kind is what gateway42 knows about one type of engine: what to call it,
// which tabs it has, how to read it, whether its outage is critical at once,
// and how it is run on this Mac. Routing does not look at it: every kind is
// served by the same adapter.
type Kind struct {
	Type, Label      string
	Tabs             []string          // tabs besides "config" when it has an adapter
	Reader           string            // ReaderOMLX, ReaderImage or ReaderCompat
	CriticalWhenDown bool              // the chat engine: not answering is critical at once
	Service          *host.ServiceSpec // nil: gateway42 does not run it
}

var kinds = []Kind{
	{Type: TypeOMLX, Label: "oMLX", Tabs: []string{"overview", "models", "usage", "service"},
		Reader: ReaderOMLX, CriticalWhenDown: true, Service: &host.OMLXService},
	{Type: TypeMfluxible, Label: "mfluxible (images)", Tabs: []string{"overview", "models", "usage", "service"},
		Reader: ReaderImage, Service: &host.MfluxibleService},
	{Type: TypeOpenAICompat, Label: "OpenAI-compatible", Tabs: []string{"overview"}, Reader: ReaderCompat},
}

// KindOf is the kind of engine type t. An unknown type reads as
// OpenAI-compatible, keeping t.
func KindOf(t string) Kind {
	for _, k := range kinds {
		if k.Type == t {
			return k
		}
	}
	k := kinds[len(kinds)-1]
	k.Type = t
	return k
}

// Kinds lists every kind, in the order the Type select offers them.
func Kinds() []Kind { return kinds }

// KnownType reports whether t is a kind gateway42 knows.
func KnownType(t string) bool {
	for _, k := range kinds {
		if k.Type == t {
			return true
		}
	}
	return false
}
