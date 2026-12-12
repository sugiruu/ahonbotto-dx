// Package storage provides the legacy SQLite repositories for Markov and media.
package storage

import (
	"database/sql"
	_ "embed"
	"net/url"
	"os"
	"path/filepath"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

//go:embed schema.sql
var schema string

// DefaultPath is the original bot's database path relative to the working directory.
const DefaultPath = "runtime/db/sqlite.db"

// Store serializes SQLite access for the Markov and audio cache repositories.
type Store struct {
	db     *sql.DB
	orm    *gorm.DB
	worker worker
}

// Open creates missing directories and schema objects without migrating existing data.
func Open(path string) (*Store, error) {
	dsn := ":memory:"
	if path != ":memory:" {
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		if err = os.MkdirAll(filepath.Dir(abs), 0700); err != nil {
			return nil, err
		}
		dsn = (&url.URL{Scheme: "file", Path: abs}).String()
	}
	db, err := sql.Open("sqlite3", dsn+"?_foreign_keys=on&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	// Serialize writers and keep in-memory connections on a single database.
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	// Keep schema ownership in schema.sql. GORM never infers migrations or
	// logs SQL with message contents. Multi-step writes use explicit transactions.
	orm, err := gorm.Open(sqlite.Dialector{Conn: db}, &gorm.Config{
		Logger: logger.Discard, SkipDefaultTransaction: true,
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{db: db, orm: orm}
	s.worker.start()
	return s, nil
}

// Close stops accepting jobs and drains the queue before releasing SQLite.
func (s *Store) Close() error {
	s.worker.stop()
	return s.db.Close()
}
