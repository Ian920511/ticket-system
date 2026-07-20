package repository

import (
	"context"
	"database/sql"

	"github.com/lib/pq"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/tracing"
)

var activityTracer = tracing.Tracer("ticket-system/repository")

// Activity is an event's metadata plus the tiers of tickets it sells. The
// four stock totals are summed across Tiers in Go, not stored — they exist
// for an at-a-glance, tier-agnostic view.
type Activity struct {
	ID                 int64   `json:"id"`
	Name               string  `json:"name"`
	MaxTicketsPerUser  *int    `json:"max_tickets_per_user,omitempty"`
	Tiers              []*Tier `json:"tiers"`
	TotalTickets       int     `json:"total_tickets"`
	ConfirmedTickets   int     `json:"confirmed_tickets"`
	ActiveReservations int     `json:"active_reservations"`
	AvailableTickets   int     `json:"available_tickets"`
}

// Tier is one kind of ticket an activity sells (e.g. VIP, General
// Admission), with its own price and its own independent stock pool.
type Tier struct {
	ID                 int64  `json:"id"`
	ActivityID         int64  `json:"activity_id"`
	Name               string `json:"name"`
	PriceCents         int64  `json:"price_cents"`
	Currency           string `json:"currency"`
	TotalTickets       int    `json:"total_tickets"`
	ConfirmedTickets   int    `json:"confirmed_tickets"`
	ActiveReservations int    `json:"active_reservations"`
	AvailableTickets   int    `json:"available_tickets"`
}

// TierInput is the caller-supplied shape for creating or updating a tier —
// one at a time; every tier-creating endpoint accepts exactly one tier per call.
type TierInput struct {
	Name         string
	TotalTickets int
	PriceCents   int64
	Currency     string
}

func sumTiers(tiers []*Tier) (total, confirmed, active, available int) {
	for _, t := range tiers {
		total += t.TotalTickets
		confirmed += t.ConfirmedTickets
		active += t.ActiveReservations
		available += t.AvailableTickets
	}
	return
}

// ActivityTierCache is an optional read-through cache for per-activity tier+stock
// data. A nil cache means reads go straight to Postgres. It is display-only: the
// sell decision never consults it.
type ActivityTierCache interface {
	Load(ctx context.Context, activityIDs []int64, loader func(missIDs []int64) (map[int64][]*Tier, error)) (map[int64][]*Tier, error)
}

type ActivityRepo struct {
	db    *sql.DB
	cache ActivityTierCache
}

// NewActivityRepo constructs an ActivityRepo. Pass a nil cache to read tier+stock
// data directly from Postgres on every request.
func NewActivityRepo(db *sql.DB, cache ActivityTierCache) *ActivityRepo {
	return &ActivityRepo{db: db, cache: cache}
}

// CreateActivity creates a new activity together with its first tier,
// atomically — an activity needs at least one tier to have any sellable
// stock at all.
func (r *ActivityRepo) CreateActivity(ctx context.Context, name string, maxTicketsPerUser *int, tier TierInput) (*Activity, error) {
	ctx, span := activityTracer.Start(ctx, "ActivityRepo.CreateActivity",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(semconv.DBSystemPostgreSQL),
	)
	defer span.End()

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	defer tx.Rollback()

	var activityID int64
	if err := tx.QueryRowContext(ctx,
		`INSERT INTO activities (name, max_tickets_per_user) VALUES ($1, $2) RETURNING id`,
		name, maxTicketsPerUser,
	).Scan(&activityID); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}

	var tierID int64
	if err := tx.QueryRowContext(ctx,
		`INSERT INTO ticket_tiers (activity_id, name, price_cents, currency) VALUES ($1, $2, $3, $4) RETURNING id`,
		activityID, tier.Name, tier.PriceCents, tier.Currency,
	).Scan(&tierID); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO ticket_stock (activity_id, tier_id, total_quantity) VALUES ($1, $2, $3)`,
		activityID, tierID, tier.TotalTickets,
	); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}

	t := &Tier{
		ID: tierID, ActivityID: activityID, Name: tier.Name,
		PriceCents: tier.PriceCents, Currency: tier.Currency,
		TotalTickets: tier.TotalTickets, AvailableTickets: tier.TotalTickets,
	}
	a := &Activity{ID: activityID, Name: name, MaxTicketsPerUser: maxTicketsPerUser, Tiers: []*Tier{t}}
	a.TotalTickets, a.ConfirmedTickets, a.ActiveReservations, a.AvailableTickets = sumTiers(a.Tiers)
	span.SetAttributes(attribute.Int64("activity.id", activityID))
	return a, nil
}

// UpdateActivity updates an activity's own metadata (name, purchase limit).
// Tier-level changes (price, capacity) go through UpdateTier instead.
func (r *ActivityRepo) UpdateActivity(ctx context.Context, id int64, name string, maxTicketsPerUser *int) (*Activity, error) {
	ctx, span := activityTracer.Start(ctx, "ActivityRepo.UpdateActivity",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(semconv.DBSystemPostgreSQL, attribute.Int64("activity.id", id)),
	)
	defer span.End()

	res, err := r.db.ExecContext(ctx,
		`UPDATE activities SET name = $2, max_tickets_per_user = $3 WHERE id = $1`,
		id, name, maxTicketsPerUser,
	)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		span.RecordError(appErr.ErrActivityNotFound)
		span.SetStatus(codes.Error, appErr.ErrActivityNotFound.Error())
		return nil, appErr.ErrActivityNotFound
	}

	return r.GetActivity(ctx, id)
}

// CreateTier adds one new tier to an existing activity.
func (r *ActivityRepo) CreateTier(ctx context.Context, activityID int64, tier TierInput) (*Tier, error) {
	ctx, span := activityTracer.Start(ctx, "ActivityRepo.CreateTier",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(semconv.DBSystemPostgreSQL, attribute.Int64("activity.id", activityID)),
	)
	defer span.End()

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	defer tx.Rollback()

	var exists bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM activities WHERE id = $1)`, activityID,
	).Scan(&exists); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	if !exists {
		span.RecordError(appErr.ErrActivityNotFound)
		span.SetStatus(codes.Error, appErr.ErrActivityNotFound.Error())
		return nil, appErr.ErrActivityNotFound
	}

	var tierID int64
	if err := tx.QueryRowContext(ctx,
		`INSERT INTO ticket_tiers (activity_id, name, price_cents, currency) VALUES ($1, $2, $3, $4) RETURNING id`,
		activityID, tier.Name, tier.PriceCents, tier.Currency,
	).Scan(&tierID); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO ticket_stock (activity_id, tier_id, total_quantity) VALUES ($1, $2, $3)`,
		activityID, tierID, tier.TotalTickets,
	); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}

	span.SetAttributes(attribute.Int64("tier.id", tierID))
	return &Tier{
		ID: tierID, ActivityID: activityID, Name: tier.Name,
		PriceCents: tier.PriceCents, Currency: tier.Currency,
		TotalTickets: tier.TotalTickets, AvailableTickets: tier.TotalTickets,
	}, nil
}

// UpdateTier updates one tier's name/price/currency/capacity. Shrinking
// capacity below what's already confirmed+active is rejected by
// ticket_stock's own CHECK constraint (chk_ts_active_plus_confirmed_le_total),
// caught here and mapped to ErrTierCapacityViolation — mirrors how
// UpdateActivity handled the same CHECK before tiers existed.
func (r *ActivityRepo) UpdateTier(ctx context.Context, activityID, tierID int64, tier TierInput) (*Tier, error) {
	ctx, span := activityTracer.Start(ctx, "ActivityRepo.UpdateTier",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			semconv.DBSystemPostgreSQL,
			attribute.Int64("activity.id", activityID),
			attribute.Int64("tier.id", tierID),
		),
	)
	defer span.End()

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx,
		`UPDATE ticket_tiers SET name = $3, price_cents = $4, currency = $5 WHERE id = $1 AND activity_id = $2`,
		tierID, activityID, tier.Name, tier.PriceCents, tier.Currency,
	)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		span.RecordError(appErr.ErrTierNotFound)
		span.SetStatus(codes.Error, appErr.ErrTierNotFound.Error())
		return nil, appErr.ErrTierNotFound
	}

	t := &Tier{ID: tierID, ActivityID: activityID, Name: tier.Name, PriceCents: tier.PriceCents, Currency: tier.Currency}
	err = tx.QueryRowContext(ctx, `
		UPDATE ticket_stock
		SET total_quantity = $3
		WHERE activity_id = $1 AND tier_id = $2
		RETURNING total_quantity, confirmed_quantity, active_reservations
	`, activityID, tierID, tier.TotalTickets).Scan(&t.TotalTickets, &t.ConfirmedTickets, &t.ActiveReservations)
	if err != nil {
		if pqErr, ok := err.(*pq.Error); ok && pqErr.Code == "23514" {
			span.RecordError(appErr.ErrTierCapacityViolation)
			span.SetStatus(codes.Error, appErr.ErrTierCapacityViolation.Error())
			return nil, appErr.ErrTierCapacityViolation
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}

	t.AvailableTickets = t.TotalTickets - t.ConfirmedTickets - t.ActiveReservations
	return t, nil
}

// ListActivities returns up to limit activities ordered by id descending
// (newest first). afterID, when non-nil, seeks to activities with id less
// than the given value (keyset pagination). The returned bool reports
// whether more activities exist beyond the returned page: it is derived by
// fetching one extra row and trimming it, rather than a separate COUNT
// query. Tiers are fetched in a second, batched query (fetchTiersForActivities)
// rather than a single fan-out JOIN — a JOIN would make LIMIT count
// activity-tier rows instead of activities once any activity has more than
// one tier.
func (r *ActivityRepo) ListActivities(ctx context.Context, limit int, afterID *int64) ([]*Activity, bool, error) {
	ctx, span := activityTracer.Start(ctx, "ActivityRepo.ListActivities",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(semconv.DBSystemPostgreSQL),
	)
	defer span.End()

	var rows *sql.Rows
	var err error
	if afterID != nil {
		rows, err = r.db.QueryContext(ctx, `
			SELECT id, name, max_tickets_per_user
			FROM activities
			WHERE id < $1
			ORDER BY id DESC
			LIMIT $2
		`, *afterID, limit+1)
	} else {
		rows, err = r.db.QueryContext(ctx, `
			SELECT id, name, max_tickets_per_user
			FROM activities
			ORDER BY id DESC
			LIMIT $1
		`, limit+1)
	}
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, false, err
	}
	defer rows.Close()

	activities := []*Activity{}
	ids := []int64{}
	for rows.Next() {
		var a Activity
		if err := rows.Scan(&a.ID, &a.Name, &a.MaxTicketsPerUser); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			return nil, false, err
		}
		activities = append(activities, &a)
		ids = append(ids, a.ID)
	}
	if err := rows.Err(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, false, err
	}

	hasMore := len(activities) > limit
	if hasMore {
		activities = activities[:limit]
		ids = ids[:limit]
	}

	tiersByActivity, err := r.fetchTiersForActivities(ctx, ids)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, false, err
	}
	for _, a := range activities {
		a.Tiers = tiersByActivity[a.ID]
		a.TotalTickets, a.ConfirmedTickets, a.ActiveReservations, a.AvailableTickets = sumTiers(a.Tiers)
	}

	return activities, hasMore, nil
}

// fetchTiersForActivities batches the tier+stock lookup for a page of
// activity IDs into one query (pq.Array — the same idiom
// ExpireReservationsBatch already uses for excludeActivityIDs).
func (r *ActivityRepo) fetchTiersForActivities(ctx context.Context, activityIDs []int64) (map[int64][]*Tier, error) {
	if len(activityIDs) == 0 {
		return map[int64][]*Tier{}, nil
	}
	if r.cache != nil {
		return r.cache.Load(ctx, activityIDs, func(missIDs []int64) (map[int64][]*Tier, error) {
			return r.queryTiersForActivities(ctx, missIDs)
		})
	}
	return r.queryTiersForActivities(ctx, activityIDs)
}

// queryTiersForActivities is the Postgres read for tier+stock data — the single
// place the availability formula lives (available = total - confirmed - active).
func (r *ActivityRepo) queryTiersForActivities(ctx context.Context, activityIDs []int64) (map[int64][]*Tier, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT tt.id, tt.activity_id, tt.name, tt.price_cents, tt.currency,
		       ts.total_quantity, ts.confirmed_quantity, ts.active_reservations
		FROM ticket_tiers tt
		JOIN ticket_stock ts ON ts.activity_id = tt.activity_id AND ts.tier_id = tt.id
		WHERE tt.activity_id = ANY($1)
		ORDER BY tt.activity_id, tt.id
	`, pq.Array(activityIDs))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make(map[int64][]*Tier)
	for rows.Next() {
		var t Tier
		if err := rows.Scan(&t.ID, &t.ActivityID, &t.Name, &t.PriceCents, &t.Currency, &t.TotalTickets, &t.ConfirmedTickets, &t.ActiveReservations); err != nil {
			return nil, err
		}
		t.AvailableTickets = t.TotalTickets - t.ConfirmedTickets - t.ActiveReservations
		result[t.ActivityID] = append(result[t.ActivityID], &t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func (r *ActivityRepo) GetActivity(ctx context.Context, id int64) (*Activity, error) {
	ctx, span := activityTracer.Start(ctx, "ActivityRepo.GetActivity",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(semconv.DBSystemPostgreSQL, attribute.Int64("activity.id", id)),
	)
	defer span.End()

	var a Activity
	err := r.db.QueryRowContext(ctx,
		`SELECT id, name, max_tickets_per_user FROM activities WHERE id = $1`, id,
	).Scan(&a.ID, &a.Name, &a.MaxTicketsPerUser)
	if err != nil {
		if err == sql.ErrNoRows {
			span.RecordError(appErr.ErrActivityNotFound)
			span.SetStatus(codes.Error, appErr.ErrActivityNotFound.Error())
			return nil, appErr.ErrActivityNotFound
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}

	tiersByActivity, err := r.fetchTiersForActivities(ctx, []int64{id})
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	a.Tiers = tiersByActivity[id]
	a.TotalTickets, a.ConfirmedTickets, a.ActiveReservations, a.AvailableTickets = sumTiers(a.Tiers)

	return &a, nil
}
