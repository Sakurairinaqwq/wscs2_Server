package game

import "errors"

// Error.Code follows the APK popup_config.cfg codes where known.
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Message }

var (
	ErrIdentity       = &Error{10001, "invalid account identity"}
	ErrPlayerNotFound = &Error{10002, "player not found"}
	ErrCarNotFound    = &Error{10004, "unknown car"}
	ErrCarOwned       = &Error{10005, "car already owned"}
	ErrCarNotOwned    = &Error{10004, "car is not owned"}
	ErrRaceInvalid    = &Error{10008, "invalid, expired, or aborted race"}
	ErrRaceActive     = &Error{10008, "a race is already active"}
	ErrRaceUnfinished = &Error{10031, "race has not been successfully completed"}
	ErrCoin           = &Error{10011, "insufficient coins"}
	ErrGem            = &Error{10012, "insufficient gems"}
	ErrEnergy         = &Error{10013, "insufficient energy"}
	ErrRules          = &Error{10017, "invalid game configuration"}
	ErrName           = &Error{10017, "invalid player name"}
	ErrProfileState   = &Error{10017, "invalid profile state"}
	ErrUpgradeMax     = &Error{10017, "car has reached maximum level"}
	ErrDailyClaimed   = &Error{10017, "daily reward already claimed"}
)

func Code(err error) int {
	var gameError *Error
	if errors.As(err, &gameError) {
		return gameError.Code
	}
	return 10017
}
