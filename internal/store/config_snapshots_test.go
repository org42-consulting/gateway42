package store

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func TestConfigSnapshotRoundTrip(t *testing.T) {
	withTestDB(t)
	at := time.Date(2026, 12, 3, 18, 2, 0, 0, time.UTC)
	id, err := st.SaveConfigSnapshot(ConfigSnapshot{EngineID: 1, EngineName: "studio", Label: "pre-upgrade", Kind: "manual",
		Version: "0.8.4", TakenAt: at, Settings: `{"server.port":8000}`})
	if err != nil {
		t.Fatal(err)
	}
	got, err := st.GetConfigSnapshot(id)
	if err != nil || got.Label != "pre-upgrade" || got.Kind != "manual" || got.Version != "0.8.4" ||
		!got.TakenAt.Equal(at) || got.Settings != `{"server.port":8000}` || got.EngineName != "studio" {
		t.Errorf("got %+v err %v", got, err)
	}
	list, _ := st.ListConfigSnapshots(1)
	if len(list) != 1 || list[0].ID != id || list[0].Settings != "" {
		t.Errorf("list %+v (settings must be left out)", list)
	}
	if err := st.DeleteConfigSnapshot(id); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetConfigSnapshot(id); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("after delete: %v, want sql.ErrNoRows", err)
	}
}

// Automatic snapshots (one before every save) are capped at the newest 30
// per engine; named ones are kept until deleted.
func TestConfigSnapshotPrunesAuto(t *testing.T) {
	withTestDB(t)
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for i := range 2 {
		st.SaveConfigSnapshot(ConfigSnapshot{EngineID: 1, EngineName: "studio", Label: fmt.Sprint("m", i), Kind: "manual", TakenAt: base, Settings: "{}"})
	}
	for i := range 35 {
		st.SaveConfigSnapshot(ConfigSnapshot{EngineID: 1, EngineName: "studio", Label: fmt.Sprint("a", i), Kind: "auto",
			TakenAt: base.Add(time.Duration(i+1) * time.Minute), Settings: "{}"})
	}
	list, _ := st.ListConfigSnapshots(1)
	auto, manual, oldest := 0, 0, false
	for _, s := range list {
		switch s.Kind {
		case "auto":
			auto++
			oldest = oldest || s.Label == "a0"
		case "manual":
			manual++
		}
	}
	if auto != 30 || manual != 2 || oldest {
		t.Errorf("auto %d manual %d oldest kept %v", auto, manual, oldest)
	}
	if list[0].Label != "a34" {
		t.Errorf("newest first: %s", list[0].Label)
	}
}

func TestConfigSnapshotPerEngine(t *testing.T) {
	withTestDB(t)
	st.SaveConfigSnapshot(ConfigSnapshot{EngineID: 1, EngineName: "studio", Kind: "manual", TakenAt: time.Now(), Settings: "{}"})
	st.SaveConfigSnapshot(ConfigSnapshot{EngineID: 2, EngineName: "mini", Kind: "manual", TakenAt: time.Now(), Settings: "{}"})
	if l, _ := st.ListConfigSnapshots(1); len(l) != 1 || l[0].EngineName != "studio" {
		t.Errorf("studio sees %+v", l)
	}
}

// TestConfigSnapshotFollowsEngineID: renaming an engine keeps its snapshots;
// a new engine that reuses an old name does not inherit them.
func TestConfigSnapshotFollowsEngineID(t *testing.T) {
	withTestDB(t)
	st.SaveConfigSnapshot(ConfigSnapshot{EngineID: 1, EngineName: "studio", Kind: "manual", TakenAt: time.Now(), Settings: "{}"})
	if l, _ := st.ListConfigSnapshots(1); len(l) != 1 || l[0].EngineID != 1 {
		t.Errorf("engine 1 sees %+v", l)
	}
	if l, _ := st.ListConfigSnapshots(2); len(l) != 0 {
		t.Errorf("engine 2 (same name later) sees %+v", l)
	}
}

// TestConfigSnapshotOrderWithinSecond: RFC3339Nano drops trailing zeros, so
// ordering by the text of taken_at puts ":00Z" after ":00.1Z".
func TestConfigSnapshotOrderWithinSecond(t *testing.T) {
	withTestDB(t)
	at := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	st.SaveConfigSnapshot(ConfigSnapshot{EngineID: 1, Label: "first", Kind: "manual", TakenAt: at.Add(100 * time.Millisecond), Settings: "{}"})
	st.SaveConfigSnapshot(ConfigSnapshot{EngineID: 1, Label: "second", Kind: "manual", TakenAt: at.Add(time.Second), Settings: "{}"})
	st.SaveConfigSnapshot(ConfigSnapshot{EngineID: 1, Label: "third", Kind: "manual", TakenAt: at.Add(time.Second + 500*time.Millisecond), Settings: "{}"})
	l, _ := st.ListConfigSnapshots(1)
	if len(l) != 3 || l[0].Label != "third" || l[1].Label != "second" {
		t.Errorf("order %v", l)
	}
}

// TestConfigSnapshotMigrationAddsEngineID: a database made before snapshots
// were keyed by engine id opens, and new snapshots list by id.
func TestConfigSnapshotMigrationAddsEngineID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE omlx_config_snapshots(id INTEGER PRIMARY KEY AUTOINCREMENT,
		engine_name TEXT NOT NULL, label TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL, taken_at TEXT NOT NULL,
		server_version TEXT NOT NULL DEFAULT '', settings TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	s, err := Open(Options{DBPath: path, MaxMsgLen: 262144})
	if err != nil {
		t.Fatalf("Open on old schema: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if _, err := s.SaveConfigSnapshot(ConfigSnapshot{EngineID: 3, EngineName: "x", Kind: "manual", TakenAt: time.Now(), Settings: "{}"}); err != nil {
		t.Fatal(err)
	}
	if l, err := s.ListConfigSnapshots(3); err != nil || len(l) != 1 {
		t.Errorf("list %v err %v", l, err)
	}
}
