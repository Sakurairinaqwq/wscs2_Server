package transport

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestConcurrentAdmissionAndBodyLimit(t *testing.T) {
	m := &Metrics{}
	entered := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan struct{})
	h := m.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(entered); <-release; w.WriteHeader(204) }), 1, 8)
	go func() {
		defer close(finished)
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	}()
	<-entered
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 503 {
		t.Fatal(w.Code)
	}
	close(release)
	<-finished
	if m.requests.Load() != 2 || m.failures.Load() != 1 || m.active.Load() != 0 {
		t.Fatal("invalid request counters")
	}
	bounded := m.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, e := io.ReadAll(r.Body); e != nil {
			http.Error(w, "too large", 413)
		}
	}), 1, 8)
	w = httptest.NewRecorder()
	bounded.ServeHTTP(w, httptest.NewRequest("POST", "/", strings.NewReader("123456789")))
	if w.Code != 413 {
		t.Fatal("missing body limit")
	}
}

func TestPanicReturnsError(t *testing.T) {
	m := &Metrics{}
	h := m.Wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("test") }), 1, 1024)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 500 || m.failures.Load() != 1 || m.active.Load() != 0 {
		t.Fatal("panic cleanup failed")
	}
}
