package game

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Rules are local reconstruction settings. APK model names are known, but the
// original remote economy tables are not bundled: these values are development
// defaults, not a claim to reproduce the original live game's balance.
type Rules struct {
	InitialCoin       uint64               `json:"initial_coin"`
	InitialGem        uint64               `json:"initial_gem"`
	InitialEnergy     uint32               `json:"initial_energy"`
	MaxEnergy         uint32               `json:"max_energy"`
	EnergyRegenSec    uint32               `json:"energy_regen_sec"`
	StarterCar        string               `json:"starter_car"`
	Cars              map[string]CarRule   `json:"cars"`
	Stages            map[string]StageRule `json:"stages"`
	DailyReward       Reward               `json:"daily_reward"`
	RaceTTLSeconds    uint32               `json:"race_ttl_seconds"`
	FinishToleranceMS uint32               `json:"finish_tolerance_ms"`
	MaxNameRunes      int                  `json:"max_name_runes"`
	// Optional explicit development save seed; no race or reward is generated.
	InitialCompletedStages map[string]uint32 `json:"initial_completed_stages,omitempty"`
}

type CarRule struct {
	// Zero means no original numeric ID has been established from evidence.
	LegacyID          uint32   `json:"legacy_id,omitempty"`
	CoinPrice         uint64   `json:"coin_price"`
	GemPrice          uint64   `json:"gem_price"`
	MaxLevel          uint32   `json:"max_level"`
	UpgradeBaseCoin   uint64   `json:"upgrade_base_coin"`
	UpgradeStepCoin   uint64   `json:"upgrade_step_coin"`
	DefaultPaintID    uint32   `json:"default_paint_id,omitempty"`
	DefaultTirebossID uint32   `json:"default_tireboss_id,omitempty"`
	DefaultEquipIDs   []uint32 `json:"default_equip_ids,omitempty"`
}

type StageRule struct {
	EnergyCost    uint32 `json:"energy_cost"`
	Reward        Reward `json:"reward"`
	MinDurationMS uint32 `json:"min_duration_ms"`
	MaxDurationMS uint32 `json:"max_duration_ms"`
	// Empty disables turns. A configured policy has the client's three slots;
	// amounts and costs are explicit local rules, not recovered live balance.
	TurnRewards []TurnRewardRule `json:"turn_rewards,omitempty"`
}

type TurnRewardRule struct {
	Reward   Reward `json:"reward"`
	CoinCost uint64 `json:"coin_cost"`
	GemCost  uint64 `json:"gem_cost"`
}

func validTurnRewards(turns []TurnRewardRule) bool {
	if len(turns) == 0 {
		return true
	}
	if len(turns) != 3 {
		return false
	}
	for _, turn := range turns {
		// GDBRewardBase::GetCoin confirms coin's wire type 5. Other reward
		// enums are not established here, so do not invent display mappings.
		if turn.Reward.Coin == 0 || turn.Reward.Coin > math.MaxInt32 || turn.Reward.Gem != 0 ||
			turn.Reward.Exp != 0 || turn.Reward.Energy != 0 || turn.CoinCost > math.MaxInt32 ||
			turn.GemCost > math.MaxInt32 || (turn.CoinCost != 0 && turn.GemCost != 0) {
			return false
		}
	}
	return true
}

func DefaultRules() Rules {
	car := func(price uint64) CarRule {
		return CarRule{CoinPrice: price, MaxLevel: 10, UpgradeBaseCoin: 500, UpgradeStepCoin: 250}
	}
	return Rules{
		InitialCoin: 10000, InitialGem: 100, InitialEnergy: 20, MaxEnergy: 20,
		EnergyRegenSec: 300, StarterCar: "golfgti", RaceTTLSeconds: 1800,
		FinishToleranceMS: 1500, MaxNameRunes: 16,
		Cars: map[string]CarRule{
			"golfgti": car(0), "370z": car(5000), "camaro": car(10000), "r8": car(30000),
		},
		Stages: map[string]StageRule{
			"stage_bridge_random": {EnergyCost: 2, Reward: Reward{Coin: 300, Exp: 40}, MinDurationMS: 10000, MaxDurationMS: 900000},
			"stage_city_drift":    {EnergyCost: 3, Reward: Reward{Coin: 500, Exp: 60}, MinDurationMS: 15000, MaxDurationMS: 900000},
			"stage_parking_drift": {EnergyCost: 3, Reward: Reward{Coin: 500, Exp: 60}, MinDurationMS: 15000, MaxDurationMS: 900000},
		},
		DailyReward: Reward{Coin: 1000, Gem: 10, Energy: 5},
	}
}

func (r Rules) Validate() error {
	if len(r.InitialCompletedStages) > 1024 {
		return fmt.Errorf("too many initial completed stages")
	}
	for key, duration := range r.InitialCompletedStages {
		if !validCompletedStageKey(key) || duration == 0 || duration > math.MaxInt32 {
			return fmt.Errorf("invalid initial completed stage %q", key)
		}
	}
	if r.MaxEnergy == 0 || r.InitialEnergy > r.MaxEnergy || r.EnergyRegenSec == 0 {
		return fmt.Errorf("invalid energy rules")
	}
	if _, ok := r.Cars[r.StarterCar]; !ok || len(r.Stages) == 0 {
		return fmt.Errorf("starter car or stages missing")
	}
	if r.RaceTTLSeconds == 0 || r.MaxNameRunes < 1 || r.MaxNameRunes > 64 {
		return fmt.Errorf("invalid race TTL or name limit")
	}
	legacyCars := make(map[uint32]bool)
	for id, car := range r.Cars {
		if id == "" || car.MaxLevel == 0 || car.MaxLevel > math.MaxInt32 || car.LegacyID > math.MaxInt32 || car.DefaultPaintID > math.MaxInt32 || car.DefaultTirebossID > math.MaxInt32 {
			return fmt.Errorf("invalid car %q", id)
		}
		if len(car.DefaultEquipIDs) != 0 && len(car.DefaultEquipIDs) != 6 {
			return fmt.Errorf("car %q needs exactly six default equipment slots or no equipment", id)
		}
		for _, equipmentID := range car.DefaultEquipIDs {
			if equipmentID > math.MaxInt32 {
				return fmt.Errorf("invalid equipment catalog ID for car %q", id)
			}
		}
		if car.LegacyID != 0 {
			if legacyCars[car.LegacyID] {
				return fmt.Errorf("duplicate car legacy ID %d", car.LegacyID)
			}
			legacyCars[car.LegacyID] = true
		}
	}
	for id, stage := range r.Stages {
		if id == "" || stage.MinDurationMS == 0 || stage.MaxDurationMS < stage.MinDurationMS ||
			stage.EnergyCost > r.MaxEnergy || uint64(stage.MaxDurationMS) > uint64(r.RaceTTLSeconds)*1000 {
			return fmt.Errorf("invalid stage %q", id)
		}
		if !validTurnRewards(stage.TurnRewards) {
			return fmt.Errorf("invalid turn rewards for stage %q", id)
		}
	}
	return nil
}

func validCompletedStageKey(key string) bool {
	parts := strings.Split(key, "-")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if len(part) == 0 || len(part) > 10 {
			return false
		}
		for i := range len(part) {
			if part[i] < '0' || part[i] > '9' {
				return false
			}
		}
		value, err := strconv.ParseUint(part, 10, 31)
		if err != nil || value == 0 {
			return false
		}
	}
	return true
}
