package database

import (
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/rotisserie/eris"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

const migrationsDir = "migrations"

type migration struct {
	version int
	name    string
	path    string
}

// MigrateUp applies all pending up migrations in ascending version order.
func MigrateUp(db *sql.DB) (int, error) {
	if err := ensureSchemaMigrationsTable(db); err != nil {
		return 0, err
	}

	applied, err := appliedVersions(db)
	if err != nil {
		return 0, err
	}

	migrations, err := loadMigrations("up")
	if err != nil {
		return 0, err
	}

	count := 0
	for _, m := range migrations {
		if applied[m.version] {
			continue
		}

		if err := applyMigration(db, m, true); err != nil {
			return count, err
		}
		count++
	}

	return count, nil
}

// MigrateDown rolls back applied migrations in descending version order.
// If steps <= 0, all applied migrations are rolled back.
func MigrateDown(db *sql.DB, steps int) (int, error) {
	if err := ensureSchemaMigrationsTable(db); err != nil {
		return 0, err
	}

	applied, err := appliedVersions(db)
	if err != nil {
		return 0, err
	}

	migrations, err := loadMigrations("down")
	if err != nil {
		return 0, err
	}

	count := 0
	for _, m := range migrations {
		if !applied[m.version] {
			continue
		}
		if steps > 0 && count >= steps {
			break
		}

		if err := applyMigration(db, m, false); err != nil {
			return count, err
		}
		count++
	}

	return count, nil
}

func ensureSchemaMigrationsTable(db *sql.DB) error {
	const query = `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version INTEGER PRIMARY KEY,
			name TEXT NOT NULL,
			applied_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		);`

	if _, err := db.Exec(query); err != nil {
		return eris.Wrap(err, "failed to create schema_migrations table")
	}

	return nil
}

func appliedVersions(db *sql.DB) (map[int]bool, error) {
	rows, err := db.Query(`SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, eris.Wrap(err, "failed to query applied migrations")
	}

	var closeErr error
	defer CloseRowsSafely(rows, &closeErr)

	applied := make(map[int]bool)
	for rows.Next() {
		var version int
		if scanErr := rows.Scan(&version); scanErr != nil {
			return nil, eris.Wrap(scanErr, "failed to scan migration version")
		}
		applied[version] = true
	}

	if closeErr != nil {
		return nil, closeErr
	}

	return applied, nil
}

func loadMigrations(direction string) ([]migration, error) {
	entries, err := fs.ReadDir(migrationsFS, migrationsDir)
	if err != nil {
		return nil, eris.Wrap(err, "failed to read embedded migrations directory")
	}

	suffix := fmt.Sprintf(".%s.sql", direction)
	var migrations []migration

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), suffix) {
			continue
		}

		base := strings.TrimSuffix(entry.Name(), suffix)
		versionStr, name, ok := strings.Cut(base, "_")
		if !ok || versionStr == "" || name == "" {
			return nil, eris.Errorf("invalid migration filename: %s", entry.Name())
		}

		version, parseErr := strconv.Atoi(versionStr)
		if parseErr != nil {
			return nil, eris.Wrapf(parseErr, "invalid migration version in %s", entry.Name())
		}

		migrations = append(migrations, migration{
			version: version,
			name:    name,
			path:    path.Join(migrationsDir, entry.Name()),
		})
	}

	sort.Slice(migrations, func(i, j int) bool {
		if direction == "down" {
			return migrations[i].version > migrations[j].version
		}
		return migrations[i].version < migrations[j].version
	})

	return migrations, nil
}

func applyMigration(db *sql.DB, m migration, up bool) error {
	content, err := fs.ReadFile(migrationsFS, m.path)
	if err != nil {
		return eris.Wrapf(err, "failed to read migration %s", m.path)
	}

	tx, err := db.Begin()
	if err != nil {
		return eris.Wrapf(err, "failed to begin transaction for migration %d", m.version)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	if _, err := tx.Exec(string(content)); err != nil {
		return eris.Wrapf(err, "failed to execute migration %s", m.path)
	}

	if up {
		if _, err := tx.Exec(
			`INSERT INTO schema_migrations (version, name) VALUES (?, ?)`,
			m.version,
			m.name,
		); err != nil {
			return eris.Wrapf(err, "failed to record migration %d", m.version)
		}
	} else {
		if _, err := tx.Exec(
			`DELETE FROM schema_migrations WHERE version = ?`,
			m.version,
		); err != nil {
			return eris.Wrapf(err, "failed to remove migration record %d", m.version)
		}
	}

	if err := tx.Commit(); err != nil {
		return eris.Wrapf(err, "failed to commit migration %d", m.version)
	}

	return nil
}
