package web

import (
	"fmt"
	"gateway42/internal/engine"
	"gateway42/internal/omlx"
	"log/slog"
	"strconv"
	"strings"
	"time"
)

// mfluxible's Overview: what /health says it runs and holds, and what the
// request log says about today's renders. Every figure it does not report
// reads "not available", never 0.

// ImageView is the Overview of an image engine, in the page's words.
type ImageView struct {
	Status  string // "Running · mfluxible 0.9.3"
	Title   string // the model's label, else its key; "" = not reported
	Quant   string // "4-bit"; "" = not reported
	Steps   string // "4 steps by default"; "" = not reported
	Takes   string // "Takes guidance and a mask."; "" = nothing reported true
	Loading bool   // the model is not loaded yet
	Vision  string // "Off", "On · mlx-vlm · worker attached · model loaded"; "" = not reported
	Memory  []ImageFigure
	Renders string // "42 renders, 1 failed, 9.8 s on average"
}

// ImageFigure is one memory figure.
type ImageFigure struct{ Label, Value string }

// imageView builds the Overview of image engine o.
func (ws *Server) imageView(o omlx.Overview, now time.Time) *ImageView {
	v := &ImageView{Status: "Not answering"}
	if o.State == omlx.StateRunning {
		v.Status = strings.TrimSpace("Running · mfluxible " + o.Version)
	}
	im := o.Image
	if im == nil {
		im = &omlx.ImageInfo{}
	}
	if m := im.Model; m != nil {
		v.Title, v.Quant = m.Title(), quantLabel(m.Quantize)
		if s := m.DefaultSteps; s != nil && *s > 0 {
			v.Steps = fmt.Sprintf("%d steps by default", *s)
			if *s == 1 {
				v.Steps = "1 step by default"
			}
		}
		v.Takes = takes(m)
	}
	v.Loading = o.State == omlx.StateRunning && !im.ModelLoaded
	if vl := im.VLM; vl != nil {
		v.Vision = "Off"
		if vl.Enabled {
			parts := []string{"On"}
			if vl.Backend != "" {
				parts = append(parts, vl.Backend)
			}
			parts = append(parts, map[bool]string{true: "worker attached", false: "no worker attached"}[vl.WorkerAttached],
				map[bool]string{true: "model loaded", false: "model not loaded"}[vl.ModelLoaded])
			v.Vision = strings.Join(parts, " · ")
		}
	}
	mem := im.Memory
	if mem == nil {
		mem = &omlx.ImageMemory{}
	}
	for _, f := range []struct {
		label string
		n     *int64
	}{{"In use", mem.Active}, {"Cache", mem.Cache}, {"Peak", mem.Peak}} {
		val := "not available"
		if f.n != nil && *f.n > 0 {
			val = engine.FormatBytes(*f.n)
		} else if f.n != nil {
			val = "none"
		}
		v.Memory = append(v.Memory, ImageFigure{f.label, val})
	}
	v.Renders = ws.rendersToday(o.EngineName, now)
	return v
}

// quantLabel says how the model is quantized: 4 or "4bit" is "4-bit".
func quantLabel(q string) string {
	q = strings.TrimSpace(q)
	if bits := strings.TrimSuffix(q, "bit"); bits != "" {
		if n, err := strconv.Atoi(bits); err == nil && n > 0 {
			return strconv.Itoa(n) + "-bit"
		}
	}
	return q
}

// takes lists what the model accepts besides a prompt, from what /health
// reports true.
func takes(m *omlx.ImageModel) string {
	var out []string
	for _, f := range []struct {
		on   *bool
		name string
	}{{m.SupportsGuidance, "guidance"}, {m.SupportsNegative, "a negative prompt"}, {m.SupportsImageInput, "an input image"},
		{m.SupportsMask, "a mask"}, {m.SupportsLoRA, "LoRA"}, {m.SupportsPreview, "a preview"}} {
		if f.on != nil && *f.on {
			out = append(out, f.name)
		}
	}
	if len(out) == 0 {
		return ""
	}
	return "Takes " + listed(out) + "."
}

// rendersToday is what the request log says about engine name's renders
// since local midnight.
func (ws *Server) rendersToday(name string, now time.Time) string {
	y, m, d := now.Date()
	r, err := ws.store.RenderStats(name, time.Date(y, m, d, 0, 0, 0, 0, now.Location()))
	if err != nil {
		slog.Error("overview: render stats", "engine", name, "err", err)
		return "not available"
	}
	if r.Renders == 0 {
		return "No renders today."
	}
	s := fmt.Sprintf("%d renders", r.Renders)
	if r.Renders == 1 {
		s = "1 render"
	}
	if r.Failed > 0 {
		s += fmt.Sprintf(", %d failed", r.Failed)
	}
	if r.AvgMS >= 0 {
		s += fmt.Sprintf(", %.1f s on average", float64(r.AvgMS)/1000)
	}
	return s
}
