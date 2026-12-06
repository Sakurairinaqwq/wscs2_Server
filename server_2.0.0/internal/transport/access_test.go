package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func accessRecords(t *testing.T, output *bytes.Buffer) []map[string]any {
	t.Helper()
	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(output.String()), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		records = append(records, record)
	}
	return records
}

func TestAccessLogNeverRecordsPrivateBodyQueryHeadersIPOrUnknownPath(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, nil))
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/anysdk/login", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Private-Token", "response-secret-token")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"token":"response-secret-token","name":"私人昵称"}`))
	})
	h := AccessLog(mux, logger, AccessLogConfig{Enabled: true})
	r := httptest.NewRequest("POST", "/api/anysdk/login?openkey=query-private-key", strings.NewReader("deviceid=device-private-id&name=私人昵称"))
	r.Header.Set("Authorization", "Bearer header-private-token")
	r.Header.Set("User-Agent", "device-private-id")
	r.RemoteAddr = "192.168.234.56:12345"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusCreated || !strings.Contains(w.Body.String(), "response-secret-token") {
		t.Fatal("access logger changed the actual response")
	}
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/private-user-path?token=another-private-token", nil))
	for _, secret := range []string{"query-private-key", "device-private-id", "私人昵称", "header-private-token", "192.168.234.56", "response-secret-token", "private-user-path", "another-private-token"} {
		if strings.Contains(output.String(), secret) {
			t.Fatalf("private request/response data appeared in access log: %q", secret)
		}
	}
	records := accessRecords(t, &output)
	if len(records) != 2 || records[0]["route"] != "/api/anysdk/login" || records[0]["http_status"] != float64(201) || records[1]["route"] != "<unmatched>" || records[1]["http_status"] != float64(404) {
		t.Fatalf("unexpected safe routing/status metadata: %v", records)
	}
}

func TestAccessLogSuccessSamplingNeverSuppressesFailures(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, nil))
	status := http.StatusOK
	h := AccessLog(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }), logger,
		AccessLogConfig{Enabled: true, SampleEvery: 3})
	for range 7 {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/get_server_list", nil))
	}
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/healthz", nil))
	status = http.StatusServiceUnavailable
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/get_server_list", nil))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/healthz", nil))
	records := accessRecords(t, &output)
	if len(records) != 5 {
		t.Fatalf("expected three sampled successes and two failures, got %v", records)
	}
	for _, record := range records[3:] {
		if record["level"] != "WARN" || record["http_status"] != float64(503) {
			t.Fatal("HTTP failure was sampled out or logged at the wrong level")
		}
	}
}

func TestAccessLogDisabledAndErrorsOnlyControls(t *testing.T) {
	for _, config := range []AccessLogConfig{{}, {Enabled: true, ErrorsOnly: true}} {
		var output bytes.Buffer
		logger := slog.New(slog.NewJSONHandler(&output, nil))
		observed := false
		h := AccessLog(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			observed = AccessObserved(r)
			w.WriteHeader(http.StatusNoContent)
		}), logger, config)
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/notice", nil))
		if output.Len() != 0 || observed != config.Enabled {
			t.Fatal("optional logging controls were not applied")
		}
	}
}

func TestAccessLogSeesRecoveredPanicStatusWithoutPanicValue(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, nil))
	metrics := &Metrics{}
	h := AccessLog(metrics.Wrap(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		ObserveLegacyRequest(r, "/getTime", 1001)
		ObserveLegacyFlow(r, 42)
		panic("private-user-token-in-panic")
	}), 1, 1024), logger, AccessLogConfig{Enabled: true})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/getTime", nil))
	records := accessRecords(t, &output)
	if w.Code != 500 || len(records) != 1 || records[0]["http_status"] != float64(500) || records[0]["flow"] != float64(42) || records[0]["level"] != "WARN" {
		t.Fatalf("recovered failure was not observable: %v", records)
	}
	if strings.Contains(output.String(), "private-user-token-in-panic") {
		t.Fatal("panic payload was exposed")
	}
}

type panickingLogHandler struct{}

func (panickingLogHandler) Enabled(context.Context, slog.Level) bool { return true }
func (panickingLogHandler) Handle(context.Context, slog.Record) error {
	panic("log sink failed")
}
func (h panickingLogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h panickingLogHandler) WithGroup(string) slog.Handler      { return h }

func TestFaultyOptionalLogSinkCannotChangeHTTPResponse(t *testing.T) {
	h := AccessLog(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), slog.New(panickingLogHandler{}), AccessLogConfig{Enabled: true})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/api/notice", nil))
	if w.Code != http.StatusNoContent {
		t.Fatal("log-sink failure changed the HTTP response")
	}
}

func TestConcurrentRequestObservationsCannotMixFlowMetadata(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, nil))
	h := AccessLog(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ObserveLegacyRequest(r, "/getTime", 1001)
		flow := r.Context().Value("test-flow").(uint32)
		ObserveLegacyFlow(r, flow)
		ObserveLegacyResponse(r, 1002, 0)
		w.WriteHeader(200)
	}), logger, AccessLogConfig{Enabled: true})
	var workers sync.WaitGroup
	for flow := uint32(1); flow <= 24; flow++ {
		workers.Go(func() {
			r := httptest.NewRequest("POST", "/getTime", nil)
			r = r.WithContext(context.WithValue(r.Context(), "test-flow", flow))
			h.ServeHTTP(httptest.NewRecorder(), r)
		})
	}
	workers.Wait()
	records := accessRecords(t, &output)
	flows := make(map[float64]bool)
	for _, record := range records {
		flow := record["flow"].(float64)
		if flow < 1 || flow > 24 || flows[flow] || record["legacy_message_id"] != float64(1002) {
			t.Fatalf("request metadata crossed request boundaries: %v", record)
		}
		flows[flow] = true
	}
	if len(flows) != 24 {
		t.Fatalf("only %d of 24 requests were observed", len(flows))
	}
}

type failingResponseWriter struct {
	header http.Header
	err    error
}

func (w failingResponseWriter) Header() http.Header       { return w.header }
func (failingResponseWriter) WriteHeader(int)             {}
func (w failingResponseWriter) Write([]byte) (int, error) { return 0, w.err }

func TestResponseWriteFailureIsObservableWithoutLoggingErrorDetails(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, nil))
	wantError := errors.New("private-token-and-address-in-network-error")
	var gotError error
	h := AccessLog(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, gotError = w.Write([]byte("private-response-body"))
	}), logger, AccessLogConfig{Enabled: true, ErrorsOnly: true})
	h.ServeHTTP(failingResponseWriter{header: make(http.Header), err: wantError}, httptest.NewRequest("GET", "/api/notice", nil))
	records := accessRecords(t, &output)
	if gotError != wantError || len(records) != 1 || records[0]["write_error"] != true || records[0]["level"] != "WARN" {
		t.Fatal("write failure was changed or omitted")
	}
	if strings.Contains(output.String(), "private-") {
		t.Fatal("network error or response payload was logged")
	}
}
