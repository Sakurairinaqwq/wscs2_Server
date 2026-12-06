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

func newTestService(t *testing.T) (*Service, *time.Time) {
	t.Helper()
	db, err := storage.Open(filepath.Join(t.TempDir(), "game.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	s := New(db, DefaultRules())
	s.now = func() time.Time { return now }
	return s, &now
}

func mustLogin(t *testing.T, s *Service, identity string) Player {
	t.Helper()
	p, err := s.Login(identity)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoginConcurrentIdentityIsSinglePlayer(t *testing.T) {
	s, _ := newTestService(t)
	const workers = 24
	ids := make(chan uint64, workers)
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			p, err := s.Login("TXYSDK:guest:one")
			if err != nil {
				errs <- err
				return
			}
			ids <- p.ID
		})
	}
	wg.Wait()
	close(ids)
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	var first uint64
	for id := range ids {
		if first == 0 {
			first = id
		}
		if id != first {
			t.Errorf("identity split into IDs %d and %d", first, id)
		}
	}
	if first == 0 {
		t.Fatal("no player created")
	}
	other := mustLogin(t, s, "TXYSDK:guest:two")
	if other.ID == first {
		t.Fatal("different identities share player")
	}
}

func TestPurchaseAtomicAndConcurrent(t *testing.T) {
	s, _ := newTestService(t)
	p := mustLogin(t, s, "buyer")
	const workers = 12
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Go(func() { _, err := s.BuyCar(p.ID, "370z"); errs <- err })
	}
	wg.Wait()
	close(errs)
	var successes int
	for err := range errs {
		if err == nil {
			successes++
		} else if !errors.Is(err, ErrCarOwned) {
			t.Error(err)
		}
	}
	if successes != 1 {
		t.Errorf("successful purchases = %d, want 1", successes)
	}
	after, err := s.Get(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Coin != p.Coin-5000 || len(after.Cars) != 2 {
		t.Fatalf("incorrect debit or ownership: %+v", after)
	}
	before := after
	if _, err = s.BuyCar(p.ID, "r8"); !errors.Is(err, ErrCoin) {
		t.Fatalf("insufficient balance: %v", err)
	}
	after, err = s.Get(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Coin != before.Coin || after.Revision != before.Revision {
		t.Fatal("failed purchase mutated player")
	}
	if _, err = s.SelectCar(p.ID, "r8"); !errors.Is(err, ErrCarNotOwned) {
		t.Fatal("selected unowned car")
	}
	if _, err = s.BuyCar(p.ID, "injected"); !errors.Is(err, ErrCarNotFound) {
		t.Fatal("purchased unknown car")
	}
}

func TestPurchaseWithInsufficientGemsDoesNotDebitCoin(t *testing.T) {
	s, _ := newTestService(t)
	rules := DefaultRules()
	rules.Cars["370z"] = CarRule{CoinPrice: 100, GemPrice: 1000, MaxLevel: 10}
	s = New(s.db, rules)
	p := mustLogin(t, s, "buyer-with-no-gems")
	if _, err := s.BuyCar(p.ID, "370z"); !errors.Is(err, ErrGem) {
		t.Fatalf("want gem error: %v", err)
	}
	after, err := s.Get(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Coin != p.Coin || after.Gem != p.Gem || after.Revision != p.Revision {
		t.Fatal("failed gem payment mutated player")
	}
}

func TestRaceServerRewardsAndIdempotentSettlement(t *testing.T) {
	s, now := newTestService(t)
	p := mustLogin(t, s, "driver")
	race, err := s.StartRace(p.ID, "stage_bridge_random")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.StartRace(p.ID, "stage_bridge_random"); !errors.Is(err, ErrRaceActive) {
		t.Fatalf("overlapping race: %v", err)
	}
	if _, err = s.FinishRace(p.ID, race.Ticket, 10000, true); !errors.Is(err, ErrRaceInvalid) {
		t.Fatal("instant finish accepted")
	}
	if _, err = s.FinishRace(p.ID, race.Ticket, 1, true); !errors.Is(err, ErrRaceInvalid) {
		t.Fatal("impossible duration accepted")
	}
	other := mustLogin(t, s, "another-driver")
	*now = now.Add(12 * time.Second)
	if _, err = s.FinishRace(other.ID, race.Ticket, 10000, true); !errors.Is(err, ErrRaceInvalid) {
		t.Fatal("foreign race accepted")
	}
	const workers = 16
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Go(func() {
			result, err := s.FinishRace(p.ID, race.Ticket, 10000, true)
			if err == nil && (result.Reward.Coin != 300 || result.Player.Coin != p.Coin+300) {
				errs <- errors.New("unexpected configured settlement reward")
				return
			}
			errs <- err
		})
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
	if after.Coin != p.Coin+300 || after.Exp != 40 || after.Energy != p.Energy-2 || after.ActiveRace != "" || after.StageBest[race.StageID] != 10000 {
		t.Fatalf("settlement not atomic or awarded more than once: %+v", after)
	}
}

func TestDailyAndSettlementRemainIdempotentAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "game.db")
	db, err := storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s := New(db, DefaultRules())
	now := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	p := mustLogin(t, s, "restart-driver")
	if _, err = s.ClaimDaily(p.ID); err != nil {
		t.Fatal(err)
	}
	race, err := s.StartRace(p.ID, "stage_bridge_random")
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(20 * time.Second)
	result, err := s.FinishRace(p.ID, race.Ticket, 15000, true)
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
	resolved, err := s.GetLegacyRace(p.ID, race.LegacyID)
	if err != nil || resolved.Ticket != race.Ticket {
		t.Fatalf("legacy game ID lost after restart: %+v %v", resolved, err)
	}
	if _, err = s.GetLegacyRace(p.ID+1, race.LegacyID); !errors.Is(err, ErrRaceInvalid) {
		t.Fatal("legacy game ID accepted for another player")
	}
	if _, err = s.ClaimDaily(p.ID); !errors.Is(err, ErrDailyClaimed) {
		t.Fatalf("claimed daily twice after restart: %v", err)
	}
	again, err := s.FinishRace(p.ID, race.Ticket, 15000, true)
	if err != nil {
		t.Fatal(err)
	}
	if again.Player.Coin != result.Player.Coin || again.Player.Revision != result.Player.Revision {
		t.Fatal("retry changed persisted settlement")
	}
	if _, err = s.FinishRace(p.ID, race.Ticket, 15001, true); !errors.Is(err, ErrRaceInvalid) {
		t.Fatal("restart allowed a changed settlement duration")
	}
	if _, err = s.FinishRace(p.ID, race.Ticket, 15000, false); !errors.Is(err, ErrRaceInvalid) {
		t.Fatal("restart allowed a changed settlement result")
	}
	logged := mustLogin(t, s, "restart-driver")
	if logged.ID != p.ID || logged.Coin != result.Player.Coin {
		t.Fatal("player did not survive restart")
	}
	now = now.Add(24 * time.Hour)
	if _, err = s.ClaimDaily(p.ID); err != nil {
		t.Fatalf("next day claim rejected: %v", err)
	}
}

func TestBooleanRaceRetriesRejectConflictsWithoutChangingReceipt(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		for _, won := range []bool{false, true} {
			t.Run(fmt.Sprintf("legacy_%v_won_%v", legacy, won), func(t *testing.T) {
				s, now := newTestService(t)
				p := mustLogin(t, s, "conflicting-retry")
				race, err := s.StartRace(p.ID, "stage_bridge_random")
				if err != nil {
					t.Fatal(err)
				}
				*now = now.Add(20 * time.Second)
				finish := s.FinishRace
				if legacy {
					finish = s.FinishLegacyRace
				}
				first, err := finish(p.ID, race.Ticket, 15000, won)
				if err != nil {
					t.Fatal(err)
				}
				before, _ := s.GetLegacyRace(p.ID, race.LegacyID)
				for _, conflict := range []struct {
					duration uint32
					won      bool
				}{{15001, won}, {15000, !won}} {
					if _, err := finish(p.ID, race.Ticket, conflict.duration, conflict.won); !errors.Is(err, ErrRaceInvalid) {
						t.Fatal("conflicting retry was accepted")
					}
				}
				again, err := finish(p.ID, race.Ticket, 15000, won)
				if err != nil || again.Player.Coin != first.Player.Coin || again.Player.Revision != first.Player.Revision {
					t.Fatal("matching retry no longer returns the original settlement")
				}
				after, _ := s.GetLegacyRace(p.ID, race.LegacyID)
				if !reflect.DeepEqual(before, after) {
					t.Fatal("retry rewrote persisted race history")
				}
			})
		}
	}
}

func TestLegacyCarMappingsRequireExplicitIDs(t *testing.T) {
	s, _ := newTestService(t)
	if _, ok := s.LegacyCarID("golfgti"); ok {
		t.Fatal("invented default legacy ID")
	}
	if _, ok := s.ResolveLegacyCar(1); ok {
		t.Fatal("invented reverse legacy mapping")
	}
	rules := DefaultRules()
	car := rules.Cars["golfgti"]
	car.LegacyID = 42
	rules.Cars["golfgti"] = car
	s = New(s.db, rules)
	if id, ok := s.LegacyCarID("golfgti"); !ok || id != 42 {
		t.Fatal("explicit legacy ID unavailable")
	}
	if id, ok := s.ResolveLegacyCar(42); !ok || id != "golfgti" {
		t.Fatal("explicit reverse mapping unavailable")
	}
	car = rules.Cars["camaro"]
	car.LegacyID = 42
	rules.Cars["camaro"] = car
	if err := rules.Validate(); err == nil {
		t.Fatal("duplicate legacy ID accepted")
	}
}

func TestUpgradeChargesConfiguredCostAndHonorsLimit(t *testing.T) {
	s, _ := newTestService(t)
	rules := DefaultRules()
	car := rules.Cars["golfgti"]
	car.MaxLevel = 3
	rules.Cars["golfgti"] = car
	s = New(s.db, rules)
	p := mustLogin(t, s, "upgrader")
	first, err := s.UpgradeCar(p.ID, "golfgti")
	if err != nil {
		t.Fatal(err)
	}
	if first.Coin != p.Coin-500 || first.Cars["golfgti"].Level != 2 {
		t.Fatalf("bad first upgrade: %+v", first)
	}
	second, err := s.UpgradeCar(p.ID, "golfgti")
	if err != nil {
		t.Fatal(err)
	}
	if second.Coin != first.Coin-750 || second.Cars["golfgti"].Level != 3 {
		t.Fatalf("bad second upgrade: %+v", second)
	}
	if _, err = s.UpgradeCar(p.ID, "golfgti"); !errors.Is(err, ErrUpgradeMax) {
		t.Fatal("max-level upgrade accepted")
	}
	got, err := s.Get(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Coin != second.Coin || got.Revision != second.Revision {
		t.Fatal("max-level upgrade mutated state")
	}
}

func TestEnergyRegenerationPreservesRemainder(t *testing.T) {
	s, now := newTestService(t)
	p := mustLogin(t, s, "energy-driver")
	race, err := s.StartRace(p.ID, "stage_bridge_random")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AbortRace(p.ID, race.Ticket); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(299 * time.Second)
	got, _ := s.Get(p.ID)
	if got.Energy != 18 {
		t.Fatalf("early regeneration: %d", got.Energy)
	}
	*now = now.Add(2 * time.Second)
	got, _ = s.Get(p.ID)
	if got.Energy != 19 {
		t.Fatalf("first regeneration: %d", got.Energy)
	}
	if _, err = s.Rename(p.ID, "保持余秒"); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(299 * time.Second)
	got, _ = s.Get(p.ID)
	if got.Energy != 20 {
		t.Fatalf("lost regeneration remainder: %d", got.Energy)
	}
}

func TestAbortedAndExpiredRaceCannotPay(t *testing.T) {
	s, now := newTestService(t)
	p := mustLogin(t, s, "abort-driver")
	race, err := s.StartRace(p.ID, "stage_bridge_random")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AbortRace(p.ID, race.Ticket); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(20 * time.Second)
	if _, err = s.FinishRace(p.ID, race.Ticket, 10000, true); !errors.Is(err, ErrRaceInvalid) {
		t.Fatal("aborted race paid")
	}
	race, err = s.StartRace(p.ID, "stage_bridge_random")
	if err != nil {
		t.Fatal(err)
	}
	*now = now.Add(31 * time.Minute)
	if _, err = s.FinishRace(p.ID, race.Ticket, 10000, true); !errors.Is(err, ErrRaceInvalid) {
		t.Fatal("expired race paid")
	}
	if _, err = s.StartRace(p.ID, "stage_bridge_random"); err != nil {
		t.Fatalf("expired race blocks next race: %v", err)
	}
}

func TestInputAndRuleValidation(t *testing.T) {
	s, _ := newTestService(t)
	for _, identity := range []string{"", " \t", "evil\nidentity", string([]byte{0xff})} {
		if _, err := s.Login(identity); !errors.Is(err, ErrIdentity) {
			t.Fatalf("identity %q accepted: %v", identity, err)
		}
	}
	p := mustLogin(t, s, "names")
	for _, name := range []string{"", " \t", "ab\x00cd", "一二三四五六七八九十一二三四五六七"} {
		if _, err := s.Rename(p.ID, name); !errors.Is(err, ErrName) {
			t.Fatalf("name %q accepted: %v", name, err)
		}
	}
	if _, err := s.Rename(p.ID, "新车手"); err != nil {
		t.Fatal(err)
	}
	rules := DefaultRules()
	delete(rules.Cars, rules.StarterCar)
	bad := New(s.db, rules)
	if _, err := bad.Login("bad-rules"); !errors.Is(err, ErrRules) {
		t.Fatal("invalid rules accepted")
	}
}
