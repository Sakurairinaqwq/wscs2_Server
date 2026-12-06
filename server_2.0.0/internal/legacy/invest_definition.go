package legacy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"slices"
	"strconv"

	"wscs2/internal/game"
)

// Exact initial development Route/Source fingerprint, recomputed in tests
// from analysis/migrations/reward-type-v1/{operation_invest,reward}.xml.
// Never accept arbitrary old raw fingerprints as migrations.
const initialInvestRawFingerprint = "596c4a570aae7f7f8b0dbe98c9cd67e1f3c8cc9696f9e6f86551885b2967a9c7"

type investRewardSemantic struct {
	ID     uint32  `json:"id"`
	Type   uint32  `json:"type"`
	Key    uint32  `json:"key"`
	Amount uint32  `json:"amount"`
	Weight float64 `json:"weight"`
	Direct bool    `json:"direct"`
	Random bool    `json:"random"`
	Change uint32  `json:"change"`
}

type investTierSemantic struct {
	Level  uint32               `json:"level"`
	Reward investRewardSemantic `json:"reward"`
}

type investDefinitionSemantic struct {
	Policy string               `json:"policy"`
	ID     uint32               `json:"id"`
	Unit   string               `json:"unit"`
	Price  uint32               `json:"price"`
	Tiers  []investTierSemantic `json:"tiers"`
}

func investSemanticFingerprint(definition investDefinitionSemantic) string {
	data, _ := json.Marshal(definition)
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func initialInvestSemantic() investDefinitionSemantic {
	return investDefinitionSemantic{Policy: "development-invest-semantic-v1", ID: 1, Unit: "coin", Price: 0,
		Tiers: []investTierSemantic{{Level: 1, Reward: investRewardSemantic{ID: 4001, Type: 5, Key: 0, Amount: 300, Weight: 1, Direct: true, Random: false, Change: 0}}}}
}

func configuredInvestDefinition(data, rewardData []byte) (BackgroundBenefitDefinition, bool) {
	var empty BackgroundBenefitDefinition
	rows, ok := benefitRows(data)
	if !ok || len(rows) != 1 || len(rows[0]) != 5 {
		return empty, false
	}
	row := rows[0]
	id, ok := positiveBenefitID(row["id"])
	if !ok || row["unit"] != "coin" || row["price"] != "0" {
		return empty, false
	}
	levels, ok := benefitIDList(row["level"], true)
	if !ok {
		return empty, false
	}
	rewards, ok := benefitIDList(row["reward"], false)
	if !ok || len(levels) != len(rewards) {
		return empty, false
	}
	rewardRows, ok := benefitRows(rewardData)
	if !ok {
		return empty, false
	}
	byID := make(map[uint32]map[string]string)
	for _, reward := range rewardRows {
		rewardID, valid := positiveBenefitID(reward["id"])
		if !valid {
			return empty, false
		}
		if _, duplicate := byID[rewardID]; duplicate {
			return empty, false
		}
		byID[rewardID] = reward
	}
	semantic := investDefinitionSemantic{Policy: "development-invest-semantic-v1", ID: id, Unit: row["unit"], Price: 0}
	for index, rewardID := range rewards {
		reward, valid := canonicalInvestReward(rewardID, byID[rewardID])
		if !valid {
			return empty, false
		}
		semantic.Tiers = append(semantic.Tiers, investTierSemantic{Level: levels[index], Reward: reward})
	}
	fingerprint := investSemanticFingerprint(semantic)
	definition := BackgroundBenefitDefinition{Catalog: game.BenefitCatalog{Fingerprint: fingerprint, FreeIDs: slices.Clone(levels)}, OrderedIDs: slices.Clone(levels)}
	// This compatibility allowance requires both exact known historical hash
	// and the unchanged initial profile's actual referenced reward semantics.
	if fingerprint == investSemanticFingerprint(initialInvestSemantic()) {
		definition.Catalog.CompatibleFingerprints = []string{initialInvestRawFingerprint}
	}
	return definition, true
}

func canonicalInvestReward(id uint32, row map[string]string) (investRewardSemantic, bool) {
	var empty investRewardSemantic
	// Text "coin" is accepted only as the prior developer table spelling;
	// numeric 5 is the native loader-compatible representation of this same
	// intended developer definition. Other/unproven reward types fail closed.
	if row == nil || (row["type"] != "coin" && row["type"] != "5") || row["key"] != "0" ||
		row["random"] != "false" || row["direct"] != "true" || row["change"] != "0" {
		return empty, false
	}
	amount, ok := positiveBenefitID(row["num"])
	if !ok {
		return empty, false
	}
	weight, err := strconv.ParseFloat(row["weight"], 64)
	if err != nil || math.IsNaN(weight) || math.IsInf(weight, 0) || weight <= 0 {
		return empty, false
	}
	return investRewardSemantic{ID: id, Type: 5, Key: 0, Amount: amount, Weight: weight, Direct: true, Random: false, Change: 0}, true
}
