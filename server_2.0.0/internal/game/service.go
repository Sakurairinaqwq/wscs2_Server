package game

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"wscs2/internal/storage"
)

const (
	playersBucket     = "players"
	accountsBucket    = "accounts"
	racesBucket       = "races"
	legacyRacesBucket = "legacy_races"
)

type Service struct {
	db           *storage.DB
	rules        Rules
	rulesErr     error
	now          func() time.Time
	legacyCars   map[uint32]string
	carOwnership carOwnershipCache
}

// New copies configuration maps so callers cannot mutate live game rules.
// Invalid rules produce ErrRules from operations; callers can Validate at boot.
func New(db *storage.DB, rules Rules) *Service {
	cars := make(map[string]CarRule, len(rules.Cars))
	legacyCars := make(map[uint32]string)
	for id, rule := range rules.Cars {
		rule.DefaultEquipIDs = slices.Clone(rule.DefaultEquipIDs)
		cars[id] = rule
		if rule.LegacyID != 0 {
			legacyCars[rule.LegacyID] = id
		}
	}
	stages := make(map[string]StageRule, len(rules.Stages))
	for id, rule := range rules.Stages {
		rule.TurnRewards = slices.Clone(rule.TurnRewards)
		stages[id] = rule
	}
	rules.Cars, rules.Stages = cars, stages
	rules.InitialCompletedStages = maps.Clone(rules.InitialCompletedStages)
	return &Service{db: db, rules: rules, rulesErr: rules.Validate(), now: time.Now, legacyCars: legacyCars}
}

func playerKey(id uint64) string { return strconv.FormatUint(id, 10) }

func loadPlayer(tx *storage.Tx, uid uint64) (Player, error) {
	var p Player
	if uid == 0 {
		return p, ErrPlayerNotFound
	}
	err := tx.Get(playersBucket, playerKey(uid), &p)
	if errors.Is(err, storage.ErrNotFound) {
		return p, ErrPlayerNotFound
	}
	return p, err
}

func (s *Service) Login(identity string) (Player, error) {
	var p Player
	if s.rulesErr != nil || s.db == nil {
		return p, ErrRules
	}
	identity = strings.TrimSpace(identity)
	if identity == "" || len(identity) > 256 || !utf8.ValidString(identity) || strings.IndexFunc(identity, unicode.IsControl) >= 0 {
		return p, ErrIdentity
	}
	hash := sha256.Sum256([]byte(identity))
	accountKey := hex.EncodeToString(hash[:])
	err := s.db.Update(func(tx *storage.Tx) error {
		var uid uint64
		err := tx.Get(accountsBucket, accountKey, &uid)
		if err == nil {
			p, err = loadPlayer(tx, uid)
			if err != nil {
				return err
			}
			if p.Identity != identity {
				return ErrIdentity
			}
			if s.regenerateEnergy(&p, s.now().Unix()) {
				return s.save(tx, &p)
			}
			return nil
		}
		if !errors.Is(err, storage.ErrNotFound) {
			return err
		}
		uid, err = tx.NextID(playersBucket)
		if err != nil {
			return err
		}
		now := s.now().Unix()
		starter, err := s.newCar(tx, s.rules.StarterCar)
		if err != nil {
			return err
		}
		completedStages := make(map[string]uint32, len(s.rules.InitialCompletedStages))
		for key, duration := range s.rules.InitialCompletedStages {
			completedStages[key] = duration
		}
		p = Player{
			ID: uid, Identity: identity, Name: fmt.Sprintf("车手%d", uid), Level: 1,
			Coin: s.rules.InitialCoin, Gem: s.rules.InitialGem, Energy: s.rules.InitialEnergy,
			EnergyAt: now, SelectedCar: s.rules.StarterCar,
			Cars:      map[string]Car{s.rules.StarterCar: starter},
			StageBest: completedStages, CreatedAt: now,
		}
		if err = tx.Put(accountsBucket, accountKey, uid); err != nil {
			return err
		}
		return s.save(tx, &p)
	})
	return p, err
}

// Get is a read transaction, so concurrent profile reads do not serialize with
// one another. Regeneration is projected until the next authoritative write.
func (s *Service) Get(uid uint64) (Player, error) {
	var p Player
	if s.rulesErr != nil || s.db == nil {
		return p, ErrRules
	}
	err := s.db.View(func(tx *storage.Tx) error {
		var err error
		p, err = loadPlayer(tx, uid)
		return err
	})
	if err == nil {
		s.regenerateEnergy(&p, s.now().Unix())
	}
	return p, err
}

// ValidateName checks and normalizes a name without changing persistent state.
func (s *Service) ValidateName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if !utf8.ValidString(name) || utf8.RuneCountInString(name) == 0 || utf8.RuneCountInString(name) > s.rules.MaxNameRunes ||
		strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return "", ErrName
	}
	return name, nil
}

func (s *Service) Rename(uid uint64, name string) (Player, error) {
	name, err := s.ValidateName(name)
	if err != nil {
		return Player{}, ErrName
	}
	return s.update(uid, func(_ *storage.Tx, p *Player) error { p.Name = name; return nil })
}

func (s *Service) update(uid uint64, change func(*storage.Tx, *Player) error) (Player, error) {
	var p Player
	if s.rulesErr != nil || s.db == nil {
		return p, ErrRules
	}
	err := s.db.Update(func(tx *storage.Tx) error {
		var err error
		p, err = loadPlayer(tx, uid)
		if err != nil {
			return err
		}
		s.regenerateEnergy(&p, s.now().Unix())
		if err = change(tx, &p); err != nil {
			return err
		}
		return s.save(tx, &p)
	})
	return p, err
}

func (s *Service) save(tx *storage.Tx, p *Player) error {
	p.Revision++
	p.UpdatedAt = s.now().Unix()
	return tx.Put(playersBucket, playerKey(p.ID), p)
}

func (s *Service) regenerateEnergy(p *Player, now int64) bool {
	if p.Energy >= s.rules.MaxEnergy {
		if p.EnergyAt != now {
			p.EnergyAt = now
			return true
		}
		return false
	}
	if now <= p.EnergyAt || s.rules.EnergyRegenSec == 0 {
		return false
	}
	ticks := uint64(now-p.EnergyAt) / uint64(s.rules.EnergyRegenSec)
	if ticks == 0 {
		return false
	}
	missing := uint64(s.rules.MaxEnergy - p.Energy)
	if ticks >= missing {
		p.Energy = s.rules.MaxEnergy
		p.EnergyAt = now
	} else {
		p.Energy += uint32(ticks)
		p.EnergyAt += int64(ticks * uint64(s.rules.EnergyRegenSec))
	}
	return true
}

func add64(value, amount uint64) (uint64, error) {
	if amount > math.MaxUint64-value {
		return value, ErrRules
	}
	return value + amount, nil
}

func (s *Service) applyReward(p *Player, reward Reward) error {
	var err error
	if p.Coin, err = add64(p.Coin, reward.Coin); err != nil {
		return err
	}
	if p.Gem, err = add64(p.Gem, reward.Gem); err != nil {
		return err
	}
	if p.Exp, err = add64(p.Exp, reward.Exp); err != nil {
		return err
	}
	energy := uint64(p.Energy) + uint64(reward.Energy)
	if energy >= uint64(s.rules.MaxEnergy) {
		p.Energy = s.rules.MaxEnergy
		p.EnergyAt = s.now().Unix()
	} else {
		p.Energy = uint32(energy)
	}
	// A simple development progression, deliberately separate from APK assets.
	level := p.Exp/1000 + 1
	if level > 100 {
		level = 100
	}
	p.Level = uint32(level)
	return nil
}
