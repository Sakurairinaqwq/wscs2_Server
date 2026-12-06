package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wscs2/internal/auth"
	"wscs2/internal/game"
	"wscs2/internal/storage"
)

func TestInvalidGuestNamesDoNotCreatePlayersOrConsumeIDs(t *testing.T) {
	db, err := storage.Open(filepath.Join(t.TempDir(), "guest.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rules := game.DefaultRules()
	h := New(game.New(db, rules), auth.New(db, time.Hour), rules, []byte(`{}`))
	for _, name := range []string{"   ", strings.Repeat("车", 17), "车\x01手"} {
		body, _ := json.Marshal(map[string]string{"name": name})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/guests", bytes.NewReader(body)))
		if w.Code != http.StatusConflict {
			t.Fatalf("invalid name %q: %d %s", name, w.Code, w.Body.String())
		}
	}
	if err := db.View(func(tx *storage.Tx) error {
		for _, bucket := range []string{"players", "accounts", "sessions"} {
			count := 0
			if err := tx.ForEach(bucket, func(string, []byte) error { count++; return nil }); err != nil {
				return err
			}
			if count != 0 {
				t.Errorf("invalid guest created %d documents in %s", count, bucket)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/guests", strings.NewReader(`{}`)))
	if w.Code != http.StatusCreated {
		t.Fatalf("automatic guest: %d %s", w.Code, w.Body.String())
	}
	var created struct {
		Player game.Player `json:"player"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Player.ID != 1 || created.Player.Name != "车手1" {
		t.Fatalf("invalid names consumed IDs or broke automatic name: %+v", created.Player)
	}
}
