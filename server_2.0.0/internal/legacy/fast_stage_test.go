package legacy

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"wscs2/internal/game"
	"wscs2/internal/protocol"
	"wscs2/internal/storage"
)

func TestFastStageInfoReturnsActualDisabledStateWithRequiredZeroFields(t *testing.T) {
	f := newFixture(t, true)
	dir := filepath.Join("..", "..", "configs", "tables")
	h, err := New(f.service, f.sessions, "http://localhost/game", WithTables(dir))
	if err != nil {
		t.Fatal(err)
	}
	id, msg := frame(t, call(h, "getFastStageInfo", f.request(1300)))
	if id != 1338 || !msg.Has(2) || !msg.Has(3) || msg.Uint(2) != 0 || msg.Uint(3) != 0 {
		t.Fatalf("invalid fast-stage zero response: %d %v", id, msg)
	}
	tail, err := protocol.Decode(msg.Bytes(1))
	if err != nil || tail.Uint(2) != 1300 {
		t.Fatal("fast-stage response lost flow")
	}
	var stored game.FastStageState
	if err = f.db.View(func(tx *storage.Tx) error { return tx.Get("stage_fast_daily", "1", &stored) }); err != nil || !stored.Disabled || stored.Remaining != 0 || stored.PurchasedToday != 0 || stored.UsedToday != 0 || stored.DayUTC == "" {
		t.Fatalf("response did not use actual persistent disabled daily state: %+v %v", stored, err)
	}
	f.service = game.New(f.db, f.rules)
	h, err = New(f.service, f.sessions, "http://localhost/game", WithTables(dir))
	if err != nil {
		t.Fatal(err)
	}
	id, _ = frame(t, call(h, "getFastStageInfo", f.request(1301)))
	if id != 1338 {
		t.Fatal("relogin/service recreation lost fast-stage state")
	}
	after, _ := f.service.Get(f.player.ID)
	if after.Coin != f.player.Coin || after.Gem != f.player.Gem || after.Energy != f.player.Energy || after.Revision != f.player.Revision {
		t.Fatal("read-only fast-stage information mutated player economy")
	}
}

func TestFastStageInfoDoesNotEnableSweepOrPurchase(t *testing.T) {
	f := newFixture(t, true)
	h, err := New(f.service, f.sessions, "http://localhost/game", WithTables(filepath.Join("..", "..", "configs", "tables")))
	if err != nil {
		t.Fatal(err)
	}
	if id, _ := frame(t, call(h, "getFastStageInfo", f.request(1310))); id != 1338 {
		t.Fatal("initial read failed")
	}
	// c2s_start_game.is_fast is optional field 3. A sweep attempt must remain
	// unsupported even though its read-only information endpoint now works.
	response := httptest.NewRecorder()
	// This handler has its own restart ID; use its current handshake marker.
	fast := requestBody(f.token, 1311, h.(*handler).restartID)
	fast.AddString(2, "stage_bridge_random")
	fast.AddUint(3, 1)
	request := httptest.NewRequest(http.MethodPost, "/game/startPve", bytes.NewReader(encodeFrame(1111, fast.Marshal())))
	h.ServeHTTP(response, request)
	assertError(t, response, 1311, 10017)
	buy := requestBody(f.token, 1312, h.(*handler).restartID)
	buy.AddUint(2, 1)
	request = httptest.NewRequest(http.MethodPost, "/game/buyFastStageNum", bytes.NewReader(encodeFrame(1335, buy.Marshal())))
	response = httptest.NewRecorder()
	h.ServeHTTP(response, request)
	assertError(t, response, 1312, 10017)
	// The ordinary start route is independent of the disabled sweep policy.
	normal := requestBody(f.token, 1313, h.(*handler).restartID)
	normal.AddString(2, "stage_bridge_random")
	id, _ := frame(t, call(h, "startPve", normal))
	if id != 1112 {
		t.Fatal("disabled sweep information blocked ordinary server-side race start")
	}
}

func TestFastStageInfoRequiresExactDevelopmentDisabledPolicy(t *testing.T) {
	f := newFixture(t, true)
	assertError(t, call(f.handler, "getFastStageInfo", f.request(1320)), 1320, 10017)
	global, err := os.ReadFile(filepath.Join("..", "..", "configs", "tables", "source", "global.xml"))
	if err != nil {
		t.Fatal(err)
	}
	vip, err := os.ReadFile(filepath.Join("..", "..", "configs", "tables", "source", "player_vip.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if configuredDisabledFastStage(global, vip) == "" {
		t.Fatal("actual local disabled configuration not recognized")
	}
	for _, candidate := range []struct{ global, vip []byte }{
		{nil, vip}, {global, nil}, {global, bytes.Replace(vip, []byte(`right_stage_quick="0"`), []byte(`right_stage_quick="1"`), 1)},
		{bytes.Replace(global, []byte(`buy_stage_quick_price="0,0,0"`), []byte(`buy_stage_quick_price="10,20,30"`), 1), vip},
	} {
		if configuredDisabledFastStage(candidate.global, candidate.vip) != "" {
			t.Fatal("unsupported enabled/unknown sweep policy accepted")
		}
	}
	// A production manifest cannot activate the development-only capability.
	sources := backgroundSources(t)
	dir := writeBackgroundTables(t, "production", sources)
	h, err := New(f.service, f.sessions, "http://localhost/game", WithTables(dir))
	if err != nil {
		t.Fatal(err)
	}
	assertError(t, call(h, "getFastStageInfo", f.request(1321)), 1321, 10017)
}
