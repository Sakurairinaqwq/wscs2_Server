package legacy

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wscs2/internal/game"
	"wscs2/internal/storage"
)

func archivedInvestSources(t *testing.T) (invest, rewards []byte) {
	t.Helper()
	directory := filepath.Join("..", "..", "..", "analysis", "migrations", "reward-type-v1")
	var err error
	invest, err = os.ReadFile(filepath.Join(directory, "operation_invest.xml"))
	if err != nil {
		t.Fatal(err)
	}
	rewards, err = os.ReadFile(filepath.Join(directory, "reward.xml"))
	if err != nil {
		t.Fatal(err)
	}
	return invest, rewards
}

func TestInvestSemanticFingerprintNormalizesKnownRepresentationAndIgnoresUnrelatedRewards(t *testing.T) {
	invest, oldRewards := archivedInvestSources(t)
	oldRaw := backgroundDefinition("initInvest", []uint32{1}, nil, []uint32{1}, invest, oldRewards)
	if oldRaw.Catalog.Fingerprint != initialInvestRawFingerprint {
		t.Fatalf("historical whitelist is not the archived exact raw fingerprint: %s", oldRaw.Catalog.Fingerprint)
	}
	text, ok := configuredInvestDefinition(invest, oldRewards)
	if !ok {
		t.Fatal("archived initial development definition rejected")
	}
	numericRewards := bytes.ReplaceAll(oldRewards, []byte(`type="coin"`), []byte(`type="5"`))
	numeric, ok := configuredInvestDefinition(invest, numericRewards)
	if !ok || numeric.Catalog.Fingerprint != text.Catalog.Fingerprint {
		t.Fatal("numeric5 changed intended investment coin-only semantics")
	}
	additional := []byte(`<row id="4011" name="unrelated race reward" random="false" direct="true" type="5,8" key="0,0" num="300,40" weight="1,1" change="0"/>`)
	additional = append(additional, []byte(`<row id="4999" name="other reward" random="false" direct="true" type="5" key="0" num="999" weight="1" change="0"/>`)...)
	withUnrelated := bytes.Replace(numericRewards, []byte("</root>"), append(additional, []byte("</root>")...), 1)
	unrelated, ok := configuredInvestDefinition(invest, withUnrelated)
	if !ok || unrelated.Catalog.Fingerprint != numeric.Catalog.Fingerprint {
		t.Fatal("unreferenced reward additions changed investment definition")
	}
	cosmetic := bytes.ReplaceAll(numericRewards, []byte("DEV race reward"), []byte("display text changed"))
	cosmetic = bytes.ReplaceAll(cosmetic, []byte(`weight="1"`), []byte(`weight="1.0"`))
	formatted, ok := configuredInvestDefinition(invest, cosmetic)
	if !ok || formatted.Catalog.Fingerprint != numeric.Catalog.Fingerprint {
		t.Fatal("cosmetic/redundant numeric formatting changed canonical semantics")
	}
	for _, definition := range []BackgroundBenefitDefinition{text, numeric, unrelated, formatted} {
		if len(definition.Catalog.CompatibleFingerprints) != 1 || definition.Catalog.CompatibleFingerprints[0] != initialInvestRawFingerprint {
			t.Fatal("initial semantic profile did not carry its exact reviewed old source hash")
		}
		encoded, _ := json.Marshal(definition.Catalog)
		if bytes.Contains(encoded, []byte(initialInvestRawFingerprint)) || bytes.Contains(encoded, []byte("compatible")) {
			t.Fatal("trusted migration hints serialized into public JSON")
		}
	}
	t.Logf("semantic investment fingerprint: %s", numeric.Catalog.Fingerprint)
}

func TestInvestSemanticChangesCannotUseInitialProfileMigration(t *testing.T) {
	invest, rewards := archivedInvestSources(t)
	base, ok := configuredInvestDefinition(invest, rewards)
	if !ok {
		t.Fatal("base definition missing")
	}
	for _, change := range []struct {
		name           string
		invest, reward []byte
	}{
		{"reward amount", invest, bytes.Replace(rewards, []byte(`num="300"`), []byte(`num="301"`), 1)},
		{"reward weight", invest, bytes.Replace(rewards, []byte(`weight="1"`), []byte(`weight="2"`), 1)},
		{"threshold", bytes.Replace(invest, []byte(`level="1"`), []byte(`level="2"`), 1), rewards},
		{"configuration ID", bytes.Replace(invest, []byte(`id="1"`), []byte(`id="2"`), 1), rewards},
	} {
		t.Run(change.name, func(t *testing.T) {
			definition, ok := configuredInvestDefinition(change.invest, change.reward)
			if !ok || definition.Catalog.Fingerprint == base.Catalog.Fingerprint || len(definition.Catalog.CompatibleFingerprints) != 0 {
				t.Fatal("changed semantic definition inherited a known old-profile migration")
			}
		})
	}
	for _, invalid := range []struct{ before, after string }{
		{`type="coin"`, `type="8"`}, {`type="coin"`, `type="5,8"`}, {`num="300"`, `num="0"`},
		{`key="0"`, `key="1"`}, {`direct="true"`, `direct="false"`}, {`random="false"`, `random="true"`},
		{`change="0"`, `change="1"`}, {`weight="1"`, `weight="NaN"`},
	} {
		if _, ok := configuredInvestDefinition(invest, bytes.Replace(rewards, []byte(invalid.before), []byte(invalid.after), 1)); ok {
			t.Fatalf("unproven investment reward accepted: %s", invalid.after)
		}
	}
}

func TestInvestHTTPMigratesOnlyKnownInitialMetadataAndPreservesClaimedHistory(t *testing.T) {
	f := newFixture(t, true)
	invest, oldRewards := archivedInvestSources(t)
	old := backgroundDefinition("initInvest", []uint32{1}, nil, []uint32{1}, invest, oldRewards)
	if _, err := f.service.InitInvest(f.player.ID, old.Catalog); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Update(func(tx *storage.Tx) error {
		var state game.InvestState
		if err := tx.Get("benefit_invest", "1", &state); err != nil {
			return err
		}
		state.Active, state.ClaimedLevels[1], state.InitializedAt = true, true, 1700000000
		return tx.Put("benefit_invest", "1", state)
	}); err != nil {
		t.Fatal(err)
	}
	sources := backgroundSources(t)
	// Keep this fixture independent of deployment timing: numeric coin-only
	// 4001 is the same definition whether other race rows have been generated.
	sources["operation_invest"] = invest
	sources["reward"] = bytes.ReplaceAll(oldRewards, []byte(`type="coin"`), []byte(`type="5"`))
	dir := writeBackgroundTables(t, "development-only", sources)
	h, err := New(f.service, f.sessions, "http://localhost/game", WithTables(dir))
	if err != nil {
		t.Fatal(err)
	}
	id, reply := frame(t, call(h, "initInvest", f.request(1600)))
	if id != 1192 || reply.Uint(3) != 1 {
		t.Fatalf("known old state did not initialize after metadata migration: %d %v", id, reply)
	}
	list := decodeList(t, reply, 2)
	if len(list) != 1 || list[0].Uint(1) != 1 || list[0].Uint(2) != 2 {
		t.Fatal("migration reset existing nonzero claim history")
	}
	var migrated game.InvestState
	if err = f.db.View(func(tx *storage.Tx) error { return tx.Get("benefit_invest", "1", &migrated) }); err != nil {
		t.Fatal(err)
	}
	if migrated.Catalog.Fingerprint == old.Catalog.Fingerprint || migrated.InitializedAt != 1700000000 || !migrated.Active || !migrated.ClaimedLevels[1] {
		t.Fatal("metadata migration lost initial state")
	}
	f.service = game.New(f.db, f.rules)
	h, err = New(f.service, f.sessions, "http://localhost/game", WithTables(dir))
	if err != nil {
		t.Fatal(err)
	}
	id, _ = frame(t, call(h, "initInvest", f.request(1601)))
	if id != 1192 {
		t.Fatal("service/handler restart lost migrated definition")
	}
	after, _ := f.service.Get(f.player.ID)
	if after.Coin != f.player.Coin || after.Gem != f.player.Gem || after.Exp != f.player.Exp || after.Revision != f.player.Revision {
		t.Fatal("metadata migration paid or debited reward")
	}
	// The exact same IDs are insufficient if the historical hash is unknown.
	if err = f.db.Update(func(tx *storage.Tx) error {
		migrated.Catalog.Fingerprint = strings.Repeat("f", 64)
		return tx.Put("benefit_invest", "1", migrated)
	}); err != nil {
		t.Fatal(err)
	}
	assertError(t, call(h, "initInvest", f.request(1602)), 1602, 10017)
	var rejected game.InvestState
	if err = f.db.View(func(tx *storage.Tx) error { return tx.Get("benefit_invest", "1", &rejected) }); err != nil || rejected.Catalog.Fingerprint != strings.Repeat("f", 64) || !rejected.Active || !rejected.ClaimedLevels[1] {
		t.Fatal("unknown historical hash was rewritten")
	}
}

func TestCurrentNumericRewardTablesKeepInvestCoinOnlySemanticProfile(t *testing.T) {
	sources := backgroundSources(t)
	provider, err := loadTables(filepath.Join("..", "..", "configs", "tables"))
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := provider.BackgroundBenefit("initInvest")
	if !ok || definition.Catalog.Fingerprint != investSemanticFingerprint(initialInvestSemantic()) || len(definition.Catalog.CompatibleFingerprints) != 1 {
		t.Fatal("current numeric tables do not expose the reviewed investment profile")
	}
	rows, ok := benefitRows(sources["reward"])
	if !ok {
		t.Fatal("current reward table malformed")
	}
	found := false
	for _, row := range rows {
		if row["id"] != "4001" {
			continue
		}
		found = true
		if row["type"] != "5" || row["num"] != "300" || row["key"] != "0" {
			t.Fatal("investment 4001 acquired race experience or changed its coin-only reward")
		}
	}
	if !found {
		t.Fatal("current numeric investment reward 4001 missing")
	}
}
