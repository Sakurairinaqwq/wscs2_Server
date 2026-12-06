package game

import (
	"fmt"
	"math"
	"testing"

	"wscs2/internal/storage"
)

func TestInitialCompletedStagesAreCopiedPerPlayerWithoutRewards(t *testing.T) {
	s, _ := newTestService(t)
	rules := DefaultRules()
	if len(rules.InitialCompletedStages) != 0 {
		t.Fatal("default local rules seed development progress")
	}
	rules.InitialCompletedStages = map[string]uint32{"100-1-1": 1}
	if _, exists := rules.Stages["100-1-1"]; exists {
		t.Fatal("test needs seed absent from playable stage rules")
	}
	s = New(s.db, rules)
	// Service construction owns its own copy of caller-supplied map data.
	rules.InitialCompletedStages["100-1-1"] = 99
	rules.InitialCompletedStages["200-1-1"] = 5
	first := mustLogin(t, s, "seed-first")
	second := mustLogin(t, s, "seed-second")
	for _, p := range []Player{first, second} {
		if len(p.StageBest) != 1 || p.StageBest["100-1-1"] != 1 {
			t.Fatalf("invalid copied seed: %+v", p.StageBest)
		}
		if p.Coin != rules.InitialCoin || p.Gem != rules.InitialGem || p.Energy != rules.InitialEnergy || p.Exp != 0 || p.Level != 1 || p.Revision != 1 {
			t.Fatalf("development seed changed balances or awarded progress rewards: %+v", p)
		}
		if p.ActiveRace != "" {
			t.Fatal("development seed created active race")
		}
	}
	// Returned aggregates cannot mutate another player's map or persisted state.
	first.StageBest["100-1-1"] = 777
	if second.StageBest["100-1-1"] != 1 {
		t.Fatal("players share seed map")
	}
	stored, err := s.Get(first.ID)
	if err != nil || stored.StageBest["100-1-1"] != 1 {
		t.Fatalf("caller mutated stored progress: %+v %v", stored, err)
	}
	var races int
	if err = s.db.View(func(tx *storage.Tx) error {
		return tx.ForEach(racesBucket, func(_ string, _ []byte) error { races++; return nil })
	}); err != nil {
		t.Fatal(err)
	}
	if races != 0 {
		t.Fatal("development seed generated race receipts")
	}
}

func TestInitialCompletedStagesNeverRewriteExistingPlayers(t *testing.T) {
	s, _ := newTestService(t)
	existing := mustLogin(t, s, "pre-seed-player")
	rules := DefaultRules()
	rules.InitialCompletedStages = map[string]uint32{"100-1-1": 1}
	s = New(s.db, rules)
	logged := mustLogin(t, s, "pre-seed-player")
	if logged.ID != existing.ID || len(logged.StageBest) != 0 || logged.Coin != existing.Coin || logged.Exp != existing.Exp {
		t.Fatal("enabling seed modified existing player")
	}
	newPlayer := mustLogin(t, s, "post-seed-player")
	if newPlayer.StageBest["100-1-1"] != 1 {
		t.Fatal("new player did not receive explicit development seed")
	}
	rules.InitialCompletedStages = map[string]uint32{"100-1-1": 88}
	s = New(s.db, rules)
	logged = mustLogin(t, s, "post-seed-player")
	if logged.StageBest["100-1-1"] != 1 {
		t.Fatal("changing seed rewrote existing player")
	}
}

func TestInitialCompletedStageRuleValidation(t *testing.T) {
	for _, key := range []string{"", "0-1-1", "1-0-1", "1-1-0", "1-1", "1-1-1-1", "-1-1-1", "1-1-+3", "1--2-3", " 1-1-1", "１-1-1", "2147483648-1-1", "1-1-2147483648"} {
		rules := DefaultRules()
		rules.InitialCompletedStages = map[string]uint32{key: 1}
		if err := rules.Validate(); err == nil {
			t.Fatalf("invalid seed key accepted: %q", key)
		}
	}
	for _, duration := range []uint32{0, math.MaxInt32 + 1} {
		rules := DefaultRules()
		rules.InitialCompletedStages = map[string]uint32{"100-1-1": duration}
		if err := rules.Validate(); err == nil {
			t.Fatalf("invalid seed duration accepted: %d", duration)
		}
	}
	rules := DefaultRules()
	rules.InitialCompletedStages = map[string]uint32{"2147483647-2147483647-2147483647": math.MaxInt32}
	if err := rules.Validate(); err != nil {
		t.Fatalf("positive int32 boundary rejected: %v", err)
	}
	rules.InitialCompletedStages = make(map[string]uint32)
	for i := range 1024 {
		rules.InitialCompletedStages[fmt.Sprintf("100-1-%d", i+1)] = 1
	}
	if err := rules.Validate(); err != nil {
		t.Fatalf("1024 seed entries rejected: %v", err)
	}
	rules.InitialCompletedStages["200-1-1"] = 1
	if err := rules.Validate(); err == nil {
		t.Fatal("more than 1024 seed entries accepted")
	}
}
