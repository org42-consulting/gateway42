package web

import (
	"fmt"
	"gateway42/internal/engine"
	"gateway42/internal/omlx"
	"gateway42/internal/store"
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
type ImageFigure struct{ Label, Value, Note string } // Note: small, beside Value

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
		fig := ImageFigure{Label: f.label, Value: "—", Note: "not available"}
		if f.n != nil && *f.n > 0 {
			fig.Value, fig.Note = engine.FormatBytes(*f.n), ""
		} else if f.n != nil {
			fig.Value, fig.Note = "none", ""
		}
		v.Memory = append(v.Memory, fig)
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
		s += ", " + avgSeconds(r.AvgMS) + " on average"
	}
	return s
}

// renderDays is how far back an image engine's Usage tab looks: the request
// log keeps 30 days.
const renderDays = 30

// RenderUsage is an image engine's Usage tab: its renders through gateway42.
type RenderUsage struct {
	Renders, Failed int64
	Avg             string // "8.4 s"; "—" when none succeeded
	Days, Clients   RenderTable
	Err             string // the request log could not be read
	Engine          string // the engine's name, for the link to the Usage page
}

// RenderTable is the per-day or the per-client table.
type RenderTable struct {
	Head string // what a row is: "Day", "Client"
	Rows []RenderRow
}

// RenderRow is one day or one client.
type RenderRow struct {
	Name            string
	Renders, Failed int64
	Avg             string
}

// renderUsage reads engine name's renders over the last renderDays local days.
func (ws *Server) renderUsage(name string, now time.Time) *RenderUsage {
	y, m, d := now.Date()
	since := time.Date(y, m, d-(renderDays-1), 0, 0, 0, 0, now.Location())
	u := &RenderUsage{Days: RenderTable{Head: "Day"}, Clients: RenderTable{Head: "Client"}, Engine: name}
	total, err := ws.store.RenderStats(name, since)
	var days []store.RenderDay
	var clients []store.RenderClient
	if err == nil {
		days, err = ws.store.RenderDays(name, since, now.Location())
	}
	if err == nil {
		clients, err = ws.store.RenderClients(name, since)
	}
	if err != nil {
		slog.Error("usage: renders", "engine", name, "err", err)
		u.Err = "The request log could not be read."
		return u
	}
	u.Renders, u.Failed, u.Avg = total.Renders, total.Failed, avgSeconds(total.AvgMS)
	for _, d := range days {
		u.Days.Rows = append(u.Days.Rows, RenderRow{Name: d.Day.Format("Mon 2 Jan"), Renders: d.Renders, Failed: d.Failed, Avg: avgSeconds(d.AvgMS)})
	}
	for _, c := range clients {
		n := c.Client
		if n == "" {
			n = "unknown client"
		}
		u.Clients.Rows = append(u.Clients.Rows, RenderRow{Name: n, Renders: c.Renders, Failed: c.Failed, Avg: avgSeconds(c.AvgMS)})
	}
	return u
}

// avgSeconds is an average render time as the page says it.
func avgSeconds(ms int64) string {
	if ms < 0 {
		return "—"
	}
	return fmt.Sprintf("%.1f s", float64(ms)/1000)
}
