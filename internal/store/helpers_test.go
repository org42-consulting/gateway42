package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// st is the store under test, and db/dbRead its writer and reader pools, for
// tests that seed or inspect rows with raw SQL. withTestDB sets all three.
var (
	st         *Store
	db, dbRead *sql.DB
)

// withTestDB opens a fresh database in a temp directory for the duration of a
// test. No test in this package runs in parallel, so the package vars are safe.
func withTestDB(t *testing.T) {
	t.Helper()
	s, err := Open(Options{
		DBPath:    filepath.Join(t.TempDir(), "gateway.db"),
		MaxMsgLen: 262144,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	st, db, dbRead = s, s.w, s.r
	t.Cleanup(func() {
		_ = s.Close()
		st, db, dbRead = nil, nil, nil
	})
}
