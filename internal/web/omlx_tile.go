package web

import (
	"context"
	"fmt"
	"gateway42/internal/engine"
	"gateway42/internal/omlx"
	"sync"
	"time"
)

// tileBudget bounds how long the dashboard waits on oMLX for its tile; an
// engine that has not answered by then counts as not answering.
const tileBudget = 1500 * time.Millisecond

// OMLXTile is the dashboard's "oMLX memory" key figure: model memory used
// against the ceiling, summed over every oMLX engine, linking to the Engines
// page.
type OMLXTile struct {
	Has   bool   // at least one oMLX engine answered
	Value string // "30.0 GB / 100.0 GB", or "—"
	Pct   int64  // used as a percentage of the ceiling
	Note  string
	Alert bool // an engine is past its soft limit, not answering, or rejecting its key
}

// buildOMLXTile reads every oMLX engine's overview at once, through the
// shared cache, within tileBudget of ctx.
func (ws *Server) buildOMLXTile(ctx context.Context) OMLXTile {
	var cfgs []engine.Config
	for _, e := range ws.engines.Configs() {
		if e.Type == engine.TypeOMLX {
			cfgs = append(cfgs, e)
		}
	}
	if len(cfgs) == 0 {
		return OMLXTile{Value: "—", Note: "No oMLX engine"}
	}

	ctx, cancel := context.WithTimeout(ctx, tileBudget)
	defer cancel()
	overviews := make([]omlx.Overview, len(cfgs))
	var wg sync.WaitGroup
	for i, e := range cfgs {
		a := ws.engines.OMLXEngine(e.ID)
		if a == nil {
			overviews[i] = omlx.Overview{State: omlx.StateDown}
			continue
		}
		wg.Go(func() { overviews[i] = ws.omlx.Get(ctx, e.ID, e.Name, a) })
	}
	wg.Wait()

	var t OMLXTile
	var used, ceiling int64
	var active, waiting, down, rejected int
	for _, o := range overviews {
		switch o.State {
		case omlx.StateRunning:
		case omlx.StateAuth:
			rejected++
			continue
		default:
			down++
			continue
		}
		t.Has = true
		used, ceiling = used+o.MemUsed, ceiling+o.MemCeiling
		active, waiting = active+o.Active, waiting+o.Waiting
		if o.Mem != omlx.MemOK {
			t.Alert = true
		}
	}
	if down > 0 || rejected > 0 {
		t.Alert = true
	}
	if !t.Has {
		t.Value, t.Note = "—", "Not answering"
		if down == 0 {
			t.Note = "Key rejected" // up, but refusing the engine's API key
		}
		return t
	}
	t.Value = engine.FormatBytes(used) + " / " + engine.FormatBytes(ceiling)
	t.Pct = pctOf(used, ceiling)
	t.Note = fmt.Sprintf("%d active · %d waiting", active, waiting)
	if down > 0 {
		t.Note += fmt.Sprintf(" · %d not answering", down)
	}
	if rejected > 0 {
		t.Note += fmt.Sprintf(" · %d key rejected", rejected)
	}
	return t
}
