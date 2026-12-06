package legacy

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wscs2/internal/game"
	"wscs2/internal/protocol"
	"wscs2/internal/realtime"
)

func TestDevelopmentStartupSequenceUsesActualTablesAndLiveTCPListener(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "configs", "development-rules.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rules game.Rules
	if err := json.Unmarshal(data, &rules); err != nil {
		t.Fatal(err)
	}
	if err := rules.Validate(); err != nil {
		t.Fatal(err)
	}
	f := newRulesFixture(t, rules)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	realtimeServer := realtime.New(realtime.Config{Enabled: true}, f.service)
	served := make(chan error, 1)
	go func() { served <- realtimeServer.Serve(listener) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := realtimeServer.Shutdown(ctx); err != nil {
			t.Error(err)
		}
		select {
		case <-served:
		case <-ctx.Done():
			t.Error("live TCP listener did not stop")
		}
	})
	address := listener.Addr().String()
	h, err := New(f.service, f.sessions, "http://localhost/game",
		WithTables(filepath.Join("..", "..", "configs", "tables")), WithRoomServers(address, address))
	if err != nil {
		t.Fatal(err)
	}
	login := requestBody(f.token, 1)
	login.AddString(2, "")
	login.AddUint(3, 0)
	id, reply := frame(t, call(h, "login", login))
	if id != 1102 {
		t.Fatal("startup login failed")
	}
	token, restartID := reply.String(3), uint32(reply.Uint(2))
	flow := uint64(2)
	request := func() protocol.Message {
		body := requestBody(token, flow, restartID)
		flow++
		return body
	}
	for _, item := range []struct {
		Route string
		ID    uint32
	}{
		{"getTime", 1002}, {"checkDiffDay", 1108}, {"initCarCollect", 1378}, {"getResourceInfo", 1186},
	} {
		id, _ := frame(t, call(h, item.Route, request()))
		if id != item.ID {
			t.Fatalf("startup %s returned %d, wanted %d", item.Route, id, item.ID)
		}
	}
	id, catalogReply := frame(t, call(h, "getData", request()))
	infos := decodeDataInfos(t, catalogReply)
	if id != 1176 || len(infos) != 56 {
		t.Fatal("cold startup did not enumerate exactly 56 static tables")
	}
	for _, info := range infos {
		body := request()
		body.AddString(2, info.String(1))
		body.AddString(3, "")
		id, table := frame(t, call(h, "getTable", body))
		if id != 1104 || table.String(2) != info.String(2) || !table.Has(3) || !table.Has(4) {
			t.Fatalf("startup table %s could not be obtained", info.String(1))
		}
	}
	id, userReply := frame(t, call(h, "getUserInfo", request()))
	if id != 1172 {
		t.Fatal("startup user snapshot failed")
	}
	user, _ := protocol.Decode(userReply.Bytes(2))
	player, _ := protocol.Decode(user.Bytes(1))
	if player.Uint(11) != 1001 || player.Uint(29) != 1001 {
		t.Fatal("startup player does not reference the development car table")
	}
	id, roomReply := frame(t, call(h, "getRoomServer", request()))
	if id != 1272 || roomReply.String(2) != address || roomReply.String(3) != address || !roomReply.Has(4) || roomReply.String(4) != "" {
		t.Fatal("room-server response did not advertise the live chat/lobby listener")
	}
	connection, err := net.DialTimeout("tcp", roomReply.String(2), time.Second)
	if err != nil {
		t.Fatalf("advertised TCP endpoint is not listening: %v", err)
	}
	_ = connection.Close()
}

func TestEmptyCollectionRequiresExplicitDevelopmentConfiguration(t *testing.T) {
	f := newFixture(t, true)
	assertError(t, call(f.handler, "initCarCollect", f.request(300)), 300, 10017)
	for _, invalid := range []string{"<root/>", `<root><row id="1"/></root>`, "<root><row><reward/></row></root>"} {
		if isEmptyDevelopmentCollection([]byte(invalid)) {
			t.Fatalf("nonempty or unknown collection falsely reported empty: %s", invalid)
		}
	}
	if !isEmptyDevelopmentCollection([]byte("<root><!--development--><row /></root>")) {
		t.Fatal("explicit development empty collection was not recognized")
	}
	// A configured no-collection state does not implement a claim operation.
	h, err := New(f.service, f.sessions, "http://localhost/game", WithTables(filepath.Join("..", "..", "configs", "tables")))
	if err != nil {
		t.Fatal(err)
	}
	body := requestBody(f.token, 301, h.(*handler).restartID)
	body.AddUint(2, 1)
	assertError(t, call(h, "getCarCollectReward", body), 301, 10017)
}

func TestRoomServerOptionRejectsInvalidAddressAndNoEndpointIsInvented(t *testing.T) {
	f := newFixture(t, true)
	assertError(t, call(f.handler, "getRoomServer", f.request(310)), 310, 10017)
	for _, address := range []string{"", "localhost", "localhost:30004", "[::1]:30004", "[::ffff:127.0.0.1]:30004", "0.0.0.0:30004", "http://127.0.0.1:30004", "127.0.0.1:0", "127.0.0.1:70000"} {
		if _, err := New(f.service, f.sessions, "http://localhost/game", WithRoomServers(address, "127.0.0.1:30004")); err == nil {
			t.Errorf("invalid advertised endpoint was accepted: %q", address)
		}
	}
}
