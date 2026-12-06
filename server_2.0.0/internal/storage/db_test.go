package storage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	bolt "go.etcd.io/bbolt"
)

type playerDocument struct {
	ID    uint64 `json:"id"`
	Coins int64  `json:"coins"`
	Name  string `json:"name"`
}

func openTestDB(t *testing.T) (*DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "nested", "game.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, path
}

func TestTransactionRollbackAndSequencePersistence(t *testing.T) {
	db, path := openTestDB(t)
	want := playerDocument{ID: 1, Coins: 9007199254740993, Name: "车手"}
	if err := db.Update(func(tx *Tx) error {
		id, err := tx.NextID("players")
		if err != nil {
			return err
		}
		if id != want.ID {
			return fmt.Errorf("first ID = %d, want %d", id, want.ID)
		}
		return tx.Put("players", "1", want)
	}); err != nil {
		t.Fatal(err)
	}
	abort := errors.New("abort purchase")
	if err := db.Update(func(tx *Tx) error {
		if _, err := tx.NextID("players"); err != nil {
			return err
		}
		if err := tx.Put("players", "1", playerDocument{ID: 1, Coins: 0}); err != nil {
			return err
		}
		if err := tx.Put("inventory", "1", []string{"car"}); err != nil {
			return err
		}
		return abort
	}); !errors.Is(err, abort) {
		t.Fatalf("rollback error = %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err := reopened.View(func(tx *Tx) error {
		var got playerDocument
		if err := tx.Get("players", "1", &got); err != nil {
			return err
		}
		if got != want {
			return fmt.Errorf("persisted player = %+v, want %+v", got, want)
		}
		var inventory []string
		if err := tx.Get("inventory", "1", &inventory); !errors.Is(err, ErrNotFound) {
			return fmt.Errorf("rolled-back inventory error = %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Update(func(tx *Tx) error {
		id, err := tx.NextID("players")
		if err != nil {
			return err
		}
		if id != 2 {
			return fmt.Errorf("ID after restart and rollback = %d, want 2", id)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Check(); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentAtomicUpdates(t *testing.T) {
	db, _ := openTestDB(t)
	if err := db.Update(func(tx *Tx) error { return tx.Put("players", "1", playerDocument{ID: 1}) }); err != nil {
		t.Fatal(err)
	}
	const workers, iterations = 12, 12
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range iterations {
				if err := db.Update(func(tx *Tx) error {
					var p playerDocument
					if err := tx.Get("players", "1", &p); err != nil {
						return err
					}
					p.Coins++
					return tx.Put("players", "1", p)
				}); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if err := db.View(func(tx *Tx) error {
		var p playerDocument
		if err := tx.Get("players", "1", &p); err != nil {
			return err
		}
		if p.Coins != workers*iterations {
			return fmt.Errorf("lost update: coins = %d, want %d", p.Coins, workers*iterations)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestMissingReadsDoNotCreateBucketsAndReadOnlyWritesFail(t *testing.T) {
	db, _ := openTestDB(t)
	if err := db.View(func(tx *Tx) error {
		var p playerDocument
		if err := tx.Get("missing", "key", &p); !errors.Is(err, ErrNotFound) {
			return fmt.Errorf("missing document error = %v", err)
		}
		if err := tx.ForEach("missing", func(string, []byte) error {
			return errors.New("callback called for absent bucket")
		}); err != nil {
			return err
		}
		if err := tx.Put("missing", "key", p); !errors.Is(err, bolt.ErrTxNotWritable) {
			return fmt.Errorf("read-only Put error = %v", err)
		}
		if err := tx.Delete("missing", "key"); !errors.Is(err, bolt.ErrTxNotWritable) {
			return fmt.Errorf("read-only Delete error = %v", err)
		}
		if _, err := tx.NextID("missing"); !errors.Is(err, bolt.ErrTxNotWritable) {
			return fmt.Errorf("read-only NextID error = %v", err)
		}
		if tx.tx.Bucket([]byte("missing")) != nil {
			return errors.New("read created missing bucket")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestForEachCopiesDocumentsAndStopsOnError(t *testing.T) {
	db, _ := openTestDB(t)
	if err := db.Update(func(tx *Tx) error {
		for _, key := range []string{"b", "a"} {
			if err := tx.Put("players", key, playerDocument{Name: key}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var keys []string
	var retained [][]byte
	if err := db.View(func(tx *Tx) error {
		return tx.ForEach("players", func(key string, raw []byte) error {
			keys = append(keys, key)
			retained = append(retained, raw)
			return nil
		})
	}); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 || keys[0] != "a" || keys[1] != "b" {
		t.Fatalf("iteration order = %v", keys)
	}
	retained[0][0] = 'x'
	if err := db.View(func(tx *Tx) error {
		var p playerDocument
		return tx.Get("players", "a", &p)
	}); err != nil {
		t.Fatalf("caller mutation affected stored document: %v", err)
	}
	stop := errors.New("stop iteration")
	visits := 0
	if err := db.View(func(tx *Tx) error {
		return tx.ForEach("players", func(string, []byte) error { visits++; return stop })
	}); !errors.Is(err, stop) || visits != 1 {
		t.Fatalf("iteration error = %v, visits = %d", err, visits)
	}
}

func TestBackupRestoresDocumentsAndSequences(t *testing.T) {
	db, _ := openTestDB(t)
	want := playerDocument{ID: 1, Coins: 12345, Name: "备份车手"}
	if err := db.Update(func(tx *Tx) error {
		if _, err := tx.NextID("players"); err != nil {
			return err
		}
		return tx.Put("players", "1", want)
	}); err != nil {
		t.Fatal(err)
	}
	var snapshot bytes.Buffer
	if err := db.Backup(&snapshot); err != nil {
		t.Fatal(err)
	}
	if err := db.Update(func(tx *Tx) error { return tx.Delete("players", "1") }); err != nil {
		t.Fatal(err)
	}
	restorePath := filepath.Join(t.TempDir(), "restored.db")
	if err := os.WriteFile(restorePath, snapshot.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	restored, err := Open(restorePath)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if err := restored.Check(); err != nil {
		t.Fatal(err)
	}
	if err := restored.Update(func(tx *Tx) error {
		var got playerDocument
		if err := tx.Get("players", "1", &got); err != nil {
			return err
		}
		if got != want {
			return fmt.Errorf("restored = %+v, want %+v", got, want)
		}
		id, err := tx.NextID("players")
		if err != nil {
			return err
		}
		if id != 2 {
			return fmt.Errorf("restored sequence = %d, want 2", id)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

func TestBackupPropagatesWriterFailure(t *testing.T) {
	db, _ := openTestDB(t)
	failure := errors.New("disk full")
	if err := db.Backup(failingWriter{err: failure}); !errors.Is(err, failure) {
		t.Fatalf("backup error = %v", err)
	}
}

func TestInvalidJSONAndDelete(t *testing.T) {
	db, _ := openTestDB(t)
	if err := db.Update(func(tx *Tx) error {
		if err := tx.Put("bad", "value", make(chan int)); err == nil {
			return errors.New("unsupported value accepted")
		}
		if tx.tx.Bucket([]byte("bad")) != nil {
			return errors.New("marshal failure created bucket")
		}
		if err := tx.Delete("missing", "key"); err != nil {
			return err
		}
		if err := tx.Put("players", "1", playerDocument{ID: 1}); err != nil {
			return err
		}
		return tx.Delete("players", "1")
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.View(func(tx *Tx) error {
		var p json.RawMessage
		if err := tx.Get("players", "1", &p); !errors.Is(err, ErrNotFound) {
			return fmt.Errorf("deleted document error = %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestHealthDetectsClosedDatabase(t *testing.T) {
	db, _ := openTestDB(t)
	if err := db.Health(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.Health(); !errors.Is(err, bolt.ErrDatabaseNotOpen) {
		t.Fatalf("closed health error = %v", err)
	}
}
