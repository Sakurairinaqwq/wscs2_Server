package legacy

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"wscs2/internal/game"
	"wscs2/internal/protocol"
)

func newTurnFixture(t *testing.T) fixture {
	t.Helper()
	f := newFixture(t, true)
	stage := f.rules.Stages["stage_bridge_random"]
	stage.TurnRewards = []game.TurnRewardRule{{Reward: game.Reward{Coin: 100}}, {Reward: game.Reward{Coin: 100}}, {Reward: game.Reward{Coin: 100}}}
	f.rules.Stages["stage_bridge_random"] = stage
	f.service = game.New(f.db, f.rules)
	var err error
	f.handler, err = New(f.service, f.sessions, "http://127.0.0.1:8080/game")
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func startTurnRace(t *testing.T, f fixture) (uint64, protocol.Message) {
	t.Helper()
	start := f.request(800)
	start.AddString(2, "stage_bridge_random")
	id, msg := frame(t, call(f.handler, "startPve", start))
	if id != 1112 || msg.Uint(3) == 0 {
		t.Fatalf("startPve failed: %d %v", id, msg)
	}
	return msg.Uint(3), msg
}

func finishTurnRace(t *testing.T, f fixture, gameID uint64) {
	t.Helper()
	finish := finishBody(f.token, 801, gameID, 999999, f.handler.(*handler).restartID)
	id, msg := frame(t, call(f.handler, "finishPve", finish))
	if id != 1114 {
		t.Fatalf("finishPve failed: %d %v", id, msg)
	}
}

func turnBody(token string, restart uint32, flow, gameID, count uint64, stage string) protocol.Message {
	body := requestBody(token, flow, restart)
	body.AddString(2, stage)
	body.AddUint(3, gameID)
	body.AddUint(4, count)
	return body
}

func TestTurnRewardRealHTTPUsesPlayerInfo1108AndDurableCumulativeReceipt(t *testing.T) {
	f := newTurnFixture(t)
	gameID, start := startTurnRace(t, f)
	var cards int
	for _, field := range start {
		if field.Number != 4 {
			continue
		}
		reward, err := protocol.Decode(field.Data)
		if err != nil || reward.Uint(1) != 5 || !reward.Has(2) || reward.Uint(2) != 0 || reward.Uint(3) != 100 {
			t.Fatalf("bad coin card projection: %v %v", reward, err)
		}
		cards++
	}
	if cards != 3 {
		t.Fatalf("startPve cards = %d, want 3", cards)
	}
	finishTurnRace(t, f, gameID)
	before, _ := f.service.Get(f.player.ID)
	request := turnBody(f.token, f.handler.(*handler).restartID, 802, gameID, 2, "stage_bridge_random")
	firstWire := call(f.handler, "turnReward", request)
	id, msg := frame(t, firstWire)
	player, err := protocol.Decode(msg.Bytes(2))
	if id != 1108 || err != nil || player.Uint(8) != before.Coin+200 {
		t.Fatalf("turnReward did not produce player_info1108: %d %v %v", id, player, err)
	}
	duplicateWire := call(f.handler, "turnReward", request)
	if !bytes.Equal(firstWire.Body.Bytes(), duplicateWire.Body.Bytes()) {
		t.Fatal("same-flow turn retry was not coalesced")
	}
	f.service = game.New(f.db, f.rules)
	f.handler, err = New(f.service, f.sessions, "http://127.0.0.1:8080/game")
	if err != nil {
		t.Fatal(err)
	}
	id, _ = frame(t, call(f.handler, "turnReward", turnBody(f.token, f.handler.(*handler).restartID, 803, gameID, 3, "stage_bridge_random")))
	if id != 1108 {
		t.Fatalf("new handler could not continue durable turn receipt: %d", id)
	}
	after, _ := f.service.Get(f.player.ID)
	if after.Coin != before.Coin+300 {
		t.Fatalf("cumulative claim paid wrong amount: %d", after.Coin)
	}
	id, _ = frame(t, call(f.handler, "turnReward", turnBody(f.token, f.handler.(*handler).restartID, 804, gameID, 1, "stage_bridge_random")))
	again, _ := f.service.Get(f.player.ID)
	if id != 1108 || again.Coin != after.Coin || again.Revision != after.Revision {
		t.Fatal("new-flow cumulative retry paid again")
	}
	id, msg = frame(t, call(f.handler, "getUserInfo", f.request(805)))
	user, err := protocol.Decode(msg.Bytes(2))
	if err != nil {
		t.Fatal(err)
	}
	player, err = protocol.Decode(user.Bytes(1))
	if id != 1172 {
		t.Fatalf("getUserInfo returned unexpected ID %d", id)
	}
	if id != f.handler.(*handler).routes.Responses["s2c_user_info"] || err != nil || player.Uint(8) != after.Coin {
		t.Fatal("getUserInfo did not expose persisted turn wallet")
	}
}

func TestTurnRewardRejectsForeignStageUnfinishedAndInvalidCounts(t *testing.T) {
	f := newTurnFixture(t)
	gameID, _ := startTurnRace(t, f)
	restart := f.handler.(*handler).restartID
	assertError(t, call(f.handler, "turnReward", turnBody(f.token, restart, 810, gameID, 1, "stage_bridge_random")), 810, 10031)
	other, err := f.service.Login("TXYSDK:foreign-turn-account")
	if err != nil {
		t.Fatal(err)
	}
	otherToken, _ := f.sessions.Issue(other.ID)
	assertError(t, call(f.handler, "turnReward", turnBody(otherToken, restart, 811, gameID, 1, "stage_bridge_random")), 811, 10008)
	assertError(t, call(f.handler, "turnReward", turnBody(f.token, restart, 812, gameID, 1, "stage_city_drift")), 812, 10008)
	finishTurnRace(t, f, gameID)
	for index, count := range []uint64{0, 4, 1<<32 - 1, ^uint64(0)} {
		flow := uint64(820 + index)
		assertError(t, call(f.handler, "turnReward", turnBody(f.token, restart, flow, gameID, count, "stage_bridge_random")), uint32(flow), 10008)
	}
	assertError(t, call(f.handler, "turnReward", turnBody(f.token, restart, 825, 0, 1, "stage_bridge_random")), 825, 10008)
	assertError(t, call(f.handler, "turnReward", turnBody(f.token, 0, 826, gameID, 1, "stage_bridge_random")), 826, 10041)
	before, _ := f.service.Get(f.player.ID)
	assertError(t, call(f.handler, "turnReward", turnBody("unissued", restart, 827, gameID, 1, "stage_bridge_random")), 827, 10001)
	after, _ := f.service.Get(f.player.ID)
	if after.Coin != before.Coin {
		t.Fatal("invalid turn request paid reward")
	}
}

func TestTurnRewardConcurrentFreshFlowsPayOnce(t *testing.T) {
	f := newTurnFixture(t)
	gameID, _ := startTurnRace(t, f)
	finishTurnRace(t, f, gameID)
	before, _ := f.service.Get(f.player.ID)
	const count = 20
	ids := make(chan uint32, count)
	var wg sync.WaitGroup
	for index := range count {
		flow := uint64(900 + index)
		wg.Go(func() {
			response := call(f.handler, "turnReward", turnBody(f.token, f.handler.(*handler).restartID, flow, gameID, 3, "stage_bridge_random"))
			// Frame decoding occurs after the workers finish so test failures
			// cannot terminate only one worker via testing.Fatal.
			data := response.Body.Bytes()
			if len(data) < 8 {
				ids <- 0
				return
			}
			ids <- uint32(data[4])<<24 | uint32(data[5])<<16 | uint32(data[6])<<8 | uint32(data[7])
		})
	}
	wg.Wait()
	close(ids)
	for id := range ids {
		if id != 1108 {
			t.Errorf("concurrent turn response = %d", id)
		}
	}
	after, _ := f.service.Get(f.player.ID)
	if after.Coin != before.Coin+300 || after.Revision != before.Revision+1 {
		t.Fatal("fresh-flow concurrency duplicated turn payout")
	}
}

func TestTurnRewardUnconfiguredPolicyFailsInsteadOfEmptySuccess(t *testing.T) {
	f := newFixture(t, true)
	gameID, start := startTurnRace(t, f)
	if start.Has(4) {
		t.Fatal("unconfigured race advertised cards")
	}
	finishTurnRace(t, f, gameID)
	before, _ := f.service.Get(f.player.ID)
	assertError(t, call(f.handler, "turnReward", turnBody(f.token, f.handler.(*handler).restartID, 830, gameID, 1, "stage_bridge_random")), 830, 10017)
	after, _ := f.service.Get(f.player.ID)
	if after.Coin != before.Coin || after.Revision != before.Revision {
		t.Fatal("unconfigured claim changed state")
	}
}

func TestDevelopmentTurnRulesMatchExplicitFreeClientPriceTable(t *testing.T) {
	configPath := filepath.Join("..", "..", "configs", "development-rules.json")
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	var rules game.Rules
	if err = json.Unmarshal(raw, &rules); err != nil {
		t.Fatal(err)
	}
	if err = rules.Validate(); err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(filepath.Join("..", "..", "configs", "tables", "source", "global.xml"))
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		Rows []struct {
			Type  string `xml:"stage_reward_type,attr"`
			Price string `xml:"stage_reward_price,attr"`
		} `xml:"row"`
	}
	if err = xml.Unmarshal(raw, &table); err != nil || len(table.Rows) != 1 || table.Rows[0].Type != "coin,coin,coin" || table.Rows[0].Price != "0,0,0" {
		t.Fatalf("development client turn prices changed: %v", err)
	}
	for _, stageID := range []string{"100-1-1", "100-1-2", "100-1-3"} {
		turns := rules.Stages[stageID].TurnRewards
		if len(turns) != 3 {
			t.Fatalf("stage %s needs three configured turn slots", stageID)
		}
		for _, turn := range turns {
			if turn.Reward.Coin != 100 || turn.CoinCost != 0 || turn.GemCost != 0 {
				t.Fatalf("stage %s does not match free coin100 development policy", stageID)
			}
		}
	}
}
