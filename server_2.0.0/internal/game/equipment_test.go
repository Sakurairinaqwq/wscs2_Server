package game

import (
	"errors"
	"math"
	"path/filepath"
	"testing"

	"wscs2/internal/storage"
)

func equipmentRules() Rules {
	rules := DefaultRules()
	for _, carID := range []string{"golfgti", "370z"} {
		car := rules.Cars[carID]
		car.DefaultPaintID = 2001
		car.DefaultTirebossID = 3001
		car.DefaultEquipIDs = []uint32{6001, 6002, 6003, 6004, 6005, 6006}
		rules.Cars[carID] = car
	}
	return rules
}

func TestConfiguredEquipmentIsUniqueAndPersistent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "equipment.db")
	db, err := storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s := New(db, equipmentRules())
	p := mustLogin(t, s, "equipment-owner")
	if s.StarterCarID() != "golfgti" {
		t.Fatal("wrong starter car")
	}
	p, err = s.BuyCar(p.ID, "370z")
	if err != nil {
		t.Fatal(err)
	}
	other := mustLogin(t, s, "second-equipment-owner")
	seen := make(map[uint32]bool)
	for _, player := range []Player{p, other} {
		for _, car := range player.Cars {
			if car.PaintID != 2001 || car.TirebossID != 3001 || len(car.Equips) != 6 {
				t.Fatalf("missing configured defaults: %+v", car)
			}
			for slot, equip := range car.Equips {
				if equip.ID == 0 || seen[equip.ID] {
					t.Fatalf("invalid or shared equipment instance %d", equip.ID)
				}
				seen[equip.ID] = true
				if equip.ItemID != uint32(6001+slot) {
					t.Fatalf("wrong catalog ID for slot %d: %+v", slot, equip)
				}
			}
		}
	}
	if len(seen) != 18 {
		t.Fatalf("equipment count = %d, want 18", len(seen))
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s = New(db, equipmentRules())
	after, err := s.Get(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	for carID, car := range p.Cars {
		got := after.Cars[carID]
		if got.PaintID != car.PaintID || got.TirebossID != car.TirebossID || len(got.Equips) != 6 {
			t.Fatal("appearance lost after restart")
		}
		for slot, equip := range car.Equips {
			if got.Equips[slot].ID != equip.ID || got.Equips[slot].ItemID != equip.ItemID {
				t.Fatal("equipment ID changed after restart")
			}
		}
	}
}

func TestEquipmentAllocationRollsBackWithPlayerTransaction(t *testing.T) {
	s, _ := newTestService(t)
	s = New(s.db, equipmentRules())
	p := mustLogin(t, s, "rollback-equipment")
	fault := errors.New("fail after allocating equipment")
	_, err := s.update(p.ID, func(tx *storage.Tx, candidate *Player) error {
		car, err := s.newCar(tx, "370z")
		if err != nil {
			return err
		}
		candidate.Cars["370z"] = car
		candidate.Coin -= 5000
		return fault
	})
	if !errors.Is(err, fault) {
		t.Fatalf("want injected transaction error: %v", err)
	}
	after, err := s.Get(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Coin != p.Coin || len(after.Cars) != 1 || after.Revision != p.Revision {
		t.Fatal("failed equipment transaction changed player")
	}
	bought, err := s.BuyCar(p.ID, "370z")
	if err != nil {
		t.Fatal(err)
	}
	if bought.Cars["370z"].Equips[0].ID != 7 {
		t.Fatal("failed transaction consumed equipment sequence")
	}
}

func TestRulesCopyEquipmentDefaultsAndValidateSlots(t *testing.T) {
	s, _ := newTestService(t)
	rules := equipmentRules()
	s = New(s.db, rules)
	// Mutating a caller-owned slice cannot change the service's live rules.
	rules.Cars["golfgti"].DefaultEquipIDs[0] = 9999
	p := mustLogin(t, s, "immutable-rules")
	if p.Cars["golfgti"].Equips[0].ItemID != 6001 {
		t.Fatal("caller mutated live equipment rules")
	}
	for _, slots := range [][]uint32{{1}, {1, 2, 3, 4, 5}, {1, 2, 3, 4, 5, math.MaxInt32 + 1}} {
		bad := equipmentRules()
		car := bad.Cars["golfgti"]
		car.DefaultEquipIDs = slots
		bad.Cars["golfgti"] = car
		if err := bad.Validate(); err == nil {
			t.Fatalf("invalid equipment slots accepted: %v", slots)
		}
	}
	for _, field := range []string{"paint", "tireboss"} {
		bad := equipmentRules()
		car := bad.Cars["golfgti"]
		if field == "paint" {
			car.DefaultPaintID = math.MaxInt32 + 1
		} else {
			car.DefaultTirebossID = math.MaxInt32 + 1
		}
		bad.Cars["golfgti"] = car
		if err := bad.Validate(); err == nil {
			t.Fatalf("out-of-int32 %s accepted", field)
		}
	}
}

func TestNoConfiguredEquipmentDoesNotInventInstances(t *testing.T) {
	s, _ := newTestService(t)
	p := mustLogin(t, s, "unmapped-equipment")
	car := p.Cars[p.SelectedCar]
	if car.PaintID != 0 || car.TirebossID != 0 || len(car.Equips) != 0 {
		t.Fatalf("unconfigured defaults were invented: %+v", car)
	}
}
