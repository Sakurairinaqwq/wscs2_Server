// Package auth issues persistent, cryptographically random local sessions.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"wscs2/internal/storage"
)

type Manager struct {
	db  *storage.DB
	ttl time.Duration
}
type session struct {
	UID     uint64 `json:"uid"`
	Expires int64  `json:"expires"`
}

func New(db *storage.DB, ttl time.Duration) *Manager { return &Manager{db: db, ttl: ttl} }
func tokenKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (m *Manager) Issue(uid uint64) (string, error) {
	if uid == 0 {
		return "", errors.New("zero player ID")
	}
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	token := hex.EncodeToString(random[:])
	err := m.db.Update(func(tx *storage.Tx) error {
		return tx.Put("sessions", tokenKey(token), session{UID: uid, Expires: time.Now().Add(m.ttl).Unix()})
	})
	return token, err
}

func (m *Manager) Validate(token string) (uint64, bool) {
	if len(token) != 64 {
		return 0, false
	}
	if _, err := hex.DecodeString(token); err != nil {
		return 0, false
	}
	var value session
	err := m.db.View(func(tx *storage.Tx) error { return tx.Get("sessions", tokenKey(token), &value) })
	return value.UID, err == nil && value.UID != 0 && value.Expires > time.Now().Unix()
}

func (m *Manager) Revoke(token string) error {
	return m.db.Update(func(tx *storage.Tx) error { return tx.Delete("sessions", tokenKey(token)) })
}
