package bootstrap

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"wscs2/internal/auth"
	"wscs2/internal/game"
	"wscs2/internal/storage"
)

func newGuestTestHandler(t *testing.T, enabled bool) (http.Handler, *game.Service, *auth.Manager) {
	t.Helper()
	db, err := storage.Open(filepath.Join(t.TempDir(), "bootstrap.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	service := game.New(db, game.DefaultRules())
	sessions := auth.New(db, time.Hour)
	return New(Config{BaseURL: "http://127.0.0.1:30003", LegacyGuest: enabled}, service, sessions), service, sessions
}

func postGuestForm(handler http.Handler, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func checkJSONHeaders(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	headers := w.Result().Header
	if headers.Get("Content-Type") != "application/json; charset=utf-8" || headers.Get("Cache-Control") != "no-store" {
		t.Fatalf("committed response headers = %v", headers)
	}
}

func TestBootstrapErrorResponsesCommitJSONHeaders(t *testing.T) {
	disabled, _, _ := newGuestTestHandler(t, false)
	enabled, _, _ := newGuestTestHandler(t, true)
	for _, test := range []struct {
		handler http.Handler
		path    string
		body    string
		status  int
	}{
		{disabled, "/api/user/guest", "gameid=cs2&deviceid=test", http.StatusForbidden},
		{enabled, "/api/user/guest", "deviceid=test", http.StatusBadRequest},
		{enabled, "/api/user/guest", "gameid=cs2&deviceid=%", http.StatusBadRequest},
		{enabled, "/api/user/guest", "gameid=cs2&deviceid=%FF", http.StatusBadRequest},
		{disabled, "/api/anysdk/login", "", http.StatusForbidden},
		{enabled, "/api/anysdk/login", "", http.StatusBadRequest},
	} {
		w := postGuestForm(test.handler, test.path, test.body)
		if w.Code != test.status {
			t.Fatalf("%s: %d %s", test.path, w.Code, w.Body.String())
		}
		checkJSONHeaders(t, w)
	}
}

func TestDeviceIdentitySupportsFullUTF8ByteLimit(t *testing.T) {
	h, service, _ := newGuestTestHandler(t, true)
	device := strings.Repeat("车", 85) + "a"
	var firstUID uint64
	for range 2 {
		w := postGuestForm(h, "/api/user/guest", url.Values{"gameid": {"cs2"}, "deviceid": {device}}.Encode())
		if w.Code != http.StatusOK {
			t.Fatalf("256-byte UTF-8 device ID: %d %s", w.Code, w.Body.String())
		}
		var response struct {
			Account struct {
				UID uint64 `json:"uid"`
			} `json:"account"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if firstUID == 0 {
			firstUID = response.Account.UID
		}
		if firstUID != response.Account.UID {
			t.Fatal("device identity changed between requests")
		}
	}
	player, err := service.Get(firstUID)
	if err != nil {
		t.Fatal(err)
	}
	if len(player.Identity) != len("apk-device:")+64 || strings.Contains(player.Identity, "车") {
		t.Fatalf("device identity is not a bounded digest: %q", player.Identity)
	}
	w := postGuestForm(h, "/api/user/guest", url.Values{"gameid": {"cs2"}, "deviceid": {device + "b"}}.Encode())
	if w.Code != http.StatusBadRequest {
		t.Fatalf("257-byte device ID: %d", w.Code)
	}
}

func TestAnySDKGuestExactExtAndPersistentIdentity(t *testing.T) {
	h, _, sessions := newGuestTestHandler(t, true)
	form := url.Values{"plugin_id": {"328"}, "channel": {"TXYSDK"}, "platform": {"7"}, "openid": {strings.Repeat("d", 256)}, "openkey": {"local-development"}}
	var firstUID string
	for range 2 {
		w := postGuestForm(h, "/api/anysdk/login", form.Encode())
		if w.Code != http.StatusOK {
			t.Fatalf("SDK response: %d %s", w.Code, w.Body.String())
		}
		checkJSONHeaders(t, w)
		var response struct {
			Status string `json:"status"`
			Common struct {
				UID string `json:"uid"`
			} `json:"common"`
			Ext string `json:"ext"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if response.Status != "ok" || response.Common.UID == "" {
			t.Fatalf("SDK response = %+v", response)
		}
		var ext map[string]map[string]string
		if err := json.Unmarshal([]byte(response.Ext), &ext); err != nil {
			t.Fatalf("ext is not a JSON string containing account data: %v", err)
		}
		account := ext["account"]
		if len(ext) != 1 || len(account) != 2 || account["uid"] != response.Common.UID || len(account["token"]) != 64 {
			t.Fatalf("native callback ext shape = %v", ext)
		}
		uid, err := strconv.ParseUint(account["uid"], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		if sessionUID, ok := sessions.Validate(account["token"]); !ok || sessionUID != uid {
			t.Fatal("SDK token does not identify ext account")
		}
		if firstUID == "" {
			firstUID = account["uid"]
		}
		if firstUID != account["uid"] {
			t.Fatal("SDK identity did not persist")
		}
	}
}

func TestAnySDKRejectsUnsupportedAndMalformedForms(t *testing.T) {
	h, _, _ := newGuestTestHandler(t, true)
	for _, change := range []struct{ key, value string }{
		{"plugin_id", "329"}, {"channel", "other"}, {"platform", "1"},
		{"openid", ""}, {"openid", strings.Repeat("d", 257)}, {"openid", string([]byte{0xff})}, {"openid", "guest\x00"},
	} {
		form := url.Values{"plugin_id": {"328"}, "channel": {"TXYSDK"}, "platform": {"7"}, "openid": {"guest"}}
		form.Set(change.key, change.value)
		w := postGuestForm(h, "/api/anysdk/login", form.Encode())
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s=%q: %d", change.key, change.value, w.Code)
		}
		var response struct {
			Status string `json:"status"`
			Data   struct {
				Number int    `json:"error_no"`
				Error  string `json:"error"`
			} `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if response.Status != "fail" || response.Data.Number != 10001 || response.Data.Error == "" {
			t.Fatalf("SDK failure shape = %+v", response)
		}
	}
}
