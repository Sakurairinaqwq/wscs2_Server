package realtime

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"wscs2/internal/game"
	"wscs2/internal/storage"
)

func startTCPTest(t *testing.T, config Config) (*Server, string, uint64) {
	t.Helper()
	db, err := storage.Open(filepath.Join(t.TempDir(), "game.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	games := game.New(db, game.DefaultRules())
	player, err := games.Login("realtime-test")
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	config.Enabled = true
	s := New(config, games)
	serveResult := make(chan error, 1)
	go func() { serveResult <- s.Serve(listener) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := s.Shutdown(ctx); err != nil {
			t.Errorf("shutdown: %v", err)
		}
		select {
		case err := <-serveResult:
			if !errors.Is(err, ErrServerClosed) {
				t.Errorf("Serve: %v", err)
			}
		case <-time.After(time.Second):
			t.Error("Serve did not return")
		}
	})
	return s, listener.Addr().String(), player.ID
}

func dialTCP(t *testing.T, address string) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func sendJSON(t *testing.T, conn net.Conn, value any) {
	t.Helper()
	payload, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteFrame(conn, payload, 64<<10); err != nil {
		t.Fatal(err)
	}
}

func readJSON(t *testing.T, conn net.Conn, out any) {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	payload, err := ReadFrame(conn, 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(payload, out); err != nil {
		t.Fatal(err)
	}
}

func loginRequest(uid uint64) loginMessage {
	id, timestamp := strconv.FormatUint(uid, 10), "1470000000"
	return loginMessage{Op: "login", UID: id, Time: timestamp, Version: "2.0.0", Channel: "TXYSDK", Code: LoginCode(id, timestamp)}
}

func authenticate(t *testing.T, conn net.Conn, uid uint64) {
	t.Helper()
	sendJSON(t, conn, loginRequest(uid))
	var response loginResponse
	readJSON(t, conn, &response)
	if response.Op != "s2c_login" || response.Channel != 1 {
		t.Fatalf("login response = %+v", response)
	}
}

func awaitStats(t *testing.T, s *Server, predicate func(Stats) bool) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if predicate(s.Stats()) {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("stats condition not met: %+v", s.Stats())
}

func TestTCPLoginHeartbeatAndUnsupportedOperation(t *testing.T) {
	s, address, uid := startTCPTest(t, Config{})
	conn := dialTCP(t, address)
	authenticate(t, conn, uid)
	var sticky bytes.Buffer
	for _, payload := range []string{`{"op":"heartbeat"}`, `{"op":"joinRoom"}`} {
		if err := WriteFrame(&sticky, []byte(payload), 64<<10); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := conn.Write(sticky.Bytes()); err != nil {
		t.Fatal(err)
	}
	var response errorResponse
	readJSON(t, conn, &response)
	if response.Op != "s2c_error" || response.Code != 10017 || response.Reason != "unsupported TCP operation: joinRoom" {
		t.Fatalf("unsupported response = %+v; heartbeat must not receive a response", response)
	}
	awaitStats(t, s, func(stats Stats) bool { return stats.Logins == 1 && stats.Heartbeats == 1 && stats.Requests == 3 })
}

func TestTCPRejectsInvalidLoginAndUnauthenticatedHeartbeat(t *testing.T) {
	_, address, uid := startTCPTest(t, Config{})
	for _, test := range []struct {
		name  string
		value any
	}{
		{"bad-checksum", loginMessage{Op: "login", UID: strconv.FormatUint(uid, 10), Time: "123", Version: "2.0.0", Channel: "TXYSDK", Code: "00000000000000000000000000000000"}},
		{"unknown-player", loginRequest(uid + 100)},
		{"heartbeat-first", map[string]string{"op": "heartbeat"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			conn := dialTCP(t, address)
			sendJSON(t, conn, test.value)
			var response errorResponse
			readJSON(t, conn, &response)
			if response.Op != "s2c_error" || response.Code != 10001 {
				t.Fatalf("response = %+v", response)
			}
			if _, err := ReadFrame(conn, 64<<10); err == nil {
				t.Error("rejected authentication left connection open")
			}
		})
	}
}

func TestTCPRejectsMalformedFramesBeforeAllocation(t *testing.T) {
	_, address, _ := startTCPTest(t, Config{MaxFrameBytes: 1024})
	for _, value := range [][]byte{
		{0, 0, 0, 0},
		{0xff, 0xff, 0xff, 0xff},
		{1, 0, 0, 0, 0xff},
		{2, 0, 0, 0, '[', ']'},
	} {
		conn := dialTCP(t, address)
		if _, err := conn.Write(value); err != nil {
			t.Fatal(err)
		}
		var response errorResponse
		readJSON(t, conn, &response)
		if response.Op != "s2c_error" || response.Code != 10017 {
			t.Fatalf("response = %+v", response)
		}
		_ = conn.Close()
	}
}

func TestTCPConnectionAndRequestLimits(t *testing.T) {
	s, address, uid := startTCPTest(t, Config{MaxConnections: 1, MaxRequestsPerSecond: 2})
	first := dialTCP(t, address)
	authenticate(t, first, uid)
	second := dialTCP(t, address)
	_ = second.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := ReadFrame(second, 1024); err == nil {
		t.Fatal("connection limit accepted second client")
	}
	awaitStats(t, s, func(stats Stats) bool { return stats.Rejected == 1 && stats.ActiveConnections == 1 })
	sendJSON(t, first, map[string]string{"op": "heartbeat"})
	sendJSON(t, first, map[string]string{"op": "heartbeat"})
	var response errorResponse
	readJSON(t, first, &response)
	if response.Reason != "request limit exceeded" {
		t.Fatalf("request limit response = %+v", response)
	}
}

func TestTCPHandshakeTimeoutAndPartialDisconnect(t *testing.T) {
	s, address, _ := startTCPTest(t, Config{LoginTimeout: 40 * time.Millisecond})
	conn := dialTCP(t, address)
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := ReadFrame(conn, 1024); err == nil {
		t.Fatal("idle unauthenticated connection stayed open")
	}
	partial := dialTCP(t, address)
	if _, err := partial.Write([]byte{1, 0}); err != nil {
		t.Fatal(err)
	}
	_ = partial.Close()
	awaitStats(t, s, func(stats Stats) bool { return stats.Accepted == 2 && stats.ActiveConnections == 0 })
}

func TestTCPAuthenticatedIdleTimeout(t *testing.T) {
	_, address, uid := startTCPTest(t, Config{ReadTimeout: 40 * time.Millisecond})
	conn := dialTCP(t, address)
	authenticate(t, conn, uid)
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := ReadFrame(conn, 1024); err == nil {
		t.Fatal("idle authenticated connection stayed open")
	}
}

func TestTCPTotalRequestLimit(t *testing.T) {
	_, address, uid := startTCPTest(t, Config{MaxRequestsPerConnection: 2})
	conn := dialTCP(t, address)
	authenticate(t, conn, uid)
	sendJSON(t, conn, map[string]string{"op": "heartbeat"})
	sendJSON(t, conn, map[string]string{"op": "heartbeat"})
	var response errorResponse
	readJSON(t, conn, &response)
	if response.Reason != "request limit exceeded" {
		t.Fatalf("request limit response = %+v", response)
	}
}

func TestTCPShutdownClosesBlockedConnections(t *testing.T) {
	s, address, _ := startTCPTest(t, Config{})
	conn := dialTCP(t, address)
	var prefix [4]byte
	binary.LittleEndian.PutUint32(prefix[:], 100)
	if _, err := conn.Write(prefix[:]); err != nil {
		t.Fatal(err)
	}
	awaitStats(t, s, func(stats Stats) bool { return stats.ActiveConnections == 1 })
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := s.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if s.Stats().ActiveConnections != 0 {
		t.Fatal("shutdown retained connections")
	}
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := ReadFrame(conn, 1024); err == nil {
		t.Fatal("shutdown did not close peer")
	}
}

func TestTCPDisabledAndLoopbackOnlyByDefault(t *testing.T) {
	for _, test := range []struct {
		address string
		config  Config
		want    error
	}{
		{"127.0.0.1:0", Config{}, ErrDisabled},
		{"0.0.0.0:0", Config{Enabled: true}, ErrNonLoopback},
	} {
		listener, err := net.Listen("tcp", test.address)
		if err != nil {
			t.Fatal(err)
		}
		s := New(test.config, nil)
		if err := s.Serve(listener); !errors.Is(err, test.want) {
			t.Fatalf("Serve = %v, want %v", err, test.want)
		}
		if _, err := listener.Accept(); !errors.Is(err, net.ErrClosed) {
			t.Fatalf("listener was not closed: %v", err)
		}
	}
}

func TestTCPShutdownRespectsCancellation(t *testing.T) {
	s := New(Config{}, nil)
	s.wg.Add(1)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := s.Shutdown(ctx)
	s.wg.Done()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("shutdown error = %v", err)
	}
	if err := s.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestLoginCodeAndFieldValidation(t *testing.T) {
	if got := LoginCode("42", "1470000000"); got != "c35f4b73dbc473456fcec2b3f8166056" {
		t.Fatalf("login checksum = %q", got)
	}
	request := loginRequest(42)
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	if uid, err := decodeLogin(payload); err != nil || uid != 42 {
		t.Fatalf("decode = %d, %v", uid, err)
	}
	for _, key := range []string{"op", "time", "uid", "code", "version", "channel"} {
		var invalid map[string]any
		if err := json.Unmarshal(payload, &invalid); err != nil {
			t.Fatal(err)
		}
		invalid[key] = 123
		bad, _ := json.Marshal(invalid)
		if _, err := decodeLogin(bad); err == nil {
			t.Fatalf("numeric %s was accepted", key)
		}
	}
}
