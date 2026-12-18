// Package store is Gateway42's SQLite data layer: the schema and its
// migrations, users and their API keys, the admin account, settings, the
// interaction and request logs (written by batched async writers), usage and
// quota figures, retention and maintenance.
//
// A Store owns two connection pools on one database file — a single-
// connection writer and a read-only reader pool — plus the in-memory user
// cache and the log writer queues. Everything that used to be a package
// global lives on it, so tests can open as many independent stores as they
// like.
package store

import (
	"container/list"
	"database/sql"
	"errors"
	"gateway42/internal/auth"
	"sync"
	"sync/atomic"
)

// Options are the settings a Store needs, taken from config.Config by main.
type Options struct {
	// DBPath is the SQLite file. Its directory is created if missing.
	DBPath string
	// AdminPassword seeds the admin account of a fresh database; empty means
	// the well-known default (auth.DefaultAdminPassword).
	AdminPassword string
	// MaxMsgLen caps each prompt and response the audit log stores, in bytes.
	MaxMsgLen int
	// LogRetentionDays bounds how long log rows are kept; 0 disables pruning.
	LogRetentionDays int
	// KeyCipher, when set, keeps an encrypted copy of every API key issued
	// (users.api_key_enc) so StoredAPIKey can return it. Nil stores the hash
	// only, as before.
	KeyCipher *auth.KeyCipher
}

// Store is an open Gateway42 database.
//
// w is the writer pool, a single connection: every Exec/INSERT/UPDATE/DELETE
// and every transaction that mutates state must go through it. r is the
// reader pool, multi-connection, opened with mode=ro: every query that does
// not need write semantics goes there, and a write attempted through it
// fails with SQLITE_READONLY.
type Store struct {
	opts Options
	w    *sql.DB
	r    *sql.DB

	// fts5 is set when the schema is created. When false, log search falls
	// back to LIKE (slow on large tables, but correct).
	fts5 bool

	// The user cache: a size-capped LRU with TTL (see users).
	cacheMu  sync.Mutex
	cacheLRU *list.List // front = most recently used
	cacheIdx map[interface{}]*list.Element

	// The async log writer queues (see logwriter.go).
	chInteraction      chan interactionLogEntry
	droppedInteraction atomic.Uint64
	chRequest          chan requestLogEntry
	droppedRequest     atomic.Uint64

	// OnUserLimitsChanged, when set, is called after a user's rate limit
	// changes or the user is deleted, so the in-memory rate limiter can drop
	// that user's bucket.
	OnUserLimitsChanged func(userID int)
	// OnReset, when set, is called by ResetSystem after the logs are cleared,
	// so in-memory rate-limit state is reset along with them.
	OnReset func()

	// Refusals by the rate limit, counted in memory until the next flush
	// (see ratelimited.go).
	refusedMu sync.Mutex
	refused   map[hourClient]int
}

// Open opens (creating and migrating if needed) the database at opts.DBPath.
// The log writers are not started; call StartLogWriters.
func Open(opts Options) (*Store, error) {
	s := &Store{
		opts:          opts,
		cacheLRU:      list.New(),
		cacheIdx:      map[interface{}]*list.Element{},
		chInteraction: make(chan interactionLogEntry, logQueueSize),
		chRequest:     make(chan requestLogEntry, logQueueSize),
	}
	if err := s.open(); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

// Close closes both pools. Call it after the log writers have drained: the
// close errors are the last chance to learn that the WAL did not checkpoint
// cleanly — which is exactly the state the zero-byte-WAL recovery in open
// exists to clean up after.
func (s *Store) Close() error {
	var errs []error
	if s.r != nil {
		if err := s.r.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if s.w != nil {
		if err := s.w.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// QueueDepth reports how many entries are buffered in a log writer queue:
// kind is "interaction" or "request". It feeds the gw42_log_queue_depth gauge.
func (s *Store) QueueDepth(kind string) int {
	if kind == "interaction" {
		return len(s.chInteraction)
	}
	return len(s.chRequest)
}

func (s *Store) userLimitsChanged(userID int) {
	if s.OnUserLimitsChanged != nil {
		s.OnUserLimitsChanged(userID)
	}
}

func (s *Store) limitsReset() {
	if s.OnReset != nil {
		s.OnReset()
	}
}

// Setting returns the value stored under key, and false when there is no row
// for it (a first run, not an error).
func (s *Store) Setting(key string) (string, bool, error) {
	var val string
	err := s.r.QueryRow("SELECT value FROM settings WHERE key=?", key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, true, nil
}

// DB returns the writer pool, for tests and tools that need SQL the Store has
// no method for. Writes through it bypass the user cache.
func (s *Store) DB() *sql.DB { return s.w }

// ReadDB returns the read-only pool. See DB.
func (s *Store) ReadDB() *sql.DB { return s.r }
