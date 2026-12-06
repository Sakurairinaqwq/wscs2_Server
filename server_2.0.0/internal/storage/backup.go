package storage

import (
	"fmt"
	"io"

	bolt "go.etcd.io/bbolt"
)

// Backup writes a consistent, restorable database snapshot. Request handlers
// may continue using the database during the copy. Long backups retain their
// read snapshot, so schedule them away from large write bursts.
func (db *DB) Backup(w io.Writer) error {
	return db.db.View(func(tx *bolt.Tx) error {
		writer := &backupWriter{target: w}
		if _, err := tx.WriteTo(writer); err != nil {
			// bbolt adds copy context using string formatting. Preserve the
			// original I/O error so callers can still use errors.Is/As.
			if writer.err != nil {
				return fmt.Errorf("storage: backup database: %w", writer.err)
			}
			return fmt.Errorf("storage: backup database: %w", err)
		}
		return nil
	})
}

type backupWriter struct {
	target io.Writer
	err    error
}

func (w *backupWriter) Write(p []byte) (int, error) {
	n, err := w.target.Write(p)
	if n != len(p) && err == nil {
		err = io.ErrShortWrite
	}
	if err != nil && w.err == nil {
		w.err = err
	}
	return n, err
}
