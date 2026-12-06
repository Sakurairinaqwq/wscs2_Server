package transport

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// AccessLogConfig controls metadata-only HTTP logging. No request/response body,
// query, header, remote address, player ID, device ID, name, or token is logged.
type AccessLogConfig struct {
	Enabled       bool
	ErrorsOnly    bool
	IncludeHealth bool
	// SampleEvery applies only to successful requests. Zero means every request.
	// HTTP/protocol failures are always logged at warn without sampling.
	SampleEvery uint64
}

type accessKey struct{}

type accessObservation struct {
	legacy    bool
	route     string
	requestID uint32
	messageID uint32
	errorCode uint32
	flow      uint32
}

// AccessObserved is cheap when access logging is disabled. Legacy handlers use
// it to avoid decoding even a small error frame when no observer is installed.
func AccessObserved(r *http.Request) bool { return observation(r) != nil }

func observation(r *http.Request) *accessObservation {
	value, _ := r.Context().Value(accessKey{}).(*accessObservation)
	return value
}

// ObserveLegacyRequest accepts a server-owned static route, never a raw URL or
// a client-provided string. Call it within the request's serving goroutine.
func ObserveLegacyRequest(r *http.Request, route string, requestID uint32) {
	if event := observation(r); event != nil {
		event.legacy, event.route, event.requestID = true, route, requestID
	}
}

func ObserveLegacyFlow(r *http.Request, flow uint32) {
	if event := observation(r); event != nil {
		event.flow = flow
	}
}

// ObserveLegacyResponse records only public numeric protocol metadata. It must
// not receive or retain the payload itself.
func ObserveLegacyResponse(r *http.Request, messageID, errorCode uint32) {
	if event := observation(r); event != nil {
		event.messageID, event.errorCode = messageID, errorCode
	}
}

// AccessLog should wrap the outermost HTTP handler (including Metrics.Wrap) so
// recovered panics and admission failures have their final HTTP status logged.
// Disabled logging returns next directly, with no wrapper or request allocation.
func AccessLog(next http.Handler, logger *slog.Logger, config AccessLogConfig) http.Handler {
	if !config.Enabled {
		return next
	}
	if logger == nil {
		logger = slog.Default()
	}
	if config.SampleEvery == 0 {
		config.SampleEvery = 1
	}
	var successes atomic.Uint64
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		event := &accessObservation{}
		r = r.WithContext(context.WithValue(r.Context(), accessKey{}, event))
		writer := &accessWriter{ResponseWriter: w}
		completed := false
		defer func() {
			status := writer.status
			if status == 0 {
				status = http.StatusOK
				if !completed {
					status = http.StatusInternalServerError
				}
			}
			failed := status >= 400 || event.errorCode != 0 || writer.writeError || !completed
			route := accessRoute(r, event)
			if !failed {
				if config.ErrorsOnly || (!config.IncludeHealth && isHealthRoute(route)) {
					return
				}
				if config.SampleEvery > 1 && (successes.Add(1)-1)%config.SampleEvery != 0 {
					return
				}
			}
			level := slog.LevelInfo
			if failed {
				level = slog.LevelWarn
			}
			attributes := []slog.Attr{
				slog.String("method", accessMethod(r.Method)), slog.String("route", route),
				slog.Int("http_status", status), slog.Float64("duration_ms", float64(time.Since(start))/float64(time.Millisecond)),
			}
			if event.legacy {
				attributes = append(attributes,
					slog.Uint64("legacy_request_id", uint64(event.requestID)),
					slog.Uint64("legacy_message_id", uint64(event.messageID)),
					slog.Uint64("legacy_error_code", uint64(event.errorCode)),
					slog.Uint64("flow", uint64(event.flow)))
			}
			if !completed {
				attributes = append(attributes, slog.Bool("panic", true))
			}
			if writer.writeError {
				attributes = append(attributes, slog.Bool("write_error", true))
			}
			// A faulty optional log sink must not turn a successful game reply
			// into a protocol failure. Panic values are never inspected/logged.
			func() {
				defer func() { _ = recover() }()
				logger.LogAttrs(r.Context(), level, "http_access", attributes...)
			}()
		}()
		next.ServeHTTP(writer, r)
		completed = true
	})
}

type accessWriter struct {
	http.ResponseWriter
	status     int
	writeError bool
}

func (w *accessWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *accessWriter) WriteHeader(status int) {
	if status >= 100 && status < 200 && status != http.StatusSwitchingProtocols {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	if w.status != 0 {
		return
	}
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *accessWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	written, err := w.ResponseWriter.Write(data)
	if err != nil || written != len(data) {
		w.writeError = true
	}
	return written, err
}

func accessMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodOptions, http.MethodTrace, http.MethodConnect:
		return method
	default:
		return "<other>"
	}
}

func accessRoute(r *http.Request, event *accessObservation) string {
	if event.legacy {
		return event.route
	}
	// These are public fixed bootstrap/operations routes, including 405 cases
	// where ServeMux does not populate Pattern. Unknown raw paths are omitted:
	// they can contain credentials or user-provided names in path segments.
	switch r.URL.Path {
	case "/api/check_server", "/api/notice", "/api/get_update_url", "/api/get_server_list",
		"/api/user/guest", "/api/anysdk/login", "/healthz", "/readyz", "/metrics":
		return r.URL.Path
	}
	pattern := r.Pattern
	if index := strings.IndexByte(pattern, ' '); index >= 0 {
		pattern = pattern[index+1:]
	}
	if pattern == "/{$}" {
		return "/"
	}
	if pattern == "" || pattern == "/" || pattern == "/api/" || pattern == "/v1/" {
		return "<unmatched>"
	}
	return pattern // A registered server-side pattern, not actual path values.
}

func isHealthRoute(route string) bool {
	return route == "/healthz" || route == "/readyz" || route == "/metrics"
}
