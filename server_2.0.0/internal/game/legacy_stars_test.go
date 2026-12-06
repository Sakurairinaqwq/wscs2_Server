package game

import (
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"testing"
	"time"

	"wscs2/internal/storage"
)

func TestLegacyFinishAcceptsExactStarsAndKeepsMillisecondChecks(t *testing.T) {
	for _, stars := range []uint32{0, 1, 2, 3} {
		t.Run(fmt.Sprintf("stars_%d", stars), func(t *testing.T) {
			s, now := newTestService(t)
			p := mustLogin(t, s, "exact-stars")
			race, err := s.StartRace(p.ID, "stage_bridge_random")
			if err != nil {
				t.Fatal(err)
			}
			*now = now.Add(120 * time.Second)
			// 1:40.23 in the APK is 100230 milliseconds, not 100 seconds or
			// a changed server-side threshold. All existing limits stay active.
			result, err := s.FinishLegacyRaceStars(p.ID, race.Ticket, 100230, stars)
			if err != nil || result.DurationMS != 100230 || result.Won != (stars != 0) {
				t.Fatalf("exact star result failed: %+v %v", result, err)
			}
			wantCoin := p.Coin
			if stars != 0 {
				wantCoin += 300
			}
			if result.Player.Coin != wantCoin {
				t.Fatal("stars changed configured payout or failure paid a win reward")
			}
			stored, err := s.GetLegacyRace(p.ID, race.LegacyID)
			if err != nil || stored.Result == nil || stored.Result.LegacyStars == nil || *stored.Result.LegacyStars != stars {
				t.Fatalf("original stars not persisted: %+v %v", stored.Result, err)
			}
			again, err := s.FinishLegacyRaceStars(p.ID, race.Ticket, 100230, stars)
			if err != nil || again.Player.Coin != wantCoin || again.Player.Revision != result.Player.Revision {
				t.Fatal("same-star retry paid again")
			}
			conflict := uint32(3)
			if stars == 3 {
				conflict = 2
			}
			if _, err = s.FinishLegacyRaceStars(p.ID, race.Ticket, 100230, conflict); !errors.Is(err, ErrRaceInvalid) {
				t.Fatal("different-star retry accepted")
			}
			if _, err = s.FinishLegacyRaceStars(p.ID, race.Ticket, 100231, stars); !errors.Is(err, ErrRaceInvalid) {
				t.Fatal("different-duration retry accepted")
			}
		})
	}
}

func TestLegacyFinishRejectsOutOfRangeStarsWithoutConsumingRace(t *testing.T) {
	s, now := newTestService(t)
	p := mustLogin(t, s, "invalid-stars")
	race, err := s.StartRace(p.ID, "stage_bridge_random")
	if err != nil {
		t.Fatal(err)
	}
	*now = now.Add(20 * time.Second)
	for _, stars := range []uint32{4, math.MaxUint32} {
		if _, err = s.FinishLegacyRaceStars(p.ID, race.Ticket, 15000, stars); !errors.Is(err, ErrRaceInvalid) {
			t.Fatalf("invalid star value %d accepted", stars)
		}
	}
	stored, _ := s.GetLegacyRace(p.ID, race.LegacyID)
	if stored.Result != nil {
		t.Fatal("invalid star request consumed race")
	}
	if _, err = s.FinishLegacyRaceStars(p.ID, race.Ticket, 15000, 3); err != nil {
		t.Fatal("valid result could not follow rejected star values")
	}
}

func TestLegacyStarsPersistAcrossReopenAndOldReceiptsRemainUnchanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-stars.db")
	db, err := storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s := New(db, DefaultRules())
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	p := mustLogin(t, s, "star-reopen")
	race, err := s.StartRace(p.ID, "stage_bridge_random")
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(20 * time.Second)
	first, err := s.FinishLegacyRaceStars(p.ID, race.Ticket, 15000, 3)
	if err != nil {
		t.Fatal(err)
	}
	old, err := s.StartRace(p.ID, "stage_bridge_random")
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(20 * time.Second)
	// The modern development API remains boolean and produces no invented
	// original legacy star value. Treat this as an older compatible receipt.
	modern, err := s.FinishRace(p.ID, old.Ticket, 15000, true)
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
	s.now = func() time.Time { return now }
	again, err := s.FinishLegacyRaceStars(p.ID, race.Ticket, 15000, 3)
	if err != nil || again.Player.Coin != modern.Player.Coin {
		t.Fatalf("persisted exact-star retry failed: %+v %v", again, err)
	}
	if _, err = s.FinishLegacyRaceStars(p.ID, race.Ticket, 15000, 2); !errors.Is(err, ErrRaceInvalid) {
		t.Fatal("reopen lost original stars")
	}
	if _, err = s.FinishLegacyRaceStars(p.ID, old.Ticket, 15000, 1); !errors.Is(err, ErrRaceInvalid) {
		t.Fatal("old boolean receipt was silently assigned legacy stars")
	}
	stored, err := s.GetLegacyRace(p.ID, old.LegacyID)
	if err != nil || stored.Result == nil || stored.Result.LegacyStars != nil {
		t.Fatal("old receipt was modified by rejected retry")
	}
	after, _ := s.Get(p.ID)
	if after.Coin != modern.Player.Coin || after.Coin != first.Player.Coin+300 {
		t.Fatal("reopen/rejected old receipt awarded extra coins")
	}
	if _, err = s.FinishRace(p.ID, old.Ticket, 15000, true); err != nil {
		t.Fatal("boolean development API compatibility lost")
	}
}
