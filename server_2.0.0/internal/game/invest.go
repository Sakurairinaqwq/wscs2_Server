package game

const investBucket = "benefit_invest"

type InvestState struct {
	BenefitMeta
	Active        bool            `json:"active"`
	ClaimedLevels map[uint32]bool `json:"claimed_levels"`
}

// InitInvest records an account's unactivated, unclaimed investment state.
// FreeIDs are configured reward thresholds. Activation/claiming is not implied.
func (s *Service) InitInvest(uid uint64, definition BenefitCatalog) (InvestState, error) {
	var state InvestState
	catalog, err := normalizeBenefitCatalog(definition, false)
	if err != nil || len(catalog.BuyIDs) != 0 {
		return state, ErrRules
	}
	err = s.initBenefit(uid, catalog, investBucket, &state, func() { state.ClaimedLevels = claimFlags(catalog.FreeIDs) })
	return state, err
}
