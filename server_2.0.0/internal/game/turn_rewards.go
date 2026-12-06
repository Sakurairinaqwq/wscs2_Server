package game

import (
	"errors"
	"math"

	"wscs2/internal/storage"
)

// ClaimRaceTurns settles a cumulative count (1..3), not a visual card index.
// Missing earlier slots are charged and rewarded in order in one transaction.
func (s *Service) ClaimRaceTurns(uid uint64, ticket, stageID string, turnNum uint32) (Player, error) {
	if !validTicket(ticket) {
		return Player{}, ErrRaceInvalid
	}
	return s.claimRaceTurns(uid, ticket, 0, stageID, turnNum, false)
}

// ClaimLegacyRaceTurns resolves game_id, checks ownership, and enforces int32
// response budgets inside the same persistent transaction as the payout.
func (s *Service) ClaimLegacyRaceTurns(uid uint64, gameID uint32, stageID string, turnNum uint32) (Player, error) {
	if gameID == 0 || gameID > math.MaxInt32 {
		return Player{}, ErrRaceInvalid
	}
	return s.claimRaceTurns(uid, "", gameID, stageID, turnNum, true)
}

func (s *Service) claimRaceTurns(uid uint64, ticket string, legacyID uint32, stageID string, turnNum uint32, legacy bool) (Player, error) {
	var p Player
	if s.rulesErr != nil || s.db == nil {
		return p, ErrRules
	}
	if turnNum == 0 || turnNum > 3 {
		return p, ErrRaceInvalid
	}
	err := s.db.Update(func(tx *storage.Tx) error {
		if legacyID != 0 {
			if err := tx.Get(legacyRacesBucket, playerKey(uint64(legacyID)), &ticket); err != nil {
				if errors.Is(err, storage.ErrNotFound) {
					return ErrRaceInvalid
				}
				return err
			}
		}
		var race Race
		if err := tx.Get(racesBucket, ticket, &race); err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				return ErrRaceInvalid
			}
			return err
		}
		if race.PlayerID != uid || race.StageID != stageID || race.Aborted || (legacyID != 0 && race.LegacyID != legacyID) {
			return ErrRaceInvalid
		}
		if race.Result == nil || !race.Result.Won {
			return ErrRaceUnfinished
		}
		if len(race.TurnRewards) != 3 || !validTurnRewards(race.TurnRewards) || race.TurnClaimed > 3 {
			return ErrRules
		}
		var err error
		p, err = loadPlayer(tx, uid)
		if err != nil {
			return err
		}
		s.regenerateEnergy(&p, s.now().Unix())
		if legacy && !s.legacyTurnPlayerFits(p) {
			return ErrRules
		}
		// Durable cumulative receipts make both fresh-flow retries and lower
		// cumulative retries harmless, including after process/database reopen.
		if turnNum <= race.TurnClaimed {
			return nil
		}
		for slot := race.TurnClaimed; slot < turnNum; slot++ {
			turn := race.TurnRewards[slot]
			if p.Coin < turn.CoinCost {
				return ErrCoin
			}
			if p.Gem < turn.GemCost {
				return ErrGem
			}
			p.Coin -= turn.CoinCost
			p.Gem -= turn.GemCost
			if err = s.applyReward(&p, turn.Reward); err != nil {
				return err
			}
		}
		if legacy && !s.legacyTurnPlayerFits(p) {
			return ErrRules
		}
		if err = s.save(tx, &p); err != nil {
			return err
		}
		race.TurnClaimed = turnNum
		return tx.Put(racesBucket, ticket, &race)
	})
	return p, err
}

// player_info encodes the selected/starter car IDs in addition to balances.
// Check their explicit mappings before committing a legacy turn payout.
func (s *Service) legacyTurnPlayerFits(p Player) bool {
	if !legacyPlayerFits(p) {
		return false
	}
	if _, ok := s.LegacyCarID(p.SelectedCar); !ok {
		return false
	}
	_, ok := s.LegacyCarID(s.rules.StarterCar)
	return ok
}
