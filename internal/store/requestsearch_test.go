package store

import (
	"slices"
	"sort"
	"testing"
	"time"
)

// bothSearches runs f once with the FTS index and once with the LIKE
// fallback, which must give the same answers.
func bothSearches(t *testing.T, f func(t *testing.T)) {
	t.Helper()
	t.Run("fts", func(t *testing.T) {
		if !st.fts5 {
			t.Fatal("this build has no FTS5: the fts case would test the fallback twice")
		}
		f(t)
	})
	t.Run("like", func(t *testing.T) {
		st.fts5 = false
		t.Cleanup(func() { st.fts5 = true })
		f(t)
	})
}

// findUsers runs a search and gives the user names it found, sorted.
func findUsers(t *testing.T, q RequestLogQuery) []string {
	t.Helper()
	rows, _, err := st.RequestLogsFind(q, 100, 0)
	if err != nil {
		t.Fatalf("RequestLogsFind(%+v): %v", q, err)
	}
	var out []string
	for _, r := range rows {
		out = append(out, r.UserName)
	}
	sort.Strings(out)
	return out
}

func TestRequestSearchWordsAndExclusions(t *testing.T) {
	withTestDB(t)
	at := hour9
	for i, r := range []struct{ user, engine string }{
		{"alpha", "omlx"}, {"alpha", "omlx"}, {"alpha", "mfluxible"},
		{"beta", "omlx"}, {"beta", "mfluxible"},
	} {
		seed(t, reqRow{ts: at.Add(time.Duration(i) * time.Minute), user: r.user, engine: r.engine, served: "qwen3"})
	}
	bothSearches(t, func(t *testing.T) {
		if got := findUsers(t, RequestLogQuery{Words: []string{"alpha", "omlx"}}); !slices.Equal(got, []string{"alpha", "alpha"}) {
			t.Errorf("alpha omlx found %q, want alpha's two omlx rows", got)
		}
		if got := findUsers(t, RequestLogQuery{Words: []string{"omlx"}, Not: []string{"alpha"}}); !slices.Equal(got, []string{"beta"}) {
			t.Errorf("omlx -alpha found %q, want beta's omlx row", got)
		}
		if got := findUsers(t, RequestLogQuery{Not: []string{"omlx"}}); !slices.Equal(got, []string{"alpha", "beta"}) {
			t.Errorf("-omlx found %q, want the two mfluxible rows", got)
		}
		if got := findUsers(t, RequestLogQuery{}); len(got) != 5 {
			t.Errorf("no words found %d rows, want all 5", len(got))
		}
	})
}

func TestRequestSearchFindsARequestID(t *testing.T) {
	withTestDB(t)
	seed(t, reqRow{ts: hour9, user: "wanted", reqID: "req_0123456789abcdef"})
	seed(t, reqRow{ts: hour9, user: "neighbour", reqID: "req_0123456789abcdee"})
	seed(t, reqRow{ts: hour9, user: "req_0123456789abcdef-lookalike"})
	bothSearches(t, func(t *testing.T) {
		if got := findUsers(t, RequestLogQuery{Words: []string{"req_0123456789abcdef"}}); !slices.Equal(got, []string{"wanted"}) {
			t.Errorf("request id found %q, want exactly its row", got)
		}
	})
}

func TestRequestSearchTakesAnyTextLiterally(t *testing.T) {
	withTestDB(t)
	for _, u := range []string{"abc", `xa"by`, `q"z`, "100%", "a_b", "OR-gate", "NEAR(x)", "star*", "dash-only", "plain"} {
		seed(t, reqRow{ts: hour9, user: u, served: "m", engine: "e"})
	}
	cases := []struct {
		q    RequestLogQuery
		want []string
	}{
		{RequestLogQuery{Words: []string{"ab"}}, []string{"abc"}},
		{RequestLogQuery{Words: []string{`"`}}, []string{`q"z`, `xa"by`}},
		{RequestLogQuery{Words: []string{"%"}}, []string{"100%"}},
		{RequestLogQuery{Words: []string{"_"}}, []string{"a_b"}},
		{RequestLogQuery{Words: []string{"or"}}, []string{"OR-gate"}},
		{RequestLogQuery{Words: []string{"near("}}, []string{"NEAR(x)"}},
		{RequestLogQuery{Words: []string{"*"}}, []string{"star*"}},
		{RequestLogQuery{Words: []string{"-"}}, []string{"OR-gate", "dash-only"}},
		{RequestLogQuery{Words: []string{`a"b`}}, []string{`xa"by`}},
		{RequestLogQuery{Words: []string{`"or"`}}, nil},
		{RequestLogQuery{Words: []string{"plain"}, Not: []string{"%"}}, []string{"plain"}},
		{RequestLogQuery{Not: []string{`"`, "%", "_", "*", "-", "ab", "near("}}, []string{"plain"}},
	}
	bothSearches(t, func(t *testing.T) {
		for _, c := range cases {
			if got := findUsers(t, c.q); !slices.Equal(got, c.want) {
				t.Errorf("%+v found %q, want %q", c.q, got, c.want)
			}
		}
	})
}

func TestRequestLevels(t *testing.T) {
	withTestDB(t)
	for i, r := range []reqRow{
		{user: "alpha", status: 200},
		{user: "alpha", status: 200},
		{user: "beta", status: 200},
		{user: "alpha", status: 404},
		{user: "beta", status: 429},
		{user: "alpha", status: 200, outcome: "client disconnected"},
		{user: "alpha", status: 502, upstream: "dial tcp: refused"},
		{user: "beta", status: 400, upstream: "context too long"},
		{user: "gamma", status: 200, upstream: "engine broke after the headers"},
	} {
		r.ts = hour9.Add(time.Duration(i) * time.Minute)
		seed(t, r)
	}
	bothSearches(t, func(t *testing.T) {
		rows, n, err := st.RequestLogsFind(RequestLogQuery{}, 100, 0)
		if err != nil {
			t.Fatal(err)
		}
		if n != (RequestLevelCounts{All: 9, Problem: 6, Failed: 3}) || len(rows) != 9 {
			t.Errorf("every level: counts %+v and %d rows, want {9 6 3} and 9", n, len(rows))
		}
		rows, n, err = st.RequestLogsFind(RequestLogQuery{MinLevel: RequestLevelProblem}, 100, 0)
		if err != nil {
			t.Fatal(err)
		}
		if n != (RequestLevelCounts{All: 9, Problem: 6, Failed: 3}) || len(rows) != 6 {
			t.Errorf("problems: counts %+v and %d rows, want {9 6 3} and 6: a failed row is a problem too", n, len(rows))
		}
		rows, _, err = st.RequestLogsFind(RequestLogQuery{MinLevel: RequestLevelFailed}, 100, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 3 || rows[0].UserName != "gamma" || rows[1].StatusCode != 400 || rows[2].StatusCode != 502 {
			t.Errorf("failed: %d rows %+v, want gamma's, the 400, then the 502, newest first", len(rows), rows)
		}
		_, n, err = st.RequestLogsFind(RequestLogQuery{Words: []string{"alpha"}, MinLevel: RequestLevelFailed}, 100, 0)
		if err != nil {
			t.Fatal(err)
		}
		if n != (RequestLevelCounts{All: 5, Problem: 3, Failed: 1}) {
			t.Errorf("alpha: counts %+v, want {5 3 1}: the counts are within the words", n)
		}
		page2, _, err := st.RequestLogsFind(RequestLogQuery{}, 3, 3)
		if err != nil {
			t.Fatal(err)
		}
		if len(page2) != 3 || page2[0].Outcome == "" || page2[1].StatusCode != 429 || page2[2].StatusCode != 404 {
			t.Errorf("second page of 3: %+v, want the cut-short row, the 429, then the 404", page2)
		}
	})
}
