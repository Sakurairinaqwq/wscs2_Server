package transport

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"time"
)

type Metrics struct {
	requests atomic.Uint64
	failures atomic.Uint64
	active   atomic.Int64
	nanos    atomic.Uint64
}
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
		w.ResponseWriter.WriteHeader(status)
	}
}
func (w *statusWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

func (m *Metrics) Wrap(next http.Handler, limit int, maxBody int64) http.Handler {
	semaphore := make(chan struct{}, limit)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.requests.Add(1)
		select {
		case semaphore <- struct{}{}:
			defer func() { <-semaphore }()
		default:
			m.failures.Add(1)
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		start := time.Now()
		m.active.Add(1)
		defer func() { m.active.Add(-1); m.nanos.Add(uint64(time.Since(start))) }()
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		sw := &statusWriter{ResponseWriter: w}
		defer func() {
			if recover() != nil {
				m.failures.Add(1)
				http.Error(sw, "internal error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(sw, r)
		if sw.status >= 400 {
			m.failures.Add(1)
		}
	})
}

func (m *Metrics) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	fmt.Fprintf(w, "# TYPE wscs2_http_requests_total counter\nwscs2_http_requests_total %d\n# TYPE wscs2_http_failures_total counter\nwscs2_http_failures_total %d\n# TYPE wscs2_http_active gauge\nwscs2_http_active %d\n# TYPE wscs2_http_duration_seconds_sum counter\nwscs2_http_duration_seconds_sum %.9f\n", m.requests.Load(), m.failures.Load(), m.active.Load(), float64(m.nanos.Load())/float64(time.Second))
}
