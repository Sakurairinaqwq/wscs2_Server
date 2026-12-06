package game

import (
	"errors"
	"strings"
	"testing"
)

func TestValidateNameWithoutDatabase(t *testing.T) {
	s := New(nil, DefaultRules())
	if got, err := s.ValidateName("  车手一号  "); err != nil || got != "车手一号" {
		t.Fatalf("normalized name = %q, %v", got, err)
	}
	for _, name := range []string{"", " \t ", strings.Repeat("车", 17), "车\x01手", string([]byte{0xff})} {
		if _, err := s.ValidateName(name); !errors.Is(err, ErrName) {
			t.Errorf("name %q error = %v", name, err)
		}
	}
}
