package game

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"math"
	"slices"
	"strings"

	"wscs2/internal/storage"
)

func (s *Service) StartRace(uid uint64, stageID string) (Race, error) {
	var race Race
	stage, exists := s.rules.Stages[stageID]
	if !exists {
		return race, ErrRules
	}
	var token [24]byte
	if _, err := rand.Read(token[:]); err != nil {
		return race, err
	}
	ticket := hex.EncodeToString(token[:])
	_, err := s.update(uid, func(tx *storage.Tx, p *Player) error {
		now := s.now().UnixMilli()
		if p.ActiveRace != "" {
			var active Race
			if err := tx.Get(racesBucket, p.ActiveRace, &active); err != nil {
				return err
			}
			if active.Result == nil && !active.Aborted && active.ExpiresAt > now {
				return ErrRaceActive
			}
		}
		if _, ok := p.Cars[p.SelectedCar]; !ok {
			return ErrCarNotOwned
		}
		if _, ok := s.rules.Cars[p.SelectedCar]; !ok {
			return ErrCarNotFound
		}
		if p.Energy < stage.EnergyCost {
			return ErrEnergy
		}
		if p.Energy == s.rules.MaxEnergy {
			p.EnergyAt = now / 1000
		}
		p.Energy -= stage.EnergyCost
		p.ActiveRace = ticket
		legacyID, err := tx.NextID(legacyRacesBucket)
		if err != nil {
			return err
		}
		if legacyID == 0 || legacyID > math.MaxInt32 {
			return ErrRules
		}
		if err = tx.Put(legacyRacesBucket, playerKey(legacyID), ticket); err != nil {
			return err
		}
		race = Race{Ticket: ticket, LegacyID: uint32(legacyID), PlayerID: uid, StageID: stageID, CarID: p.SelectedCar,
			StartedAt: now, ExpiresAt: now + int64(s.rules.RaceTTLSeconds)*1000, TurnRewards: slices.Clone(stage.TurnRewards)}
		return tx.Put(racesBucket, ticket, &race)
	})
	return race, err
}

func validTicket(ticket string) bool {
	if len(ticket) != 48 || strings.ToLower(ticket) != ticket {
		return false
	}
	_, err := hex.DecodeString(ticket)
	return err == nil
}

func (s *Service) FinishRace(uid uint64, ticket string, durationMS uint32, won bool) (RaceResult, error) {
	return s.finishRace(uid, ticket, durationMS, won, false, nil)
}

// FinishLegacyRace checks protocol int32 budgets in the same transaction as
// settlement, so an unencodable reply cannot leave a committed reward behind.
// It retains the boolean helper API; original APK requests must use
// FinishLegacyRaceStars to preserve their exact on-wire star value.
func (s *Service) FinishLegacyRace(uid uint64, ticket string, durationMS uint32, won bool) (RaceResult, error) {
	return s.finishRace(uid, ticket, durationMS, won, true, nil)
}

// FinishLegacyRaceStars accepts the APK's exact result: zero is failure and
// 1..3 are success stars. The original value is part of the durable receipt.
// Old boolean-only receipts cannot prove the value and are not silently
// reinterpreted or awarded again through this endpoint.
func (s *Service) FinishLegacyRaceStars(uid uint64, ticket string, durationMS, stars uint32) (RaceResult, error) {
	if stars > 3 {
		return RaceResult{}, ErrRaceInvalid
	}
	return s.finishRace(uid, ticket, durationMS, stars != 0, true, &stars)
}

func (s *Service) finishRace(uid uint64, ticket string, durationMS uint32, won bool, legacy bool, legacyStars *uint32) (RaceResult, error) {
	var result RaceResult
	if s.rulesErr != nil || s.db == nil {
		return result, ErrRules
	}
	if !validTicket(ticket) {
		return result, ErrRaceInvalid
	}
	if legacy && durationMS > math.MaxInt32 {
		return result, ErrRules
	}
	err := s.db.Update(func(tx *storage.Tx) error {
		var race Race
		if err := tx.Get(racesBucket, ticket, &race); err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				return ErrRaceInvalid
			}
			return err
		}
		if race.PlayerID != uid || race.Aborted {
			return ErrRaceInvalid
		}
		if race.Result != nil {
			if race.Result.DurationMS != durationMS || race.Result.Won != won {
				return ErrRaceInvalid
			}
			if legacyStars != nil && (race.Result.LegacyStars == nil || *race.Result.LegacyStars != *legacyStars) {
				return ErrRaceInvalid
			}
			p, err := loadPlayer(tx, uid)
			if err != nil {
				return err
			}
			s.regenerateEnergy(&p, s.now().Unix())
			receipt := race.Result
			if legacy && (!legacyPlayerFits(p) || !legacyRewardFits(receipt.Reward)) {
				return ErrRules
			}
			result = RaceResult{Ticket: receipt.Ticket, StageID: receipt.StageID, Won: receipt.Won,
				DurationMS: receipt.DurationMS, Reward: receipt.Reward, Player: p}
			return nil
		}
		now := s.now().UnixMilli()
		if now > race.ExpiresAt || now < race.StartedAt {
			return ErrRaceInvalid
		}
		stage, exists := s.rules.Stages[race.StageID]
		if !exists {
			return ErrRules
		}
		elapsed := uint64(now - race.StartedAt)
		if durationMS < stage.MinDurationMS || durationMS > stage.MaxDurationMS ||
			uint64(durationMS) > elapsed+uint64(s.rules.FinishToleranceMS) {
			return ErrRaceInvalid
		}
		p, err := loadPlayer(tx, uid)
		if err != nil {
			return err
		}
		if p.ActiveRace != ticket {
			return ErrRaceInvalid
		}
		s.regenerateEnergy(&p, now/1000)
		var reward Reward
		if won {
			reward = stage.Reward
			if err = s.applyReward(&p, reward); err != nil {
				return err
			}
			if p.StageBest == nil {
				p.StageBest = make(map[string]uint32)
			}
			if best, ok := p.StageBest[race.StageID]; !ok || durationMS < best {
				p.StageBest[race.StageID] = durationMS
			}
		}
		p.ActiveRace = ""
		if legacy && (!legacyPlayerFits(p) || !legacyRewardFits(reward)) {
			return ErrRules
		}
		if err = s.save(tx, &p); err != nil {
			return err
		}
		result = RaceResult{Ticket: ticket, StageID: race.StageID, Won: won, DurationMS: durationMS, Reward: reward, Player: p}
		race.Result = &RaceReceipt{Ticket: ticket, StageID: race.StageID, Won: won, DurationMS: durationMS, Reward: reward}
		if legacyStars != nil {
			stars := *legacyStars
			race.Result.LegacyStars = &stars
		}
		return tx.Put(racesBucket, ticket, &race)
	})
	return result, err
}

// AbortRace clears the active race without refunding entry energy.
func (s *Service) AbortRace(uid uint64, ticket string) (Player, error) {
	if !validTicket(ticket) {
		return Player{}, ErrRaceInvalid
	}
	return s.update(uid, func(tx *storage.Tx, p *Player) error {
		var race Race
		if err := tx.Get(racesBucket, ticket, &race); err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				return ErrRaceInvalid
			}
			return err
		}
		if race.PlayerID != uid || race.Result != nil {
			return ErrRaceInvalid
		}
		if p.ActiveRace != ticket && !race.Aborted {
			return ErrRaceInvalid
		}
		race.Aborted = true
		if p.ActiveRace == ticket {
			p.ActiveRace = ""
		}
		return tx.Put(racesBucket, ticket, &race)
	})
}
