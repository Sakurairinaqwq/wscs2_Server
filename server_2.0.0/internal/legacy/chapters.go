package legacy

import "strings"

// EmptyChapterRewardsProvider proves that the configured development chapter
// table explicitly defines no reward thresholds or reward IDs. It is not a
// general chapter-history or reward-claim implementation.
type EmptyChapterRewardsProvider interface {
	EmptyChapterRewards() bool
}

func (p *directoryTables) EmptyChapterRewards() bool { return p.emptyChapterRewards }

func noConfiguredChapterRewards(data []byte) bool {
	rows, ok := configuredRows(data)
	if !ok {
		return false
	}
	for _, row := range rows {
		stars, ids := false, false
		for _, attribute := range row.Attributes {
			if attribute.Name.Space != "" {
				return false
			}
			switch attribute.Name.Local {
			case "main_reward_star":
				if stars || strings.TrimSpace(attribute.Value) != "" {
					return false
				}
				stars = true
			case "main_reward_id":
				if ids || strings.TrimSpace(attribute.Value) != "" {
					return false
				}
				ids = true
			}
		}
		if !stars || !ids {
			return false
		}
	}
	return true
}
