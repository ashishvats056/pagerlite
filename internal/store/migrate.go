package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Schema versioning, so several releases can share one database safely.
//
//   - A database records its schema version (PRAGMA user_version).
//   - Opening an older database migrates it forward, after copying it to a
//     fresh <db>.schema-v<N>.<UTC time>.bak, so a rollback can restore it.
//   - Opening a newer database (left by a newer release) fails with a clear
//     message listing the backups, instead of writing to tables this build
//     does not understand.
//
// Rules for changes: never edit a released migration; append a new one.
// Patch releases never add migrations (see RELEASING.md).

// migrations[i] upgrades schema version i+1 to i+2. Version 1 is `schema`.
var migrations = []string{}

// SchemaVersion is the database schema version this build writes.
func SchemaVersion() int { return 1 + len(migrations) }

// ErrNewerSchema means the database was upgraded by a newer pagerlite.
var ErrNewerSchema = errors.New("database is from a newer pagerlite")

// now is replaceable in tests (backup names carry the time).
var now = func() time.Time { return time.Now().UTC() }

func migrate(db *sql.DB, path string) error {
	var v int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if v == 0 { // a new database, or one from before versioning (same tables as version 1)
		if _, err := db.Exec(schema); err != nil {
			return fmt.Errorf("apply schema: %w", err)
		}
		if err := setVersion(db, 1); err != nil {
			return err
		}
		v = 1
	}
	latest := SchemaVersion()
	if v > latest {
		return fmt.Errorf("%w: %s has schema version %d, this build knows up to %d. "+
			"Run the newer pagerlite again, or stop pagerlite and restore a backup taken "+
			"before that upgrade. %s", ErrNewerSchema, path, v, latest, listBackups(path))
	}
	if v == latest {
		return nil
	}
	if err := backup(db, path, v); err != nil {
		return err
	}
	for ; v < latest; v++ {
		if err := applyMigration(db, v, migrations[v-1]); err != nil {
			return err
		}
	}
	return nil
}

// backup copies the database to a new owner-only file before a migration.
// Every upgrade gets its own file, so an older backup is never mistaken for
// a current one.
func backup(db *sql.DB, path string, version int) error {
	name := fmt.Sprintf("%s.schema-v%d.%s.bak", path, version, now().Format("20060102T150405Z"))
	// Create it owner-only first: VACUUM INTO would use the umask.
	f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create backup before migrating: %w", err)
	}
	f.Close()
	if _, err := db.Exec(`VACUUM INTO ?`, name); err != nil {
		os.Remove(name) // never leave a partial backup that looks usable
		return fmt.Errorf("back up database before migrating: %w", err)
	}
	return nil
}

func listBackups(path string) string {
	found, _ := filepath.Glob(path + ".schema-v*.bak")
	if len(found) == 0 {
		return "No automatic backup was found next to it; use your own backup."
	}
	return "Automatic backups (version and time in the name): " + strings.Join(found, ", ")
}

func applyMigration(db *sql.DB, from int, stmt string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // rollback after commit is a no-op
	if _, err := tx.Exec(stmt); err != nil {
		return fmt.Errorf("migrate schema %d → %d: %w", from, from+1, err)
	}
	if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, from+1)); err != nil {
		return fmt.Errorf("record schema version %d: %w", from+1, err)
	}
	return tx.Commit()
}

func setVersion(db *sql.DB, v int) error {
	// PRAGMA takes no bound parameters; v is an int from this package.
	if _, err := db.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, v)); err != nil {
		return fmt.Errorf("record schema version: %w", err)
	}
	return nil
}
