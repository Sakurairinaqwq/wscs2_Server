package game

import (
	"math"
	"testing"
)

func TestCarLevelLimitFitsLegacyInt32(t *testing.T) {
	rules := DefaultRules()
	car := rules.Cars["golfgti"]
	car.LegacyID = 1001
	car.MaxLevel = math.MaxInt32
	rules.Cars["golfgti"] = car
	if err := rules.Validate(); err != nil {
		t.Fatalf("maximum positive int32 level rejected: %v", err)
	}
	car.MaxLevel = math.MaxInt32 + 1
	rules.Cars["golfgti"] = car
	if err := rules.Validate(); err == nil {
		t.Fatal("unencodable car max level accepted")
	}
	car.LegacyID = 0
	rules.Cars["golfgti"] = car
	if err := rules.Validate(); err == nil {
		t.Fatal("car max level boundary should not depend on whether a mapping is already present")
	}
}
