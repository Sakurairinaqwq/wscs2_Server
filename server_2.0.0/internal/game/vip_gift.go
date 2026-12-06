package game

const vipGiftBucket = "benefit_vip_gift"

type VipGiftState struct {
	BenefitMeta
	FreeClaimed        map[uint32]bool `json:"free_claimed"`
	BuyClaimed         map[uint32]bool `json:"buy_claimed"`
	VIPExp             uint32          `json:"vip_exp"`
	HasClaimedVIPExp   bool            `json:"has_claimed_vip_exp"`
	LastVIPExpClaimDay string          `json:"last_vip_exp_claim_day,omitempty"`
}

// InitVipGift creates unclaimed/free and unpurchased VIP gift records. VIP tier
// zero is a valid catalog key. No payment or VIP experience is created here.
func (s *Service) InitVipGift(uid uint64, definition BenefitCatalog) (VipGiftState, error) {
	var state VipGiftState
	catalog, err := normalizeBenefitCatalog(definition, true)
	if err != nil {
		return state, err
	}
	err = s.initBenefit(uid, catalog, vipGiftBucket, &state, func() {
		state.FreeClaimed, state.BuyClaimed = claimFlags(catalog.FreeIDs), claimFlags(catalog.BuyIDs)
	})
	return state, err
}
