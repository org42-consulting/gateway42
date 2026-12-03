package main

import (
	"fmt"
	"gateway42/internal/engine"
	"gateway42/internal/store"
	"strconv"
	"strings"
)

// DashboardSummary feeds the dashboard's header: a one-line lede under the
// headline and four key-figure tiles (requests, tokens, engines, clients).
// Every figure is derived from data the dashboard handler already loads, so
// building it costs no extra queries or probes.
type DashboardSummary struct {
	Lede string

	EnginesOnline int
	EnginesTotal  int
	EnginesDown   int

	ActiveClients int
	TotalClients  int

	// HasUsage is false when the usage aggregate could not be read. The tiles
	// then show a dash rather than a zero: unknown is not the same as idle.
	HasUsage    bool
	WindowLabel string
	Requests    string
	Tokens      string
	InTokens    string
	OutTokens   string
}

// buildDashboardSummary derives the header figures from the engine list, the
// probe results (engineID → reachable, as the handler keys them), the client
// roster and the usage panel (nil when the aggregate failed).
func buildDashboardSummary(engines []engine.Config, status map[string]bool, users []store.User, usage *UsagePanel) DashboardSummary {
	s := DashboardSummary{EnginesTotal: len(engines), TotalClients: len(users)}
	for _, e := range engines {
		if status[strconv.Itoa(e.ID)] {
			s.EnginesOnline++
		}
	}
	s.EnginesDown = s.EnginesTotal - s.EnginesOnline
	for _, u := range users {
		if u.Status == "active" {
			s.ActiveClients++
		}
	}
	if usage != nil {
		t := usage.Totals
		s.HasUsage = true
		s.WindowLabel = usage.WindowLabel
		s.Requests = compactCount(t.Requests)
		s.Tokens = compactCount(t.Total())
		s.InTokens = compactCount(t.InTokens)
		s.OutTokens = compactCount(t.OutTokens)
	}
	s.Lede = summaryLede(s, usage)
	return s
}

// summaryLede is the sentence under the dashboard headline: engine health
// first, since that is what an operator opens the page to check, then the
// window's traffic. It never turns an unreadable usage aggregate into a claim
// that nothing happened.
func summaryLede(s DashboardSummary, usage *UsagePanel) string {
	var parts []string
	switch {
	case s.EnginesTotal == 0:
		parts = append(parts, "No engines configured yet.")
	case s.EnginesOnline == s.EnginesTotal && s.EnginesTotal == 1:
		parts = append(parts, "Your engine is answering.")
	case s.EnginesOnline == s.EnginesTotal:
		parts = append(parts, fmt.Sprintf("All %d engines are answering.", s.EnginesTotal))
	case s.EnginesOnline == 0:
		parts = append(parts, "No engine is answering.")
	default:
		parts = append(parts, fmt.Sprintf("%d of %d engines are answering.", s.EnginesOnline, s.EnginesTotal))
	}
	switch {
	case usage == nil:
		parts = append(parts, "Token usage could not be read.")
	case usage.Totals.Requests == 0:
		parts = append(parts, fmt.Sprintf("No chat requests in the last %s.", usage.WindowLabel))
	default:
		parts = append(parts, fmt.Sprintf("%s made %s in the last %s, using %s tokens.",
			plural(usage.Totals.Clients, "client", "clients"),
			plural(usage.Totals.Requests, "request", "requests"),
			usage.WindowLabel, s.Tokens))
	}
	return strings.Join(parts, " ")
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return compactCount(n) + " " + many
}

// compactCount formats a count for a key-figure tile: exact with thousands
// separators below 100,000, then rounded to k, then to M with three
// significant digits (1.84M, 12.4M).
func compactCount(n int) string {
	switch {
	case n <= 0:
		return "0"
	case n < 100_000:
		return groupThousands(n)
	case n < 1_000_000:
		return fmt.Sprintf("%dk", (n+500)/1000)
	default:
		m := float64(n) / 1e6
		prec := 2
		if m >= 100 {
			prec = 0
		} else if m >= 10 {
			prec = 1
		}
		out := strconv.FormatFloat(m, 'f', prec, 64)
		if strings.Contains(out, ".") {
			out = strings.TrimRight(strings.TrimRight(out, "0"), ".")
		}
		return out + "M"
	}
}

func groupThousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
