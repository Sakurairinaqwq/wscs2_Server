package legacy

import (
	"math"

	"wscs2/internal/game"
)

func (h *handler) turnRewardInfo(turn game.TurnRewardRule) *builder {
	// Native GDBRewardBase::GetCoin at 0xa19e34 checks type == 5. The
	// configured development currency reward has no catalog key (key 0).
	return h.schema.build("Reward").u("reward_type", 5).u("reward_key", 0).u("reward_num", turn.Reward.Coin)
}

func (h *handler) turnReward(req request) (string, *builder, error) {
	if err := h.preflight(req); err != nil {
		return "", nil, err
	}
	gameID := req.body.Uint(h.schema.number(req.message, "game_id"))
	turnNum := req.body.Uint(h.schema.number(req.message, "turn_num"))
	if gameID == 0 || gameID > math.MaxInt32 || turnNum == 0 || turnNum > 3 {
		return "", nil, game.ErrRaceInvalid
	}
	stageID := req.body.String(h.schema.number(req.message, "stage_id"))
	p, err := h.service.ClaimLegacyRaceTurns(req.uid, uint32(gameID), stageID, uint32(turnNum))
	// Recovered client OnProcessMessage identifies source request 1125 on
	// player_info 1108. There is no recovered 1126 response to fabricate.
	return "s2c_player_info", h.response("s2c_player_info", req).nested("player", h.playerInfo(req, p)), err
}
