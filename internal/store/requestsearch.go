package store

import (
	"database/sql"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Request levels, lowest first. Each is a floor: Problem holds Failed.
const (
	RequestLevelAll     = 0 // every request
	RequestLevelProblem = 1 // status >= 400, outcome <> '', or failed
	RequestLevelFailed  = 2 // status >= 500 or upstream_error <> ''
)

// RequestLogQuery is a search of the request log: rows that hold every word
// in Words and none in Not, at MinLevel or above. Words come from host.Terms.
type RequestLogQuery struct {
	Words, Not []string
	MinLevel   int
}

// RequestLevelCounts is how many rows each level shows for the words, so a
// level list can show its numbers whichever level is chosen.
type RequestLevelCounts struct{ All, Problem, Failed int }

const (
	requestProblemCond = `(status_code >= 400 OR outcome <> '' OR upstream_error <> '')`
	requestFailedCond  = `(status_code >= 500 OR upstream_error <> '')`
)

// requestIDWord is a request id as the RequestLog middleware writes it and
// as error messages quote it: a word of this shape looks up that request.
var requestIDWord = regexp.MustCompile(`^req_[0-9a-f]{16}$`)

// requestSearchCols are the columns a word is looked for in: the ones
// request_logs_fts indexes, so the FTS and LIKE searches agree.
var requestSearchCols = []string{"path", "client_ip", "user_name", "model_served", "engine_name"}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// anyColumnLike is "w appears in one of the searched columns", literally.
func anyColumnLike(w string) (string, []any) {
	p := "%" + likeEscaper.Replace(w) + "%"
	parts := make([]string, len(requestSearchCols))
	args := make([]any, len(requestSearchCols))
	for i, c := range requestSearchCols {
		parts[i] = c + ` LIKE ? ESCAPE '\'`
		args[i] = p
	}
	return "(" + strings.Join(parts, " OR ") + ")", args
}

// requestSearchWhere is the WHERE clause for q's words (not its level) with
// its arguments. A request id is an exact lookup. Other words of three
// characters or more go to the trigram index as quoted phrases, which FTS5
// ANDs; shorter words (trigrams cannot match them), and every word when there
// is no index, are LIKE. Exclusions are NOT LIKE. Every word is literal text:
// FTS operators, quotes and LIKE wildcards match only themselves.
func (s *Store) requestSearchWhere(q RequestLogQuery) (string, []any) {
	var (
		conds, phrases []string
		args           []any
	)
	for _, w := range q.Words {
		switch {
		case requestIDWord.MatchString(w):
			conds = append(conds, "request_id = ?")
			args = append(args, w)
		case s.fts5 && utf8.RuneCountInString(w) >= 3:
			phrases = append(phrases, ftsPhrase(w))
		default:
			c, a := anyColumnLike(w)
			conds = append(conds, c)
			args = append(args, a...)
		}
	}
	if len(phrases) > 0 {
		conds = append(conds, `id IN (SELECT rowid FROM request_logs_fts WHERE request_logs_fts MATCH ?)`)
		args = append(args, strings.Join(phrases, " "))
	}
	for _, w := range q.Not {
		c, a := anyColumnLike(w)
		conds = append(conds, "NOT "+c)
		args = append(args, a...)
	}
	if len(conds) == 0 {
		return "1", nil
	}
	return strings.Join(conds, " AND "), args
}

// RequestLogsFind is one page of the request log for q, newest first, with
// the level counts for q's words.
func (s *Store) RequestLogsFind(q RequestLogQuery, limit, offset int) ([]RequestLogRow, RequestLevelCounts, error) {
	where, args := s.requestSearchWhere(q)
	var n RequestLevelCounts
	if err := s.r.QueryRow(
		`SELECT COUNT(*), COALESCE(SUM(`+requestProblemCond+`), 0), COALESCE(SUM(`+requestFailedCond+`), 0)
		FROM request_logs WHERE `+where, args...,
	).Scan(&n.All, &n.Problem, &n.Failed); err != nil {
		return nil, n, err
	}
	switch q.MinLevel {
	case RequestLevelProblem:
		where += " AND " + requestProblemCond
	case RequestLevelFailed:
		where += " AND " + requestFailedCond
	}
	rows, err := s.r.Query(
		`SELECT `+requestLogColumns+` FROM request_logs WHERE `+where+`
		ORDER BY ts DESC, id DESC LIMIT ? OFFSET ?`,
		append(args, limit, offset)...,
	)
	if err != nil {
		return nil, n, err
	}
	defer rows.Close()
	out, err := scanRequestLogRows(rows)
	return out, n, err
}

func scanRequestLogRows(rows *sql.Rows) ([]RequestLogRow, error) {
	var out []RequestLogRow
	for rows.Next() {
		var r RequestLogRow
		if err := rows.Scan(requestLogDest(&r)...); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
