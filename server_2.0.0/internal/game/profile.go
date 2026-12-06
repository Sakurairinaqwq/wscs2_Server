package game

import (
	"math"
	"slices"

	"wscs2/internal/storage"
)

// Profile bounds are local development constraints. The original remote icon
// and tutorial catalogs are not present in the APK; no unlock rules are implied.
const (
	MaxIconID          = 128
	MaxTutorialEntries = 4096
)

func (s *Service) SetIcon(uid uint64, icon uint32) (Player, error) {
	if icon > MaxIconID {
		return Player{}, ErrProfileState
	}
	return s.updateProfile(uid, func(p *Player) (bool, error) {
		if p.Icon == icon {
			return false, nil
		}
		p.Icon = icon
		return true, nil
	})
}

func (s *Service) SetTutorial(uid uint64, tutorialID uint32) (Player, error) {
	if tutorialID > math.MaxInt32 {
		return Player{}, ErrProfileState
	}
	return s.updateProfile(uid, func(p *Player) (bool, error) {
		if slices.Contains(p.Tutorials, tutorialID) {
			return false, nil
		}
		if len(p.Tutorials) >= MaxTutorialEntries {
			return false, ErrProfileState
		}
		p.Tutorials = append(p.Tutorials, tutorialID)
		slices.Sort(p.Tutorials)
		return true, nil
	})
}

// SetGuideStep is monotonic: retries are harmless and old clients cannot roll
// a player back to an earlier guide phase.
func (s *Service) SetGuideStep(uid uint64, step uint32) (Player, error) {
	if step > math.MaxInt32 {
		return Player{}, ErrProfileState
	}
	return s.updateProfile(uid, func(p *Player) (bool, error) {
		if step < p.GuideStep {
			return false, ErrProfileState
		}
		if step == p.GuideStep {
			return false, nil
		}
		p.GuideStep = step
		return true, nil
	})
}

func (s *Service) updateProfile(uid uint64, change func(*Player) (bool, error)) (Player, error) {
	var p Player
	if s.rulesErr != nil || s.db == nil {
		return p, ErrRules
	}
	err := s.db.Update(func(tx *storage.Tx) error {
		var err error
		p, err = loadPlayer(tx, uid)
		if err != nil {
			return err
		}
		regenerated := s.regenerateEnergy(&p, s.now().Unix())
		changed, err := change(&p)
		if err != nil {
			return err
		}
		if !changed && !regenerated {
			return nil
		}
		return s.save(tx, &p)
	})
	return p, err
}
