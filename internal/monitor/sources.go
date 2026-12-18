package monitor

import (
	"context"
	"log/slog"
	"os"
	"time"

	"gateway42/internal/engine"
	"gateway42/internal/host"
	"gateway42/internal/omlx"
	"gateway42/internal/store"
)

// NewSources reads the real box: the registry's engines through the oMLX
// overview cache (the same snapshot the engine Overview shows), the Mac
// through host.Sample on the volume holding the home folder, oMLX's
// supervisors through host.Probe, and the clients' quotas from the store.
func NewSources(reg *engine.Registry, cache *omlx.Cache, runner host.Runner, st *store.Store) Sources {
	home, err := os.UserHomeDir()
	if err != nil {
		home = "/"
	}
	return Sources{
		Engines: reg.Configs,
		ReadEngine: func(ctx context.Context, c engine.Config) EngineReading {
			a, _ := reg.Adapter(c.ID).(*engine.OpenAICompatAdapter)
			if a == nil {
				return unknownReading("")
			}
			// Refresh the registry's probe cache alongside, so the sidebar
			// and routing find a fresh probe instead of making their own.
			probed := make(chan struct{})
			go func() {
				defer close(probed)
				reg.Probe(c.ID, a)
			}()
			o := cache.Read(ctx, c.ID, c.Name, a)
			select {
			case <-probed:
			case <-ctx.Done():
			}
			if ctx.Err() != nil {
				// The tick ran out of time: whatever Read had is not this
				// tick's reading.
				return unknownReading("")
			}
			if ok, err := recognize(reg, st, c, o, time.Now()); err != nil {
				slog.Warn("engine recognition failed", "engine", c.ID, "err", err)
			} else if ok {
				cache.Invalidate(c.ID) // the next read uses the mfluxible reader
			}
			return fromOverview(o)
		},
		ReadHost: func(ctx context.Context) host.Reading { return host.Sample(ctx, runner, home) },
		ProbeSupervisor: func(ctx context.Context, c engine.Config) *host.Service {
			spec := engine.KindOf(c.Type).Service
			if spec == nil || !host.IsLocalURL(c.BaseURL) {
				return nil
			}
			svc := host.Probe(ctx, runner, *spec, host.PortOf(c.BaseURL))
			return &svc
		},
		Quotas: func() ([]store.QuotaUsage, error) {
			users, err := st.AllUsers()
			if err != nil {
				return nil, err
			}
			return st.DailyQuotas(users), nil
		},
	}
}

func unknownReading(state string) EngineReading {
	return EngineReading{State: state, Active: -1, Waiting: -1, TotalRequests: -1, MemUsed: -1, MemCeiling: -1, Models: -1}
}

// fromOverview maps an overview to a reading. Only a fresh, running overview
// gives numbers, and only from the sections that answered: a down engine's
// overview holds the last running values (Stale), which are not readings.
func fromOverview(o omlx.Overview) EngineReading {
	switch o.State {
	case omlx.StateRunning:
	case omlx.StateDown:
		return unknownReading("down")
	case omlx.StateAuth:
		return unknownReading("auth")
	default:
		return unknownReading("")
	}
	r := unknownReading("running")
	if o.Stale {
		return r
	}
	if o.Kind == omlx.KindImage {
		if o.Image != nil {
			r.Models, r.ImageModel = len(o.Models), o.Image.Model.Title()
		}
		if o.MemUsed >= 0 {
			r.MemUsed = o.MemUsed
		}
		return r
	}
	_, statusErr := o.Errors["status"]
	_, activityErr := o.Errors["activity"]
	_, modelsErr := o.Errors["models"]
	if o.Kind == omlx.KindOMLX {
		if !statusErr {
			r.Active, r.Waiting, r.TotalRequests = o.Active, o.Waiting, o.TotalRequests
		}
		if !activityErr {
			r.Pressure = o.PressureLevel
		}
	}
	if (!statusErr || !activityErr) && o.MemCeiling > 0 {
		r.MemUsed, r.MemCeiling = o.MemUsed, o.MemCeiling
	}
	if !modelsErr {
		r.Models = len(o.Models)
	}
	return r
}
