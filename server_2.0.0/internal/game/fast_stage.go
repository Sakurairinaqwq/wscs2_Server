package game

import (
	"errors"
	"time"

	"wscs2/internal/storage"
)

const fastStageBucket = "stage_fast_daily"

// FastStageState describes this reconstruction's explicitly disabled sweep
// feature. Zero counters are real local state, not recovered production quotas.
type FastStageState struct {
	BenefitMeta
	DayUTC         string `json:"day_utc"`
	Disabled       bool   `json:"disabled"`
	UsedToday      uint32 `json:"used_today"`
	PurchasedToday uint32 `json:"purchased_today"`
	Remaining      uint32 `json:"remaining"`
	UpdatedAt      int64  `json:"updated_at"`
}

// ReadDisabledFastStage records/read-checks a trusted explicit disabled policy.
// It cannot enable sweeping, create quota, consume energy, or buy attempts.
func (s *Service) ReadDisabledFastStage(uid uint64, fingerprint string) (FastStageState, error) {
	var state FastStageState
	if s.rulesErr != nil || s.db == nil {
		return state, ErrRules
	}
	catalog, err := normalizeBenefitCatalog(BenefitCatalog{Fingerprint: fingerprint}, false)
	if err != nil {
		return state, err
	}
	err = s.db.Update(func(tx *storage.Tx) error {
		if _, err := loadPlayer(tx, uid); err != nil {
			return err
		}
		now := s.now().UTC()
		day := now.Format("2006-01-02")
		err := tx.Get(fastStageBucket, playerKey(uid), &state)
		if errors.Is(err, storage.ErrNotFound) {
			state = FastStageState{BenefitMeta: BenefitMeta{PlayerID: uid, SchemaVersion: 1, Catalog: catalog, InitializedAt: now.Unix()},
				DayUTC: day, Disabled: true, UpdatedAt: now.Unix()}
			return tx.Put(fastStageBucket, playerKey(uid), state)
		}
		if err != nil {
			return err
		}
		if state.PlayerID != uid || state.SchemaVersion != 1 || state.Catalog.Fingerprint != catalog.Fingerprint ||
			len(state.Catalog.FreeIDs) != 0 || len(state.Catalog.BuyIDs) != 0 || !state.Disabled ||
			state.UsedToday != 0 || state.PurchasedToday != 0 || state.Remaining != 0 {
			return ErrRules
		}
		storedDay, err := time.Parse("2006-01-02", state.DayUTC)
		if err != nil || storedDay.Format("2006-01-02") != state.DayUTC || state.DayUTC > day {
			return ErrRules
		}
		if state.DayUTC == day {
			return nil
		}
		state.DayUTC, state.UpdatedAt = day, now.Unix()
		return tx.Put(fastStageBucket, playerKey(uid), state)
	})
	return state, err
}
