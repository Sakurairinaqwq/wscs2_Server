package legacy

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"wscs2/internal/transport"
)

func TestAccessLogReportsActualWireMetadataWithoutCredentials(t *testing.T) {
	f := newFixture(t, true)
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	f.handler.(*handler).now = func() time.Time { return now }
	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, nil))
	observed := transport.AccessLog(f.handler, logger, transport.AccessLogConfig{Enabled: true})
	body := f.request(700)
	plain := call(f.handler, "getTime", body)
	logged := call(observed, "getTime", body)
	if plain.Code != logged.Code || !bytes.Equal(plain.Body.Bytes(), logged.Body.Bytes()) || plain.Header().Get("Content-Type") != logged.Header().Get("Content-Type") {
		t.Fatal("observability changed protocol response bytes or headers")
	}
	invalid := requestBody("sensitive-invalid-session-token", 701)
	r := httptest.NewRequest(http.MethodPost, "/game/getTime?openkey=sensitive-open-key", bytes.NewReader(encodeFrame(1001, invalid.Marshal())))
	r.Header.Set("X-Device-ID", "sensitive-device-id")
	w := httptest.NewRecorder()
	observed.ServeHTTP(w, r)
	assertError(t, w, 701, 10001)
	login := f.request(702)
	login.AddString(2, "私人玩家昵称")
	login.AddUint(3, 0)
	_, loginReply := frame(t, call(observed, "login", login))
	for _, secret := range []string{f.token, "sensitive-invalid-session-token", "sensitive-open-key", "sensitive-device-id", "client-claims-another-identity", "私人玩家昵称", loginReply.String(3)} {
		if secret != "" && strings.Contains(output.String(), secret) {
			t.Fatalf("private protocol data appeared in log: %q", secret)
		}
	}
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected one event per observed request: %s", output.String())
	}
	var success, failure map[string]any
	_ = json.Unmarshal([]byte(lines[0]), &success)
	_ = json.Unmarshal([]byte(lines[1]), &failure)
	if success["legacy_request_id"] != float64(1001) || success["legacy_message_id"] != float64(1002) || success["legacy_error_code"] != float64(0) || success["flow"] != float64(700) {
		t.Fatalf("incorrect successful wire metadata: %v", success)
	}
	if failure["route"] != "/getTime" || failure["http_status"] != float64(200) || failure["legacy_request_id"] != float64(1001) || failure["legacy_message_id"] != float64(1000) || failure["legacy_error_code"] != float64(10001) || failure["flow"] != float64(701) || failure["level"] != "WARN" {
		t.Fatalf("incorrect failed wire metadata: %v", failure)
	}
}
