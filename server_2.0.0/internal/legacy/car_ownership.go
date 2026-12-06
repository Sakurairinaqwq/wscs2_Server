package legacy

import (
	"cmp"
	"slices"

	"wscs2/internal/game"
)

func (h *handler) getCarOwnInfo(req request) (string, *builder, error) {
	state, err := h.service.ReadCarOwnership(req.uid)
	if err != nil {
		return "", nil, err
	}
	type entry struct{ id, count uint32 }
	entries := make([]entry, 0, len(state.Models))
	for _, model := range state.Models {
		id, mapped := h.service.LegacyCarID(model.CarID)
		if !mapped {
			return "", nil, game.ErrRules
		}
		entries = append(entries, entry{id: id, count: model.Owners})
	}
	slices.SortFunc(entries, func(a, b entry) int { return cmp.Compare(a.id, b.id) })
	response := h.response("s2c_get_car_own_info", req).u("total_num", uint64(state.TotalPlayers))
	for _, value := range entries {
		response.nested("own_num_list", h.schema.build("IntObj").
			u("id", uint64(value.id)).u("count", uint64(value.count)))
	}
	// Native GDBCarOwnInfo::GetCarNumberByCarID returns zero for an absent
	// model. Only real ownership rows are sent; no placeholder owners are added.
	return "s2c_get_car_own_info", response, nil
}
