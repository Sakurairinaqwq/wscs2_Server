package game

import "wscs2/internal/storage"

// ClaimDaily uses UTC calendar days to make server-side reset behavior stable.
func (s *Service) ClaimDaily(uid uint64) (Player, error) {
	return s.update(uid, func(_ *storage.Tx, p *Player) error {
		day := s.now().UTC().Format("2006-01-02")
		if p.LastDaily == day {
			return ErrDailyClaimed
		}
		if err := s.applyReward(p, s.rules.DailyReward); err != nil {
			return err
		}
		p.LastDaily = day
		return nil
	})
}
