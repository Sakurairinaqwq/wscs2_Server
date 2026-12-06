package legacy

import (
	"fmt"
	"sort"
	"strconv"

	"wscs2/internal/game"
)

func (h *handler) preflight(req request) error {
	p, err := h.service.Get(req.uid)
	if err != nil {
		return err
	}
	if _, err := h.userInfo(req, p).result(); err != nil {
		return game.ErrRules
	}
	return nil
}

func (h *handler) playerInfo(req request, p game.Player) *builder {
	b := h.schema.build("Player")
	carID, ok := h.service.LegacyCarID(p.SelectedCar)
	if !ok {
		b.err = fmt.Errorf("legacy: no verified numeric ID for car %q", p.SelectedCar)
		return b
	}
	starterID, ok := h.service.LegacyCarID(h.service.StarterCarID())
	if !ok {
		b.err = fmt.Errorf("legacy: no verified numeric starter-car mapping")
		return b
	}
	// Values absent from the reconstructed domain have explicit neutral local
	// defaults: no VIP, GM flags, or inventory capacity.
	// They are not assertions about an original production account.
	b.str("id", strconv.FormatUint(p.ID, 10)).str("version", req.version).
		str("channel", req.channel).str("name", p.Name).u("icon", uint64(p.Icon)).u("sex", 0).
		u("level", uint64(p.Level)).u("coin", p.Coin).u("gem", p.Gem).
		u("stamina", uint64(p.Energy)).u("cur_car_id", uint64(carID)).u("bag_size", 0).
		u("exp", p.Exp).str("car_license", "").u("guide_step", uint64(p.GuideStep)).
		u("gm_open_all_stage", 0).u("gm_win_stage", 0).u("gm_stage_speed_up", 0).
		u("vip", 0).u("free_star", 0).u("first_car", uint64(starterID)).u("online", 1).
		u("last_online_time", uint64(p.UpdatedAt)).u("like_num", 0)
	for _, tid := range p.Tutorials {
		b.u("tutorial", uint64(tid))
	}
	paints, tirebosses := make(map[uint32]bool), make(map[uint32]bool)
	for _, car := range p.Cars {
		if car.PaintID != 0 {
			paints[car.PaintID] = true
		}
		if car.TirebossID != 0 {
			tirebosses[car.TirebossID] = true
		}
	}
	for _, id := range sortedNumericIDs(paints) {
		b.u("own_colors", uint64(id))
	}
	for _, id := range sortedNumericIDs(tirebosses) {
		b.u("own_tireboss", uint64(id))
	}
	return b
}

func (h *handler) carInfo(uid uint64, car game.Car) *builder {
	b := h.schema.build("PlayerCar")
	carID, ok := h.service.LegacyCarID(car.ID)
	if !ok {
		b.err = fmt.Errorf("legacy: no verified numeric ID for car %q", car.ID)
		return b
	}
	b.u("car_id", uint64(carID)).str("uid", strconv.FormatUint(uid, 10)).u("level", uint64(car.Level))
	if car.PaintID != 0 {
		b.u("cur_paint_id", uint64(car.PaintID))
	}
	if car.TirebossID != 0 {
		b.u("cur_tireboss_id", uint64(car.TirebossID))
	}
	slots := [...]string{"engine", "turbo", "nos", "gearbox", "suspension", "tire"}
	if len(car.Equips) != 0 && len(car.Equips) != len(slots) {
		b.err = fmt.Errorf("legacy: car %s does not have a complete six-slot equipment layout", car.ID)
		return b
	}
	for index, equipment := range car.Equips {
		if equipment.ID == 0 && equipment.ItemID == 0 {
			continue
		}
		if equipment.ID == 0 || equipment.ItemID == 0 {
			b.err = fmt.Errorf("legacy: incomplete persistent equipment reference for car %s", car.ID)
			return b
		}
		// Native GDBPlayerEquip::Load uses wire id (field 1) as the static
		// equipment-table key, while itemid (field 2) is the owned instance.
		// These APK names are opposite to the clearer persisted domain names.
		equip := h.schema.build("Equip").u("id", uint64(equipment.ItemID)).u("itemid", uint64(equipment.ID))
		for _, part := range equipment.Parts {
			equip.u("parts", uint64(part))
		}
		b.nested(slots[index], equip)
	}
	return b
}

func (h *handler) userInfo(req request, p game.Player) *builder {
	b := h.schema.build("UserInfo").nested("player", h.playerInfo(req, p))
	for _, id := range sortedCarIDs(p) {
		b.nested("player_car", h.carInfo(p.ID, p.Cars[id]))
	}
	for _, id := range sortedStageIDs(p) {
		b.nested("player_stage", h.stageInfo(p, id))
	}
	return b
}

func (h *handler) stageInfo(p game.Player, stageID string) *builder {
	passed := uint64(0)
	if _, exists := p.StageBest[stageID]; exists {
		passed = 1
	}
	return h.schema.build("PlayerStage").str("stage_id", stageID).
		str("uid", strconv.FormatUint(p.ID, 10)).u("is_pass", passed).u("max_score", 0).
		u("first_reward", 0).u("pve_num_per_day", 0).u("chapter_reward_flag", 0).
		u("extra_num", 0).u("buy_num", 0).u("pass_time", uint64(p.StageBest[stageID]))
}

func sortedCarIDs(p game.Player) []string {
	ids := make([]string, 0, len(p.Cars))
	for id := range p.Cars {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func sortedStageIDs(p game.Player) []string {
	ids := make([]string, 0, len(p.StageBest))
	for id := range p.StageBest {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func sortedNumericIDs(set map[uint32]bool) []uint32 {
	ids := make([]uint32, 0, len(set))
	for id := range set {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}
