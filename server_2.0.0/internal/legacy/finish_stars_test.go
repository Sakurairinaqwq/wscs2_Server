package legacy

import (
	"fmt"
	"testing"

	"wscs2/internal/game"
	"wscs2/internal/protocol"
)

func finishStarBody(token string, flow, gameID, stars uint64, restart uint32) protocol.Message {
	body := finishBody(token, flow, gameID, 0, restart)
	for index := range body {
		if body[index].Number == 4 {
			body[index].Value = stars
		}
	}
	return body
}

func TestFinishPveStarWireValuesZeroThroughThreeAndInvalidNumbers(t *testing.T) {
	for _, stars := range []uint64{0, 1, 2, 3, 4, 0xffffffff, ^uint64(0)} {
		t.Run(fmt.Sprintf("wire_stars_%d", stars), func(t *testing.T) {
			f := newFixture(t, true)
			start := f.request(1500)
			start.AddString(2, "stage_bridge_random")
			id, msg := frame(t, call(f.handler, "startPve", start))
			if id != 1112 {
				t.Fatal("could not start fixture race")
			}
			gameID := msg.Uint(3)
			body := finishStarBody(f.token, 1501, gameID, stars, f.handler.(*handler).restartID)
			response := call(f.handler, "finishPve", body)
			if stars > 3 {
				assertError(t, response, 1501, 10008)
				stored, err := f.service.GetLegacyRace(f.player.ID, uint32(gameID))
				if err != nil || stored.Result != nil {
					t.Fatal("invalid wire star value consumed result")
				}
				return
			}
			id, _ = frame(t, response)
			if id != 1114 {
				t.Fatalf("valid star value %d was rejected with %d", stars, id)
			}
			stored, err := f.service.GetLegacyRace(f.player.ID, uint32(gameID))
			if err != nil || stored.Result.LegacyStars == nil || uint64(*stored.Result.LegacyStars) != stars || stored.Result.DurationMS != 100 {
				t.Fatal("original wire stars or millisecond time not persisted")
			}
			before, _ := f.service.Get(f.player.ID)
			f.service = game.New(f.db, f.rules)
			f.handler, err = New(f.service, f.sessions, "http://localhost/game")
			if err != nil {
				t.Fatal(err)
			}
			body = finishStarBody(f.token, 1502, gameID, stars, f.handler.(*handler).restartID)
			id, _ = frame(t, call(f.handler, "finishPve", body))
			if id != 1114 {
				t.Fatal("same-star durable retry failed after handler restart")
			}
			conflict := uint64(3)
			if stars == 3 {
				conflict = 2
			}
			body = finishStarBody(f.token, 1503, gameID, conflict, f.handler.(*handler).restartID)
			assertError(t, call(f.handler, "finishPve", body), 1503, 10008)
			after, _ := f.service.Get(f.player.ID)
			if after.Coin != before.Coin || after.Revision != before.Revision {
				t.Fatal("durable retry/conflicting stars altered payout")
			}
		})
	}
}

func TestFinishPveDoesNotRewriteOldBooleanReceipt(t *testing.T) {
	f := newFixture(t, true)
	race, err := f.service.StartRace(f.player.ID, "stage_bridge_random")
	if err != nil {
		t.Fatal(err)
	}
	first, err := f.service.FinishRace(f.player.ID, race.Ticket, 100, true)
	if err != nil {
		t.Fatal(err)
	}
	body := finishStarBody(f.token, 1510, uint64(race.LegacyID), 1, f.handler.(*handler).restartID)
	assertError(t, call(f.handler, "finishPve", body), 1510, 10008)
	after, _ := f.service.Get(f.player.ID)
	stored, _ := f.service.GetLegacyRace(f.player.ID, race.LegacyID)
	if after.Coin != first.Player.Coin || after.Revision != first.Player.Revision || stored.Result.LegacyStars != nil {
		t.Fatal("legacy retry manufactured stars or awarded an old receipt")
	}
}
