package store

import (
	"time"
)

// ConfigSnapshot is a stored copy of an oMLX engine's global settings,
// flattened and with every secret redacted before it gets here. Kind is
// "auto" (taken before a save or restore) or "manual" (named by an admin).
type ConfigSnapshot struct {
	ID         int64
	EngineID   int    // the engine's row id; snapshots follow it across renames
	EngineName string // the name when taken, for display
	Label      string
	Kind       string
	Version    string
	TakenAt    time.Time
	Settings   string // JSON object of dotted paths
}

// autoSnapshotsKept is how many automatic snapshots each engine keeps.
const autoSnapshotsKept = 30

// SaveConfigSnapshot stores cs and drops the engine's automatic snapshots
// beyond the newest autoSnapshotsKept. Order is by id (insertion), not by the
// taken_at text, which RFC3339Nano does not keep sortable within a second.
func (s *Store) SaveConfigSnapshot(cs ConfigSnapshot) (int64, error) {
	res, err := s.w.Exec(`INSERT INTO omlx_config_snapshots(engine_id, engine_name, label, kind, taken_at, server_version, settings)
		VALUES(?,?,?,?,?,?,?)`, cs.EngineID, cs.EngineName, cs.Label, cs.Kind, cs.TakenAt.UTC().Format(time.RFC3339Nano), cs.Version, cs.Settings)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	_, err = s.w.Exec(`DELETE FROM omlx_config_snapshots WHERE engine_id = ? AND kind = 'auto' AND id NOT IN (
		SELECT id FROM omlx_config_snapshots WHERE engine_id = ? AND kind = 'auto'
		ORDER BY id DESC LIMIT ?)`, cs.EngineID, cs.EngineID, autoSnapshotsKept)
	return id, err
}

// ListConfigSnapshots returns engine engineID's snapshots, newest first,
// without their settings.
func (s *Store) ListConfigSnapshots(engineID int) ([]ConfigSnapshot, error) {
	rows, err := s.r.Query(`SELECT id, engine_id, engine_name, label, kind, taken_at, server_version
		FROM omlx_config_snapshots WHERE engine_id = ? ORDER BY id DESC`, engineID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ConfigSnapshot
	for rows.Next() {
		var cs ConfigSnapshot
		var at string
		if err := rows.Scan(&cs.ID, &cs.EngineID, &cs.EngineName, &cs.Label, &cs.Kind, &at, &cs.Version); err != nil {
			return nil, err
		}
		cs.TakenAt, _ = time.Parse(time.RFC3339Nano, at)
		out = append(out, cs)
	}
	return out, rows.Err()
}

// GetConfigSnapshot returns one snapshot with its settings, or
// sql.ErrNoRows.
func (s *Store) GetConfigSnapshot(id int64) (ConfigSnapshot, error) {
	var cs ConfigSnapshot
	var at string
	err := s.r.QueryRow(`SELECT id, engine_id, engine_name, label, kind, taken_at, server_version, settings
		FROM omlx_config_snapshots WHERE id = ?`, id).Scan(&cs.ID, &cs.EngineID, &cs.EngineName, &cs.Label, &cs.Kind, &at, &cs.Version, &cs.Settings)
	if err != nil {
		return ConfigSnapshot{}, err
	}
	cs.TakenAt, _ = time.Parse(time.RFC3339Nano, at)
	return cs, nil
}

// DeleteConfigSnapshot removes one snapshot.
func (s *Store) DeleteConfigSnapshot(id int64) error {
	_, err := s.w.Exec(`DELETE FROM omlx_config_snapshots WHERE id = ?`, id)
	return err
}
