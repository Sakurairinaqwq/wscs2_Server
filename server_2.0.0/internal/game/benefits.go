package game

import (
	"encoding/hex"
	"errors"
	"math"
	"slices"

	"wscs2/internal/storage"
)

// BenefitCatalog is supplied only by trusted, validated local configuration.
// Fingerprint describes the logical definition, not a client-provided request.
// Empty ID lists may represent an explicitly configured offer-free module; the
// zero catalog (including an empty fingerprint) is never an enabled fallback.
type BenefitCatalog struct {
	Fingerprint string   `json:"fingerprint"`
	FreeIDs     []uint32 `json:"free_ids"`
	BuyIDs      []uint32 `json:"buy_ids"`
	// Trusted one-time migration sources; never persisted or sent over wire.
	CompatibleFingerprints []string `json:"-"`
}

type BenefitMeta struct {
	PlayerID      uint64         `json:"player_id"`
	SchemaVersion uint32         `json:"schema_version"`
	Catalog       BenefitCatalog `json:"catalog"`
	InitializedAt int64          `json:"initialized_at"`
}

func (m *BenefitMeta) benefitMeta() *BenefitMeta { return m }

type benefitRecord interface{ benefitMeta() *BenefitMeta }

func normalizeBenefitCatalog(catalog BenefitCatalog, allowZero bool) (BenefitCatalog, error) {
	if len(catalog.Fingerprint) != 64 || len(catalog.FreeIDs)+len(catalog.BuyIDs) > 1024 {
		return BenefitCatalog{}, ErrRules
	}
	if _, err := hex.DecodeString(catalog.Fingerprint); err != nil {
		return BenefitCatalog{}, ErrRules
	}
	if len(catalog.CompatibleFingerprints) > 4 {
		return BenefitCatalog{}, ErrRules
	}
	catalog.CompatibleFingerprints = slices.Clone(catalog.CompatibleFingerprints)
	seen := make(map[string]bool)
	for _, fingerprint := range catalog.CompatibleFingerprints {
		if len(fingerprint) != 64 || fingerprint == catalog.Fingerprint || seen[fingerprint] {
			return BenefitCatalog{}, ErrRules
		}
		if _, err := hex.DecodeString(fingerprint); err != nil {
			return BenefitCatalog{}, ErrRules
		}
		seen[fingerprint] = true
	}
	catalog.FreeIDs = slices.Clone(catalog.FreeIDs)
	catalog.BuyIDs = slices.Clone(catalog.BuyIDs)
	for _, ids := range [][]uint32{catalog.FreeIDs, catalog.BuyIDs} {
		slices.Sort(ids)
		for index, id := range ids {
			if id > math.MaxInt32 || (!allowZero && id == 0) || (index > 0 && ids[index-1] == id) {
				return BenefitCatalog{}, ErrRules
			}
		}
	}
	return catalog, nil
}

func claimFlags(ids []uint32) map[uint32]bool {
	flags := make(map[uint32]bool, len(ids))
	for _, id := range ids {
		flags[id] = false
	}
	return flags
}

// initBenefit creates state without touching player balances/revision. Existing
// claim/purchase state is returned intact. Catalog changes require an explicit
// migration; they must not silently reset a player's entitlement history.
func (s *Service) initBenefit(uid uint64, catalog BenefitCatalog, bucket string, record benefitRecord, initialize func()) error {
	if s.rulesErr != nil || s.db == nil {
		return ErrRules
	}
	// Only investment has an explicitly reviewed historical migration. Other
	// modules retain strict definition equality even if a caller supplies hints.
	if bucket != investBucket && len(catalog.CompatibleFingerprints) != 0 {
		return ErrRules
	}
	return s.db.Update(func(tx *storage.Tx) error {
		if _, err := loadPlayer(tx, uid); err != nil {
			return err
		}
		err := tx.Get(bucket, playerKey(uid), record)
		if err == nil {
			meta := record.benefitMeta()
			if meta.PlayerID != uid || meta.SchemaVersion != 1 ||
				!slices.Equal(meta.Catalog.FreeIDs, catalog.FreeIDs) || !slices.Equal(meta.Catalog.BuyIDs, catalog.BuyIDs) {
				return ErrRules
			}
			if meta.Catalog.Fingerprint == catalog.Fingerprint {
				return nil
			}
			if bucket != investBucket || !slices.Contains(catalog.CompatibleFingerprints, meta.Catalog.Fingerprint) {
				return ErrRules
			}
			invest, ok := record.(*InvestState)
			if !ok || len(invest.ClaimedLevels) != len(catalog.FreeIDs) {
				return ErrRules
			}
			for _, level := range catalog.FreeIDs {
				if _, exists := invest.ClaimedLevels[level]; !exists {
					return ErrRules
				}
			}
			// Metadata-only migration: keep initialization time, owner, active
			// flag and every claim record. No player aggregate is written.
			meta.Catalog.Fingerprint = catalog.Fingerprint
			meta.Catalog.CompatibleFingerprints = nil
			return tx.Put(bucket, playerKey(uid), record)
		}
		if !errors.Is(err, storage.ErrNotFound) {
			return err
		}
		// Seed defaults only for absent records. Seeding before JSON decode
		// would retain missing map keys and could fabricate old claim history.
		initialize()
		persistedCatalog := catalog
		persistedCatalog.CompatibleFingerprints = nil
		*record.benefitMeta() = BenefitMeta{PlayerID: uid, SchemaVersion: 1, Catalog: persistedCatalog, InitializedAt: s.now().Unix()}
		return tx.Put(bucket, playerKey(uid), record)
	})
}
