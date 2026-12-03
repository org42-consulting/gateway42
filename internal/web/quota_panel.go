package web

import (
	"gateway42/internal/store"
	"strconv"
)

// QuotaRow is one user's quota state for the dashboard table.
type QuotaRow struct {
	Name      string
	Limit     int
	Used      int
	Remaining int
	Bar       string // quantized qb-* class, see quotaBarClass
}

// quotaBarClass maps a user's consumed fraction of the daily budget to one of
// eleven fixed widths, the same quantized-class trick as usageBarClass:
// static_css_test forbids style attributes in templates, and a data-driven
// width would have to be a style attribute, so Go picks the class and the
// stylesheet already knows every width.
//
// Unlike usageBarClass there is no 10% floor for the smallest non-zero value.
// That floor exists because usage bars rank clients against each other — the
// smallest spender still has to be visibly present. A quota bar is an
// absolute gauge of one user's budget, where the fraction itself is the
// signal: 3% consumed is 97% fine, and a bar pinned at 10% would read as a
// problem that does not exist.
func quotaBarClass(used, limit int) string {
	if limit <= 0 {
		return "qb-0"
	}
	pct := used * 100 / limit
	pct -= pct % 10 // floor to the class grid; a gauge must never overstate
	if pct > 100 {
		pct = 100
	}
	return "qb-" + strconv.Itoa(pct)
}

// buildQuotaRows assembles the dashboard's quota panel: the store's daily
// figures, each with its bar class. Wired into DashboardData.QuotaRows by
// handleAdminPanel. Like store.DailyQuotas it returns nil when there is
// nothing to show, which is what the template's {{if .QuotaRows}} tests.
func (ws *Server) buildQuotaRows(users []store.User) []QuotaRow {
	qs := ws.store.DailyQuotas(users)
	if qs == nil {
		return nil
	}
	rows := make([]QuotaRow, 0, len(qs))
	for _, q := range qs {
		rows = append(rows, QuotaRow{
			Name: q.Name, Limit: q.Limit, Used: q.Used, Remaining: q.Remaining,
			Bar: quotaBarClass(q.Used, q.Limit),
		})
	}
	return rows
}
