package legacy

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"wscs2/internal/protocol"
)

func TestDiagnosticsReportsMissingHeadFieldsWithoutValuesOrWireChanges(t *testing.T) {
	f := newFixture(t, true)
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	var head, body protocol.Message
	head.AddString(1, "private-head-token")
	head.AddString(2, "private-device-identifier")
	head.AddUint(3, 123456789)
	body.AddMessage(1, head)
	body.AddString(2, "private-nickname")
	body.AddUint(3, 0)
	// Make response time deterministic to compare the diagnostic-disabled and
	// enabled response byte-for-byte, including the error frame's Tail.
	f.handler.(*handler).now = func() time.Time { return time.UnixMilli(1795550000123) }
	plain := call(f.handler, "login", body)
	if output.Len() != 0 {
		t.Fatal("diagnostics were enabled by default")
	}
	f.handler.(*handler).diagnostics = true
	r := httptest.NewRequest(http.MethodPost, "/game/login?openkey=private-open-key", bytes.NewReader(encodeFrame(1101, body.Marshal())))
	r.Header.Set("Content-Type", "private-credential-as-content-type")
	r.Header.Set("Content-Encoding", "private-credential-as-content-encoding")
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	if plain.Code != w.Code || !bytes.Equal(plain.Body.Bytes(), w.Body.Bytes()) {
		t.Fatal("structural diagnostics changed protocol rejection")
	}
	for _, secret := range []string{"private-head-token", "private-device-identifier", "private-nickname", "123456789", "private-open-key", "private-credential"} {
		if strings.Contains(output.String(), secret) {
			t.Fatalf("diagnostics leaked a value: %q", secret)
		}
	}
	var event map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(output.Bytes()), &event); err != nil {
		t.Fatal(err)
	}
	if event["stage"] != "head_schema" || event["schema"] != "c2s_login" || event["content_type"] != "<other>" || event["content_encoding"] != "<other>" {
		t.Fatalf("unexpected structural event: %v", event)
	}
	for _, expected := range []string{"Head.version", "Head.channel", "Head.restart", "required_missing", `"number":1`, `"wire":2`} {
		if !strings.Contains(output.String(), expected) {
			t.Errorf("missing structural diagnostic %q", expected)
		}
	}
}

func TestDiagnosticsRecognizesOnlyExactKnownEnvelopeStructure(t *testing.T) {
	f := newFixture(t, true)
	f.handler.(*handler).diagnostics = true
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	body := f.request(800)
	body.AddString(2, "private-embedded-name")
	body.AddUint(3, 0)
	// Call structural inspection directly, without treating the credentials in
	// this envelope as loggable values or dispatching a login mutation.
	framed := encodeFrame(1101, body.Marshal())
	r := httptest.NewRequest(http.MethodPost, "/game/login", bytes.NewReader(framed))
	f.handler.(*handler).diagnose(r, "login", "c2s_login", "envelope", framed, nil)
	if !strings.Contains(output.String(), `"matching_be_envelope":true`) || !strings.Contains(output.String(), `"envelope_payload_shape"`) {
		t.Fatal("matching known 8-byte envelope was not identified structurally")
	}
	if strings.Contains(output.String(), "private-embedded-name") || strings.Contains(output.String(), f.token) {
		t.Fatal("envelope inspection leaked payload values")
	}
	output.Reset()
	binary.BigEndian.PutUint32(framed[4:8], 999)
	r = httptest.NewRequest(http.MethodPost, "/game/login", bytes.NewReader(framed))
	f.handler.ServeHTTP(httptest.NewRecorder(), r)
	if strings.Contains(output.String(), `"matching_be_envelope":true`) {
		t.Fatal("arbitrary scalar bytes were treated as an allowed message ID")
	}
}

func TestWireOutlineIsBoundedAndOmitsScalarValues(t *testing.T) {
	var message protocol.Message
	for number := uint32(1); number <= 100; number++ {
		message.AddUint(number, 987654321)
	}
	shape := inspectWire(message.Marshal())
	if shape.FieldCount != 100 || len(shape.Fields) != 16 || !shape.Truncated || shape.Failure != "" {
		t.Fatalf("wire outline is not bounded: %v", shape)
	}
	data, _ := json.Marshal(shape)
	if bytes.Contains(data, []byte("987654321")) {
		t.Fatal("scalar field values were retained in outline")
	}
	for _, sample := range []struct {
		Data []byte
		Hint string
	}{
		{nil, "empty"}, {[]byte{0x1f, 0x8b, 0}, "gzip_header"}, {[]byte{0x78, 0x9c}, "zlib_header"},
		{[]byte(`{"token":"private"}`), "json_like"}, {[]byte("token=private&cuid=private"), "ascii_form_like"},
		{[]byte("cHJpdmF0ZS10b2tlbg=="), "base64_like"}, {[]byte{0x0a, 1, 0}, "protobuf_or_binary"},
	} {
		if got := structuralHint(sample.Data); got != sample.Hint {
			t.Errorf("hint=%s; expected %s", got, sample.Hint)
		}
	}
}

func TestTableDiagnosticsLogsOnlyConfiguredNameAndTransportSizes(t *testing.T) {
	f := newFixture(t, true)
	directory, digest, payload, _ := writeTableFixture(t)
	h, err := New(f.service, f.sessions, "http://localhost/game", WithTables(directory), WithDiagnostics(true))
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	body := f.request(880)
	body.AddString(2, "car")
	body.AddString(3, "private-client-cache-hash")
	frame(t, call(h, "getTable", body))
	for _, secret := range []string{f.token, digest, "private-client-cache-hash"} {
		if strings.Contains(output.String(), secret) {
			t.Fatalf("table diagnostic leaked %q", secret)
		}
	}
	var event map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(output.Bytes()), &event); err != nil {
		t.Fatal(err)
	}
	if event["msg"] != "legacy_table_response" || event["table_name"] != "car" || event["payload_bytes"] != float64(len(payload)) || event["activity_bytes"] != float64(0) || event["md5_matched"] != false || event["flow"] != float64(880) {
		t.Fatalf("unexpected safe table metadata: %v", event)
	}
	output.Reset()
	body = f.request(881)
	body.AddString(2, "car")
	body.AddString(3, digest)
	frame(t, call(h, "getTable", body))
	if err := json.Unmarshal(bytes.TrimSpace(output.Bytes()), &event); err != nil {
		t.Fatal(err)
	}
	if event["payload_bytes"] != float64(0) || event["md5_matched"] != true {
		t.Fatal("cache hit logged bytes that were not sent")
	}
	output.Reset()
	body = f.request(882)
	body.AddString(2, "private-unknown-table-name")
	body.AddString(3, "")
	assertError(t, call(h, "getTable", body), 882, 10003)
	if output.Len() != 0 {
		t.Fatal("unverified table name was logged")
	}
}
