package legacy

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"wscs2/internal/game"
	"wscs2/internal/protocol"
	"wscs2/internal/storage"
)

func checkOwnershipResponse(t *testing.T, w *httptest.ResponseRecorder, flow, total uint64, want map[uint64]uint64) {
	t.Helper()
	id, msg := frame(t, w)
	if id != 1262 || !msg.Has(2) || msg.Uint(2) != total {
		t.Fatalf("ownership response = %d/%v, want 1262 and total_num=%d", id, msg, total)
	}
	tail, err := protocol.Decode(msg.Bytes(1))
	if err != nil || !tail.Has(1) || !tail.Has(2) || tail.Uint(2) != flow {
		t.Fatalf("invalid ownership Tail: %v, %v", tail, err)
	}
	got := make(map[uint64]uint64)
	var previous uint64
	for _, field := range msg {
		if field.Number != 3 {
			continue
		}
		item, err := protocol.Decode(field.Data)
		if err != nil || !item.Has(1) || !item.Has(2) || item.Uint(1) <= previous {
			t.Fatalf("invalid, duplicate, or unsorted required IntObj fields: %v, %v", item, err)
		}
		previous = item.Uint(1)
		got[previous] = item.Uint(2)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("own_num_list = %v, want %v", got, want)
	}
}

func persistedOwnershipPlayers(t *testing.T, db *storage.DB) (uint64, map[string]string) {
	t.Helper()
	var revision uint64
	players := make(map[string]string)
	if err := db.View(func(tx *storage.Tx) error {
		revision = tx.Revision()
		return tx.ForEach("players", func(key string, raw []byte) error {
			players[key] = string(raw)
			return nil
		})
	}); err != nil {
		t.Fatal(err)
	}
	return revision, players
}

func TestCarOwnershipWireUsesPersistedPopulationAndIsReadOnly(t *testing.T) {
	f := newFixture(t, true)
	second, err := f.service.Login("TXYSDK:second-ownership-player")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.BuyCar(f.player.ID, "370z"); err != nil {
		t.Fatal(err)
	}
	beforeRevision, beforePlayers := persistedOwnershipPlayers(t, f.db)
	// Reads accept the same flow repeatedly without replaying a stale aggregate,
	// and do not need the mutation-only restart handshake.
	body := requestBody(f.token, 901)
	for range 32 {
		checkOwnershipResponse(t, call(f.handler, "getCarOwnInfo", body), 901, 2, map[uint64]uint64{1: 2, 2: 1})
	}
	afterRevision, afterPlayers := persistedOwnershipPlayers(t, f.db)
	if beforeRevision != afterRevision || !reflect.DeepEqual(beforePlayers, afterPlayers) {
		t.Fatal("getCarOwnInfo modified persistent accounts, inventory, balances, or revisions")
	}
	if _, err := f.service.BuyCar(second.ID, "370z"); err != nil {
		t.Fatal(err)
	}
	checkOwnershipResponse(t, call(f.handler, "getCarOwnInfo", body), 901, 2, map[uint64]uint64{1: 2, 2: 2})
}

func TestCarOwnershipRequiresAuthenticatedExistingPlayerAndExplicitMappings(t *testing.T) {
	f := newFixture(t, true)
	assertError(t, call(f.handler, "getCarOwnInfo", requestBody("not-issued", 902)), 902, 10001)
	missingToken, err := f.sessions.Issue(f.player.ID + 100)
	if err != nil {
		t.Fatal(err)
	}
	assertError(t, call(f.handler, "getCarOwnInfo", requestBody(missingToken, 903)), 903, 10002)
	// Models with no owners are omitted; the recovered native lookup returns0
	// for any requested model absent from own_num_list.
	checkOwnershipResponse(t, call(f.handler, "getCarOwnInfo", f.request(904)), 904, 1, map[uint64]uint64{1: 1})

	unmapped := newFixture(t, false)
	beforeRevision, beforePlayers := persistedOwnershipPlayers(t, unmapped.db)
	assertError(t, call(unmapped.handler, "getCarOwnInfo", unmapped.request(905)), 905, 10017)
	afterRevision, afterPlayers := persistedOwnershipPlayers(t, unmapped.db)
	if beforeRevision != afterRevision || !reflect.DeepEqual(beforePlayers, afterPlayers) {
		t.Fatal("unmapped ownership read changed persisted data")
	}
}

func TestCarOwnershipCorruptOwnerDoesNotBecomeEmptySuccess(t *testing.T) {
	f := newFixture(t, true)
	checkOwnershipResponse(t, call(f.handler, "getCarOwnInfo", f.request(906)), 906, 1, map[uint64]uint64{1: 1})
	if err := f.db.Update(func(tx *storage.Tx) error {
		return tx.Put("players", "999", game.Player{ID: 999, Cars: map[string]game.Car{"unknown-model": {ID: "unknown-model"}}})
	}); err != nil {
		t.Fatal(err)
	}
	assertError(t, call(f.handler, "getCarOwnInfo", f.request(907)), 907, 10017)
}

func TestCarOwnershipRealHTTPHandlesRepeatedFramedAndEnabledUnframedRequests(t *testing.T) {
	f := newFixture(t, true)
	handler, err := New(f.service, f.sessions, "http://127.0.0.1/game", WithUnframedRequests(true))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	client := server.Client()
	for n := range 20 {
		flow := uint64(1000 + n)
		payload := requestBody(f.token, flow).Marshal()
		if n%2 == 0 {
			payload = encodeFrame(1261, payload)
		}
		response, err := client.Post(server.URL+"/game/getCarOwnInfo", "application/octet-stream", bytes.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		data, readErr := io.ReadAll(io.LimitReader(response.Body, 4096))
		closeErr := response.Body.Close()
		if readErr != nil || closeErr != nil {
			t.Fatal(fmt.Errorf("read ownership HTTP response: %v, close: %v", readErr, closeErr))
		}
		recorded := httptest.NewRecorder()
		recorded.Code = response.StatusCode
		recorded.Header().Set("Content-Type", response.Header.Get("Content-Type"))
		_, _ = recorded.Body.Write(data)
		if recorded.Code != http.StatusOK {
			t.Fatalf("HTTP status = %d", recorded.Code)
		}
		checkOwnershipResponse(t, recorded, flow, 1, map[uint64]uint64{1: 1})
	}
}
