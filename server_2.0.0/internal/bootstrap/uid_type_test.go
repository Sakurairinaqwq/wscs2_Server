package bootstrap

import (
	"encoding/json"
	"math"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
	"wscs2/internal/auth"
	"wscs2/internal/game"
	"wscs2/internal/storage"
)

func TestHTTPGuestUIDIsJSONNumberWithExactUint32Boundary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "guest-uid-range.db")
	raw, err := bolt.Open(path, 0600, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.Update(func(tx *bolt.Tx) error {
		players, err := tx.CreateBucketIfNotExists([]byte("players"))
		if err != nil {
			return err
		}
		return players.SetSequence(math.MaxUint32 - 1)
	}); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	sessions := auth.New(db, time.Hour)
	h := New(Config{LegacyGuest: true}, game.New(db, game.DefaultRules()), sessions)
	w := postGuestForm(h, "/api/user/guest", "gameid=cs2&deviceid=uint32-boundary")
	if w.Code != http.StatusOK {
		t.Fatalf("maximum uint32 guest was rejected: status=%d", w.Code)
	}
	decoder := json.NewDecoder(strings.NewReader(w.Body.String()))
	decoder.UseNumber()
	var response map[string]any
	if err := decoder.Decode(&response); err != nil {
		t.Fatal(err)
	}
	account, ok := response["account"].(map[string]any)
	if !ok {
		t.Fatal("guest account object missing")
	}
	uid, numeric := account["uid"].(json.Number)
	if !numeric || uid.String() != "4294967295" {
		t.Fatal("HTTP guest UID was quoted, rounded or truncated instead of a JSON uint32 number")
	}
	token, _ := account["token"].(string)
	if sessionUID, valid := sessions.Validate(token); !valid || sessionUID != math.MaxUint32 {
		t.Fatal("maximum uint32 UID session did not match its numeric response")
	}
	w = postGuestForm(h, "/api/user/guest", "gameid=cs2&deviceid=uint32-overflow")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("overflow UID must fail explicitly, got %d", w.Code)
	}
	var failure struct {
		Status  string          `json:"status"`
		Code    int             `json:"code"`
		Account json.RawMessage `json:"account"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &failure); err != nil {
		t.Fatal(err)
	}
	if failure.Status != "fail" || failure.Code != 10001 || len(failure.Account) != 0 {
		t.Fatal("overflow response exposed a truncated or unusable account")
	}
	count := 0
	if err := db.View(func(tx *storage.Tx) error {
		return tx.ForEach("sessions", func(_ string, _ []byte) error { count++; return nil })
	}); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatal("overflow guest issued an unusable session")
	}
	checkJSONHeaders(t, w)
}
