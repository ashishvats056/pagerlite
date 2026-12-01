package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func userVersion(t *testing.T, s *Store) int {
	t.Helper()
	var v int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func backups(t *testing.T, path string) []string {
	t.Helper()
	found, err := filepath.Glob(path + ".schema-v*.bak")
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestSchemaVersioning(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pagerlite.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if v := userVersion(t, s); v != SchemaVersion() {
		t.Fatalf("a new database records the schema version: %d", v)
	}
	s.Close()

	// A newer release adds a migration: the old database is backed up and moved forward.
	migrations = []string{`CREATE TABLE extra (x INTEGER)`}
	t.Cleanup(func() { migrations = nil })
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if v := userVersion(t, s); v != 2 {
		t.Fatalf("migrated to 2: %d", v)
	}
	s.Close()
	got := backups(t, path)
	if len(got) != 1 || !strings.Contains(got[0], ".schema-v1.") {
		t.Fatalf("one backup of schema 1: %v", got)
	}
	if st, err := os.Stat(got[0]); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("backup must be owner-only: %v %v", st, err)
	}

	// Rolling back to the older release: it refuses and lists the real backups.
	migrations = nil
	_, err = Open(path)
	if !errors.Is(err, ErrNewerSchema) || !strings.Contains(err.Error(), got[0]) {
		t.Fatalf("an older build must refuse a newer database and name the backup: %v", err)
	}
}

// Restoring a backup, running the old version, then upgrading again takes a
// new backup with the newer data, never reusing the earlier file.
func TestEveryUpgradeTakesAFreshBackup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pagerlite.db")
	s, _ := Open(path)
	s.Close()
	t.Cleanup(func() { migrations = nil; now = func() time.Time { return time.Now().UTC() } })
	migrations = []string{`CREATE TABLE extra (x INTEGER)`}
	now = func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }
	s, _ = Open(path)
	s.Close()
	first := backups(t, path)[0]
	// Roll back: restore the backup and keep using the old version.
	raw, _ := os.ReadFile(first)
	os.WriteFile(path, raw, 0o600)
	os.Remove(path + "-wal")
	os.Remove(path + "-shm")
	migrations = nil
	s, err := Open(path)
	if err != nil {
		t.Fatalf("old version on the restored backup: %v", err)
	}
	if _, err := s.db.Exec(`INSERT INTO heartbeats (name, last_ping_at) VALUES ('after-rollback', 1)`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	// Upgrade again later.
	migrations = []string{`CREATE TABLE extra (x INTEGER)`}
	now = func() time.Time { return time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC) }
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if got := backups(t, path); len(got) != 2 {
		t.Fatalf("a second upgrade takes its own backup: %v", got)
	}
}

// Databases created before versioning (user_version 0) are adopted as 1.
func TestUnversionedDatabaseAdopted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pagerlite.db")
	s, _ := Open(path)
	s.db.Exec(`PRAGMA user_version = 0`)
	s.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if v := userVersion(t, s); v != 1 {
		t.Fatalf("adopted as version 1: %d", v)
	}
	if !strings.Contains(listBackups(filepath.Join(t.TempDir(), "none.db")), "No automatic backup") {
		t.Fatal("listing with no backups should say so")
	}
}
