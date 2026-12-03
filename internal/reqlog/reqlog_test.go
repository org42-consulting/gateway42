package reqlog

import (
	"errors"
	"net/http/httptest"
	"testing"
)

// Handlers called directly (as in tests) have no collector in their context,
// so every setter must be a no-op on nil rather than a panic.
func TestNilDetailSettersAreSafe(t *testing.T) {
	var d *Detail
	d.SetRouted("e", "omlx", "m")
	d.SetStreamed()
	d.ApplyMeta(ChunkMeta{Model: "m", InTokens: 1})
	d.SetFirstToken()
	d.SetUpstreamErr(errors.New("x"))
	d.SetTokens(1, 2)
	d.SetOutcome("o")
	if FromContext(httptest.NewRequest("GET", "/", nil)) != nil {
		t.Error("a request without a collector returned one")
	}
}

func TestApplyMetaKeepsServedModelAndLatestUsage(t *testing.T) {
	d, r := New(httptest.NewRequest("POST", "/v1/chat/completions", nil))
	if FromContext(r) != d {
		t.Fatal("New did not install the collector in the request context")
	}
	d.ApplyMeta(ChunkMeta{Model: "served"})
	d.ApplyMeta(ChunkMeta{InTokens: 11, OutTokens: 5, Finish: "stop"})
	if d.ModelServed != "served" || d.InTokens != 11 || d.OutTokens != 5 || d.StopReason != "stop" {
		t.Errorf("detail = %+v", d)
	}
	if len(d.ID) != len("req_")+16 {
		t.Errorf("request id %q is not req_ plus 16 hex digits", d.ID)
	}
}
