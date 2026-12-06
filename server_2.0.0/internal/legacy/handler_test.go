package legacy

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"wscs2/internal/game"
	"wscs2/internal/protocol"
	"wscs2/internal/storage"
)

type testSessions struct {
	mu     sync.Mutex
	tokens map[string]uint64
	issued uint64
}

func (s *testSessions) Issue(uid uint64) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.issued++
	token := fmt.Sprintf("verified-test-token-%d-%d", uid, s.issued)
	s.tokens[token] = uid
	return token, nil
}

func (s *testSessions) Validate(token string) (uint64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	uid, ok := s.tokens[token]
	return uid, ok
}

type fixture struct {
	handler  http.Handler
	service  *game.Service
	sessions *testSessions
	player   game.Player
	token    string
	db       *storage.DB
	rules    game.Rules
}

func newFixture(t *testing.T, mapped bool) fixture {
	t.Helper()
	rules := game.DefaultRules()
	if mapped {
		for index, id := range []string{"golfgti", "370z", "camaro", "r8"} {
			car := rules.Cars[id]
			// IDs are explicit fixture mappings, not original APK car IDs.
			car.LegacyID = uint32(index + 1)
			car.DefaultPaintID, car.DefaultTirebossID = 2001, 3001
			car.DefaultEquipIDs = []uint32{6001, 6002, 6003, 6004, 6005, 6006}
			rules.Cars[id] = car
		}
	}
	stage := rules.Stages["stage_bridge_random"]
	stage.MinDurationMS = 1
	rules.Stages["stage_bridge_random"] = stage
	return newRulesFixture(t, rules)
}

func newRulesFixture(t *testing.T, rules game.Rules) fixture {
	t.Helper()
	db, err := storage.Open(filepath.Join(t.TempDir(), "legacy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	service := game.New(db, rules)
	p, err := service.Login("TXYSDK:verified-fixture")
	if err != nil {
		t.Fatal(err)
	}
	sessions := &testSessions{tokens: make(map[string]uint64)}
	token, _ := sessions.Issue(p.ID)
	h, err := New(service, sessions, "http://127.0.0.1:8080/game")
	if err != nil {
		t.Fatal(err)
	}
	return fixture{handler: h, service: service, player: p, sessions: sessions, token: token, db: db, rules: rules}
}

// Field numbers here are literal recovered APK evidence, independent of the
// adapter's embedded field lookup. This catches schema or projection drift.
func requestHead(token string, flow uint64, restart ...uint32) protocol.Message {
	var head protocol.Message
	head.AddString(1, token)
	head.AddString(2, "client-claims-another-identity")
	head.AddUint(3, flow)
	head.AddString(4, "2.0.0")
	head.AddString(5, "TXYSDK")
	serverID := uint32(0)
	if len(restart) > 0 {
		serverID = restart[0]
	}
	head.AddUint(6, uint64(serverID))
	return head
}

func requestBody(token string, flow uint64, restart ...uint32) protocol.Message {
	var body protocol.Message
	body.AddMessage(1, requestHead(token, flow, restart...))
	return body
}

func (f fixture) request(flow uint64) protocol.Message {
	return requestBody(f.token, flow, f.handler.(*handler).restartID)
}

func call(h http.Handler, route string, body protocol.Message) *httptest.ResponseRecorder {
	requestIDs := map[string]uint32{
		"login": 1101, "getTime": 1001, "getResourceInfo": 1185, "getRoomServer": 1271,
		"initCarCollect": 1377, "checkDiffDay": 1325, "getData": 1175, "getTable": 1103,
		"getUserInfo": 1171, "getStage": 1205, "getStamina": 1215, "buyCar": 1105,
		"getFastStageInfo": 1337,
		"getCarOwnInfo":    1261,
		"selectCar":        1107, "upgradeCar": 1115, "changeName": 1333, "changeIcon": 1203,
		"setTutorial": 1183, "setGuideStep": 1163, "startPve": 1111, "finishPve": 1113,
		"turnReward": 1125,
		"initInvest": 1191, "initLuckyBox": 1253, "initVipGift": 1241, "initLevelGift": 1197,
		"getCarCollectReward": 1379,
		"initNormalShop":      1329, "buyItem": 1129,
		"getChapterInfo": 1383, "getChapterReward": 1385,
	}
	r := httptest.NewRequest(http.MethodPost, "/game/"+route, bytes.NewReader(encodeFrame(requestIDs[route], body.Marshal())))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func frame(t *testing.T, w *httptest.ResponseRecorder) (uint32, protocol.Message) {
	t.Helper()
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("unexpected HTTP response: status=%d type=%q body=%q", w.Code, w.Header().Get("Content-Type"), w.Body.String())
	}
	b := w.Body.Bytes()
	if len(b) < 8 || int(binary.BigEndian.Uint32(b[:4])) != len(b)-8 {
		t.Fatalf("invalid BE payload length: %x", b)
	}
	msg, err := protocol.Decode(b[8:])
	if err != nil {
		t.Fatal(err)
	}
	return binary.BigEndian.Uint32(b[4:8]), msg
}

func assertError(t *testing.T, w *httptest.ResponseRecorder, flow uint32, code uint64) {
	t.Helper()
	id, msg := frame(t, w)
	if id != 1000 || msg.Uint(2) != code {
		t.Fatalf("wanted error 1000/%d, got %d/%d", code, id, msg.Uint(2))
	}
	tail, err := protocol.Decode(msg.Bytes(1))
	if err != nil || tail.Uint(2) != uint64(flow) {
		t.Fatalf("flow ID was not echoed: tail=%v error=%v", tail, err)
	}
}

func TestFrameMatchesRecoveredEnvelope(t *testing.T) {
	got := encodeFrame(1102, []byte{8, 1})
	want := []byte{0, 0, 0, 2, 0, 0, 4, 78, 8, 1}
	if !bytes.Equal(got, want) {
		t.Fatalf("frame = %x; want %x", got, want)
	}
}

func TestLoginCannotTakeOverClientClaimedIdentity(t *testing.T) {
	f := newFixture(t, false)
	body := f.request(5)
	body.AddString(2, "forged-victim-account")
	body.AddUint(3, 0)
	id, msg := frame(t, call(f.handler, "login", body))
	if id != 1102 || msg.String(3) == "" || msg.Uint(2) == 0 {
		t.Fatalf("invalid login response: id=%d msg=%v", id, msg)
	}
	uid, valid := f.sessions.Validate(msg.String(3))
	if !valid || uid != f.player.ID {
		t.Fatalf("login changed verified identity: %d/%v", uid, valid)
	}
	p, _ := f.service.Get(f.player.ID)
	if p.Identity != f.player.Identity || p.Name != f.player.Name {
		t.Fatal("login trusted unverified identity or renamed player")
	}
	forged := requestBody("not-issued", 6)
	forged.AddString(2, f.player.Identity)
	forged.AddUint(3, 0)
	assertError(t, call(f.handler, "login", forged), 6, 10001)
}

func TestClockUsesMillisecondsAndISOWeekday(t *testing.T) {
	f := newFixture(t, false)
	now := time.Date(2026, 11, 29, 23, 59, 59, 123000000, time.UTC) // Sunday.
	f.handler.(*handler).now = func() time.Time { return now }
	id, msg := frame(t, call(f.handler, "getTime", f.request(9)))
	if id != 1002 || msg.Uint(2) != uint64(now.UnixMilli()) || msg.Uint(4) != 7 || msg.String(3) != "2026-11-29" {
		t.Fatalf("wrong clock projection: %d %v", id, msg)
	}
	if tomorrow := time.UnixMilli(int64(msg.Uint(5))).UTC(); tomorrow.Hour() != 0 || tomorrow.Day() != 30 {
		t.Fatalf("wrong tomorrow timestamp: %v", tomorrow)
	}
	tail, _ := protocol.Decode(msg.Bytes(1))
	if tail.Uint(1) != uint64(now.UnixMilli()) || tail.Uint(2) != 9 {
		t.Fatal("Tail milliseconds or flow ID incorrect")
	}
}

func TestCleanAPKResourceResponseUsesNativeNullPatchMD5(t *testing.T) {
	f := newFixture(t, false)
	id, msg := frame(t, call(f.handler, "getResourceInfo", f.request(10)))
	if id != 1186 || msg.String(2) != "00000000000000000000000000000000" || !msg.Has(3) || msg.String(3) != "" || !msg.Has(4) || msg.Uint(4) != 0 {
		t.Fatalf("wrong clean-install no-patch response: %d %v", id, msg)
	}
}

func TestMissingRequiredAndWrongWireTypeAreRejected(t *testing.T) {
	f := newFixture(t, true)
	assertError(t, call(f.handler, "buyCar", f.request(14)), 14, 11)
	body := f.request(15)
	body.AddString(2, "car-id-must-be-varint")
	body.AddUint(3, 0)
	assertError(t, call(f.handler, "buyCar", body), 15, 11)
	body = f.request(16)
	body.AddUint(999, 1) // Original protobuf accepts unknown fields.
	id, _ := frame(t, call(f.handler, "getTime", body))
	if id != 1002 {
		t.Fatal("unknown extension field was not tolerated")
	}
}

func TestUnsupportedTableAndUnmappedCarDoNotMutate(t *testing.T) {
	f := newFixture(t, false)
	body := f.request(20)
	body.AddString(2, "car")
	body.AddString(3, "")
	assertError(t, call(f.handler, "getTable", body), 20, 10017)
	body = f.request(21)
	body.AddUint(2, 2)
	body.AddUint(3, 0)
	assertError(t, call(f.handler, "buyCar", body), 21, 10017)
	body = f.request(22)
	body.AddString(2, "stage_bridge_random")
	assertError(t, call(f.handler, "startPve", body), 22, 10017)
	p, _ := f.service.Get(f.player.ID)
	if p.Coin != f.player.Coin || p.Energy != f.player.Energy || p.Revision != f.player.Revision {
		t.Fatal("failed compatibility preflight changed player state")
	}
}

func TestConcurrentMutationRetriesChargeOnce(t *testing.T) {
	f := newFixture(t, true)
	body := f.request(30)
	body.AddUint(2, 1)
	var wg sync.WaitGroup
	responses := make(chan *httptest.ResponseRecorder, 24)
	for range 24 {
		wg.Go(func() { responses <- call(f.handler, "upgradeCar", body) })
	}
	wg.Wait()
	close(responses)
	var first []byte
	for response := range responses {
		id, _ := frame(t, response)
		if id != 1106 {
			t.Fatalf("upgrade returned message %d", id)
		}
		if first == nil {
			first = bytes.Clone(response.Body.Bytes())
		} else if !bytes.Equal(first, response.Body.Bytes()) {
			t.Fatal("same flow returned different receipts")
		}
	}
	p, _ := f.service.Get(f.player.ID)
	if p.Cars["golfgti"].Level != 2 || p.Coin != f.player.Coin-500 {
		t.Fatalf("duplicate charge: level=%d coin=%d", p.Cars["golfgti"].Level, p.Coin)
	}
	changed := f.request(30)
	changed.AddUint(2, 2)
	assertError(t, call(f.handler, "upgradeCar", changed), 30, 14)
}

func TestMappedGarageUsesAuthoritativeWalletAndRecoveredFields(t *testing.T) {
	f := newFixture(t, true)
	buy := f.request(40)
	buy.AddUint(2, 2)
	buy.AddUint(3, 0)
	id, msg := frame(t, call(f.handler, "buyCar", buy))
	if id != 1106 {
		t.Fatalf("buy returned message %d", id)
	}
	player, _ := protocol.Decode(msg.Bytes(3))
	if player.Uint(8) != 5000 {
		t.Fatalf("wrong authoritative coin balance: %d", player.Uint(8))
	}
	selectCar := f.request(41)
	selectCar.AddUint(2, 2)
	id, msg = frame(t, call(f.handler, "selectCar", selectCar))
	player, _ = protocol.Decode(msg.Bytes(2))
	if id != 1108 || player.Uint(11) != 2 {
		t.Fatalf("car selection did not use configured numeric mapping: %d %v", id, player)
	}
	id, msg = frame(t, call(f.handler, "getUserInfo", f.request(42)))
	if id != 1172 {
		t.Fatalf("getUserInfo returned %d", id)
	}
	info, _ := protocol.Decode(msg.Bytes(2))
	cars := 0
	for _, field := range info {
		if field.Number == 2 {
			cars++
		}
	}
	if cars != 2 {
		t.Fatalf("user snapshot returned %d owned cars", cars)
	}
}

func TestCarProjectionUsesPersistedCosmeticsAndSixIndependentEquipInstances(t *testing.T) {
	f := newFixture(t, true)
	buy := f.request(45)
	buy.AddUint(2, 2)
	buy.AddUint(3, 0)
	frame(t, call(f.handler, "buyCar", buy))
	id, msg := frame(t, call(f.handler, "getUserInfo", f.request(46)))
	if id != 1172 {
		t.Fatalf("user info response %d", id)
	}
	info, _ := protocol.Decode(msg.Bytes(2))
	player, _ := protocol.Decode(info.Bytes(1))
	if player.Uint(29) != 1 { // first_car must use the configured starter ID.
		t.Fatalf("wrong starter car ID %d", player.Uint(29))
	}
	colors, tires := 0, 0
	for _, field := range player {
		if field.Number == 17 {
			colors++
			if field.Value != 2001 {
				t.Fatal("unexpected owned paint")
			}
		}
		if field.Number == 18 {
			tires++
			if field.Value != 3001 {
				t.Fatal("unexpected owned tireboss")
			}
		}
	}
	if colors != 1 || tires != 1 {
		t.Fatalf("owned cosmetics were omitted or duplicated: %d/%d", colors, tires)
	}
	instances := make(map[uint64]bool)
	cars := 0
	for _, field := range info {
		if field.Number != 2 {
			continue
		}
		cars++
		car, _ := protocol.Decode(field.Data)
		if car.Uint(3) != 2001 || car.Uint(4) != 3001 {
			t.Fatal("car omitted its persisted default visual references")
		}
		for slot := uint32(0); slot < 6; slot++ {
			equip, err := protocol.Decode(car.Bytes(6 + slot))
			// Native UpdateCacheInfo queries equipment table 6 with field 1.
			// Catalog fixture values 6001..6006 must occupy this field; field
			// 2 is independently allocated and must be unique across two cars.
			if err != nil || !equip.Has(1) || !equip.Has(2) || equip.Uint(1) != uint64(6001+slot) || equip.Uint(2) == 0 || instances[equip.Uint(2)] {
				t.Fatalf("slot %d has invalid or reused instance/catalog IDs: %v", slot, equip)
			}
			instances[equip.Uint(2)] = true
		}
	}
	if cars != 2 || len(instances) != 12 {
		t.Fatalf("expected two cars with 12 distinct persisted equipment instances, got %d/%d", cars, len(instances))
	}
}

func finishBody(token string, flow uint64, gameID uint64, coin uint64, restart ...uint32) protocol.Message {
	body := requestBody(token, flow, restart...)
	body.AddString(2, "stage_bridge_random")
	body.AddUint(3, gameID)
	body.AddUint(4, 1)
	body.AddUint(5, 999999)
	var info protocol.Message
	for number := uint32(1); number <= 6; number++ {
		info.AddUint(number, 0)
	}
	body.AddMessage(6, info)
	body.AddUint(7, coin)
	body.AddUint(8, 100)
	return body
}

func TestRaceReceiptSurvivesHandlerRestartAndIgnoresClientRewards(t *testing.T) {
	f := newFixture(t, true)
	start := f.request(50)
	start.AddString(2, "stage_bridge_random")
	id, msg := frame(t, call(f.handler, "startPve", start))
	if id != 1112 || msg.Uint(3) == 0 {
		t.Fatalf("startPve returned %d %v", id, msg)
	}
	gameID := msg.Uint(3)
	// Create a fresh service and handler on the same DB. The game's persisted
	// numeric game-ID index, not an in-memory adapter map, resolves the ticket.
	f.service = game.New(f.db, f.rules)
	f.handler, _ = New(f.service, f.sessions, "http://127.0.0.1:8080/game")
	finish := finishBody(f.token, 51, gameID, math.MaxInt32, f.handler.(*handler).restartID)
	id, msg = frame(t, call(f.handler, "finishPve", finish))
	if id != 1114 {
		t.Fatalf("finishPve returned %d %v", id, msg)
	}
	p, _ := f.service.Get(f.player.ID)
	if p.Coin != f.player.Coin+300 || p.StageBest["stage_bridge_random"] != 100 {
		t.Fatalf("client reward accepted or result missing: coin=%d best=%v", p.Coin, p.StageBest)
	}
	// A fresh flow and handler retry must use the durable receipt without a
	// second reward; changing duration on a completed game is rejected.
	f.handler, _ = New(f.service, f.sessions, "http://127.0.0.1:8080/game")
	id, _ = frame(t, call(f.handler, "finishPve", finishBody(f.token, 52, gameID, 0, f.handler.(*handler).restartID)))
	if id != 1114 {
		t.Fatal("durable completion retry failed")
	}
	p2, _ := f.service.Get(f.player.ID)
	if p2.Coin != p.Coin {
		t.Fatal("completion retry granted a second reward")
	}
	other, _ := f.service.Login("TXYSDK:other-owner")
	otherToken, _ := f.sessions.Issue(other.ID)
	assertError(t, call(f.handler, "finishPve", finishBody(otherToken, 53, gameID, 0, f.handler.(*handler).restartID)), 53, 10008)
}

func TestServerRestartRejectsStaleMutationAndReloginCanContinue(t *testing.T) {
	f := newFixture(t, true)
	upgrade := f.request(200)
	upgrade.AddUint(2, 1)
	id, _ := frame(t, call(f.handler, "upgradeCar", upgrade))
	if id != 1106 {
		t.Fatal("first upgrade failed")
	}
	oldRestart := f.handler.(*handler).restartID
	newHandler, err := New(f.service, f.sessions, "http://localhost/game")
	if err != nil {
		t.Fatal(err)
	}
	newHandler.(*handler).restartID = oldRestart%math.MaxInt32 + 1
	assertError(t, call(newHandler, "upgradeCar", upgrade), 200, 10041)
	p, _ := f.service.Get(f.player.ID)
	if p.Coin != f.player.Coin-500 || p.Cars["golfgti"].Level != 2 {
		t.Fatal("old process's request was charged again after restart")
	}
	login := requestBody(f.token, 201)
	login.AddString(2, "ignored-identity")
	login.AddUint(3, 0)
	id, msg := frame(t, call(newHandler, "login", login))
	if id != 1102 || msg.String(3) == f.token || msg.Uint(2) == uint64(oldRestart) {
		t.Fatal("relogin did not return a fresh token and server restart ID")
	}
	newUpgrade := requestBody(msg.String(3), 202, uint32(msg.Uint(2)))
	newUpgrade.AddUint(2, 1)
	id, _ = frame(t, call(newHandler, "upgradeCar", newUpgrade))
	if id != 1106 {
		t.Fatal("relogin could not continue with the new restart ID")
	}
	p, _ = f.service.Get(f.player.ID)
	if p.Coin != f.player.Coin-500-750 || p.Cars["golfgti"].Level != 3 {
		t.Fatal("fresh post-login mutation did not apply exactly once")
	}
}

func TestOversizeAndMalformedRequestsStayBounded(t *testing.T) {
	f := newFixture(t, true)
	for _, payload := range [][]byte{{0xff}, bytes.Repeat([]byte{0}, maxBodyBytes+1)} {
		r := httptest.NewRequest(http.MethodPost, "/game/getTime", bytes.NewReader(payload))
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, r)
		assertError(t, w, 0, 11)
	}
}
