// Package alert decides what is wrong with the box: the engines, the Mac and
// the clients' quotas. It has no state and no I/O; the monitor feeds it one
// tick's readings and turns the result into alert events. Ported from
// omlx-manager's alert package, with the money budget replaced by quotas.
//
// A reading that could not be taken never raises or clears an alert: the
// families it would decide come back in Result.Unknown, and the monitor keeps
// their open events as they are.
package alert

import (
	"fmt"
	"time"

	"gateway42/internal/host"
)

// Severity orders alerts; the store keeps its String form.
type Severity int

const (
	Info Severity = iota
	Warning
	Critical
)

func (s Severity) String() string {
	switch s {
	case Warning:
		return "warning"
	case Critical:
		return "critical"
	}
	return "info"
}

// ParseSeverity reads a stored severity; anything unknown is Info.
func ParseSeverity(s string) Severity {
	switch s {
	case "warning":
		return Warning
	case "critical":
		return Critical
	}
	return Info
}

// Alert keys. An alert keeps its key (and subject), so memory going from
// warning to critical is one event whose severity rose.
const (
	KeyEngineDown     = "engine-down"
	KeyEngineStopped  = "engine-stopped"
	KeyEngineStarting = "engine-starting"
	KeyEngineAuth     = "engine-auth"
	KeyMemory         = "memory"
	KeyDisk           = "disk"
	KeyThermal        = "thermal"
	KeyPressure       = "pressure"
	KeyStall          = "stall"
	KeySupervisors    = "supervisors"
	KeyForeignPort    = "foreign-port"
	KeyQuota          = "quota"
	KeyGap            = "gap"
)

// Subjects: what an alert is about.
const (
	SubjectHost    = "host"
	SubjectGateway = "gateway42"
)

// EngineSubject is an engine's subject: "engine:3".
func EngineSubject(id int) string { return fmt.Sprintf("engine:%d", id) }

// ClientSubject is a client's subject: "client:alice".
func ClientSubject(name string) string { return "client:" + name }

// Thresholds are the limits the rules compare against, kept as JSON in the
// settings table. A zero field means "use the default", except
// EngineCritAfterHours, where zero means off.
type Thresholds struct {
	MemWarnPct           float64 `json:"mem_warn_pct"`
	MemCritPct           float64 `json:"mem_crit_pct"`
	DiskWarnPct          float64 `json:"disk_warn_pct"`
	DownAfter            int     `json:"down_after_polls"`
	StallAfter           int     `json:"stall_after_polls"`
	EngineCritAfterHours float64 `json:"engine_crit_after_hours"`
	QuotaWarnPct         float64 `json:"quota_warn_pct"`
}

// Defaults match oMLX's own memory guard (soft .85 / hard .95) for the model
// pool; the host figure warns a little later because macOS compresses well
// before it is in trouble.
func Defaults() Thresholds {
	return Thresholds{MemWarnPct: 90, MemCritPct: 95, DiskWarnPct: 95, DownAfter: 2, StallAfter: 3,
		EngineCritAfterHours: 0, QuotaWarnPct: 90}
}

// Resolve fills every unset field from Defaults and repairs impossible
// combinations: a critical memory level below the warning level lowers a
// default warning, or rises to a warning the admin set.
func (t Thresholds) Resolve() Thresholds {
	d := Defaults()
	warnSet := t.MemWarnPct > 0
	if t.MemWarnPct <= 0 {
		t.MemWarnPct = d.MemWarnPct
	}
	if t.MemCritPct <= 0 {
		t.MemCritPct = d.MemCritPct
	}
	if t.MemCritPct < t.MemWarnPct {
		if warnSet {
			t.MemCritPct = t.MemWarnPct
		} else {
			t.MemWarnPct = t.MemCritPct
		}
	}
	if t.DiskWarnPct <= 0 {
		t.DiskWarnPct = d.DiskWarnPct
	}
	if t.DownAfter <= 0 {
		t.DownAfter = d.DownAfter
	}
	if t.StallAfter <= 0 {
		t.StallAfter = d.StallAfter
	}
	if t.EngineCritAfterHours < 0 {
		t.EngineCritAfterHours = 0
	}
	if t.QuotaWarnPct <= 0 {
		t.QuotaWarnPct = d.QuotaWarnPct
	}
	if t.QuotaWarnPct > 100 {
		t.QuotaWarnPct = 100
	}
	return t
}

// Supervisor is what the last probe of an engine's services found worth
// reporting.
type Supervisor struct {
	Conflict  bool   // two services loaded at once
	Which     string // the two, named; "" = Homebrew and the launchd agent
	Port      int    // the engine's port
	PortOwner string // a process no service started holds the port; "" = none
	PortPID   int
}

// Engine is one engine's state this tick.
type Engine struct {
	Subject, Name        string
	CriticalWhenDown     bool      // the chat engine: not answering is critical at once
	State                string    // "running", "down", "auth"; "" = unknown this tick
	Fails                int       // consecutive "down" reads
	DownSince, StoppedAt time.Time // StoppedAt non-zero = stopped from the page
	// StartingSince non-zero: started from the page, and still loading until
	// StartingUntil (a first mfluxible start prepares its model for minutes).
	StartingSince, StartingUntil time.Time
	Pressure                     string      // "" = not reported
	PressureCalm                 int         // good Pressure reads in a row
	Waiting, WaitStreak          int         // Waiting negative = not reported; WaitStreak as Stall counts it
	Supervisor                   *Supervisor // nil = nothing to report
	// SupervisorProbed false means the services were not looked at this
	// tick, so their families are unknown. The monitor sets it true (with a
	// nil Supervisor) for engines that are not on this Mac.
	SupervisorProbed bool
}

// Quota is one client's daily token quota.
type Quota struct {
	Client      string
	Limit, Used int
}

// Input is what the rules look at.
type Input struct {
	Now     time.Time
	Host    *host.Reading // nil = no reading this tick
	Engines []Engine
	Quotas  []Quota
	Open    map[Family]bool // the alerts open before this tick
	// ThermalCalm is the good Thermal reads in a row.
	ThermalCalm int
	QuotasRead  bool
}

// Alert is one problem.
type Alert struct {
	Key, Subject string
	Severity     Severity
	Text         string
}

// Family is a key for a subject; Subject "*" stands for every subject.
type Family struct{ Key, Subject string }

// Result is the alerts that fire and the families this tick could not decide.
type Result struct {
	Alerts  []Alert
	Unknown []Family
}

// IsUnknown reports whether this tick could not decide the key for the subject.
func (r Result) IsUnknown(key, subject string) bool {
	for _, f := range r.Unknown {
		if f.Key == key && (f.Subject == subject || f.Subject == "*") {
			return true
		}
	}
	return false
}

// A reading that hovers at its limit must not end and raise its alert at every
// check. An open memory or disk alert ends margin points below its limit; an
// open alert on a level ends after calmReads good reads in a row.
const (
	margin    = 2
	calmReads = 4
)

func pct(used, total int64) float64 { return float64(used) / float64(total) * 100 }

// Evaluate applies every rule. The order is stable: per engine (stopped,
// down, key, pressure, queue, services, port), then memory, disk, thermal,
// then quotas.
func Evaluate(in Input, t Thresholds) Result {
	t = t.Resolve()
	var r Result
	add := func(key, subject string, s Severity, format string, args ...any) {
		r.Alerts = append(r.Alerts, Alert{Key: key, Subject: subject, Severity: s, Text: fmt.Sprintf(format, args...)})
	}
	unknown := func(subject string, keys ...string) {
		for _, k := range keys {
			r.Unknown = append(r.Unknown, Family{Key: k, Subject: subject})
		}
	}

	// limit is where an alert on the Mac fires, or goes on firing.
	limit := func(key string, at float64) float64 {
		if in.Open[Family{key, SubjectHost}] {
			return at - margin
		}
		return at
	}

	for _, e := range in.Engines {
		evalEngine(e, in, t, add, unknown)
	}

	if h := in.Host; h == nil {
		unknown(SubjectHost, KeyMemory, KeyDisk, KeyThermal)
	} else {
		if h.MemUsed < 0 || h.MemTotal <= 0 {
			unknown(SubjectHost, KeyMemory)
		} else {
			p := pct(h.MemUsed, h.MemTotal)
			switch {
			case p >= t.MemCritPct:
				add(KeyMemory, SubjectHost, Critical, "System memory %.0f%% used", p)
			case p >= limit(KeyMemory, t.MemWarnPct):
				add(KeyMemory, SubjectHost, Warning, "System memory %.0f%% used", p)
			}
		}
		if h.DiskUsed < 0 || h.DiskTotal <= 0 {
			unknown(SubjectHost, KeyDisk)
		} else if p := pct(h.DiskUsed, h.DiskTotal); p >= limit(KeyDisk, t.DiskWarnPct) {
			add(KeyDisk, SubjectHost, Warning, "Disk %.0f%% full", p)
		}
		switch h.Thermal {
		case "":
			unknown(SubjectHost, KeyThermal)
		case "warning":
			add(KeyThermal, SubjectHost, Critical, "macOS reports thermal throttling")
		default:
			if in.Open[Family{KeyThermal, SubjectHost}] && in.ThermalCalm < calmReads {
				unknown(SubjectHost, KeyThermal)
			}
		}
	}

	if !in.QuotasRead {
		unknown("*", KeyQuota)
	} else {
		for _, q := range in.Quotas {
			if q.Limit <= 0 {
				continue
			}
			subject := ClientSubject(q.Client)
			p := pct(int64(q.Used), int64(q.Limit))
			switch {
			case q.Used >= q.Limit:
				add(KeyQuota, subject, Warning, "%s has used its daily token quota and is refused until 00:00 UTC", q.Client)
			case p >= t.QuotaWarnPct:
				add(KeyQuota, subject, Warning, "%s has used %.0f%% of its daily token quota", q.Client, p)
			}
		}
	}
	return r
}

func evalEngine(e Engine, in Input, t Thresholds,
	add func(key, subject string, s Severity, format string, args ...any),
	unknown func(subject string, keys ...string)) {
	s := e.Subject
	if e.State == "" {
		unknown(s, KeyEngineStarting, KeyEngineStopped, KeyEngineDown, KeyEngineAuth, KeyPressure, KeyStall)
	} else {
		starting := !e.StartingSince.IsZero() && e.State != "running" && in.Now.Before(e.StartingUntil)
		stopped := !e.StoppedAt.IsZero() && e.State != "running"
		switch {
		case starting:
			add(KeyEngineStarting, s, Warning, "%s is starting (since %s)", e.Name, e.StartingSince.Local().Format("15:04"))
		case stopped:
			add(KeyEngineStopped, s, Warning, "%s is stopped (by the admin, %s)", e.Name, e.StoppedAt.Local().Format("15:04"))
		case e.State == "down" && e.Fails >= t.DownAfter:
			sev := Warning
			if e.CriticalWhenDown {
				sev = Critical
			} else if t.EngineCritAfterHours > 0 && !e.DownSince.IsZero() &&
				in.Now.Sub(e.DownSince) >= time.Duration(t.EngineCritAfterHours*float64(time.Hour)) {
				sev = Critical
			}
			add(KeyEngineDown, s, sev, "%s is not answering", e.Name)
		case e.State == "down":
			unknown(s, KeyEngineDown) // too few reads to raise it, or to clear it
		}
		if e.State == "auth" {
			add(KeyEngineAuth, s, Warning, "%s rejects its API key", e.Name)
		}
		// Pressure and the queue are read only from a running engine; a down
		// engine's are known to be over (its down alert says the rest).
		if e.State == "running" {
			switch e.Pressure {
			case "":
				unknown(s, KeyPressure)
			case "soft", "warning":
				add(KeyPressure, s, Warning, "%s: model memory pressure is %s", e.Name, e.Pressure)
			case "hard", "critical":
				add(KeyPressure, s, Critical, "%s: model memory pressure is %s", e.Name, e.Pressure)
			default:
				if in.Open[Family{KeyPressure, s}] && e.PressureCalm < calmReads {
					unknown(s, KeyPressure)
				}
			}
			switch {
			case e.Waiting < 0:
				unknown(s, KeyStall)
			case e.WaitStreak >= t.StallAfter:
				add(KeyStall, s, Warning, "%s: %d request(s) queued and none completing", e.Name, e.Waiting)
			case e.Waiting > 0 && e.WaitStreak != 0:
				unknown(s, KeyStall) // likewise
			}
		}
	}

	if !e.SupervisorProbed {
		unknown(s, KeySupervisors, KeyForeignPort)
	} else if sv := e.Supervisor; sv != nil {
		if sv.Conflict {
			which := sv.Which
			if which == "" {
				which = "Homebrew and the launchd agent"
			}
			add(KeySupervisors, s, Warning, "%s is run by two services (%s); they fight over the port", e.Name, which)
		}
		if sv.PortOwner != "" {
			add(KeyForeignPort, s, Warning, "Port %d is held by %s (pid %d), which no service started", sv.Port, sv.PortOwner, sv.PortPID)
		}
	}
}

// NoStreak is a Stall's answer to its first read, which has nothing to compare
// with.
const NoStreak = -1

// Calm counts the good reads in a row of a level, one of Engine.Pressure or
// the host's Thermal: a bad one starts over, an unread one ("") changes nothing.
func Calm(streak int, level string) int {
	switch level {
	case "":
		return streak
	case "soft", "warning", "hard", "critical":
		return 0
	}
	return streak + 1
}

// Stall counts reads in which requests were waiting and none completed.
type Stall struct {
	last   int64
	seen   bool // at least one read observed: the first is only a baseline
	Streak int
}

// Observe records one read (the completed-request total and the queue length)
// and returns the current streak, or NoStreak for the first read.
func (s *Stall) Observe(total int64, waiting int) int {
	if !s.seen {
		s.last, s.seen = total, true
		return NoStreak
	}
	if waiting > 0 && total == s.last {
		s.Streak++
	} else {
		s.Streak = 0
	}
	s.last = total
	return s.Streak
}
