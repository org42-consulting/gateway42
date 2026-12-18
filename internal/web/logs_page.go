package web

import (
	"encoding/csv"
	"log/slog"
	"net/http"
	"strings"

	"gateway42/internal/host"
	"gateway42/internal/httpx"
	"gateway42/internal/logging"
	"gateway42/internal/store"
)

// logsPageSize is how many rows a page of the request or gateway log holds.
const logsPageSize = 25

// requestLevels are the request log's level list, lowest first. The keys
// are the gateway log's, so one level control serves both.
var requestLevels = []struct {
	Key, Label string
	Level      int
}{
	{"info", "All", store.RequestLevelAll},
	{"warning", "Problems", store.RequestLevelProblem},
	{"error", "Failed", store.RequestLevelFailed},
}

// pagesFor is the number of pages total rows fill, never less than one.
func pagesFor(total int) int { return maxInt(1, (total+logsPageSize-1)/logsPageSize) }

// handleAdminLogsData is a page of the request log as JSON: q (words,
// -words, a request id), level (info, warning, error) and page.
func (ws *Server) handleAdminLogsData(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		httpx.JSON(w, 401, map[string]string{"error": "Unauthorized"})
		return
	}
	pos, neg := host.Terms(r.URL.Query().Get("q"))
	chosen := 0
	for i, l := range requestLevels {
		if l.Key == r.URL.Query().Get("level") {
			chosen = i
		}
	}
	q := store.RequestLogQuery{Words: pos, Not: neg, MinLevel: requestLevels[chosen].Level}
	page := maxInt(1, queryInt(r, "page", 1))

	rows, n, err := ws.store.RequestLogsFind(q, logsPageSize, (page-1)*logsPageSize)
	counts := []int{n.All, n.Problem, n.Failed}
	if err == nil && page > pagesFor(counts[chosen]) {
		// Past the end (the log was pruned or the filter narrowed): the last page.
		page = pagesFor(counts[chosen])
		rows, n, err = ws.store.RequestLogsFind(q, logsPageSize, (page-1)*logsPageSize)
		counts = []int{n.All, n.Problem, n.Failed}
	}
	if err != nil {
		slog.Error("request log search", "err", err)
		httpx.JSON(w, 500, map[string]string{"error": "Internal server error"})
		return
	}
	levels := make([]LevelCount, len(requestLevels))
	for i, l := range requestLevels {
		levels[i] = LevelCount{Key: l.Key, Label: l.Label, N: counts[i], On: i == chosen}
	}
	if rows == nil {
		rows = []store.RequestLogRow{}
	}
	httpx.JSON(w, 200, map[string]any{
		"logs":   rows,
		"total":  counts[chosen],
		"page":   page,
		"pages":  pagesFor(counts[chosen]),
		"levels": levels,
	})
}

// gatewayLevel is a gateway log entry's level, read from its slog level name
// (DEBUG, INFO, WARN, ERROR, or one of them with an offset such as INFO+2).
func gatewayLevel(name string) int {
	switch {
	case strings.HasPrefix(name, "DEBUG"):
		return host.LevelDebug
	case strings.HasPrefix(name, "WARN"):
		return host.LevelWarning
	case strings.HasPrefix(name, "ERROR"):
		return host.LevelError
	}
	return host.LevelInfo
}

// gatewayLog is the gateway log newest first, filtered by the request's q
// and level, with the level list for q.
func (ws *Server) gatewayLog(r *http.Request) ([]logging.Entry, []LevelCount) {
	pos, neg := host.Terms(r.URL.Query().Get("q"))
	min := host.LevelInfo
	for _, l := range logLevels {
		if l.Key == r.URL.Query().Get("level") {
			min = l.Level
		}
	}
	levels := make([]LevelCount, len(logLevels))
	for i, l := range logLevels {
		levels[i] = LevelCount{Key: l.Key, Label: l.Label, On: l.Level == min}
	}
	entries := ws.logs.Entries()
	out := []logging.Entry{}
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		if !host.Matches(e.TS+" "+e.Level+" "+e.Name+" "+e.Msg, pos, neg) {
			continue
		}
		lv := gatewayLevel(e.Level)
		for j, l := range logLevels {
			if lv >= l.Level {
				levels[j].N++
			}
		}
		if lv >= min {
			out = append(out, e)
		}
	}
	return out, levels
}

// handleAdminSystemLogs is a page of the gateway log as JSON: q, level
// (debug, info, warning, error) and page.
func (ws *Server) handleAdminSystemLogs(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		httpx.JSON(w, 401, map[string]string{"error": "Unauthorized"})
		return
	}
	entries, levels := ws.gatewayLog(r)
	total := len(entries)
	pages := pagesFor(total)
	page := minInt(maxInt(1, queryInt(r, "page", 1)), pages)
	start := minInt((page-1)*logsPageSize, total)
	httpx.JSON(w, 200, map[string]any{
		"logs":   entries[start:minInt(start+logsPageSize, total)],
		"total":  total,
		"page":   page,
		"pages":  pages,
		"levels": levels,
	})
}

// handleAdminSystemLogsExport is the gateway log as CSV, with the same q
// and level as the view.
func (ws *Server) handleAdminSystemLogsExport(w http.ResponseWriter, r *http.Request) {
	if !ws.IsAdmin(r) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	entries, _ := ws.gatewayLog(r)
	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", "attachment; filename=system_logs.csv")
	w.Header().Set("Cache-Control", "no-store")
	cw := csv.NewWriter(w)
	cw.Write([]string{"timestamp", "level", "logger", "message"})
	for _, e := range entries {
		cw.Write([]string{e.TS, e.Level, e.Name, e.Msg})
	}
	cw.Flush()
}
