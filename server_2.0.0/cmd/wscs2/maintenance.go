package main

import (
	"errors"
	"fmt"
	"math"
	"os"

	"wscs2/internal/game"
)

type maintenanceOptions struct {
	Check           bool
	Backup          string
	ExportRules     string
	AbortRaceID     uint64
	PlayerID        uint64
	AbortRequested  bool
	PlayerRequested bool
	DryRun          bool
	DryRunRequested bool
}

func (o maintenanceOptions) validate() error {
	modes := 0
	for _, active := range []bool{o.Check, o.Backup != "", o.ExportRules != "", o.AbortRequested} {
		if active {
			modes++
		}
	}
	if modes > 1 {
		return errors.New("check, backup, export-rules and abort-race are mutually exclusive")
	}
	if !o.AbortRequested {
		if o.PlayerRequested || o.DryRunRequested || o.DryRun {
			return errors.New("player and dry-run are only valid with abort-race")
		}
		return nil
	}
	if o.AbortRaceID == 0 || o.AbortRaceID > math.MaxInt32 || !o.PlayerRequested || o.PlayerID == 0 {
		return errors.New("abort-race requires a positive int32 legacy game ID and an explicit positive player ID")
	}
	return nil
}

// Maintenance must not create a fresh database when a path/config is mistaken.
func requireExistingMaintenanceDatabase(path string) error {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("offline maintenance requires an existing regular database file")
	}
	return nil
}

// abortOfflineRace is called before any listener or network handler is created.
// The database's exclusive lock prevents running it beside a serving instance.
// It changes only one owned, unfinished active race through the existing domain
// operation; it does not synthesize a result, grant rewards, or refund entry fuel.
func pendingOfflineRace(service *game.Service, legacyGameID, playerID uint64) (game.Race, error) {
	if service == nil || legacyGameID == 0 || legacyGameID > math.MaxInt32 || playerID == 0 {
		return game.Race{}, errors.New("invalid offline race-abort arguments")
	}
	race, err := service.GetLegacyRace(playerID, uint32(legacyGameID))
	if err != nil {
		return game.Race{}, fmt.Errorf("offline race abort rejected: %w", err)
	}
	if race.Result != nil {
		return game.Race{}, errors.New("offline race abort rejected: race is already settled")
	}
	if race.Aborted {
		return game.Race{}, errors.New("offline race abort rejected: race is already aborted")
	}
	player, err := service.Get(playerID)
	if err != nil {
		return game.Race{}, fmt.Errorf("offline race abort rejected: %w", err)
	}
	if player.ActiveRace != race.Ticket {
		return game.Race{}, errors.New("offline race abort rejected: race is not the player's current active race")
	}
	return race, nil
}

func abortOfflineRace(service *game.Service, legacyGameID, playerID uint64) error {
	race, err := pendingOfflineRace(service, legacyGameID, playerID)
	if err != nil {
		return err
	}
	if _, err := service.AbortRace(playerID, race.Ticket); err != nil {
		return fmt.Errorf("offline race abort rejected: %w", err)
	}
	return nil
}
