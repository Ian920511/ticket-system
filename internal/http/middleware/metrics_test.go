package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"ticket-system/internal/http/middleware"
	"ticket-system/internal/metrics"
)

// delta captures the current value of a Gauge/Counter and returns a function
// that computes the change since the snapshot was taken. Prometheus Counters
// and Gauges cannot be reset between tests in the same process, so we always
// measure deltas rather than absolute values.
func delta(f func() float64) func() float64 {
	before := f()
	return func() float64 { return f() - before }
}

// durationHistogramSampleCount returns the total sample count across all label
// combinations for the http_request_duration_seconds metric. Used to verify
// that a histogram observation was recorded without relying on testutil.ToFloat64
// (which panics on histograms).
func durationHistogramSampleCount() uint64 {
	mfs, err := metrics.Registry.Gather()
	if err != nil {
		return 0
	}
	for _, mf := range mfs {
		if mf.GetName() == "http_request_duration_seconds" {
			var count uint64
			for _, m := range mf.GetMetric() {
				count += m.GetHistogram().GetSampleCount()
			}
			return count
		}
	}
	return 0
}

// buildRouter returns a chi router with RequestMetrics middleware wired up and
// a set of simple handlers that respond with the given status code.
func buildRouter(statusCode int) *chi.Mux {
	r := chi.NewRouter()
	r.Use(middleware.RequestMetrics())
	r.Post("/reservations", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(statusCode)
	})
	r.Post("/reservations/{id}/confirm", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(statusCode)
	})
	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	r.Get("/readyz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	return r
}

func TestRequestMetrics_RecordsCounter(t *testing.T) {
	deltaCounter := delta(func() float64 {
		return testutil.ToFloat64(
			metrics.HTTPRequestsTotal.WithLabelValues("POST", "/reservations", "201"),
		)
	})

	r := buildRouter(http.StatusCreated)
	req := httptest.NewRequest(http.MethodPost, "/reservations", nil)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)

	if rr.Code != http.StatusCreated {
		t.Fatalf("handler returned %d, want 201", rr.Code)
	}
	if got := deltaCounter(); got != 1 {
		t.Errorf("http_requests_total: delta want 1, got %v", got)
	}
}

func TestRequestMetrics_RecordsDuration(t *testing.T) {
	// Verify that the duration histogram receives an observation.
	// testutil.ToFloat64 panics on histograms, so we use a Gather-based sample
	// count check instead.
	before := durationHistogramSampleCount()

	r := buildRouter(http.StatusOK)
	req := httptest.NewRequest(http.MethodPost, "/reservations", nil)
	httptest.NewRecorder()
	r.ServeHTTP(httptest.NewRecorder(), req)

	after := durationHistogramSampleCount()
	if after <= before {
		t.Errorf("http_request_duration_seconds sample count: want > %d, got %d", before, after)
	}
}

func TestRequestMetrics_UsesRoutePattern(t *testing.T) {
	id := uuid.New().String()
	// The counter label must use the chi route pattern (e.g. /reservations/{id}/confirm),
	// not the concrete UUID path. If it did use the raw path, cardinality would explode.
	deltaPattern := delta(func() float64 {
		return testutil.ToFloat64(
			metrics.HTTPRequestsTotal.WithLabelValues("POST", "/reservations/{id}/confirm", "200"),
		)
	})
	deltaRaw := delta(func() float64 {
		return testutil.ToFloat64(
			metrics.HTTPRequestsTotal.WithLabelValues("POST", "/reservations/"+id+"/confirm", "200"),
		)
	})

	r := buildRouter(http.StatusOK)
	req := httptest.NewRequest(http.MethodPost, "/reservations/"+id+"/confirm", nil)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)

	if got := deltaPattern(); got != 1 {
		t.Errorf("http_requests_total with route pattern label: delta want 1, got %v", got)
	}
	if got := deltaRaw(); got != 0 {
		t.Errorf("http_requests_total with raw UUID path: want no change, got delta %v", got)
	}
}

func TestRequestMetrics_SkipsHealthz(t *testing.T) {
	// A request to /healthz must not create any counter entry.
	// If the skip logic is missing, the counter would become non-zero after the first call.
	r := buildRouter(http.StatusOK)
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("handler returned %d, want 200", rr.Code)
	}
	val := testutil.ToFloat64(
		metrics.HTTPRequestsTotal.WithLabelValues("GET", "/healthz", "200"),
	)
	if val != 0 {
		t.Errorf("http_requests_total for /healthz: want 0, got %v", val)
	}
}

func TestRequestMetrics_SkipsReadyz(t *testing.T) {
	r := buildRouter(http.StatusOK)
	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)

	val := testutil.ToFloat64(
		metrics.HTTPRequestsTotal.WithLabelValues("GET", "/readyz", "200"),
	)
	if val != 0 {
		t.Errorf("http_requests_total for /readyz: want 0, got %v", val)
	}
}

func TestRequestMetrics_InFlightGauge(t *testing.T) {
	// After the request completes the in-flight gauge must return to its prior value.
	// HTTPRequestsInFlight is a simple (unlabelled) gauge.
	before := testutil.ToFloat64(metrics.HTTPRequestsInFlight)

	r := buildRouter(http.StatusOK)
	req := httptest.NewRequest(http.MethodPost, "/reservations", nil)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)

	after := testutil.ToFloat64(metrics.HTTPRequestsInFlight)
	if after != before {
		t.Errorf("http_requests_in_flight: want %v after request completes, got %v", before, after)
	}
}
