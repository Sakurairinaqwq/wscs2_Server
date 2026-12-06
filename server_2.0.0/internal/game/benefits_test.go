package game

import (
	"errors"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wscs2/internal/storage"
)

func benefitCatalog(free, buy []uint32) BenefitCatalog {
	return BenefitCatalog{Fingerprint: strings.Repeat("a", 64), FreeIDs: free, BuyIDs: buy}
}

func TestBenefitInitializationCreatesRealUnclaimedStateWithoutEconomyChanges(t *testing.T) {
	s, now := newTestService(t)
	p := mustLogin(t, s, "benefits-owner")
	other := mustLogin(t, s, "benefits-other")
	invest, err := s.InitInvest(p.ID, benefitCatalog([]uint32{1, 10}, nil))
	if err != nil || invest.Active || len(invest.ClaimedLevels) != 2 || invest.ClaimedLevels[1] || invest.InitializedAt != now.Unix() {
		t.Fatalf("invalid investment initial state: %+v %v", invest, err)
	}
	lucky, err := s.InitLuckyBox(p.ID, benefitCatalog([]uint32{1}, nil))
	if err != nil || lucky.CurrentID != 0 || len(lucky.RewardStates) != 0 {
		t.Fatalf("invalid lucky box initial state: %+v %v", lucky, err)
	}
	vip, err := s.InitVipGift(p.ID, benefitCatalog([]uint32{0, 1}, []uint32{0, 1}))
	if err != nil || vip.VIPExp != 0 || vip.HasClaimedVIPExp || len(vip.FreeClaimed) != 2 || len(vip.BuyClaimed) != 2 {
		t.Fatalf("invalid VIP initial state: %+v %v", vip, err)
	}
	level, err := s.InitLevelGift(p.ID, benefitCatalog([]uint32{1}, []uint32{1}))
	if err != nil || len(level.FreeClaimed) != 1 || len(level.BuyClaimed) != 1 || level.FreeClaimed[1] || level.BuyClaimed[1] {
		t.Fatalf("invalid level initial state: %+v %v", level, err)
	}
	after, err := s.Get(p.ID)
	if err != nil || after.Coin != p.Coin || after.Gem != p.Gem || after.Exp != p.Exp || after.Revision != p.Revision {
		t.Fatal("background initialization changed player economy")
	}
	otherInvest, err := s.InitInvest(other.ID, benefitCatalog([]uint32{1, 10}, nil))
	if err != nil || otherInvest.PlayerID != other.ID {
		t.Fatal("state owner was not tied to requested existing player")
	}
	invest.ClaimedLevels[1] = true
	invest.Catalog.FreeIDs[0] = 99
	if otherInvest.ClaimedLevels[1] || otherInvest.Catalog.FreeIDs[0] != 1 {
		t.Fatal("accounts share returned state maps/slices")
	}
	again, err := s.InitInvest(p.ID, benefitCatalog([]uint32{1, 10}, nil))
	if err != nil || again.ClaimedLevels[1] || again.Catalog.FreeIDs[0] != 1 {
		t.Fatal("caller could mutate persisted benefit state")
	}
}

func TestBenefitInitializationConcurrentRetriesDoNotResetState(t *testing.T) {
	s, now := newTestService(t)
	p := mustLogin(t, s, "concurrent-benefits")
	cat := benefitCatalog([]uint32{1}, nil)
	const workers = 20
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			state, err := s.InitInvest(p.ID, cat)
			if err == nil && (state.PlayerID != p.ID || state.InitializedAt != now.Unix() || len(state.ClaimedLevels) != 1) {
				err = errors.New("inconsistent concurrently initialized state")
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
	created := now.Unix()
	*now = now.Add(time.Hour)
	again, err := s.InitInvest(p.ID, cat)
	if err != nil || again.InitializedAt != created {
		t.Fatal("retry recreated existing state")
	}
}

func TestBenefitStateSurvivesReopenAndExistingHistoryIsNeverReset(t *testing.T) {
	path := filepath.Join(t.TempDir(), "benefits.db")
	db, err := storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s := New(db, DefaultRules())
	p := mustLogin(t, s, "persistent-benefits")
	cat := benefitCatalog([]uint32{1}, nil)
	if _, err = s.InitInvest(p.ID, cat); err != nil {
		t.Fatal(err)
	}
	if _, err = s.InitLuckyBox(p.ID, cat); err != nil {
		t.Fatal(err)
	}
	if _, err = s.InitVipGift(p.ID, benefitCatalog([]uint32{0}, []uint32{0})); err != nil {
		t.Fatal(err)
	}
	if _, err = s.InitLevelGift(p.ID, benefitCatalog([]uint32{1}, []uint32{1})); err != nil {
		t.Fatal(err)
	}
	// Simulate pre-existing authoritative history. This is a fixture write, not
	// a new activation/purchase/claim API exposed to the client.
	if err = db.Update(func(tx *storage.Tx) error {
		var invest InvestState
		if err := tx.Get(investBucket, playerKey(p.ID), &invest); err != nil {
			return err
		}
		invest.Active, invest.ClaimedLevels[1] = true, true
		if err := tx.Put(investBucket, playerKey(p.ID), invest); err != nil {
			return err
		}
		var lucky LuckyBoxState
		if err := tx.Get(luckyBoxBucket, playerKey(p.ID), &lucky); err != nil {
			return err
		}
		lucky.CurrentID, lucky.RewardStates = 1, []uint32{2}
		if err := tx.Put(luckyBoxBucket, playerKey(p.ID), lucky); err != nil {
			return err
		}
		var vip VipGiftState
		if err := tx.Get(vipGiftBucket, playerKey(p.ID), &vip); err != nil {
			return err
		}
		vip.FreeClaimed[0], vip.BuyClaimed[0], vip.VIPExp, vip.HasClaimedVIPExp = true, true, 10, true
		vip.LastVIPExpClaimDay = "2026-11-25"
		if err := tx.Put(vipGiftBucket, playerKey(p.ID), vip); err != nil {
			return err
		}
		var level LevelGiftState
		if err := tx.Get(levelGiftBucket, playerKey(p.ID), &level); err != nil {
			return err
		}
		level.FreeClaimed[1], level.BuyClaimed[1] = true, true
		return tx.Put(levelGiftBucket, playerKey(p.ID), level)
	}); err != nil {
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
	invest, err := s.InitInvest(p.ID, cat)
	if err != nil || !invest.Active || !invest.ClaimedLevels[1] {
		t.Fatal("investment history reset on initialize")
	}
	lucky, err := s.InitLuckyBox(p.ID, cat)
	if err != nil || lucky.CurrentID != 1 || len(lucky.RewardStates) != 1 || lucky.RewardStates[0] != 2 {
		t.Fatal("lucky-box history reset on initialize")
	}
	vip, err := s.InitVipGift(p.ID, benefitCatalog([]uint32{0}, []uint32{0}))
	if err != nil || !vip.FreeClaimed[0] || !vip.BuyClaimed[0] || vip.VIPExp != 10 || !vip.HasClaimedVIPExp || vip.LastVIPExpClaimDay != "2026-11-25" {
		t.Fatal("VIP history reset on initialize")
	}
	level, err := s.InitLevelGift(p.ID, benefitCatalog([]uint32{1}, []uint32{1}))
	if err != nil || !level.FreeClaimed[1] || !level.BuyClaimed[1] {
		t.Fatal("level-gift history reset on initialize")
	}
}

func TestBenefitCatalogValidationAndDefinitionChangesFailClosed(t *testing.T) {
	s, _ := newTestService(t)
	p := mustLogin(t, s, "benefit-validation")
	for _, cat := range []BenefitCatalog{
		{}, {Fingerprint: "not-a-definition"}, {Fingerprint: strings.Repeat("z", 64)},
		benefitCatalog([]uint32{0}, nil), benefitCatalog([]uint32{1, 1}, nil), benefitCatalog([]uint32{math.MaxInt32 + 1}, nil),
		benefitCatalog([]uint32{1}, []uint32{1}),
	} {
		if _, err := s.InitInvest(p.ID, cat); !errors.Is(err, ErrRules) {
			t.Fatalf("invalid investment catalog accepted: %+v %v", cat, err)
		}
	}
	oversize := make([]uint32, 1025)
	for i := range oversize {
		oversize[i] = uint32(i + 1)
	}
	if _, err := s.InitLevelGift(p.ID, benefitCatalog(oversize, nil)); !errors.Is(err, ErrRules) {
		t.Fatal("unbounded benefit catalog accepted")
	}
	if _, err := s.InitInvest(p.ID+100, benefitCatalog([]uint32{1}, nil)); !errors.Is(err, ErrPlayerNotFound) {
		t.Fatal("benefit state created for absent player")
	}
	cat := benefitCatalog([]uint32{10, 1}, nil)
	first, err := s.InitInvest(p.ID, cat)
	if err != nil {
		t.Fatal(err)
	}
	cat.FreeIDs[0] = 20
	if _, err = s.InitInvest(p.ID, cat); !errors.Is(err, ErrRules) {
		t.Fatal("same fingerprint changed catalog IDs")
	}
	cat = benefitCatalog([]uint32{1, 10}, nil)
	cat.Fingerprint = strings.Repeat("b", 64)
	if _, err = s.InitInvest(p.ID, cat); !errors.Is(err, ErrRules) {
		t.Fatal("new definition silently reset history")
	}
	last, err := s.InitInvest(p.ID, benefitCatalog([]uint32{1, 10}, nil))
	if err != nil || last.InitializedAt != first.InitializedAt || last.Catalog.Fingerprint != first.Catalog.Fingerprint {
		t.Fatal("rejected redefinition mutated state")
	}
	// Explicit offer-free catalogs are distinct from a missing definition.
	if _, err = s.InitLevelGift(p.ID, benefitCatalog(nil, nil)); err != nil {
		t.Fatalf("explicit offer-free catalog rejected: %v", err)
	}
}
