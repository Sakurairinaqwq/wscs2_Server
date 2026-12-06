package legacy

import (
	"archive/zip"
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wscs2/internal/game"
	"wscs2/internal/protocol"
	"wscs2/internal/storage"
)

var backgroundRoutes = []struct {
	route    string
	response uint32
}{
	{"initInvest", 1192}, {"initLuckyBox", 1254}, {"initVipGift", 1242}, {"initLevelGift", 1198},
}

func backgroundSources(t *testing.T) map[string][]byte {
	t.Helper()
	sources := make(map[string][]byte)
	for name := range backgroundBenefitTableIDs {
		data, err := os.ReadFile(filepath.Join("..", "..", "configs", "tables", "source", name+".xml"))
		if err != nil {
			t.Fatal(err)
		}
		sources[name] = data
	}
	return sources
}

func writeBackgroundTables(t *testing.T, profile string, sources map[string][]byte) string {
	t.Helper()
	dir := t.TempDir()
	manifest := tableManifest{Profile: profile}
	for name, source := range sources {
		var buffer bytes.Buffer
		writer := zip.NewWriter(&buffer)
		entry, err := writer.Create(name + ".xml")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = entry.Write(source)
		if err = writer.Close(); err != nil {
			t.Fatal(err)
		}
		payload := buffer.Bytes()
		if err = os.WriteFile(filepath.Join(dir, name+".zip"), payload, 0600); err != nil {
			t.Fatal(err)
		}
		digest := md5.Sum(source)
		// Use the same manifest record type as the loader to preserve its full
		// MD5/payload validation path in these real HTTP integration fixtures.
		record := tableManifest{}.Tables
		record = append(record, struct {
			ID       uint32 `json:"id"`
			Name     string `json:"name"`
			File     string `json:"file"`
			Source   string `json:"source"`
			MD5      string `json:"md5"`
			Size     uint64 `json:"size"`
			Activity bool   `json:"activity"`
		}{
			ID: backgroundBenefitTableIDs[name], Name: name, File: name + ".zip", MD5: hex.EncodeToString(digest[:]), Size: uint64(len(payload)),
		})
		manifest.Tables = append(manifest.Tables, record...)
	}
	data, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func decodeList(t *testing.T, message protocol.Message, number uint32) []protocol.Message {
	t.Helper()
	var list []protocol.Message
	for _, field := range message {
		if field.Number != number {
			continue
		}
		item, err := protocol.Decode(field.Data)
		if err != nil {
			t.Fatal(err)
		}
		list = append(list, item)
	}
	return list
}

func TestBackgroundBenefitsReturnPersistentConfiguredLockedStates(t *testing.T) {
	f := newFixture(t, true)
	tables := filepath.Join("..", "..", "configs", "tables")
	var err error
	f.handler, err = New(f.service, f.sessions, "http://localhost/game", WithTables(tables))
	if err != nil {
		t.Fatal(err)
	}
	before, _ := f.service.Get(f.player.ID)
	for index, endpoint := range backgroundRoutes {
		flow := uint64(1200 + index)
		id, msg := frame(t, call(f.handler, endpoint.route, f.request(flow)))
		if id != endpoint.response {
			t.Fatalf("%s returned %d %v", endpoint.route, id, msg)
		}
		tail, err := protocol.Decode(msg.Bytes(1))
		if err != nil || tail.Uint(2) != flow {
			t.Fatal("background init lost request flow")
		}
		switch endpoint.route {
		case "initInvest":
			list := decodeList(t, msg, 2)
			if !msg.Has(3) || msg.Uint(3) != 0 || len(list) != 1 || list[0].Uint(1) != 1 || !list[0].Has(2) || list[0].Uint(2) != 0 {
				t.Fatalf("investment inactive/list contract violated: %v", msg)
			}
		case "initLuckyBox":
			if !msg.Has(2) || msg.Uint(2) != 0 || !msg.Has(3) || msg.Uint(3) != 0 {
				t.Fatal("lucky box placeholder was activated or omitted its row state")
			}
		case "initVipGift":
			if msg.Has(2) || msg.Has(3) || !msg.Has(4) || !msg.Has(5) || msg.Uint(4) != 0 || msg.Uint(5) != 0 {
				t.Fatal("VIP no-offer/never-claimed state was fabricated")
			}
		case "initLevelGift":
			for _, field := range []uint32{2, 3} {
				list := decodeList(t, msg, field)
				if len(list) != 1 || list[0].Uint(1) != 1 || !list[0].Has(2) || list[0].Uint(2) != 0 {
					t.Fatal("level-gift arrays are not complete locked records")
				}
			}
		}
	}
	after, _ := f.service.Get(f.player.ID)
	if after.Coin != before.Coin || after.Gem != before.Gem || after.Exp != before.Exp || after.Revision != before.Revision {
		t.Fatal("background init granted/debited rewards")
	}
	var stored game.InvestState
	if err = f.db.View(func(tx *storage.Tx) error { return tx.Get("benefit_invest", "1", &stored) }); err != nil {
		t.Fatal(err)
	}
	f.service = game.New(f.db, f.rules)
	f.handler, err = New(f.service, f.sessions, "http://localhost/game", WithTables(tables))
	if err != nil {
		t.Fatal(err)
	}
	for index, endpoint := range backgroundRoutes {
		id, _ := frame(t, call(f.handler, endpoint.route, f.request(uint64(1210+index))))
		if id != endpoint.response {
			t.Fatal("handler restart lost initialized module state")
		}
	}
	var again game.InvestState
	if err = f.db.View(func(tx *storage.Tx) error { return tx.Get("benefit_invest", "1", &again) }); err != nil || again.InitializedAt != stored.InitializedAt || again.Catalog.Fingerprint != stored.Catalog.Fingerprint {
		t.Fatal("init retry recreated persistent state")
	}
}

func TestBackgroundInvestPreservesConfiguredThresholdOrder(t *testing.T) {
	f := newFixture(t, true)
	sources := backgroundSources(t)
	sources["operation_invest"] = []byte(`<root><row id="1" unit="coin" price="0" reward="4001,4002,4003" level="10,1,5"/></root>`)
	dir := writeBackgroundTables(t, "development-only", sources)
	h, err := New(f.service, f.sessions, "http://localhost/game", WithTables(dir))
	if err != nil {
		t.Fatal(err)
	}
	id, msg := frame(t, call(h, "initInvest", f.request(1220)))
	list := decodeList(t, msg, 2)
	if id != 1192 || len(list) != 3 {
		t.Fatalf("wrong invest list shape: %d %v", id, msg)
	}
	for index, want := range []uint64{10, 1, 5} {
		if list[index].Uint(1) != want || list[index].Uint(2) != 0 {
			t.Fatalf("threshold order/state changed: %v", list)
		}
	}
}

func TestBackgroundBenefitRequiresVerifiedDevelopmentDefinitions(t *testing.T) {
	for _, endpoint := range backgroundRoutes {
		f := newFixture(t, true)
		assertError(t, call(f.handler, endpoint.route, f.request(1230)), 1230, 10017)
	}
	for _, test := range []struct{ name, route, table, old, replacement, profile string }{
		{"production profile", "initInvest", "", "", "", "production"},
		{"missing investment reward", "initInvest", "operation_invest", `reward="4001"`, `reward="4999"`, "development-only"},
		{"unpaired invest arrays", "initInvest", "operation_invest", `level="1"`, `level="1,2"`, "development-only"},
		{"active lucky offer", "initLuckyBox", "operation_luckybox", `reward=""`, `reward="4001"`, "development-only"},
		{"paid lucky offer", "initLuckyBox", "operation_luckybox", `price="0"`, `price="10"`, "development-only"},
		{"free level reward", "initLevelGift", "operation_levelbonus", `reward=""`, `reward="4001"`, "development-only"},
		{"vip reward", "initVipGift", "player_vip", `gift_free=""`, `gift_free="4001"`, "development-only"},
		{"enabled vip payment", "initVipGift", "iap_vipcard", `duration="0"`, `duration="30"`, "development-only"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t, true)
			sources := backgroundSources(t)
			if test.table != "" {
				sources[test.table] = bytes.Replace(sources[test.table], []byte(test.old), []byte(test.replacement), 1)
			}
			dir := writeBackgroundTables(t, test.profile, sources)
			h, err := New(f.service, f.sessions, "http://localhost/game", WithTables(dir))
			if err != nil {
				t.Fatal(err)
			}
			assertError(t, call(h, test.route, f.request(1231)), 1231, 10017)
		})
	}
}

func TestBackgroundVipDailyFlagUsesPersistedClaimDay(t *testing.T) {
	f := newFixture(t, true)
	h, err := New(f.service, f.sessions, "http://localhost/game", WithTables(filepath.Join("..", "..", "configs", "tables")))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 25, 23, 0, 0, 0, time.UTC)
	h.(*handler).now = func() time.Time { return now }
	if id, _ := frame(t, call(h, "initVipGift", f.request(1240))); id != 1242 {
		t.Fatal("initial VIP state failed")
	}
	if err = f.db.Update(func(tx *storage.Tx) error {
		var state game.VipGiftState
		if err := tx.Get("benefit_vip_gift", "1", &state); err != nil {
			return err
		}
		state.VIPExp, state.HasClaimedVIPExp, state.LastVIPExpClaimDay = 10, true, "2026-11-25"
		return tx.Put("benefit_vip_gift", "1", state)
	}); err != nil {
		t.Fatal(err)
	}
	_, msg := frame(t, call(h, "initVipGift", f.request(1241)))
	if msg.Uint(4) != 10 || msg.Uint(5) != 1 {
		t.Fatal("today's actual stored claim not reported")
	}
	now = now.Add(2 * time.Hour)
	_, msg = frame(t, call(h, "initVipGift", f.request(1242)))
	if msg.Uint(4) != 10 || msg.Uint(5) != 0 {
		t.Fatal("yesterday's claim falsely reported as today's")
	}
}

func TestBackgroundInitDoesNotEnablePurchasingOrClaims(t *testing.T) {
	f := newFixture(t, true)
	h, err := New(f.service, f.sessions, "http://localhost/game", WithTables(filepath.Join("..", "..", "configs", "tables")))
	if err != nil {
		t.Fatal(err)
	}
	for index, endpoint := range backgroundRoutes {
		call(h, endpoint.route, f.request(uint64(1250+index)))
	}
	for index, test := range []struct {
		route  string
		id     uint32
		fields map[uint32]uint64
	}{
		{"activeInvest", 1193, nil}, {"getInvestReward", 1195, map[uint32]uint64{2: 1}},
		{"getLuckyBox", 1189, nil}, {"getLevelGift", 1199, map[uint32]uint64{2: 1}},
		{"buyLevelGift", 1207, map[uint32]uint64{2: 1}}, {"getVipGift", 1243, map[uint32]uint64{2: 1, 3: 0}}, {"getVipExp", 1251, nil},
	} {
		flow := uint64(1260 + index)
		body := f.request(flow)
		for field, value := range test.fields {
			body.AddUint(field, value)
		}
		r := httptest.NewRequest(http.MethodPost, "/game/"+test.route, bytes.NewReader(encodeFrame(test.id, body.Marshal())))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		assertError(t, w, uint32(flow), 10017)
	}
	after, _ := f.service.Get(f.player.ID)
	if after.Coin != f.player.Coin || after.Gem != f.player.Gem || after.Exp != f.player.Exp || after.Revision != f.player.Revision {
		t.Fatal("read initialization opened an unsupported economy mutation")
	}
}

func TestBackgroundCatalogRejectsAmbiguousRows(t *testing.T) {
	for _, xml := range []string{
		`<root><row id="1" id="2" price="0" unit="" reward=""/></root>`,
		`<root xmlns="urn:other"><row id="1" price="0" unit="" reward=""/></root>`,
		`<root><row id="2147483648" price="0" unit="" reward=""/></root>`,
		`<root><row id="1" price="0" unit="" reward="" extra="1"/></root>`,
	} {
		sources := backgroundSources(t)
		sources["operation_luckybox"] = []byte(xml)
		if _, exists := configuredBackgroundBenefits(sources)["initLuckyBox"]; exists {
			t.Fatalf("ambiguous lucky definition accepted: %s", xml)
		}
	}
	// A copied provider result cannot mutate the cached, verified definition.
	provider := &directoryTables{backgroundBenefits: configuredBackgroundBenefits(backgroundSources(t))}
	first, ok := provider.BackgroundBenefit("initInvest")
	if !ok || len(first.OrderedIDs) != 1 {
		t.Fatal("configured investment definition missing")
	}
	first.OrderedIDs[0], first.Catalog.FreeIDs[0] = 99, 99
	again, _ := provider.BackgroundBenefit("initInvest")
	if strings.TrimSpace(again.Catalog.Fingerprint) == "" || again.OrderedIDs[0] != 1 || again.Catalog.FreeIDs[0] != 1 {
		t.Fatal("caller could mutate verified provider capability")
	}
}
