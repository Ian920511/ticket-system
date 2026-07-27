// @title           Ticket System API
// @version         1.0
// @description     A ticket reservation system API.
//
// @host            localhost:8080
// @BasePath        /v1
//
// @securityDefinitions.apikey	BearerAuth
// @in							header
// @name						Authorization
// @description				Type "Bearer" followed by a space and the JWT token.

package main

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	chimiddleware "github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	_ "github.com/lib/pq"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/redis/go-redis/v9"
	"github.com/riandyrn/otelchi"
	httpSwagger "github.com/swaggo/http-swagger"

	_ "ticket-system/docs"
	"ticket-system/internal/cache"
	"ticket-system/internal/config"
	httpHandler "ticket-system/internal/http"
	appmiddleware "ticket-system/internal/http/middleware"
	"ticket-system/internal/metrics"
	"ticket-system/internal/payment"
	"ticket-system/internal/queue"
	"ticket-system/internal/repository"
	"ticket-system/internal/retry"
	"ticket-system/internal/service"
	"ticket-system/internal/tracing"
)

func initLogger(level, format string) *slog.Logger {
	var lvl slog.Level
	switch level {
	case "debug":
		lvl = slog.LevelDebug
	case "warn":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}

	opts := &slog.HandlerOptions{Level: lvl}

	var h slog.Handler
	if format == "text" {
		h = slog.NewTextHandler(os.Stdout, opts)
	} else {
		h = slog.NewJSONHandler(os.Stdout, opts)
	}

	return slog.New(h)
}

// runWithRecover runs fn, restarting it after a recovered panic until ctx is
// cancelled. A panicking background goroutine must not take down the process.
func runWithRecover(ctx context.Context, logger *slog.Logger, name string, fn func(context.Context)) {
	for {
		func() {
			defer func() {
				if rvr := recover(); rvr != nil {
					logger.Error("background goroutine panic recovered",
						"component", name,
						"panic", fmt.Sprint(rvr),
						"stack", string(debug.Stack()),
					)
				}
			}()
			fn(ctx)
		}()
		if ctx.Err() != nil {
			return
		}
		// Brief pause so a deterministic panic cannot spin the restart loop.
		time.Sleep(time.Second)
	}
}

// newRedisClient builds the production Redis client: explicit timeouts so a
// slow or unreachable Redis fails fast instead of hanging the queue and rate
// limit hot paths. Blocking commands (the dispatcher's BLMOVE) are unaffected
// by ReadTimeout — go-redis derives their deadline from the block duration.
func newRedisClient(cfg config.Config) *redis.Client {
	opts := &redis.Options{
		Addr:         cfg.RedisURL,
		Password:     cfg.RedisPassword,
		DialTimeout:  cfg.RedisDialTimeout,
		ReadTimeout:  cfg.RedisReadTimeout,
		WriteTimeout: cfg.RedisWriteTimeout,
		PoolSize:     cfg.RedisPoolSize,
		MinIdleConns: cfg.RedisMinIdleConns,
	}
	if cfg.RedisTLS {
		opts.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	return redis.NewClient(opts)
}

func mustConnectDB(cfg config.Config, logger *slog.Logger) *sql.DB {
	db, err := sql.Open("postgres", cfg.DatabaseURL)
	if err != nil {
		logger.Error("failed to open db", "error", err)
		os.Exit(1)
	}

	db.SetMaxOpenConns(cfg.DBMaxOpenConns)
	db.SetMaxIdleConns(cfg.DBMaxIdleConns)
	db.SetConnMaxLifetime(cfg.DBConnMaxLifetime)
	db.SetConnMaxIdleTime(cfg.DBConnMaxIdleTime)

	if err := db.Ping(); err != nil {
		logger.Error("failed to ping db", "error", err)
		os.Exit(1)
	}

	return db
}

func main() {
	// Bootstrap logger (JSON/Info) so slog.Error calls in config.Load() are structured.
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	})))

	// --- Configuration ---
	cfg := config.Load()

	// --- Real logger (configured level and format) ---
	logger := initLogger(cfg.LogLevel, cfg.LogFormat)
	slog.SetDefault(logger)

	// --- Tracing ---
	tracingShutdown, err := tracing.Setup(context.Background(), tracing.Config{
		Enabled:       cfg.TracingEnabled,
		Endpoint:      cfg.OTELEndpoint,
		ServiceName:   cfg.OTELServiceName,
		SamplingRatio: cfg.OTELSamplingRatio,
	})
	if err != nil {
		logger.Error("failed to setup tracing", "error", err)
		os.Exit(1)
	}

	// --- Infrastructure ---
	db := mustConnectDB(cfg, logger)

	// --- Redis client ---
	rdb := newRedisClient(cfg)
	pingCtx, pingCancel := context.WithTimeout(context.Background(), cfg.RedisDialTimeout+cfg.RedisReadTimeout)
	pingErr := rdb.Ping(pingCtx).Err()
	pingCancel()
	if pingErr != nil {
		logger.Error("failed to connect to redis", "error", pingErr)
		os.Exit(1)
	}
	defer rdb.Close()

	// --- Repositories ---
	reservationRepo := repository.NewReservationRepo(db)
	// Display-only read-through cache for the activity browse/detail endpoints;
	// nil (disabled) reads tier+stock straight from Postgres. Never used for the
	// sell decision.
	var stockCache repository.ActivityTierCache
	if cfg.StockCacheEnabled {
		stockCache = cache.NewStockCache(rdb, cfg.StockCacheTTL)
	}
	activityRepo := repository.NewActivityRepo(db, stockCache)
	userRepo := repository.NewUserRepo(db)
	orderRepo := repository.NewOrderRepo(db)
	paymentRepo := repository.NewPaymentRepo(db)
	refreshTokenRepo := repository.NewRefreshTokenRepo(db)

	// --- Queue (metrics → traced decorator stack) ---
	rawQueue := queue.NewRedisZSetQueue(rdb, cfg.QueueSize, cfg.QueueAdmissionWindow, cfg.QueueWaitLeaseTTL, cfg.QueueProcessingSlotTTL)
	instrumentedQueue := queue.NewTracedQueue(queue.NewMetricsQueue(rawQueue))

	// --- Services ---
	paymentProvider := payment.NewMockProvider(cfg.PaymentWebhookSecret) // first and only implementation
	reservationService := service.NewReservationService(
		reservationRepo,
		instrumentedQueue,
		cfg.ReservationTTL,
		retry.Default(),
		paymentProvider,
		cfg.PaymentTTL,
		cfg.ReservationMaxHold,
	)
	orderService := service.NewOrderService(orderRepo, paymentProvider)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cleanupService := service.NewCleanupService(
		reservationRepo,
		cfg.CleanupInterval,
		cfg.CleanupBatchSize,
		cfg.CleanupRunTimeout,
		logger,
	)
	go runWithRecover(ctx, logger, "cleanup", cleanupService.Run)

	// --- DB stats collector (polls db.Stats() every 15s) ---
	go runWithRecover(ctx, logger, "db_stats_collector", metrics.NewDBStatsCollector(db, 15*time.Second).Run)

	// --- Refresh token cleanup (purges rows past their retention window) ---
	refreshTokenCleanup := service.NewRefreshTokenCleanup(
		refreshTokenRepo,
		cfg.RefreshTokenCleanupInterval,
		cfg.RefreshTokenRetention,
		logger,
	)
	go runWithRecover(ctx, logger, "refresh_token_cleanup", refreshTokenCleanup.Run)

	// --- HTTP Handlers ---
	reservationHandler := httpHandler.NewReservationHandler(reservationService, cfg.RequestTimeout, logger)
	activityHandler := httpHandler.NewActivityHandler(activityRepo, logger)
	healthHandler := httpHandler.NewHealthHandler(db, &redisPingAdapter{rdb}, cfg.ReadyzTimeout)
	authHandler := httpHandler.NewAuthHandler(userRepo, refreshTokenRepo, cfg.JWTSecret, cfg.JWTExpiry, cfg.RefreshTokenTTL, logger)
	userHandler := httpHandler.NewUserHandler(userRepo, logger)
	orderHandler := httpHandler.NewOrderHandler(orderRepo, orderService, cfg.RequestTimeout, logger)
	paymentHandler := httpHandler.NewPaymentHandler(paymentProvider, paymentRepo, "mock", logger)

	// --- Rate limiters (R-28) ---
	// Four buckets, each with its own Redis key namespace: "auth" (per-IP,
	// pre-login routes), "public" (per-IP, unauthenticated read routes —
	// user-keyed limiting is meaningless before RequireAuth, and sharing the
	// auth bucket would let browsing eat the login allowance), "default"
	// (per-user, the general authenticated bucket), and "reservation"
	// (per-user, POST /reservations only — sized more generously than
	// "default" because it's the only route that interacts with the
	// admission queue, and the server's own Retry-After: 1 guidance on
	// 429/408 implies a materially higher legitimate retry rate than other
	// routes; see roadmap.md R-28). When disabled, all four stay no-ops so
	// every route below can use the same unconditional r.With(...) call.
	noopMiddleware := func(next http.Handler) http.Handler { return next }
	authRateLimiter := noopMiddleware
	publicRateLimiter := noopMiddleware
	defaultRateLimiter := noopMiddleware
	reservationRateLimiter := noopMiddleware
	if cfg.RateLimitEnabled {
		auth := appmiddleware.NewRedisRateLimiter(rdb, cfg.RateLimitRequests, cfg.RateLimitWindow, cfg.RateLimitTrustProxy)
		pub := appmiddleware.NewRedisIPRateLimiter(rdb, "public", cfg.RateLimitRequests, cfg.RateLimitWindow, cfg.RateLimitTrustProxy)
		def := appmiddleware.NewRedisUserRateLimiter(rdb, "default", cfg.RateLimitRequests, cfg.RateLimitWindow)
		res := appmiddleware.NewRedisUserRateLimiter(rdb, "reservation", cfg.RateLimitReservationRequests, cfg.RateLimitReservationWindow)
		auth.StartCleanup(ctx, 5*time.Minute)
		pub.StartCleanup(ctx, 5*time.Minute)
		def.StartCleanup(ctx, 5*time.Minute)
		res.StartCleanup(ctx, 5*time.Minute)
		authRateLimiter = auth.Middleware()
		publicRateLimiter = pub.Middleware()
		defaultRateLimiter = def.Middleware()
		reservationRateLimiter = res.Middleware()
	}

	// --- Auth state cache (RequireActive + RequireAdmin share one cache) ---
	authStateCache := appmiddleware.NewAuthStateCache(userRepo, cfg.AuthStatusCacheTTL)
	authStateCache.StartCleanup(ctx, 5*time.Minute)

	// --- Router ---
	r := chi.NewRouter()
	// otelchi must be first: starts the root span and propagates W3C trace context.
	r.Use(otelchi.Middleware(cfg.OTELServiceName, otelchi.WithChiRoutes(r)))
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins:   cfg.CORSAllowedOrigins,
		AllowedMethods:   cfg.CORSAllowedMethods,
		AllowedHeaders:   cfg.CORSAllowedHeaders,
		MaxAge:           cfg.CORSMaxAge,
		AllowCredentials: cfg.CORSAllowCredentials,
	}))
	r.Use(chimiddleware.RequestID)
	r.Use(appmiddleware.MaxBodySize(cfg.MaxBodyBytes))
	// RequestMetrics must come before RequestLogger so the WrapResponseWriter
	// is already in place when RequestLogger captures the response status.
	r.Use(appmiddleware.RequestMetrics())
	r.Use(appmiddleware.RequestLogger(logger))
	// Recoverer is innermost so the metrics/logger middlewares above still
	// observe the 500 it writes for a recovered panic.
	r.Use(appmiddleware.Recoverer(logger))

	// --- Health & docs (unversioned) ---
	r.Get("/healthz", healthHandler.Healthz)
	r.Get("/readyz", healthHandler.Readyz)
	r.Get("/swagger/*", httpSwagger.Handler(
		httpSwagger.URL("/swagger/doc.json"),
	))

	// --- Versioned API ---
	r.Route("/v1", func(r chi.Router) {
		// Public routes
		r.With(authRateLimiter).Post("/register", authHandler.Register)
		r.With(authRateLimiter).Post("/login", authHandler.Login)
		r.With(authRateLimiter).Post("/refresh", authHandler.Refresh)
		// Logout needs no rate limit of its own: it identifies the caller by
		// the refresh token in the body (RequireAuth never runs for this
		// route, so there's no user_id to key by anyway) and only ever
		// revokes the single token presented — the same "no amplification"
		// shape as the authenticated write routes below.
		r.Post("/logout", authHandler.Logout)
		r.With(publicRateLimiter).Get("/activities", activityHandler.ListActivities)
		r.With(publicRateLimiter).Get("/activities/{id}", activityHandler.GetActivity)
		// Webhooks come from the payment provider's servers, not a logged-in
		// user — authenticated via signature, not RequireAuth/RequireActive.
		r.Post("/payments/webhook", paymentHandler.Webhook)

		// Authenticated routes (active users only)
		r.Group(func(r chi.Router) {
			r.Use(appmiddleware.RequireAuth(cfg.JWTSecret))
			r.Use(appmiddleware.RequireActive(authStateCache))
			r.With(reservationRateLimiter).Post("/reservations", reservationHandler.CreateReservation)
			r.With(defaultRateLimiter).Get("/users/me", userHandler.GetMe)
			r.With(defaultRateLimiter).Post("/reservations/{id}/confirm", reservationHandler.ConfirmReservation)
			r.With(defaultRateLimiter).Post("/reservations/{id}/checkout", reservationHandler.Checkout)
			r.With(defaultRateLimiter).Get("/reservations/{id}", reservationHandler.GetReservation)
			r.With(defaultRateLimiter).Delete("/reservations/{id}", reservationHandler.CancelReservation)
			r.With(defaultRateLimiter).Get("/orders", orderHandler.GetOrders)
			r.With(defaultRateLimiter).Post("/orders/{id}/refund", orderHandler.Refund)
		})

		// Admin-only routes
		r.Group(func(r chi.Router) {
			r.Use(appmiddleware.RequireAuth(cfg.JWTSecret))
			r.Use(appmiddleware.RequireActive(authStateCache))
			r.Use(appmiddleware.RequireAdmin(authStateCache))
			r.With(defaultRateLimiter).Post("/activities", activityHandler.CreateActivity)
			r.With(defaultRateLimiter).Put("/activities/{id}", activityHandler.UpdateActivity)
			r.With(defaultRateLimiter).Post("/activities/{id}/tiers", activityHandler.CreateTier)
			r.With(defaultRateLimiter).Put("/activities/{id}/tiers/{tierId}", activityHandler.UpdateTier)
			r.With(defaultRateLimiter).Post("/users/{id}/role", userHandler.UpdateUserRole)
			r.With(defaultRateLimiter).Get("/admin/users", userHandler.ListUsers)
			r.With(defaultRateLimiter).Post("/users/{id}/ban", userHandler.BanUser)
			r.With(defaultRateLimiter).Delete("/users/{id}/ban", userHandler.UnbanUser)
		})
	})

	// --- API Server ---
	// ReadHeaderTimeout is separate from ReadTimeout on purpose: ReadTimeout
	// covers headers *and* body, so it has to be generous enough for a slow
	// upload, which makes it useless as a bound on a client that dribbles
	// headers and never finishes them. Without its own header deadline each
	// such connection occupies a server goroutine for the full ReadTimeout.
	srv := &http.Server{
		Addr:              cfg.ServerAddr,
		Handler:           r,
		ReadHeaderTimeout: cfg.ReadHeaderTimeout,
		ReadTimeout:       cfg.ReadTimeout,
		WriteTimeout:      cfg.WriteTimeout,
		IdleTimeout:       cfg.IdleTimeout,
	}

	go func() {
		logger.Info("server listening", "addr", cfg.ServerAddr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("server error", "error", err)
			os.Exit(1)
		}
	}()

	// --- Metrics Server (separate port, not exposed on public API) ---
	metricsMux := http.NewServeMux()
	metricsMux.Handle("/metrics", promhttp.HandlerFor(
		metrics.Registry,
		promhttp.HandlerOpts{Registry: metrics.Registry},
	))
	metricsMux.HandleFunc("/debug/pprof/", pprof.Index)
	metricsMux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	metricsMux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	metricsMux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	metricsMux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	metricsSrv := &http.Server{
		Addr:              cfg.MetricsAddr,
		Handler:           metricsMux,
		ReadHeaderTimeout: cfg.ReadHeaderTimeout,
		ReadTimeout:       cfg.ReadTimeout,
		WriteTimeout:      cfg.WriteTimeout,
		IdleTimeout:       cfg.IdleTimeout,
	}

	go func() {
		logger.Info("metrics server listening", "addr", cfg.MetricsAddr)
		if err := metricsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("metrics server error", "error", err)
		}
	}()

	// --- Graceful Shutdown ---
	signalCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	<-signalCtx.Done()
	logger.Info("shutting down")

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer shutdownCancel()

	// 1. Stop API server (drain in-flight requests; they may still use queue/DB)
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("server shutdown error", "error", err)
	}

	// 2. Stop metrics server (Prometheus may still be scraping during API drain)
	if err := metricsSrv.Shutdown(shutdownCtx); err != nil {
		logger.Error("metrics server shutdown error", "error", err)
	}

	// 3. Close queue (no HTTP requests in-flight after step 1; signals all WaitTurn waiters)
	instrumentedQueue.Close()

	// 4. Stop cleanup goroutine and DB collector
	cancel()

	// 5. Close DB connection pool (all consumers have stopped)
	if err := db.Close(); err != nil {
		logger.Error("db close error", "error", err)
	}

	// 6. Flush buffered spans last — captures spans from queue/DB shutdown above.
	if err := tracingShutdown(shutdownCtx); err != nil {
		logger.Error("tracing shutdown error", "error", err)
	}

	logger.Info("shutdown complete")
}

// redisPingAdapter adapts *redis.Client to the httpHandler.redisPinger interface.
type redisPingAdapter struct{ c *redis.Client }

func (r *redisPingAdapter) Ping(ctx context.Context) error { return r.c.Ping(ctx).Err() }
