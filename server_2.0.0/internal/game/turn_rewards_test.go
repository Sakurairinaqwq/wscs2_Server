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

func turnRules() Rules {
	rules := DefaultRules()
	car := rules.Cars[rules.StarterCar]
	car.LegacyID = 1001
	rules.Cars[rules.StarterCar] = car
	stage := rules.Stages["stage_bridge_random"]
	stage.TurnRewards = []TurnRewardRule{{Reward: Reward{Coin: 100}}, {Reward: Reward{Coin: 100}}, {Reward: Reward{Coin: 100}}}
	rules.Stages["stage_bridge_random"] = stage
	return rules
}

func newTurnTestService(t *testing.T, rules Rules) (*Service, *time.Time) {
	t.Helper()
	s, now := newTestService(t)
	s = New(s.db, rules)
	s.now = func() time.Time { return *now }
	return s, now
}

func completedTurnRace(t *testing.T, s *Service, now *time.Time, p Player, won bool) Race {
	t.Helper()
	race, err := s.StartRace(p.ID, "stage_bridge_random")
	if err != nil {
		t.Fatal(err)
	}
	*now = now.Add(20 * time.Second)
	if _, err = s.FinishRace(p.ID, race.Ticket, 15000, won); err != nil {
		t.Fatal(err)
	}
	return race
}

func TestTurnRewardsCumulativeConcurrentIdempotency(t *testing.T) {
	rules := turnRules()
	stage := rules.Stages["stage_bridge_random"]
	stage.TurnRewards[1].CoinCost = 25
	stage.TurnRewards[2].GemCost = 2
	rules.Stages["stage_bridge_random"] = stage
	s, now := newTurnTestService(t, rules)
	p := mustLogin(t, s, "turn-concurrent")
	race := completedTurnRace(t, s, now, p, true)
	before, _ := s.Get(p.ID)
	const workers = 24
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			after, err := s.ClaimLegacyRaceTurns(p.ID, race.LegacyID, race.StageID, 3)
			if err == nil && (after.Coin != before.Coin+275 || after.Gem != before.Gem-2) {
				err = errors.New("incorrect cumulative turn settlement")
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
	after, _ := s.Get(p.ID)
	if after.Revision != before.Revision+1 {
		t.Fatal("duplicate turns wrote or rewarded multiple times")
	}
	for _, count := range []uint32{1, 2, 3} {
		again, err := s.ClaimRaceTurns(p.ID, race.Ticket, race.StageID, count)
		if err != nil || again.Coin != after.Coin || again.Gem != after.Gem || again.Revision != after.Revision {
			t.Fatalf("cumulative retry %d changed balances: %+v %v", count, again, err)
		}
	}
	stored, err := s.GetLegacyRace(p.ID, race.LegacyID)
	if err != nil || stored.TurnClaimed != 3 {
		t.Fatalf("missing durable turn receipt: %+v %v", stored, err)
	}
}

func TestTurnRewardsRequireOwnedSuccessfulRaceAndMatchingStage(t *testing.T) {
	s, now := newTurnTestService(t, turnRules())
	p := mustLogin(t, s, "turn-owner")
	other := mustLogin(t, s, "turn-other")
	race, err := s.StartRace(p.ID, "stage_bridge_random")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ClaimRaceTurns(p.ID, race.Ticket, race.StageID, 1); !errors.Is(err, ErrRaceUnfinished) {
		t.Fatalf("unfinished race paid: %v", err)
	}
	if _, err = s.ClaimLegacyRaceTurns(other.ID, race.LegacyID, race.StageID, 1); !errors.Is(err, ErrRaceInvalid) {
		t.Fatal("foreign race accepted")
	}
	if _, err = s.ClaimLegacyRaceTurns(p.ID, race.LegacyID, "stage_city_drift", 1); !errors.Is(err, ErrRaceInvalid) {
		t.Fatal("wrong stage accepted")
	}
	for _, count := range []uint32{0, 4, math.MaxUint32} {
		if _, err = s.ClaimLegacyRaceTurns(p.ID, race.LegacyID, race.StageID, count); !errors.Is(err, ErrRaceInvalid) {
			t.Fatalf("turn_num %d accepted", count)
		}
	}
	if _, err = s.ClaimLegacyRaceTurns(p.ID, 0, race.StageID, 1); !errors.Is(err, ErrRaceInvalid) {
		t.Fatal("zero game ID accepted")
	}
	if _, err = s.ClaimLegacyRaceTurns(p.ID, math.MaxInt32+1, race.StageID, 1); !errors.Is(err, ErrRaceInvalid) {
		t.Fatal("negative int32 game ID accepted")
	}
	if _, err = s.AbortRace(p.ID, race.Ticket); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ClaimLegacyRaceTurns(p.ID, race.LegacyID, race.StageID, 1); !errors.Is(err, ErrRaceInvalid) {
		t.Fatal("aborted race paid")
	}
	lost := completedTurnRace(t, s, now, p, false)
	if _, err = s.ClaimLegacyRaceTurns(p.ID, lost.LegacyID, lost.StageID, 1); !errors.Is(err, ErrRaceUnfinished) {
		t.Fatal("lost race paid")
	}
}

func TestTurnRewardBatchFailureRollsBackRewardsAndCosts(t *testing.T) {
	for _, currency := range []string{"coin", "gem"} {
		t.Run(currency, func(t *testing.T) {
			rules := turnRules()
			rules.InitialCoin = 100
			stage := rules.Stages["stage_bridge_random"]
			stage.Reward = Reward{}
			want := ErrCoin
			if currency == "coin" {
				stage.TurnRewards[1].CoinCost = 250
			} else {
				stage.TurnRewards[1].GemCost = rules.InitialGem + 1
				want = ErrGem
			}
			rules.Stages["stage_bridge_random"] = stage
			s, now := newTurnTestService(t, rules)
			p := mustLogin(t, s, "turn-batch-rollback")
			race := completedTurnRace(t, s, now, p, true)
			before, _ := s.Get(p.ID)
			if _, err := s.ClaimLegacyRaceTurns(p.ID, race.LegacyID, race.StageID, 2); !errors.Is(err, want) {
				t.Fatalf("insufficient %s did not fail: %v", currency, err)
			}
			after, _ := s.Get(p.ID)
			stored, _ := s.GetLegacyRace(p.ID, race.LegacyID)
			if after.Coin != before.Coin || after.Gem != before.Gem || after.Revision != before.Revision || stored.TurnClaimed != 0 {
				t.Fatal("failed batch committed first slot or charge")
			}
			first, err := s.ClaimLegacyRaceTurns(p.ID, race.LegacyID, race.StageID, 1)
			if err != nil || first.Coin != before.Coin+100 {
				t.Fatalf("rolled-back first card was consumed: %+v %v", first, err)
			}
		})
	}
}

func TestTurnRewardsPersistSnapshotAcrossDatabaseReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "turns.db")
	db, err := storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	rules := turnRules()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	s := New(db, rules)
	s.now = func() time.Time { return now }
	p := mustLogin(t, s, "durable-turns")
	race := completedTurnRace(t, s, &now, p, true)
	before, _ := s.Get(p.ID)
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	stage := rules.Stages[race.StageID]
	stage.TurnRewards[0].Reward.Coin = 999
	stage.TurnRewards[1].CoinCost = 1000
	rules.Stages[race.StageID] = stage
	db, err = storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s = New(db, rules)
	s.now = func() time.Time { return now }
	first, err := s.ClaimLegacyRaceTurns(p.ID, race.LegacyID, race.StageID, 2)
	if err != nil || first.Coin != before.Coin+200 {
		t.Fatalf("new rules rewrote pending turn snapshot: %+v %v", first, err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s = New(db, rules)
	s.now = func() time.Time { return now }
	last, err := s.ClaimLegacyRaceTurns(p.ID, race.LegacyID, race.StageID, 3)
	if err != nil || last.Coin != before.Coin+300 {
		t.Fatalf("reopen lost cumulative receipt: %+v %v", last, err)
	}
	again, err := s.ClaimLegacyRaceTurns(p.ID, race.LegacyID, race.StageID, 2)
	if err != nil || again.Coin != last.Coin || again.Revision != last.Revision {
		t.Fatal("reopen permitted duplicate payout")
	}
}

func TestTurnRewardLegacyOverflowRollsBack(t *testing.T) {
	rules := turnRules()
	rules.InitialCoin = math.MaxInt32 - 200
	stage := rules.Stages["stage_bridge_random"]
	stage.Reward = Reward{}
	rules.Stages["stage_bridge_random"] = stage
	s, now := newTurnTestService(t, rules)
	p := mustLogin(t, s, "turn-budget")
	race := completedTurnRace(t, s, now, p, true)
	before, _ := s.Get(p.ID)
	if _, err := s.ClaimLegacyRaceTurns(p.ID, race.LegacyID, race.StageID, 3); !errors.Is(err, ErrRules) {
		t.Fatalf("wire overflow accepted: %v", err)
	}
	after, _ := s.Get(p.ID)
	stored, _ := s.GetLegacyRace(p.ID, race.LegacyID)
	if after.Coin != before.Coin || after.Revision != before.Revision || stored.TurnClaimed != 0 {
		t.Fatal("wire overflow committed payout")
	}
	if _, err := s.ClaimLegacyRaceTurns(p.ID, race.LegacyID, race.StageID, 1); err != nil {
		t.Fatal(err)
	}
	last, err := s.ClaimRaceTurns(p.ID, race.Ticket, race.StageID, 3)
	if err != nil || last.Coin != p.Coin+300 {
		t.Fatalf("modern uint64 claim failed: %+v %v", last, err)
	}
}

func TestTurnRewardPolicyIsExplicitValidatedAndCopied(t *testing.T) {
	valid := turnRules().Stages["stage_bridge_random"].TurnRewards
	bad := [][]TurnRewardRule{
		valid[:1], valid[:2], append(append([]TurnRewardRule{}, valid...), valid[0]),
		{{Reward: Reward{}}, valid[1], valid[2]},
		{{Reward: Reward{Gem: 1}}, valid[1], valid[2]},
		{{Reward: Reward{Coin: 1, Exp: 1}}, valid[1], valid[2]},
		{{Reward: Reward{Coin: math.MaxInt32 + 1}}, valid[1], valid[2]},
		{{Reward: Reward{Coin: 1}, CoinCost: math.MaxInt32 + 1}, valid[1], valid[2]},
		{{Reward: Reward{Coin: 1}, GemCost: math.MaxInt32 + 1}, valid[1], valid[2]},
		{{Reward: Reward{Coin: 1}, CoinCost: 1, GemCost: 1}, valid[1], valid[2]},
	}
	for index, policy := range bad {
		rules := turnRules()
		stage := rules.Stages["stage_bridge_random"]
		stage.TurnRewards = policy
		rules.Stages["stage_bridge_random"] = stage
		if err := rules.Validate(); err == nil {
			t.Fatalf("invalid turn policy %d accepted", index)
		}
	}
	rules := turnRules()
	s, _ := newTurnTestService(t, rules)
	rules.Stages["stage_bridge_random"].TurnRewards[0].Reward.Coin = 999
	p := mustLogin(t, s, "turn-copy")
	race, err := s.StartRace(p.ID, "stage_bridge_random")
	if err != nil || race.TurnRewards[0].Reward.Coin != 100 {
		t.Fatalf("caller mutated service turn rules: %+v %v", race, err)
	}
	race.TurnRewards[0].Reward.Coin = 777
	stored, err := s.GetLegacyRace(p.ID, race.LegacyID)
	if err != nil || stored.TurnRewards[0].Reward.Coin != 100 {
		t.Fatal("caller mutated persisted race snapshot")
	}
}

func TestTurnRewardsNotAddedRetroactivelyToUnconfiguredRace(t *testing.T) {
	s, now := newTurnTestService(t, DefaultRules())
	p := mustLogin(t, s, "no-turn-policy")
	race := completedTurnRace(t, s, now, p, true)
	if _, err := s.ClaimRaceTurns(p.ID, race.Ticket, race.StageID, 1); !errors.Is(err, ErrRules) {
		t.Fatalf("unconfigured empty card succeeded: %v", err)
	}
	s = New(s.db, turnRules())
	if _, err := s.ClaimLegacyRaceTurns(p.ID, race.LegacyID, race.StageID, 1); !errors.Is(err, ErrRules) {
		t.Fatal("new policy changed previously started race")
	}
}
