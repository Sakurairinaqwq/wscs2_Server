package game

import (
	"math"

	"wscs2/internal/storage"
)

func (s *Service) BuyCar(uid uint64, carID string) (Player, error) {
	rule, exists := s.rules.Cars[carID]
	if !exists {
		return Player{}, ErrCarNotFound
	}
	return s.update(uid, func(tx *storage.Tx, p *Player) error {
		if _, owned := p.Cars[carID]; owned {
			return ErrCarOwned
		}
		if p.Coin < rule.CoinPrice {
			return ErrCoin
		}
		if p.Gem < rule.GemPrice {
			return ErrGem
		}
		car, err := s.newCar(tx, carID)
		if err != nil {
			return err
		}
		p.Coin -= rule.CoinPrice
		p.Gem -= rule.GemPrice
		p.Cars[carID] = car
		return nil
	})
}

// StarterCarID returns the configured model key; LegacyCarID provides its
// explicit numeric mapping when one has been configured.
func (s *Service) StarterCarID() string { return s.rules.StarterCar }

func (s *Service) newCar(tx *storage.Tx, carID string) (Car, error) {
	rule, exists := s.rules.Cars[carID]
	if !exists {
		return Car{}, ErrCarNotFound
	}
	car := Car{ID: carID, Level: 1, PaintID: rule.DefaultPaintID, TirebossID: rule.DefaultTirebossID}
	if len(rule.DefaultEquipIDs) == 0 {
		return car, nil
	}
	car.Equips = make([]Equipment, 6)
	for slot, itemID := range rule.DefaultEquipIDs {
		if itemID == 0 {
			continue
		}
		instanceID, err := tx.NextID("equipment")
		if err != nil {
			return Car{}, err
		}
		if instanceID == 0 || instanceID > math.MaxInt32 {
			return Car{}, ErrRules
		}
		car.Equips[slot] = Equipment{ID: uint32(instanceID), ItemID: itemID, Parts: []uint32{}}
	}
	return car, nil
}

func (s *Service) SelectCar(uid uint64, carID string) (Player, error) {
	if _, exists := s.rules.Cars[carID]; !exists {
		return Player{}, ErrCarNotFound
	}
	return s.update(uid, func(_ *storage.Tx, p *Player) error {
		if _, owned := p.Cars[carID]; !owned {
			return ErrCarNotOwned
		}
		p.SelectedCar = carID
		return nil
	})
}

func (s *Service) UpgradeCar(uid uint64, carID string) (Player, error) {
	rule, exists := s.rules.Cars[carID]
	if !exists {
		return Player{}, ErrCarNotFound
	}
	return s.update(uid, func(_ *storage.Tx, p *Player) error {
		car, owned := p.Cars[carID]
		if !owned {
			return ErrCarNotOwned
		}
		if car.Level >= rule.MaxLevel {
			return ErrUpgradeMax
		}
		steps := uint64(car.Level - 1)
		if rule.UpgradeStepCoin != 0 && steps > (math.MaxUint64-rule.UpgradeBaseCoin)/rule.UpgradeStepCoin {
			return ErrRules
		}
		cost := rule.UpgradeBaseCoin + steps*rule.UpgradeStepCoin
		if p.Coin < cost {
			return ErrCoin
		}
		p.Coin -= cost
		car.Level++
		p.Cars[carID] = car
		return nil
	})
}
