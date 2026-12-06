package game

import (
	"errors"
	"math"

	"wscs2/internal/storage"
)

// ResolveLegacyCar only returns explicit, validated configuration mappings.
func (s *Service) ResolveLegacyCar(id uint32) (string, bool) {
	if s.rulesErr != nil || id == 0 {
		return "", false
	}
	car, ok := s.legacyCars[id]
	return car, ok
}

func (s *Service) LegacyCarID(carID string) (uint32, bool) {
	if s.rulesErr != nil {
		return 0, false
	}
	car, ok := s.rules.Cars[carID]
	return car.LegacyID, ok && car.LegacyID != 0
}

// GetLegacyRace resolves the original protocol's positive int32 game_id to a
// cryptographically random ticket. Both IDs and their ownership survive restarts.
func (s *Service) GetLegacyRace(uid uint64, legacyID uint32) (Race, error) {
	var race Race
	if s.rulesErr != nil || s.db == nil {
		return race, ErrRules
	}
	if legacyID == 0 || legacyID > math.MaxInt32 {
		return race, ErrRaceInvalid
	}
	err := s.db.View(func(tx *storage.Tx) error {
		var ticket string
		if err := tx.Get(legacyRacesBucket, playerKey(uint64(legacyID)), &ticket); err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				return ErrRaceInvalid
			}
			return err
		}
		if err := tx.Get(racesBucket, ticket, &race); err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				return ErrRaceInvalid
			}
			return err
		}
		if race.PlayerID != uid || race.LegacyID != legacyID {
			return ErrRaceInvalid
		}
		return nil
	})
	return race, err
}

func legacyPlayerFits(p Player) bool {
	if p.Coin > math.MaxInt32 || p.Gem > math.MaxInt32 || p.Exp > math.MaxInt32 ||
		p.Level > math.MaxInt32 || p.Energy > math.MaxInt32 || p.Icon > math.MaxInt32 || p.GuideStep > math.MaxInt32 {
		return false
	}
	for _, id := range p.Tutorials {
		if id > math.MaxInt32 {
			return false
		}
	}
	for _, car := range p.Cars {
		if car.Level > math.MaxInt32 || car.PaintID > math.MaxInt32 || car.TirebossID > math.MaxInt32 {
			return false
		}
		for _, equipment := range car.Equips {
			if equipment.ID > math.MaxInt32 || equipment.ItemID > math.MaxInt32 {
				return false
			}
			for _, partID := range equipment.Parts {
				if partID > math.MaxInt32 {
					return false
				}
			}
		}
	}
	return true
}

func legacyRewardFits(r Reward) bool {
	return r.Coin <= math.MaxInt32 && r.Gem <= math.MaxInt32 && r.Exp <= math.MaxInt32 && r.Energy <= math.MaxInt32
}
