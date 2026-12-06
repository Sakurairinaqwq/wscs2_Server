package legacy

import (
	"bytes"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAPKRequestEnvelopeIsRequiredAndContentTypeDoesNotDecodeBody(t *testing.T) {
	f := newFixture(t, true)
	body := f.request(850)
	framed := encodeFrame(1001, body.Marshal())
	r := httptest.NewRequest(http.MethodPost, "/game/getTime", bytes.NewReader(framed))
	// The actual APK curl sender labels its binary request as form data.
	// Dispatch must not ParseForm, unescape, or modify these bytes.
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	id, reply := frame(t, w)
	if id != 1002 || len(reply) == 0 {
		t.Fatal("valid APK form-labelled binary envelope was not decoded")
	}
	r = httptest.NewRequest(http.MethodPost, "/game/getTime", bytes.NewReader(body.Marshal()))
	w = httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	assertError(t, w, 0, 11)
}

func TestRequestEnvelopeRejectsLengthIDEndianAndTrailingBytes(t *testing.T) {
	f := newFixture(t, true)
	valid := encodeFrame(1001, f.request(851).Marshal())
	for _, test := range []struct {
		name   string
		change func([]byte) []byte
	}{
		{"wrong command", func(frame []byte) []byte { binary.BigEndian.PutUint32(frame[4:8], 1101); return frame }},
		{"short payload declaration", func(frame []byte) []byte { binary.BigEndian.PutUint32(frame[:4], uint32(len(frame)-9)); return frame }},
		{"long payload declaration", func(frame []byte) []byte { binary.BigEndian.PutUint32(frame[:4], uint32(len(frame)-7)); return frame }},
		{"little-endian length", func(frame []byte) []byte {
			binary.LittleEndian.PutUint32(frame[:4], uint32(len(frame)-8))
			return frame
		}},
		{"little-endian command", func(frame []byte) []byte { binary.LittleEndian.PutUint32(frame[4:8], 1001); return frame }},
		{"trailing byte", func(frame []byte) []byte { return append(frame, 0) }},
		{"truncated header", func(frame []byte) []byte { return frame[:7] }},
	} {
		t.Run(test.name, func(t *testing.T) {
			payload := test.change(bytes.Clone(valid))
			r := httptest.NewRequest(http.MethodPost, "/game/getTime", bytes.NewReader(payload))
			w := httptest.NewRecorder()
			f.handler.ServeHTTP(w, r)
			assertError(t, w, 0, 11)
		})
	}
}

func TestUnframedDevelopmentCompatibilityIsExplicitAndCannotBypassBadFrame(t *testing.T) {
	f := newFixture(t, true)
	h, err := New(f.service, f.sessions, "http://localhost/game", WithUnframedRequests(true))
	if err != nil {
		t.Fatal(err)
	}
	body := f.request(852).Marshal()
	r := httptest.NewRequest(http.MethodPost, "/game/getTime", bytes.NewReader(body))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	id, _ := frame(t, w)
	if id != 1002 {
		t.Fatal("opt-in development naked protobuf was rejected")
	}
	for _, payload := range [][]byte{encodeFrame(1101, body), append(encodeFrame(1001, body), 0)} {
		r = httptest.NewRequest(http.MethodPost, "/game/getTime", bytes.NewReader(payload))
		w = httptest.NewRecorder()
		h.ServeHTTP(w, r)
		assertError(t, w, 0, 11)
	}
}
