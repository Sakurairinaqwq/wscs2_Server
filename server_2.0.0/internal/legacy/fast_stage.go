package legacy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"wscs2/internal/game"
)

// DisabledFastStageProvider only describes the known local disabled-sweep
// policy. It must not advertise guessed production quotas or purchase support.
type DisabledFastStageProvider interface {
	DisabledFastStagePolicy() (fingerprint string, configured bool)
}

func (p *directoryTables) DisabledFastStagePolicy() (string, bool) {
	return p.disabledFastStage, p.disabledFastStage != ""
}

func configuredDisabledFastStage(globalData, vipData []byte) string {
	globalRows, ok := benefitRows(globalData)
	if !ok || len(globalRows) != 1 {
		return ""
	}
	vipRows, ok := benefitRows(vipData)
	if !ok || len(vipRows) != 1 {
		return ""
	}
	global, vip := globalRows[0], vipRows[0]
	if vip["vip"] != "0" || vip["right_stage_quick"] != "0" || global["buy_stage_quick_type"] != "gem" || global["buy_stage_quick_price"] != "0,0,0" {
		return ""
	}
	// Hash logical policy fields, so cosmetic/unrelated table changes cannot
	// reset a daily record. Actual enabled quotas remain unsupported.
	data, _ := json.Marshal(map[string]string{
		"policy": "development-disabled-fast-stage-v1", "vip": vip["vip"], "right_stage_quick": vip["right_stage_quick"],
		"buy_stage_quick_type": global["buy_stage_quick_type"], "buy_stage_quick_price": global["buy_stage_quick_price"],
	})
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func (h *handler) getFastStageInfo(req request) (string, *builder, error) {
	provider, ok := h.tables.(DisabledFastStageProvider)
	if !ok {
		return "", nil, game.ErrRules
	}
	fingerprint, configured := provider.DisabledFastStagePolicy()
	if !configured {
		return "", nil, game.ErrRules
	}
	state, err := h.service.ReadDisabledFastStage(req.uid, fingerprint)
	if err != nil {
		return "", nil, err
	}
	// Native 1338 loader accepts explicit zero fields. This is the actual
	// persisted disabled development state, not a gift of sweeping attempts.
	return "s2c_get_fast_stage_info", h.response("s2c_get_fast_stage_info", req).
		u("fast_stage_num", uint64(state.Remaining)).u("fast_stage_buy_num", uint64(state.PurchasedToday)), nil
}
