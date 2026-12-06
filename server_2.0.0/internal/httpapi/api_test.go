package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"wscs2/internal/auth"
	"wscs2/internal/game"
	"wscs2/internal/storage"
)

func TestHTTPGameplayAndSessionBoundaries(t *testing.T) {
	db, e := storage.Open(filepath.Join(t.TempDir(), "game.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	rules := game.DefaultRules()
	stage := rules.Stages["stage_bridge_random"]
	stage.MinDurationMS = 1
	rules.Stages["stage_bridge_random"] = stage
	h := New(game.New(db, rules), auth.New(db, time.Hour), rules, []byte(`{"cars":[]}`))
	request := func(method, path, token, body string, status int) map[string]json.RawMessage {
		t.Helper()
		r := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
		var result map[string]json.RawMessage
		if e := json.Unmarshal(w.Body.Bytes(), &result); e != nil {
			t.Fatal(e)
		}
		return result
	}
	request("GET", "/v1/player", "", "", 401)
	guest := request("POST", "/v1/guests", "", `{"name":"测试车手"}`, 201)
	var token string
	_ = json.Unmarshal(guest["token"], &token)
	var initial game.Player
	_ = json.Unmarshal(guest["player"], &initial)
	if initial.Name != "测试车手" || token == "" {
		t.Fatal("guest creation failed")
	}
	request("POST", "/v1/garage/buy", token, `{"car_id":"370z"}`, 200)
	request("POST", "/v1/garage/buy", token, `{"car_id":"370z"}`, 409)
	request("POST", "/v1/garage/select", token, `{"car_id":"370z"}`, 200)
	request("POST", "/v1/garage/upgrade", token, `{"car_id":"370z"}`, 200)
	request("POST", "/v1/player/name", token, `{"name":"new","coin":999999}`, 400)
	request("POST", "/v1/player/icon", token, `{"icon":3}`, 200)
	request("POST", "/v1/player/tutorial", token, `{"id":1}`, 200)
	request("POST", "/v1/player/guide", token, `{"step":1}`, 200)
	started := request("POST", "/v1/races/start", token, `{"stage_id":"stage_bridge_random"}`, 200)
	var ticket string
	_ = json.Unmarshal(started["ticket"], &ticket)
	finish := fmt.Sprintf(`{"ticket":%q,"duration_ms":1,"won":true}`, ticket)
	first := request("POST", "/v1/races/finish", token, finish, 200)
	second := request("POST", "/v1/races/finish", token, finish, 200)
	var p1, p2 game.Player
	_ = json.Unmarshal(first["player"], &p1)
	_ = json.Unmarshal(second["player"], &p2)
	if p1.Coin != p2.Coin || p1.Revision != p2.Revision {
		t.Fatal("duplicate payout")
	}
	for _, conflict := range []string{
		fmt.Sprintf(`{"ticket":%q,"duration_ms":2,"won":true}`, ticket),
		fmt.Sprintf(`{"ticket":%q,"duration_ms":1,"won":false}`, ticket),
	} {
		rejected := request("POST", "/v1/races/finish", token, conflict, 409)
		if string(rejected["code"]) != "10008" {
			t.Fatal("wrong rejection code for conflicting settlement")
		}
	}
	request("POST", "/v1/rewards/daily", token, `{}`, 200)
	request("POST", "/v1/rewards/daily", token, `{}`, 409)
	request("DELETE", "/v1/session", token, "", 200)
	request("GET", "/v1/player", token, "", http.StatusUnauthorized)
}

func BenchmarkParallelHTTPProfile(b *testing.B) {
	db, e := storage.Open(filepath.Join(b.TempDir(), "profile.db"))
	if e != nil {
		b.Fatal(e)
	}
	defer db.Close()
	rules := game.DefaultRules()
	service := game.New(db, rules)
	p, e := service.Login("benchmark-player")
	if e != nil {
		b.Fatal(e)
	}
	sessions := auth.New(db, time.Hour)
	token, e := sessions.Issue(p.ID)
	if e != nil {
		b.Fatal(e)
	}
	h := New(service, sessions, rules, []byte(`{}`))
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			r := httptest.NewRequest("GET", "/v1/player", nil)
			r.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != 200 {
				b.Error(w.Code)
			}
		}
	})
}
