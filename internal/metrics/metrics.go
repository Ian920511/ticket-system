package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

// Registry is a custom Prometheus registry used by this application.
// A custom registry (rather than the default global one) avoids test pollution
// and lets us control exactly which metrics are exposed.
var Registry = prometheus.NewRegistry()

// HTTP metrics
var (
	RateLimitedRequestsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "http_rate_limited_requests_total",
			Help: "Total number of requests rejected by rate limiting (keyed by IP or by user depending on bucket).",
		},
		[]string{"path"},
	)

	HTTPRequestsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "http_requests_total",
			Help: "Total number of HTTP requests handled.",
		},
		[]string{"method", "path", "status_code"},
	)

	HTTPRequestDuration = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "http_request_duration_seconds",
			Help:    "HTTP request latency in seconds.",
			Buckets: []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0},
		},
		[]string{"method", "path", "status_code"},
	)

	// HTTPRequestsInFlight is a simple (no-path label) gauge because chi's route
	// pattern is only available AFTER the handler returns, making it impossible
	// to use a consistent per-path label for both Inc and Dec calls.
	HTTPRequestsInFlight = prometheus.NewGauge(
		prometheus.GaugeOpts{
			Name: "http_requests_in_flight",
			Help: "Current number of HTTP requests being handled.",
		},
	)

	HTTPResponseSizeBytes = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "http_response_size_bytes",
			Help:    "HTTP response body size in bytes.",
			Buckets: []float64{100, 500, 1000, 5000, 10000, 50000},
		},
		[]string{"method", "path", "status_code"},
	)
)

// Auth metrics
var (
	AuthStatusCacheTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "auth_status_cache_total",
			Help: "Total RequireActive/RequireAdmin auth-state cache lookups by result (hit, miss).",
		},
		[]string{"result"},
	)

	AuthRefreshRotationTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "auth_refresh_rotation_total",
			Help: "Total refresh token rotation attempts by result.",
		},
		// Coarser than the OTel span's refresh.result attribute (which also
		// distinguishes not_found/revoked/expired) -- that finer breakdown is
		// what tracing is for; this counter is sized for alerting/dashboards.
		[]string{"result"}, // rotated, reuse_detected, banned, invalid
	)

	AuthRefreshRevocationTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "auth_refresh_revocation_total",
			Help: "Total refresh token revocation events by reason.",
		},
		[]string{"reason"}, // ban, demotion, logout, reuse_detected
	)
)

// Stock read-cache metrics
var (
	StockCacheTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "stock_cache_total",
			Help: "Total activity stock read-cache lookups by result (hit, miss, error).",
		},
		[]string{"result"},
	)
)

// Queue metrics
var (
	QueueDepth = prometheus.NewGauge(
		prometheus.GaugeOpts{
			Name: "queue_depth",
			Help: "Current number of tokens waiting in the queue.",
		},
	)

	QueueEnqueueTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "queue_enqueue_total",
			Help: "Total queue enqueue attempts by result.",
		},
		[]string{"result"},
	)

	QueueWaitDuration = prometheus.NewHistogram(
		prometheus.HistogramOpts{
			Name:    "queue_wait_duration_seconds",
			Help:    "Time from Enqueue to reaching the front of the queue.",
			Buckets: []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1.0, 2.5},
		},
	)
)

// Reservation lifecycle metrics
var (
	ReservationCreateTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "reservation_create_total",
			Help: "Total CreateReservation calls by result.",
		},
		[]string{"result"},
	)

	ReservationConfirmTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "reservation_confirm_total",
			Help: "Total ConfirmReservation calls by result.",
		},
		[]string{"result"},
	)

	ReservationCancelTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "reservation_cancel_total",
			Help: "Total CancelReservation calls by result.",
		},
		[]string{"result"},
	)
)

// Checkout metrics
var (
	CheckoutTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "checkout_total",
			Help: "Total checkout attempts by result.",
		},
		[]string{"result"},
	)
)

// Refund metrics
var (
	RefundTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "refund_total",
			Help: "Total refund initiation attempts by result.",
		},
		[]string{"result"},
	)
)

// Payment webhook metrics
var (
	WebhookEventsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "webhook_events_total",
			Help: "Total payment webhook events by result.",
		},
		[]string{"result"}, // success, replay, no_op, invalid_signature, unknown_event_type, error
	)
)

// Cleanup metrics
var (
	ReservationExpiredTotal = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: "reservation_expired_total",
			Help: "Total reservations expired by the cleanup service.",
		},
	)

	CleanupExpiredPerRun = prometheus.NewHistogram(
		prometheus.HistogramOpts{
			Name:    "cleanup_expired_per_run",
			Help:    "Number of reservations expired per cleanup tick.",
			Buckets: []float64{0, 1, 5, 10, 25, 50, 100, 250, 500, 1000},
		},
	)

	CounterDriftReconcileTotal = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: "counter_drift_reconcile_total",
			Help: "Total activity counter corrections made by the cleanup service.",
		},
	)

	// No per-activity label: activity IDs go to the ERROR log instead,
	// keeping this metric's cardinality fixed.
	CounterReconcileFailedTotal = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: "counter_reconcile_failed_total",
			Help: "Total activities whose counter correction was rejected by the stock CHECK constraint (data corruption suspected; manual intervention required).",
		},
	)

	CleanupTickDuration = prometheus.NewHistogram(
		prometheus.HistogramOpts{
			Name:    "cleanup_tick_duration_seconds",
			Help:    "Wall-clock time spent in each cleanup tick.",
			Buckets: []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0},
		},
	)

	CleanupTickTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "cleanup_tick_total",
			Help: "Total cleanup ticks by result (ok, timeout).",
		},
		[]string{"result"},
	)
)

// DB connection pool metrics
var (
	DBConnectionsOpen = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "db_connections_open",
		Help: "Number of open DB connections.",
	})

	DBConnectionsInUse = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "db_connections_in_use",
		Help: "Number of in-use DB connections.",
	})

	DBConnectionsIdle = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "db_connections_idle",
		Help: "Number of idle DB connections.",
	})

	DBConnectionsWaited = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "db_connections_waited_total",
		Help: "Total number of times a DB connection was waited for.",
	})

	DBWaitDuration = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "db_connection_wait_duration_seconds_total",
		Help: "Cumulative time blocked waiting for a DB connection (seconds).",
	})
)

func init() {
	Registry.MustRegister(
		// Go runtime + process metrics
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),

		// HTTP
		RateLimitedRequestsTotal,
		HTTPRequestsTotal,
		HTTPRequestDuration,
		HTTPRequestsInFlight,
		HTTPResponseSizeBytes,

		// Auth
		AuthStatusCacheTotal,
		AuthRefreshRotationTotal,
		AuthRefreshRevocationTotal,

		// Stock read-cache
		StockCacheTotal,

		// Queue
		QueueDepth,
		QueueEnqueueTotal,
		QueueWaitDuration,

		// Reservation lifecycle
		ReservationCreateTotal,
		ReservationConfirmTotal,
		ReservationCancelTotal,

		// Checkout
		CheckoutTotal,

		// Refund
		RefundTotal,

		// Payment webhook
		WebhookEventsTotal,

		// Cleanup
		ReservationExpiredTotal,
		CleanupExpiredPerRun,
		CounterDriftReconcileTotal,
		CounterReconcileFailedTotal,
		CleanupTickDuration,
		CleanupTickTotal,

		// DB pool
		DBConnectionsOpen,
		DBConnectionsInUse,
		DBConnectionsIdle,
		DBConnectionsWaited,
		DBWaitDuration,
	)
}
