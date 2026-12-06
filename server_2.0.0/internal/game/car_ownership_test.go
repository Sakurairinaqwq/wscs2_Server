package game

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"wscs2/internal/storage"
)

func assertCarOwnership(t *testing.T, s *Service, uid uint64, total uint32, models ...CarOwnerCount) {
	t.Helper()
	got, err := s.ReadCarOwnership(uid)
	if err != nil {
		t.Fatal(err)
	}
	want := CarOwnership{TotalPlayers: total, Models: models}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ownership = %+v, want %+v", got, want)
	}
}

func ownershipSnapshot(t *testing.T, db *storage.DB) (uint64, map[string]string) {
	t.Helper()
	var revision uint64
	players := make(map[string]string)
	if err := db.View(func(tx *storage.Tx) error {
		revision = tx.Revision()
		return tx.ForEach(playersBucket, func(key string, raw []byte) error {
			players[key] = string(raw)
			return nil
		})
	}); err != nil {
		t.Fatal(err)
	}
	return revision, players
}

func TestCarOwnershipUsesPopulationAndReflectsCommittedOwnership(t *testing.T) {
	s, now := newTestService(t)
	first := mustLogin(t, s, "owners-first")
	second := mustLogin(t, s, "owners-second")
	assertCarOwnership(t, s, first.ID, 2, CarOwnerCount{"golfgti", 2})
	if _, err := s.BuyCar(first.ID, "370z"); err != nil {
		t.Fatal(err)
	}
	assertCarOwnership(t, s, second.ID, 2, CarOwnerCount{"370z", 1}, CarOwnerCount{"golfgti", 2})
	if _, err := s.SelectCar(first.ID, "370z"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpgradeCar(first.ID, "370z"); err != nil {
		t.Fatal(err)
	}
	assertCarOwnership(t, s, first.ID, 2, CarOwnerCount{"370z", 1}, CarOwnerCount{"golfgti", 2})

	// A read must not persist energy regeneration or alter any player field.
	if err := s.db.Update(func(tx *storage.Tx) error {
		p, err := loadPlayer(tx, first.ID)
		if err != nil {
			return err
		}
		p.Energy = 1
		return tx.Put(playersBucket, playerKey(first.ID), p)
	}); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Hour)
	beforeRevision, beforePlayers := ownershipSnapshot(t, s.db)
	for range 64 {
		assertCarOwnership(t, s, first.ID, 2, CarOwnerCount{"370z", 1}, CarOwnerCount{"golfgti", 2})
	}
	afterRevision, afterPlayers := ownershipSnapshot(t, s.db)
	if beforeRevision != afterRevision || !reflect.DeepEqual(beforePlayers, afterPlayers) {
		t.Fatal("ownership reads changed the database or player state")
	}
	state, err := s.ReadCarOwnership(first.ID)
	if err != nil {
		t.Fatal(err)
	}
	state.Models[0] = CarOwnerCount{"forged-model", 9000}
	assertCarOwnership(t, s, first.ID, 2, CarOwnerCount{"370z", 1}, CarOwnerCount{"golfgti", 2})
	third := mustLogin(t, s, "owners-third")
	if third.ID != second.ID+1 {
		t.Fatal("ownership reads consumed a player ID")
	}
	assertCarOwnership(t, s, third.ID, 3, CarOwnerCount{"370z", 1}, CarOwnerCount{"golfgti", 3})
}

func TestCarOwnershipRejectsMissingAndCorruptPlayers(t *testing.T) {
	for _, corruption := range []string{"player-id", "empty-cars", "unknown-car", "car-id", "json-shape"} {
		t.Run(corruption, func(t *testing.T) {
			s, _ := newTestService(t)
			first := mustLogin(t, s, "valid-requester")
			other := mustLogin(t, s, "corrupt-owner")
			assertCarOwnership(t, s, first.ID, 2, CarOwnerCount{"golfgti", 2})
			if err := s.db.Update(func(tx *storage.Tx) error {
				p := other
				switch corruption {
				case "player-id":
					p.ID = first.ID
				case "empty-cars":
					p.Cars = nil
				case "unknown-car":
					p.Cars = map[string]Car{"injected": {ID: "injected"}}
				case "car-id":
					p.Cars = map[string]Car{"golfgti": {ID: "370z"}}
				case "json-shape":
					return tx.Put(playersBucket, playerKey(other.ID), "not a player object")
				}
				return tx.Put(playersBucket, playerKey(other.ID), p)
			}); err != nil {
				t.Fatal(err)
			}
			state, err := s.ReadCarOwnership(first.ID)
			if err == nil || !reflect.DeepEqual(state, CarOwnership{}) {
				t.Fatalf("corrupt persisted owner produced a partial/false success: %+v, %v", state, err)
			}
		})
	}
	s, _ := newTestService(t)
	first := mustLogin(t, s, "missing-owner-check")
	assertCarOwnership(t, s, first.ID, 1, CarOwnerCount{"golfgti", 1})
	for _, uid := range []uint64{0, first.ID + 1} {
		if _, err := s.ReadCarOwnership(uid); !errors.Is(err, ErrPlayerNotFound) {
			t.Fatalf("missing player %d: %v", uid, err)
		}
	}
}

func TestCarOwnershipSurvivesDatabaseReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ownership.db")
	db, err := storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	rules := DefaultRules()
	s := New(db, rules)
	first := mustLogin(t, s, "persistent-owner-one")
	mustLogin(t, s, "persistent-owner-two")
	if _, err := s.BuyCar(first.ID, "370z"); err != nil {
		t.Fatal(err)
	}
	assertCarOwnership(t, s, first.ID, 2, CarOwnerCount{"370z", 1}, CarOwnerCount{"golfgti", 2})
	beforeRevision, beforePlayers := ownershipSnapshot(t, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	assertCarOwnership(t, New(reopened, rules), first.ID, 2, CarOwnerCount{"370z", 1}, CarOwnerCount{"golfgti", 2})
	afterRevision, afterPlayers := ownershipSnapshot(t, reopened)
	if beforeRevision != afterRevision || !reflect.DeepEqual(beforePlayers, afterPlayers) {
		t.Fatal("ownership read after reopen changed persistent state")
	}
}

func TestCarOwnershipConcurrentReadsUseConsistentSnapshots(t *testing.T) {
	s, _ := newTestService(t)
	first := mustLogin(t, s, "snapshot-reader")
	errs := make(chan error, 8)
	var wg sync.WaitGroup
	wg.Go(func() {
		for n := range 16 {
			p, err := s.Login(fmt.Sprintf("snapshot-owner-%d", n))
			if err == nil {
				_, err = s.BuyCar(p.ID, "370z")
			}
			if err != nil {
				errs <- err
				return
			}
		}
	})
	for range 6 {
		wg.Go(func() {
			for range 32 {
				state, err := s.ReadCarOwnership(first.ID)
				if err != nil {
					errs <- err
					return
				}
				counts := make(map[string]uint32)
				for _, model := range state.Models {
					counts[model.CarID] = model.Owners
				}
				if counts["golfgti"] != state.TotalPlayers || counts["370z"] >= state.TotalPlayers {
					errs <- fmt.Errorf("mixed ownership snapshot: %+v", state)
					return
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	assertCarOwnership(t, s, first.ID, 17, CarOwnerCount{"370z", 16}, CarOwnerCount{"golfgti", 17})
}
