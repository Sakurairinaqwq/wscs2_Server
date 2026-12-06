package auth

import (
	"path/filepath"
	"testing"
	"time"

	"wscs2/internal/storage"
)

func TestPersistentSessionsAndRevocation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.db")
	db, e := storage.Open(path)
	if e != nil {
		t.Fatal(e)
	}
	m := New(db, time.Hour)
	token, e := m.Issue(42)
	if e != nil {
		t.Fatal(e)
	}
	if uid, ok := m.Validate(token); !ok || uid != 42 {
		t.Fatal("invalid new session")
	}
	if _, ok := m.Validate(token + "x"); ok {
		t.Fatal("accepted invalid token")
	}
	if e = db.Close(); e != nil {
		t.Fatal(e)
	}
	db, e = storage.Open(path)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	m = New(db, time.Hour)
	if uid, ok := m.Validate(token); !ok || uid != 42 {
		t.Fatal("session lost after restart")
	}
	if e = m.Revoke(token); e != nil {
		t.Fatal(e)
	}
	if _, ok := m.Validate(token); ok {
		t.Fatal("revoked token accepted")
	}
	expired := New(db, -time.Second)
	token, e = expired.Issue(42)
	if e != nil {
		t.Fatal(e)
	}
	if _, ok := expired.Validate(token); ok {
		t.Fatal("expired token accepted")
	}
}
