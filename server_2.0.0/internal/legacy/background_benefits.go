package legacy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"wscs2/internal/game"
)

// BackgroundBenefitProvider describes verified local development definitions,
// never an unconditional empty success for any init endpoint.
type BackgroundBenefitProvider interface {
	BackgroundBenefit(route string) (BackgroundBenefitDefinition, bool)
}

type BackgroundBenefitDefinition struct {
	Catalog    game.BenefitCatalog
	OrderedIDs []uint32
}

var backgroundBenefitTableIDs = map[string]uint32{
	"operation_invest": 49, "operation_luckybox": 50, "operation_levelbonus": 47,
	"player_vip": 38, "iap_vipcard": 13, "reward": 17, "global": 10,
}

func (p *directoryTables) BackgroundBenefit(route string) (BackgroundBenefitDefinition, bool) {
	definition, ok := p.backgroundBenefits[route]
	definition.Catalog.FreeIDs = slices.Clone(definition.Catalog.FreeIDs)
	definition.Catalog.BuyIDs = slices.Clone(definition.Catalog.BuyIDs)
	definition.Catalog.CompatibleFingerprints = slices.Clone(definition.Catalog.CompatibleFingerprints)
	definition.OrderedIDs = slices.Clone(definition.OrderedIDs)
	return definition, ok
}

func configuredBackgroundBenefits(sources map[string][]byte) map[string]BackgroundBenefitDefinition {
	definitions := make(map[string]BackgroundBenefitDefinition)
	if definition, ok := configuredInvestDefinition(sources["operation_invest"], sources["reward"]); ok {
		definitions["initInvest"] = definition
	}
	if ids, ok := configuredLockedRows(sources["operation_luckybox"], "id", map[string]string{"price": "0", "unit": "", "reward": ""}); ok {
		definitions["initLuckyBox"] = backgroundDefinition("initLuckyBox", ids, nil, ids, sources["operation_luckybox"])
	}
	if levels, ok := configuredLockedRows(sources["operation_levelbonus"], "level", map[string]string{
		"price": "0", "unit": "", "reward": "", "buy_reward": "", "name": "", "icon": "", "bg": "", "buy_icon": "", "buy_bg": "",
	}); ok {
		definitions["initLevelGift"] = backgroundDefinition("initLevelGift", levels, levels, levels, sources["operation_levelbonus"])
	}
	if configuredNoVipGift(sources["player_vip"]) && configuredNoVipCard(sources["iap_vipcard"]) {
		definitions["initVipGift"] = backgroundDefinition("initVipGift", nil, nil, nil, sources["player_vip"], sources["iap_vipcard"])
	}
	return definitions
}

func backgroundDefinition(route string, free, buy, ordered []uint32, source ...[]byte) BackgroundBenefitDefinition {
	// Canonical JSON framing prevents ambiguous concatenated table inputs. A
	// changed definition must be migrated explicitly rather than reset claims.
	data, _ := json.Marshal(struct {
		Route  string
		Source [][]byte
	}{route, source})
	digest := sha256.Sum256(data)
	return BackgroundBenefitDefinition{Catalog: game.BenefitCatalog{Fingerprint: hex.EncodeToString(digest[:]), FreeIDs: slices.Clone(free), BuyIDs: slices.Clone(buy)}, OrderedIDs: slices.Clone(ordered)}
}

func benefitRows(data []byte) ([]map[string]string, bool) {
	var root struct{ XMLName xml.Name }
	if err := xml.Unmarshal(data, &root); err != nil || root.XMLName.Space != "" {
		return nil, false
	}
	rows, ok := configuredRows(data)
	if !ok || len(rows) > 1024 {
		return nil, false
	}
	result := make([]map[string]string, 0, len(rows))
	for _, row := range rows {
		if row.XMLName.Space != "" {
			return nil, false
		}
		attributes := make(map[string]string)
		for _, attr := range row.Attributes {
			if attr.Name.Space != "" {
				return nil, false
			}
			if _, duplicate := attributes[attr.Name.Local]; duplicate {
				return nil, false
			}
			attributes[attr.Name.Local] = attr.Value
		}
		result = append(result, attributes)
	}
	return result, true
}

func positiveBenefitID(value string) (uint32, bool) {
	if value == "" || strings.TrimSpace(value) != value {
		return 0, false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	id, err := strconv.ParseUint(value, 10, 31)
	return uint32(id), err == nil && id != 0
}

func benefitIDList(value string, unique bool) ([]uint32, bool) {
	parts := strings.Split(value, ",")
	if len(parts) > 1024 {
		return nil, false
	}
	ids := make([]uint32, 0, len(parts))
	seen := make(map[uint32]bool)
	for _, part := range parts {
		id, ok := positiveBenefitID(part)
		if !ok || (unique && seen[id]) {
			return nil, false
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids, true
}

func configuredLockedRows(data []byte, key string, required map[string]string) ([]uint32, bool) {
	rows, ok := benefitRows(data)
	if !ok {
		return nil, false
	}
	ids := make([]uint32, 0, len(rows))
	seen := make(map[uint32]bool)
	for _, row := range rows {
		id, ok := positiveBenefitID(row[key])
		if !ok || seen[id] || len(row) != len(required)+1 {
			return nil, false
		}
		seen[id] = true
		for field, value := range required {
			if actual, exists := row[field]; !exists || actual != value {
				return nil, false
			}
		}
		ids = append(ids, id)
	}
	return ids, true
}

func configuredNoVipGift(data []byte) bool {
	rows, ok := benefitRows(data)
	if !ok || len(rows) != 1 || rows[0]["vip"] != "0" {
		return false
	}
	for _, field := range []string{"gift_free", "gift_buy", "gift_buy_price_type"} {
		if value, exists := rows[0][field]; !exists || value != "" {
			return false
		}
	}
	for _, field := range []string{"charge_gem", "charge_rmb", "gift_buy_original", "gift_buy_discount", "gift_buy_price_num"} {
		if value, exists := rows[0][field]; !exists || value != "0" {
			return false
		}
	}
	return true
}

func configuredNoVipCard(data []byte) bool {
	rows, ok := benefitRows(data)
	if !ok || !disabledPaymentCatalog(data) {
		return false
	}
	seen := make(map[uint32]bool)
	for _, row := range rows {
		id, ok := positiveBenefitID(row["id"])
		if !ok || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func (h *handler) initBackgroundBenefit(req request) (string, *builder, error) {
	provider, ok := h.tables.(BackgroundBenefitProvider)
	if !ok {
		return "", nil, game.ErrRules
	}
	definition, ok := provider.BackgroundBenefit(req.route)
	if !ok {
		return "", nil, game.ErrRules
	}
	switch req.route {
	case "initInvest":
		state, err := h.service.InitInvest(req.uid, definition.Catalog)
		if err != nil {
			return "", nil, err
		}
		p, err := h.service.Get(req.uid)
		if err != nil {
			return "", nil, err
		}
		active := uint64(0)
		if state.Active {
			active = 1
		}
		response := h.response("s2c_init_invest", req).u("active", active)
		// Native Invest.ShowPanel indexes this array by the configured reward
		// position, without a length check. Preserve configuration order.
		for _, level := range definition.OrderedIDs {
			claimed, exists := state.ClaimedLevels[level]
			if !exists {
				return "", nil, game.ErrRules
			}
			status := uint64(0)
			if claimed {
				// Local shared gift-state convention; an investment claim
				// mutation is not exposed by this initialization implementation.
				status = 2
			} else if state.Active && p.Level >= level {
				status = 1
			}
			response.nested("list", h.schema.build("IntObj").u("id", uint64(level)).u("count", status))
		}
		return "s2c_init_invest", response, nil
	case "initLuckyBox":
		state, err := h.service.InitLuckyBox(req.uid, definition.Catalog)
		if err != nil {
			return "", nil, err
		}
		// Only the current development never-started policy has been proven.
		// Do not activate the empty-reward placeholder by returning cur=1.
		if state.CurrentID != 0 {
			return "", nil, game.ErrRules
		}
		for _, flag := range state.RewardStates {
			if flag != 0 {
				return "", nil, game.ErrRules
			}
		}
		response := h.response("s2c_init_lucky_box", req).u("cur_lucky_box", 0)
		for range definition.OrderedIDs {
			response.u("lucky_box_reward_list", 0)
		}
		return "s2c_init_lucky_box", response, nil
	case "initVipGift":
		state, err := h.service.InitVipGift(req.uid, definition.Catalog)
		if err != nil {
			return "", nil, err
		}
		if state.VIPExp > math.MaxInt32 || len(state.FreeClaimed) != 0 || len(state.BuyClaimed) != 0 {
			return "", nil, game.ErrRules
		}
		hasClaimed := uint64(0)
		if state.HasClaimedVIPExp {
			day, err := time.Parse("2006-01-02", state.LastVIPExpClaimDay)
			if err != nil || day.Format("2006-01-02") != state.LastVIPExpClaimDay {
				return "", nil, game.ErrRules
			}
			if state.LastVIPExpClaimDay == h.now().UTC().Format("2006-01-02") {
				hasClaimed = 1
			}
		} else if state.LastVIPExpClaimDay != "" {
			return "", nil, game.ErrRules
		}
		return "s2c_init_vip_gift", h.response("s2c_init_vip_gift", req).u("vip_exp", uint64(state.VIPExp)).u("has_get_vip_exp", hasClaimed), nil
	case "initLevelGift":
		state, err := h.service.InitLevelGift(req.uid, definition.Catalog)
		if err != nil {
			return "", nil, err
		}
		response := h.response("s2c_init_level_gift", req)
		// Both arrays must exist for native GetLevelGiftValid. Empty reward
		// definitions stay locked (0), never become receivable fake offers.
		for _, level := range definition.OrderedIDs {
			for _, list := range []struct {
				field string
				flags map[uint32]bool
			}{{"list", state.FreeClaimed}, {"buy_list", state.BuyClaimed}} {
				claimed, exists := list.flags[level]
				if !exists {
					return "", nil, game.ErrRules
				}
				status := uint64(0)
				if claimed {
					status = 2
				}
				response.nested(list.field, h.schema.build("IntObj").u("id", uint64(level)).u("count", status))
			}
		}
		return "s2c_init_level_gift", response, nil
	}
	return "", nil, game.ErrRules
}
