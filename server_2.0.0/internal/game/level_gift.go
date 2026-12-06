package game

const levelGiftBucket = "benefit_level_gift"

type LevelGiftState struct {
	BenefitMeta
	FreeClaimed map[uint32]bool `json:"free_claimed"`
	BuyClaimed  map[uint32]bool `json:"buy_claimed"`
}

// InitLevelGift creates state for explicit free/purchasable level thresholds,
// with neither grants nor debits. Empty lists need an explicit trusted catalog.
func (s *Service) InitLevelGift(uid uint64, definition BenefitCatalog) (LevelGiftState, error) {
	var state LevelGiftState
	catalog, err := normalizeBenefitCatalog(definition, false)
	if err != nil {
		return state, err
	}
	err = s.initBenefit(uid, catalog, levelGiftBucket, &state, func() {
		state.FreeClaimed, state.BuyClaimed = claimFlags(catalog.FreeIDs), claimFlags(catalog.BuyIDs)
	})
	return state, err
}
