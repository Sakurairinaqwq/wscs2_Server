package game

import (
	"errors"
	"math"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"wscs2/internal/storage"
)

func TestProfileConcurrentTutorialDeduplication(t *testing.T) {
	s, _ := newTestService(t)
	p := mustLogin(t, s, "profile-driver")
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := range 32 {
		id := uint32(i % 4)
		wg.Go(func() { _, err := s.SetTutorial(p.ID, id); errs <- err })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	after, err := s.Get(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Tutorials) != 4 {
		t.Fatalf("duplicate tutorial records: %v", after.Tutorials)
	}
	for i, id := range after.Tutorials {
		if id != uint32(i) {
			t.Fatalf("tutorials not canonical: %v", after.Tutorials)
		}
	}
	repeated, err := s.SetTutorial(p.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if repeated.Revision != after.Revision {
		t.Fatal("duplicate tutorial changed state")
	}
}

func TestProfileBoundariesAndGuideCannotRegress(t *testing.T) {
	s, _ := newTestService(t)
	p := mustLogin(t, s, "bounded-profile")
	icon, err := s.SetIcon(p.ID, MaxIconID)
	if err != nil || icon.Icon != MaxIconID {
		t.Fatalf("set icon: %+v %v", icon, err)
	}
	guide, err := s.SetGuideStep(p.ID, 5)
	if err != nil || guide.GuideStep != 5 {
		t.Fatalf("set guide: %+v %v", guide, err)
	}
	if _, err = s.SetGuideStep(p.ID, 4); !errors.Is(err, ErrProfileState) {
		t.Fatal("guide regressed")
	}
	if _, err = s.SetGuideStep(p.ID, math.MaxInt32+1); !errors.Is(err, ErrProfileState) {
		t.Fatal("oversize guide accepted")
	}
	if _, err = s.SetTutorial(p.ID, math.MaxInt32+1); !errors.Is(err, ErrProfileState) {
		t.Fatal("oversize tutorial accepted")
	}
	if _, err = s.SetIcon(p.ID, MaxIconID+1); !errors.Is(err, ErrProfileState) {
		t.Fatal("out-of-development-catalog icon accepted")
	}
	after, err := s.Get(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Icon != MaxIconID || after.GuideStep != 5 || after.Revision != guide.Revision {
		t.Fatal("rejected profile change was persisted")
	}
}

func TestProfileStateSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profile.db")
	db, err := storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s := New(db, DefaultRules())
	p := mustLogin(t, s, "persistent-profile")
	if _, err = s.SetIcon(p.ID, 3); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SetTutorial(p.ID, 17); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SetGuideStep(p.ID, 8); err != nil {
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
	after, err := s.Get(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Icon != 3 || after.GuideStep != 8 || len(after.Tutorials) != 1 || after.Tutorials[0] != 17 {
		t.Fatalf("profile lost on restart: %+v", after)
	}
}

func TestLegacySettlementInt32OverflowRollsBack(t *testing.T) {
	s, now := newTestService(t)
	rules := DefaultRules()
	rules.InitialCoin = math.MaxInt32 - 100
	s = New(s.db, rules)
	s.now = func() time.Time { return *now }
	p := mustLogin(t, s, "legacy-budget")
	race, err := s.StartRace(p.ID, "stage_bridge_random")
	if err != nil {
		t.Fatal(err)
	}
	before, err := s.Get(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	*now = now.Add(20 * time.Second)
	if _, err = s.FinishLegacyRace(p.ID, race.Ticket, 15000, true); !errors.Is(err, ErrRules) {
		t.Fatalf("int32 overflow did not fail: %v", err)
	}
	after, err := s.Get(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Coin != before.Coin || after.Exp != before.Exp || after.Revision != before.Revision || after.ActiveRace != before.ActiveRace {
		t.Fatalf("unencodable settlement mutated state: before=%+v after=%+v", before, after)
	}
	stored, err := s.GetLegacyRace(p.ID, race.LegacyID)
	if err != nil || stored.Result != nil {
		t.Fatalf("unencodable settlement stored receipt: %+v %v", stored, err)
	}
	// The 64-bit modern operation remains valid and can settle the same ticket.
	result, err := s.FinishRace(p.ID, race.Ticket, 15000, true)
	if err != nil || result.Player.Coin != p.Coin+300 {
		t.Fatalf("failed legacy attempt consumed race: %+v %v", result, err)
	}
}
