package main

import (
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"wscs2/internal/game"
	"wscs2/internal/storage"
)

func TestMaintenanceModesRejectAmbiguousOrInvalidArguments(t *testing.T) {
	for _, options := range []maintenanceOptions{
		{AbortRequested: true, PlayerRequested: true, PlayerID: 1},
		{AbortRequested: true, AbortRaceID: math.MaxInt32 + 1, PlayerRequested: true, PlayerID: 1},
		{AbortRequested: true, AbortRaceID: 1},
		{AbortRequested: true, AbortRaceID: 1, PlayerRequested: true},
		{PlayerRequested: true, PlayerID: 1},
		{DryRun: true},
		{DryRunRequested: true, DryRun: false},
		{Check: true, DryRun: true},
		{AbortRequested: true, AbortRaceID: 1, PlayerRequested: true, PlayerID: 1, Check: true},
		{AbortRequested: true, AbortRaceID: 1, PlayerRequested: true, PlayerID: 1, Backup: "backup.db"},
		{AbortRequested: true, AbortRaceID: 1, PlayerRequested: true, PlayerID: 1, ExportRules: "rules.json"},
		{Check: true, Backup: "backup.db"},
		{Backup: "backup.db", ExportRules: "rules.json"},
	} {
		if err := options.validate(); err == nil {
			t.Fatalf("accepted invalid maintenance options: %+v", options)
		}
	}
	for _, options := range []maintenanceOptions{
		{}, {Check: true}, {Backup: "backup.db"}, {ExportRules: "rules.json"},
		{AbortRequested: true, AbortRaceID: 1, PlayerRequested: true, PlayerID: 1},
		{AbortRequested: true, AbortRaceID: 1, PlayerRequested: true, PlayerID: 1, DryRun: true},
	} {
		if err := options.validate(); err != nil {
			t.Fatal(err)
		}
	}
}

func newMaintenanceService(t *testing.T) (*game.Service, game.Player, game.Race, *storage.DB) {
	t.Helper()
	db, err := storage.Open(filepath.Join(t.TempDir(), "fixture.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	rules := game.DefaultRules()
	stage := rules.Stages["stage_bridge_random"]
	stage.MinDurationMS = 1
	rules.Stages["stage_bridge_random"] = stage
	s := game.New(db, rules)
	p, err := s.Login("maintenance-fixture")
	if err != nil {
		t.Fatal(err)
	}
	race, err := s.StartRace(p.ID, "stage_bridge_random")
	if err != nil {
		t.Fatal(err)
	}
	return s, p, race, db
}

func TestOfflineAbortOnlyClearsOwnedUnfinishedRace(t *testing.T) {
	s, initial, race, _ := newMaintenanceService(t)
	before, err := s.Get(initial.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := abortOfflineRace(s, uint64(race.LegacyID), initial.ID); err != nil {
		t.Fatal(err)
	}
	after, err := s.Get(initial.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.ActiveRace != "" || after.Coin != before.Coin || after.Gem != before.Gem || after.Exp != before.Exp || after.Energy != before.Energy || !reflect.DeepEqual(after.StageBest, before.StageBest) {
		t.Fatal("offline abort modified economy, refunded fuel, or wrote a win")
	}
	stored, err := s.GetLegacyRace(initial.ID, race.LegacyID)
	if err != nil || !stored.Aborted || stored.Result != nil || stored.TurnClaimed != 0 {
		t.Fatalf("aborted race state: %+v %v", stored, err)
	}
	if err := abortOfflineRace(s, uint64(race.LegacyID), initial.ID); err == nil {
		t.Fatal("accepted already aborted race")
	}
	last, err := s.Get(initial.ID)
	if err != nil || last.Revision != after.Revision {
		t.Fatal("rejected repeat modified the player")
	}
	if _, err := s.StartRace(initial.ID, race.StageID); err != nil {
		t.Fatalf("abort did not allow a new real race: %v", err)
	}
}

func TestOfflineAbortRejectsWrongOwnerMissingInvalidAndSettledRace(t *testing.T) {
	s, owner, race, _ := newMaintenanceService(t)
	other, err := s.Login("maintenance-other")
	if err != nil {
		t.Fatal(err)
	}
	before, err := s.Get(owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, arguments := range [][2]uint64{{0, owner.ID}, {math.MaxInt32 + 1, owner.ID}, {uint64(race.LegacyID), 0}, {uint64(race.LegacyID), other.ID}, {uint64(race.LegacyID) + 100, owner.ID}} {
		if err := abortOfflineRace(s, arguments[0], arguments[1]); err == nil {
			t.Fatalf("accepted invalid abort arguments: %v", arguments)
		}
	}
	after, err := s.Get(owner.ID)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("rejected abort modified owner state")
	}
	if _, err := s.FinishRace(owner.ID, race.Ticket, 1, true); err != nil {
		t.Fatal(err)
	}
	settled, err := s.Get(owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := abortOfflineRace(s, uint64(race.LegacyID), owner.ID); err == nil {
		t.Fatal("accepted already settled race")
	}
	final, err := s.Get(owner.ID)
	if err != nil || !reflect.DeepEqual(settled, final) {
		t.Fatal("rejected settled abort changed player")
	}
}

func TestOfflineAbortDryRunIsReadOnlyAndRejectsNonActiveRace(t *testing.T) {
	s, owner, race, db := newMaintenanceService(t)
	before, err := s.Get(owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	inspected, err := pendingOfflineRace(s, uint64(race.LegacyID), owner.ID)
	if err != nil || inspected.LegacyID != race.LegacyID || inspected.StageID != race.StageID || inspected.Result != nil || inspected.Aborted {
		t.Fatalf("dry-run target: %+v %v", inspected, err)
	}
	after, err := s.Get(owner.ID)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("dry run changed player state")
	}
	// A stale unfinished record must not be mistaken for the current race.
	if err := db.Update(func(tx *storage.Tx) error {
		var p game.Player
		if err := tx.Get("players", "1", &p); err != nil {
			return err
		}
		p.ActiveRace = ""
		return tx.Put("players", "1", p)
	}); err != nil {
		t.Fatal(err)
	}
	if err := abortOfflineRace(s, uint64(race.LegacyID), owner.ID); err == nil {
		t.Fatal("aborted a stale non-active race")
	}
	stored, err := s.GetLegacyRace(owner.ID, race.LegacyID)
	if err != nil || stored.Aborted || stored.Result != nil {
		t.Fatal("rejected non-active abort changed the race")
	}
}

func TestOfflineMaintenanceRequiresExistingDatabase(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "missing.db")
	if err := requireExistingMaintenanceDatabase(path); err == nil {
		t.Fatal("accepted nonexistent database")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("validation created a missing database")
	}
	if err := requireExistingMaintenanceDatabase(dir); err == nil {
		t.Fatal("accepted a directory")
	}
	if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := requireExistingMaintenanceDatabase(path); err != nil {
		t.Fatal(err)
	}
}

func TestOfflineMaintenanceHonorsExclusiveDatabaseLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "locked.db")
	db, err := storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := requireExistingMaintenanceDatabase(path); err != nil {
		t.Fatal(err)
	}
	second, err := storage.Open(path)
	if err == nil {
		_ = second.Close()
		t.Fatal("maintenance opened a database already held by the server")
	}
}
