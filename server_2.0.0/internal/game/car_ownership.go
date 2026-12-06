package game

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sync"

	"wscs2/internal/storage"
)

// CarOwnership describes the real population of this local server instance.
// The original service's population/denominator policy has not been recovered.
type CarOwnership struct {
	TotalPlayers uint32
	Models       []CarOwnerCount
}

type CarOwnerCount struct {
	CarID  string
	Owners uint32
}

type carOwnershipCache struct {
	mu       sync.RWMutex
	valid    bool
	revision uint64
	state    CarOwnership
}

func (state CarOwnership) clone() CarOwnership {
	state.Models = slices.Clone(state.Models)
	return state
}

// ReadCarOwnership counts each persisted player once and each owned model once
// per player. It uses one consistent read snapshot and never regenerates energy,
// changes inventory, or persists counters. A committed database change invalidates
// the cached aggregate; repeated reads of the same revision avoid another scan.
func (s *Service) ReadCarOwnership(uid uint64) (CarOwnership, error) {
	if s.rulesErr != nil || s.db == nil {
		return CarOwnership{}, ErrRules
	}
	var state CarOwnership
	err := s.db.View(func(tx *storage.Tx) error {
		p, err := loadPlayer(tx, uid)
		if err != nil {
			return err
		}
		if p.ID != uid {
			return ErrProfileState
		}
		state, err = s.carOwnershipAt(tx)
		return err
	})
	if err != nil {
		return CarOwnership{}, err
	}
	return state, nil
}

func (s *Service) carOwnershipAt(tx *storage.Tx) (CarOwnership, error) {
	cache := &s.carOwnership
	revision := tx.Revision()
	cache.mu.RLock()
	if cache.valid && cache.revision == revision {
		state := cache.state.clone()
		cache.mu.RUnlock()
		return state, nil
	}
	cache.mu.RUnlock()

	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.valid && cache.revision == revision {
		return cache.state.clone(), nil
	}
	state, err := s.countCarOwners(tx)
	if err != nil {
		return CarOwnership{}, err
	}
	// An older open snapshot must not replace a newer cached snapshot.
	if !cache.valid || revision > cache.revision {
		cache.valid, cache.revision, cache.state = true, revision, state
	}
	return state.clone(), nil
}

func (s *Service) countCarOwners(tx *storage.Tx) (CarOwnership, error) {
	var state CarOwnership
	counts := make(map[string]uint32)
	err := tx.ForEach(playersBucket, func(key string, raw []byte) error {
		// Decode only the fields used by this read, without projecting any
		// time-dependent wallet, progression, or energy values.
		var owner struct {
			ID   uint64 `json:"id"`
			Cars map[string]struct {
				ID string `json:"id"`
			} `json:"cars"`
		}
		if err := json.Unmarshal(raw, &owner); err != nil {
			return fmt.Errorf("game: decode car ownership for player %s: %w", key, err)
		}
		if owner.ID == 0 || playerKey(owner.ID) != key || len(owner.Cars) == 0 {
			return ErrProfileState
		}
		if state.TotalPlayers == math.MaxInt32 {
			return ErrRules
		}
		state.TotalPlayers++
		for id, car := range owner.Cars {
			if _, known := s.rules.Cars[id]; !known || car.ID != id {
				return ErrProfileState
			}
			counts[id]++ // One map entry per player/model; bounded by TotalPlayers.
		}
		return nil
	})
	if err != nil {
		return CarOwnership{}, err
	}
	state.Models = make([]CarOwnerCount, 0, len(counts))
	for id, owners := range counts {
		state.Models = append(state.Models, CarOwnerCount{CarID: id, Owners: owners})
	}
	slices.SortFunc(state.Models, func(a, b CarOwnerCount) int { return cmp.Compare(a.CarID, b.CarID) })
	return state, nil
}
