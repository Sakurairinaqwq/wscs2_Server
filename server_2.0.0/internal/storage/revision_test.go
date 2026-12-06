package storage

import (
	"errors"
	"testing"
)

func TestRevisionChangesOnlyAfterCommittedWrites(t *testing.T) {
	db, _ := openTestDB(t)
	read := func() uint64 {
		t.Helper()
		var revision uint64
		if err := db.View(func(tx *Tx) error { revision = tx.Revision(); return nil }); err != nil {
			t.Fatal(err)
		}
		return revision
	}
	initial := read()
	if read() != initial {
		t.Fatal("read advanced the database revision")
	}
	abort := errors.New("abort ownership change")
	if err := db.Update(func(tx *Tx) error {
		if err := tx.Put("players", "one", playerDocument{ID: 1}); err != nil {
			return err
		}
		return abort
	}); !errors.Is(err, abort) {
		t.Fatal(err)
	}
	if read() != initial {
		t.Fatal("rolled-back write advanced the committed revision")
	}
	if err := db.Update(func(tx *Tx) error { return tx.Put("players", "one", playerDocument{ID: 1}) }); err != nil {
		t.Fatal(err)
	}
	if got := read(); got <= initial || read() != got {
		t.Fatalf("committed revision = %d, initial %d", got, initial)
	}
}
