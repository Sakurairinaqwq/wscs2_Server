package game

import (
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wscs2/internal/storage"
)

func TestDisabledFastStageDailyStateIsPersistentAndHasNoEconomyEffect(t *testing.T) {
	s, now := newTestService(t)
	p := mustLogin(t, s, "fast-disabled-owner")
	other := mustLogin(t, s, "fast-disabled-other")
	definition := strings.Repeat("a", 64)
	first, err := s.ReadDisabledFastStage(p.ID, definition)
	if err != nil || !first.Disabled || first.UsedToday != 0 || first.PurchasedToday != 0 || first.Remaining != 0 || first.DayUTC != now.UTC().Format("2006-01-02") {
		t.Fatalf("invalid disabled daily state: %+v %v", first, err)
	}
	second, err := s.ReadDisabledFastStage(other.ID, definition)
	if err != nil || second.PlayerID != other.ID {
		t.Fatal("daily state was not isolated by player")
	}
	*now = now.Add(time.Hour)
	again, err := s.ReadDisabledFastStage(p.ID, definition)
	if err != nil || again.InitializedAt != first.InitializedAt || again.UpdatedAt != first.UpdatedAt {
		t.Fatal("same-day read rewrote state")
	}
	*now = now.Add(24 * time.Hour)
	next, err := s.ReadDisabledFastStage(p.ID, definition)
	if err != nil || next.DayUTC == first.DayUTC || next.InitializedAt != first.InitializedAt || next.Remaining != 0 {
		t.Fatal("daily rollover created quota or lost original initialization")
	}
	after, _ := s.Get(p.ID)
	if after.Coin != p.Coin || after.Gem != p.Gem || after.Energy != p.Energy || after.Revision != p.Revision {
		t.Fatal("disabled fast-stage read mutated player")
	}
}

func TestDisabledFastStageConcurrentRetryAndDatabaseReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fast.db")
	db, err := storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s := New(db, DefaultRules())
	p := mustLogin(t, s, "fast-reopen")
	definition := strings.Repeat("b", 64)
	const workers = 16
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Go(func() { _, err := s.ReadDisabledFastStage(p.ID, definition); errs <- err })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	before, err := s.ReadDisabledFastStage(p.ID, definition)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s = New(db, DefaultRules())
	after, err := s.ReadDisabledFastStage(p.ID, definition)
	if err != nil || after.DayUTC != before.DayUTC || after.InitializedAt != before.InitializedAt || after.UpdatedAt != before.UpdatedAt {
		t.Fatalf("daily state changed after reopen: %+v %v", after, err)
	}
}

func TestDisabledFastStageFailsClosedOnMissingOrConflictingPolicy(t *testing.T) {
	s, _ := newTestService(t)
	p := mustLogin(t, s, "fast-policy")
	for _, definition := range []string{"", "anything", strings.Repeat("z", 64)} {
		if _, err := s.ReadDisabledFastStage(p.ID, definition); !errors.Is(err, ErrRules) {
			t.Fatal("invalid/missing fast policy accepted")
		}
	}
	definition := strings.Repeat("c", 64)
	if _, err := s.ReadDisabledFastStage(p.ID+100, definition); !errors.Is(err, ErrPlayerNotFound) {
		t.Fatal("daily state created for non-player")
	}
	if _, err := s.ReadDisabledFastStage(p.ID, definition); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadDisabledFastStage(p.ID, strings.Repeat("d", 64)); !errors.Is(err, ErrRules) {
		t.Fatal("changed fast policy silently reset state")
	}
	if err := s.db.Update(func(tx *storage.Tx) error {
		var state FastStageState
		if err := tx.Get(fastStageBucket, playerKey(p.ID), &state); err != nil {
			return err
		}
		state.Remaining = 1
		return tx.Put(fastStageBucket, playerKey(p.ID), state)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadDisabledFastStage(p.ID, definition); !errors.Is(err, ErrRules) {
		t.Fatal("disabled policy concealed nonzero stored quota")
	}
}
