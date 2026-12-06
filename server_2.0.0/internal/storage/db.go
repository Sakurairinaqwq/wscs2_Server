// Package storage provides durable JSON documents over bbolt transactions.
// A single database may be shared by concurrent request handlers. Writers are
// serialized by bbolt; readers use consistent snapshots without blocking writers.
package storage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	bolt "go.etcd.io/bbolt"
)

// ErrNotFound means that a document or its bucket does not exist.
var ErrNotFound = errors.New("storage: document not found")

// DB owns the persistent database and must be closed during server shutdown.
type DB struct {
	db *bolt.DB
}

// Open creates the parent directory and opens a database with synchronous,
// durable commits. A bounded file-lock timeout prevents an accidental second
// server instance from hanging indefinitely.
func Open(path string) (*DB, error) {
	if path == "" {
		return nil, errors.New("storage: database path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("storage: create database directory: %w", err)
	}
	db, err := bolt.Open(path, 0o600, &bolt.Options{
		Timeout:      3 * time.Second,
		FreelistType: bolt.FreelistMapType,
	})
	if err != nil {
		return nil, fmt.Errorf("storage: open database: %w", err)
	}
	return &DB{db: db}, nil
}

// Close waits for active transactions, flushes data, and releases the file lock.
func (db *DB) Close() error {
	if err := db.db.Close(); err != nil {
		return fmt.Errorf("storage: close database: %w", err)
	}
	return nil
}

// View calls fn with a consistent read-only snapshot. The transaction must not
// escape the callback. Do not nest an Update inside a View on the same database.
func (db *DB) View(fn func(*Tx) error) error {
	return db.db.View(func(tx *bolt.Tx) error { return fn(&Tx{tx: tx}) })
}

// Update atomically commits every mutation made by fn, or rolls all of them
// back if fn returns an error. Do not nest transactions on the same database.
func (db *DB) Update(fn func(*Tx) error) error {
	return db.db.Update(func(tx *bolt.Tx) error { return fn(&Tx{tx: tx}) })
}

// Stats returns counters suitable for metrics and operational diagnostics.
func (db *DB) Stats() bolt.Stats { return db.db.Stats() }

// Health reports whether the database can open a read transaction. It is cheap
// enough for readiness checks; Check performs the slower full integrity scan.
func (db *DB) Health() error {
	return db.db.View(func(*bolt.Tx) error { return nil })
}

// Check verifies page reachability and freelist consistency in a read snapshot.
// It is intended for maintenance, not for per-request health probes.
func (db *DB) Check() error {
	return db.db.View(func(tx *bolt.Tx) error {
		var failures []error
		for err := range tx.Check() {
			failures = append(failures, err)
		}
		return errors.Join(failures...)
	})
}
