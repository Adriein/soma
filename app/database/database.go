// Package database
package database

import (
	"database/sql"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/adriein/soma/app/pkg/constants"
	"github.com/rotisserie/eris"
)

func New() *sql.DB {
	dbPath := os.Getenv(constants.SQLitePath)

	if dbPath == "" {
		dbPath = "./soma.db"
	}

	if dir := filepath.Dir(dbPath); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			log.Fatal(err.Error())
		}
	}

	dsn := fmt.Sprintf(
		"file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)",
		dbPath,
	)

	database, dbConnErr := sql.Open("sqlite", dsn)
	if dbConnErr != nil {
		log.Fatal(dbConnErr.Error())
	}

	// Safe baseline for a single *sql.DB handle; test higher read concurrency if needed.
	database.SetMaxOpenConns(1)
	database.SetMaxIdleConns(1)

	if pingErr := database.Ping(); pingErr != nil {
		log.Fatal(pingErr.Error())
	}

	return database
}

func CloseRowsSafely(rows *sql.Rows, err *error) {
	if rowsErr := rows.Close(); rowsErr != nil && *err == nil {
		*err = eris.Wrap(rowsErr, "Failed to close rows")
	}
	if streamErr := rows.Err(); streamErr != nil && *err == nil {
		*err = eris.Wrap(streamErr, "Database stream cut off")
	}
}
