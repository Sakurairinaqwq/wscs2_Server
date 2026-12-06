// Package game owns authoritative player state and atomic game operations.
package game

// Player is the persisted aggregate; clients never provide balances or rewards.
type Player struct {
	ID          uint64            `json:"id"`
	Identity    string            `json:"identity"`
	Name        string            `json:"name"`
	Icon        uint32            `json:"icon"`
	GuideStep   uint32            `json:"guide_step"`
	Tutorials   []uint32          `json:"tutorials"`
	Level       uint32            `json:"level"`
	Exp         uint64            `json:"exp"`
	Coin        uint64            `json:"coin"`
	Gem         uint64            `json:"gem"`
	Energy      uint32            `json:"energy"`
	EnergyAt    int64             `json:"energy_at"`
	SelectedCar string            `json:"selected_car"`
	Cars        map[string]Car    `json:"cars"`
	StageBest   map[string]uint32 `json:"stage_best"`
	ActiveRace  string            `json:"active_race,omitempty"`
	LastDaily   string            `json:"last_daily,omitempty"`
	Revision    uint64            `json:"revision"`
	CreatedAt   int64             `json:"created_at"`
	UpdatedAt   int64             `json:"updated_at"`
}

type Car struct {
	ID         string `json:"id"`
	Level      uint32 `json:"level"`
	PaintID    uint32 `json:"paint_id"`
	TirebossID uint32 `json:"tireboss_id"`
	// Six positions: engine, turbo, nos, gearbox, suspension, tire. Empty means
	// no default equipment configured; a zero element is an unoccupied slot.
	Equips []Equipment `json:"equips"`
}

type Equipment struct {
	ID     uint32   `json:"id"`
	ItemID uint32   `json:"item_id"`
	Parts  []uint32 `json:"parts"`
}

type Reward struct {
	Coin   uint64 `json:"coin"`
	Gem    uint64 `json:"gem"`
	Exp    uint64 `json:"exp"`
	Energy uint32 `json:"energy"`
}

type Race struct {
	Ticket    string       `json:"ticket"`
	LegacyID  uint32       `json:"legacy_id"`
	PlayerID  uint64       `json:"player_id"`
	StageID   string       `json:"stage_id"`
	CarID     string       `json:"car_id"`
	StartedAt int64        `json:"started_at"` // Unix milliseconds.
	ExpiresAt int64        `json:"expires_at"` // Unix milliseconds.
	Aborted   bool         `json:"aborted"`
	Result    *RaceReceipt `json:"result,omitempty"`
	// Snapshot taken at start; changing rules cannot alter a pending payout.
	TurnRewards []TurnRewardRule `json:"turn_rewards,omitempty"`
	TurnClaimed uint32           `json:"turn_claimed"`
}

// RaceReceipt is persisted once per race. Player is deliberately excluded so
// history storage grows with receipts, rather than races × entire player state.
type RaceReceipt struct {
	Ticket     string `json:"ticket"`
	StageID    string `json:"stage_id"`
	Won        bool   `json:"won"`
	DurationMS uint32 `json:"duration_ms"`
	Reward     Reward `json:"reward"`
	// nil is an older/boolean-only receipt with no proven original star
	// value. A pointer preserves an explicit legacy failure value of zero.
	LegacyStars *uint32 `json:"legacy_stars,omitempty"`
}

type RaceResult struct {
	Ticket     string `json:"ticket"`
	StageID    string `json:"stage_id"`
	Won        bool   `json:"won"`
	DurationMS uint32 `json:"duration_ms"`
	Reward     Reward `json:"reward"`
	Player     Player `json:"player"`
}
