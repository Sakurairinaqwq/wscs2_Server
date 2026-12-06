package bootstrap

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wscs2/internal/auth"
	"wscs2/internal/game"
	"wscs2/internal/storage"
)

func TestAPKBootstrapTypesAndPersistentGuest(t *testing.T) {
	db, e := storage.Open(filepath.Join(t.TempDir(), "game.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	h := New(Config{BaseURL: "http://10.0.2.2:30003", LegacyGuest: true}, game.New(db, game.DefaultRules()), auth.New(db, time.Hour))
	check := httptest.NewRecorder()
	h.ServeHTTP(check, httptest.NewRequest("POST", "/api/check_server", nil))
	if !strings.Contains(check.Body.String(), `"status":false`) {
		t.Fatal(check.Body.String())
	}
	list := httptest.NewRecorder()
	h.ServeHTTP(list, httptest.NewRequest("POST", "/api/get_server_list", nil))
	var servers struct {
		Status string `json:"status"`
		Group  bool   `json:"group"`
		List   []struct {
			Recommended bool   `json:"server_status_osusume"`
			Game        string `json:"game_server"`
			API         string `json:"game_server_api"`
		} `json:"server_list"`
	}
	if e = json.Unmarshal(list.Body.Bytes(), &servers); e != nil || len(servers.List) != 1 || servers.List[0].API != servers.List[0].Game || !servers.Group {
		t.Fatalf("server list %s: %v", list.Body.String(), e)
	}
	guest := func() uint64 {
		r := httptest.NewRequest("POST", "/api/user/guest", strings.NewReader("gameid=cs2&deviceid=test-device"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatal(w.Body.String())
		}
		var value struct {
			Account struct {
				UID   uint64 `json:"uid"`
				Token string `json:"token"`
			} `json:"account"`
		}
		if e = json.Unmarshal(w.Body.Bytes(), &value); e != nil || value.Account.Token == "" || value.Account.UID == 0 {
			t.Fatal("invalid guest", e)
		}
		return value.Account.UID
	}
	if guest() != guest() {
		t.Fatal("device identity did not persist")
	}
}
