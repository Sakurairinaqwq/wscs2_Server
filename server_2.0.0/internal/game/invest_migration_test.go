package game

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wscs2/internal/storage"
)

func TestInvestKnownFingerprintMigrationOnlyChangesMetadataAndSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "invest-migration.db")
	db, err := storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s := New(db, DefaultRules())
	clock := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return clock }
	p := mustLogin(t, s, "known-invest-migration")
	old := benefitCatalog([]uint32{1, 10}, nil)
	initial, err := s.InitInvest(p.ID, old)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Update(func(tx *storage.Tx) error {
		var state InvestState
		if err := tx.Get(investBucket, playerKey(p.ID), &state); err != nil {
			return err
		}
		// An actual pre-existing nonzero history must be retained by a metadata
		// migration, never converted back into fresh inactive/unclaimed state.
		state.Active, state.ClaimedLevels[1] = true, true
		return tx.Put(investBucket, playerKey(p.ID), state)
	}); err != nil {
		t.Fatal(err)
	}
	var before json.RawMessage
	if err = db.View(func(tx *storage.Tx) error { return tx.Get(investBucket, playerKey(p.ID), &before) }); err != nil {
		t.Fatal(err)
	}
	definition := BenefitCatalog{Fingerprint: strings.Repeat("b", 64), FreeIDs: []uint32{1, 10}, CompatibleFingerprints: []string{old.Fingerprint}}
	clock = clock.Add(24 * time.Hour)
	migrated, err := s.InitInvest(p.ID, definition)
	if err != nil || !migrated.Active || !migrated.ClaimedLevels[1] || migrated.ClaimedLevels[10] || migrated.InitializedAt != initial.InitializedAt || migrated.PlayerID != p.ID {
		t.Fatalf("migration lost existing activity state: %+v %v", migrated, err)
	}
	var after json.RawMessage
	if err = db.View(func(tx *storage.Tx) error { return tx.Get(investBucket, playerKey(p.ID), &after) }); err != nil {
		t.Fatal(err)
	}
	want := bytes.Replace(before, []byte(old.Fingerprint), []byte(definition.Fingerprint), 1)
	if !bytes.Equal(want, after) {
		t.Fatalf("migration changed more than fingerprint metadata:\nwant %s\ngot  %s", want, after)
	}
	encoded, _ := json.Marshal(migrated)
	if bytes.Contains(after, []byte("compatible")) || bytes.Contains(encoded, []byte(old.Fingerprint)) || len(migrated.Catalog.CompatibleFingerprints) != 0 {
		t.Fatal("trusted migration hints leaked into persistence or returned JSON")
	}
	player, _ := s.Get(p.ID)
	if player.Coin != p.Coin || player.Gem != p.Gem || player.Exp != p.Exp || player.Revision != p.Revision {
		t.Fatal("metadata migration changed player economy")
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
	definition.CompatibleFingerprints = nil
	again, err := s.InitInvest(p.ID, definition)
	if err != nil || !again.Active || !again.ClaimedLevels[1] || again.InitializedAt != initial.InitializedAt || again.Catalog.Fingerprint != definition.Fingerprint {
		t.Fatal("reopen lost completed metadata migration/history")
	}
	if _, err = s.InitInvest(p.ID, old); !errors.Is(err, ErrRules) {
		t.Fatal("old definition could silently downgrade migrated state")
	}
}

func TestInvestMigrationRejectsUnknownFingerprintAndDifferentIDs(t *testing.T) {
	for _, test := range []struct {
		name       string
		definition BenefitCatalog
	}{
		{"no trusted compatibility", BenefitCatalog{Fingerprint: strings.Repeat("b", 64), FreeIDs: []uint32{1}}},
		{"unknown old hash", BenefitCatalog{Fingerprint: strings.Repeat("b", 64), FreeIDs: []uint32{1}, CompatibleFingerprints: []string{strings.Repeat("c", 64)}}},
		{"different thresholds", BenefitCatalog{Fingerprint: strings.Repeat("b", 64), FreeIDs: []uint32{2}, CompatibleFingerprints: []string{strings.Repeat("a", 64)}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, _ := newTestService(t)
			p := mustLogin(t, s, "rejected-invest-migration")
			old := benefitCatalog([]uint32{1}, nil)
			if _, err := s.InitInvest(p.ID, old); err != nil {
				t.Fatal(err)
			}
			var before, after json.RawMessage
			if err := s.db.View(func(tx *storage.Tx) error { return tx.Get(investBucket, playerKey(p.ID), &before) }); err != nil {
				t.Fatal(err)
			}
			if _, err := s.InitInvest(p.ID, test.definition); !errors.Is(err, ErrRules) {
				t.Fatal("unknown/inconsistent migration accepted")
			}
			if err := s.db.View(func(tx *storage.Tx) error { return tx.Get(investBucket, playerKey(p.ID), &after) }); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Fatal("rejected migration altered persisted metadata/history")
			}
		})
	}
}

func TestBenefitCompatibilityHintsAreBoundedAndInvestOnly(t *testing.T) {
	s, _ := newTestService(t)
	p := mustLogin(t, s, "limited-compatibility")
	for _, sources := range [][]string{
		{"invalid"}, {strings.Repeat("a", 64)}, {strings.Repeat("b", 64), strings.Repeat("b", 64)},
		{strings.Repeat("b", 64), strings.Repeat("c", 64), strings.Repeat("d", 64), strings.Repeat("e", 64), strings.Repeat("f", 64)},
	} {
		catalog := benefitCatalog([]uint32{1}, nil)
		catalog.CompatibleFingerprints = sources
		if _, err := s.InitInvest(p.ID, catalog); !errors.Is(err, ErrRules) {
			t.Fatalf("bad compatibility hint accepted: %v", sources)
		}
	}
	old := benefitCatalog([]uint32{1}, nil)
	if _, err := s.InitLevelGift(p.ID, old); err != nil {
		t.Fatal(err)
	}
	definition := BenefitCatalog{Fingerprint: strings.Repeat("b", 64), FreeIDs: []uint32{1}, CompatibleFingerprints: []string{old.Fingerprint}}
	if _, err := s.InitLevelGift(p.ID, definition); !errors.Is(err, ErrRules) {
		t.Fatal("investment migration allowance expanded to level gifts")
	}
	if _, err := s.InitLuckyBox(p.ID, definition); !errors.Is(err, ErrRules) {
		t.Fatal("investment migration allowance expanded to lucky boxes")
	}
	if _, err := s.InitVipGift(p.ID, definition); !errors.Is(err, ErrRules) {
		t.Fatal("investment migration allowance expanded to VIP gifts")
	}
}

func TestInvestMigrationDoesNotFillMissingClaimHistory(t *testing.T) {
	s, _ := newTestService(t)
	p := mustLogin(t, s, "incomplete-old-history")
	old := benefitCatalog([]uint32{1, 10}, nil)
	if _, err := s.InitInvest(p.ID, old); err != nil {
		t.Fatal(err)
	}
	if err := s.db.Update(func(tx *storage.Tx) error {
		var state InvestState
		if err := tx.Get(investBucket, playerKey(p.ID), &state); err != nil {
			return err
		}
		delete(state.ClaimedLevels, 10)
		return tx.Put(investBucket, playerKey(p.ID), state)
	}); err != nil {
		t.Fatal(err)
	}
	definition := BenefitCatalog{Fingerprint: strings.Repeat("b", 64), FreeIDs: []uint32{1, 10}, CompatibleFingerprints: []string{old.Fingerprint}}
	if _, err := s.InitInvest(p.ID, definition); !errors.Is(err, ErrRules) {
		t.Fatal("migration invented a missing old claim record")
	}
	var after InvestState
	if err := s.db.View(func(tx *storage.Tx) error { return tx.Get(investBucket, playerKey(p.ID), &after) }); err != nil {
		t.Fatal(err)
	}
	if len(after.ClaimedLevels) != 1 || after.Catalog.Fingerprint != old.Fingerprint {
		t.Fatal("rejected incomplete-history migration changed stored metadata")
	}
}
