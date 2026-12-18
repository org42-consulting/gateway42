package store

import (
	"testing"
	"time"
)

func TestRenderStats(t *testing.T) {
	withTestDB(t)
	img := "/v1/images/generations"
	if got, err := st.RenderStats("mfluxible", monBase); err != nil || got != (RenderStats{AvgMS: -1}) {
		t.Fatalf("empty = %+v, %v; want none and no average", got, err)
	}
	insertRequestLog(t, monBase.Add(-time.Hour), img, "mfluxible", 200, 0, 0, 5000, 0, 0) // yesterday, say
	insertRequestLog(t, monBase.Add(time.Minute), img, "mfluxible", 200, 0, 0, 9000, 0, 0)
	insertRequestLog(t, monBase.Add(2*time.Minute), img, "mfluxible", 200, 0, 0, 10600, 0, 0)
	insertRequestLog(t, monBase.Add(3*time.Minute), img, "mfluxible", 502, 0, 0, 300, 0, 0) // failed
	insertRequestLog(t, monBase.Add(4*time.Minute), img, "flux-two", 200, 0, 0, 1000, 0, 0) // another engine
	insertRequestLog(t, monBase.Add(5*time.Minute), "/v1/chat/completions", "mfluxible", 200, 1, 10, 100, 1, 1)
	got, err := st.RenderStats("mfluxible", monBase)
	if want := (RenderStats{Renders: 3, Failed: 1, AvgMS: 9800}); err != nil || got != want {
		t.Errorf("RenderStats = %+v, %v; want %+v", got, err, want)
	}

	insertRequestLog(t, monBase.Add(time.Minute), img, "broken", 500, 0, 0, 100, 0, 0)
	if got, err := st.RenderStats("broken", monBase); err != nil || got != (RenderStats{Renders: 1, Failed: 1, AvgMS: -1}) {
		t.Errorf("only failures = %+v, %v; want no average", got, err)
	}
}
