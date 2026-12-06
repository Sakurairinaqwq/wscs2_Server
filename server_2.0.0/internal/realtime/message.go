package realtime

import (
	"crypto/md5"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const loginSalt = "_cs2_tcp_20170224"

type loginMessage struct {
	Op      string `json:"op"`
	Time    string `json:"time"`
	Version string `json:"version"`
	Channel string `json:"channel"`
	UID     string `json:"uid"`
	Code    string `json:"code"`
}

type loginResponse struct {
	Op      string `json:"op"`
	Channel uint32 `json:"channel"`
}

type errorResponse struct {
	Op     string `json:"op"`
	Code   uint32 `json:"code"`
	Reason string `json:"reason"`
}

func decodeOperation(payload []byte) (string, error) {
	if !utf8.Valid(payload) {
		return "", errors.New("invalid UTF-8 JSON")
	}
	var envelope struct {
		Op string `json:"op"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return "", errors.New("invalid JSON object")
	}
	op := envelope.Op
	if op == "" || len(op) > 64 ||
		strings.IndexFunc(op, unicode.IsControl) >= 0 {
		return "", errors.New("invalid operation")
	}
	return op, nil
}

// LoginCode reproduces the legacy client's public MD5 checksum, not a session
// token. Callers must supply the original UID and timestamp strings unchanged.
func LoginCode(uid, timestamp string) string {
	digest := md5.Sum([]byte(uid + timestamp + loginSalt))
	return hex.EncodeToString(digest[:])
}

func decodeLogin(payload []byte) (uint64, error) {
	var request loginMessage
	if err := json.Unmarshal(payload, &request); err != nil {
		return 0, errors.New("invalid login fields")
	}
	if request.Op != "login" || request.Version == "" || len(request.Version) > 64 ||
		request.Channel == "" || len(request.Channel) > 128 ||
		len(request.Time) == 0 || len(request.Time) > 20 || len(request.UID) == 0 || len(request.UID) > 20 ||
		len(request.Code) != 32 {
		return 0, errors.New("invalid login fields")
	}
	if _, err := strconv.ParseUint(request.Time, 10, 64); err != nil {
		return 0, errors.New("invalid login timestamp")
	}
	uid, err := strconv.ParseUint(request.UID, 10, 64)
	if err != nil || uid == 0 {
		return 0, errors.New("invalid login UID")
	}
	expected := LoginCode(request.UID, request.Time)
	if subtle.ConstantTimeCompare([]byte(expected), []byte(request.Code)) != 1 {
		return 0, errors.New("invalid login checksum")
	}
	return uid, nil
}
