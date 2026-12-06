package game

const luckyBoxBucket = "benefit_lucky_box"

type LuckyBoxState struct {
	BenefitMeta
	CurrentID    uint32   `json:"current_id"`
	RewardStates []uint32 `json:"reward_states"`
}

// InitLuckyBox records no purchased/current box and no claimed rewards. The
// configured FreeIDs identify catalog rows; no box purchase is performed.
func (s *Service) InitLuckyBox(uid uint64, definition BenefitCatalog) (LuckyBoxState, error) {
	var state LuckyBoxState
	catalog, err := normalizeBenefitCatalog(definition, false)
	if err != nil || len(catalog.BuyIDs) != 0 {
		return state, ErrRules
	}
	err = s.initBenefit(uid, catalog, luckyBoxBucket, &state, func() { state.RewardStates = []uint32{} })
	return state, err
}
