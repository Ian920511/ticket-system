package queue

import (
	"context"
	"fmt"
	"time"

	appErr "ticket-system/internal/errors"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// zsetEnqueueScript atomically checks total queue depth (waiting + processing)
// and adds the token to the waiting ZSET if under capacity, scored by a
// global monotonic sequence number (FIFO order). It also lazily expires
// stale processing entries first so they don't count against capacity.
// KEYS[1]: waiting ZSET, KEYS[2]: processing ZSET, KEYS[3]: seq counter.
// ARGV[1]: maxSize (0 = unlimited), ARGV[2]: token, ARGV[3]: now (ms),
// ARGV[4]: processing slot TTL (ms).
// Returns -1 if at capacity, otherwise the new seq.
var zsetEnqueueScript = redis.NewScript(`
redis.call('ZREMRANGEBYSCORE', KEYS[2], '-inf', tonumber(ARGV[3]) - tonumber(ARGV[4]))

local maxSize = tonumber(ARGV[1])
if maxSize > 0 then
  local waiting = redis.call('ZCARD', KEYS[1])
  local processing = redis.call('ZCARD', KEYS[2])
  if waiting + processing >= maxSize then
    return -1
  end
end

local seq = redis.call('INCR', KEYS[3])
redis.call('ZADD', KEYS[1], seq, ARGV[2])
return seq
`)

// zsetAdmitScript is the sole admission gate, called by every WaitTurn poll
// iteration. It self-heals both crash directions with no background reaper:
// dead waiting entries (caller crashed before admission) are GC'd from the
// front of the queue whenever ANY caller polls, and stale processing entries
// (caller crashed after admission) are lazily expired by score. Admission
// requires BOTH rank < W (fairness/ordering) AND live processing count < W
// (hard concurrency cap) -- rank alone does not bound concurrency, since an
// admitted token leaves the waiting set immediately, letting the next batch
// satisfy rank < W before the prior batch has finished and called Leave.
// KEYS[1]: waiting ZSET, KEYS[2]: processing ZSET, KEYS[3]: this token's
// liveness/reverse-lookup key.
// ARGV[1]: token, ARGV[2]: W (admission window), ARGV[3]: now (ms),
// ARGV[4]: processing slot TTL (ms), ARGV[5]: wait lease TTL (ms),
// ARGV[6]: GC batch size, ARGV[7]: token key prefix, ARGV[8]: user key prefix.
// Returns {admitted (0/1), rank (-1 if unknown/already resolved)}.
var zsetAdmitScript = redis.NewScript(`
local token, W, now = ARGV[1], tonumber(ARGV[2]), tonumber(ARGV[3])
local procTTL, leaseTTL, gcBatch = tonumber(ARGV[4]), tonumber(ARGV[5]), tonumber(ARGV[6])

local front = redis.call('ZRANGE', KEYS[1], 0, gcBatch - 1)
for i = 1, #front do
  if redis.call('EXISTS', ARGV[7] .. front[i]) == 0 then
    redis.call('ZREM', KEYS[1], front[i])
  end
end

redis.call('ZREMRANGEBYSCORE', KEYS[2], '-inf', now - procTTL)

local rank = redis.call('ZRANK', KEYS[1], token)
if not rank then
  if redis.call('ZSCORE', KEYS[2], token) then
    return {1, -1}
  end
  return {0, -1}
end

if rank < W and redis.call('ZCARD', KEYS[2]) < W then
  redis.call('ZREM', KEYS[1], token)
  redis.call('ZADD', KEYS[2], now, token)
  return {1, rank}
end

redis.call('PEXPIRE', KEYS[3], leaseTTL)
local myUserID = redis.call('GET', KEYS[3])
if myUserID then
  redis.call('PEXPIRE', ARGV[8] .. myUserID, leaseTTL)
end
return {0, rank}
`)

// admissionGCBatchSize bounds how many front-of-queue waiting entries a
// single admission attempt inspects for liveness. Internal tuning constant,
// not operator-facing configuration.
const admissionGCBatchSize = 5

// nextPollInterval returns the adaptive delay before the next admission
// poll, based on how far from the front of the queue the caller currently
// is. Polling faster near the front keeps admission latency low without
// hammering Redis for callers who are still far back. rank < 0 means the
// caller's position is unknown (e.g. right after a transient error), so it
// backs off to the slowest tier rather than retrying immediately.
func nextPollInterval(rank int64, window int) time.Duration {
	switch {
	case rank < 0:
		return 2 * time.Second
	case rank < int64(window)*2:
		return 100 * time.Millisecond
	case rank < 100:
		return 300 * time.Millisecond
	case rank < 1000:
		return time.Second
	default:
		return 2 * time.Second
	}
}

// RedisZSetQueue is a Redis-backed FIFO queue using position-polling instead
// of in-process dispatcher signaling, making it safe to run across multiple
// API instances sharing one Redis (see Decision 26).
//
// Ordering/dedup/admission/crash-recovery all live in Redis:
//   - ZADD ticket:queue:v2:z <seq> <token>       -> enqueue, global FIFO order
//   - ZRANK ticket:queue:v2:z <token>             -> WaitTurn polls own rank
//   - ZREM z + ZADD processing <now> <token>      -> atomic admission (Lua)
//   - SET  ticket:queue:v2:user:{id}  NX PX       -> SETNX dedup with TTL
//   - SET  ticket:queue:v2:token:{t}  PX          -> reverse lookup + liveness lease
//
// No background goroutines are needed: WaitTurn's own poll loop handles
// giving up on ctx cancellation inline, and every admission attempt
// opportunistically GCs dead waiting entries and stale processing entries
// left behind by other callers -- cleanup piggybacks on whoever polls next,
// rather than requiring a dedicated reaper or a startup recovery sweep.
type RedisZSetQueue struct {
	rdb               *redis.Client
	maxSize           int
	admissionWindow   int
	waitLeaseTTL      time.Duration
	processingSlotTTL time.Duration

	waitZKey       string // "ticket:queue:v2:z"
	procZKey       string // "ticket:queue:v2:processing"
	seqKey         string // "ticket:queue:v2:seq"
	userFmt        string // "ticket:queue:v2:user:%s"
	tokenFmt       string // "ticket:queue:v2:token:%s"
	tokenKeyPrefix string // "ticket:queue:v2:token:"
	userKeyPrefix  string // "ticket:queue:v2:user:"

	ctx    context.Context
	cancel context.CancelFunc
}

// NewRedisZSetQueue creates a Redis-backed FIFO queue using ZSET
// position-polling. admissionWindow (W) is the max number of tokens allowed
// to be concurrently admitted (attempting a reservation) at once.
func NewRedisZSetQueue(
	rdb *redis.Client,
	maxSize int,
	admissionWindow int,
	waitLeaseTTL time.Duration,
	processingSlotTTL time.Duration,
) Queue {
	ctx, cancel := context.WithCancel(context.Background())
	return &RedisZSetQueue{ //nolint:gosec // G101: "token" in Redis key templates trips the credential heuristic; these are key names, not secrets
		rdb:               rdb,
		maxSize:           maxSize,
		admissionWindow:   admissionWindow,
		waitLeaseTTL:      waitLeaseTTL,
		processingSlotTTL: processingSlotTTL,
		waitZKey:          "ticket:queue:v2:z",
		procZKey:          "ticket:queue:v2:processing",
		seqKey:            "ticket:queue:v2:seq",
		userFmt:           "ticket:queue:v2:user:%s",
		tokenFmt:          "ticket:queue:v2:token:%s",
		tokenKeyPrefix:    "ticket:queue:v2:token:",
		userKeyPrefix:     "ticket:queue:v2:user:",
		ctx:               ctx,
		cancel:            cancel,
	}
}

// Enqueue adds userID to the waiting ZSET, scored by a global monotonic
// sequence number (FIFO order). Returns a token or an error.
func (q *RedisZSetQueue) Enqueue(ctx context.Context, userID string) (Token, error) {
	if q.ctx.Err() != nil {
		return "", appErr.ErrQueueClosed
	}

	token := Token(uuid.NewString())

	if userID != "" {
		//nolint:staticcheck // SA1019: SetNX's replacement (SetArgs{Mode:"NX"}) returns *StatusCmd+redis.Nil instead of *BoolCmd+bool; this sits in the admission dedup path (concurrency-sensitive), not worth changing error semantics for a cosmetic deprecation
		ok, err := q.rdb.SetNX(ctx, fmt.Sprintf(q.userFmt, userID), string(token), q.waitLeaseTTL).Result()
		if err != nil {
			return "", fmt.Errorf("queue: setnx user: %w", err)
		}
		if !ok {
			return "", appErr.ErrAlreadyInQueue
		}
	}

	// The reverse-lookup key doubles as the liveness lease checked by other
	// callers' admission attempts (see zsetAdmitScript's front-of-queue GC
	// step) -- it must exist even for anonymous callers (userID == ""), or
	// their waiting entry would look dead and be garbage-collected on sight.
	if err := q.rdb.Set(ctx, fmt.Sprintf(q.tokenFmt, token), userID, q.waitLeaseTTL).Err(); err != nil {
		q.rollbackKeys(userID, token)
		return "", fmt.Errorf("queue: set token: %w", err)
	}

	now := time.Now().UnixMilli()
	res, err := zsetEnqueueScript.Run(ctx, q.rdb,
		[]string{q.waitZKey, q.procZKey, q.seqKey},
		q.maxSize, string(token), now, q.processingSlotTTL.Milliseconds(),
	).Int64()
	if err != nil {
		q.rollbackKeys(userID, token)
		return "", fmt.Errorf("queue: enqueue: %w", err)
	}
	if res == -1 {
		q.rollbackKeys(userID, token)
		return "", appErr.ErrQueueFull
	}

	return token, nil
}

// rollbackKeys deletes the dedup + reverse-lookup keys created by Enqueue
// when a later step in the same call fails.
func (q *RedisZSetQueue) rollbackKeys(userID string, token Token) {
	ctx := context.Background()
	if userID != "" {
		q.rdb.Del(ctx, fmt.Sprintf(q.userFmt, userID))
	}
	q.rdb.Del(ctx, fmt.Sprintf(q.tokenFmt, token))
}

// WaitTurn polls the token's position until it is admitted (rank within the
// admission window and a processing slot is free), the caller's context is
// cancelled, or the queue is closed. Poll interval adapts to how far from
// the front the token currently is.
func (q *RedisZSetQueue) WaitTurn(ctx context.Context, token Token) error {
	var lastRank int64 = -1
	first := true

	for {
		select {
		case <-q.ctx.Done():
			return appErr.ErrQueueClosed
		case <-ctx.Done():
			q.releaseToken(token)
			return appErr.ErrQueueTimeout
		default:
		}

		if !first {
			timer := time.NewTimer(nextPollInterval(lastRank, q.admissionWindow))
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				q.releaseToken(token)
				return appErr.ErrQueueTimeout
			case <-q.ctx.Done():
				timer.Stop()
				return appErr.ErrQueueClosed
			}
		}
		first = false

		admitted, rank, err := q.tryAdmit(ctx, token)
		if err != nil {
			// Transient Redis error: keep polling. If ctx itself has expired
			// (rather than a one-off blip), the next loop iteration's
			// top-of-loop select catches it and cleans up.
			lastRank = -1
			continue
		}
		if admitted {
			return nil
		}
		if rank < 0 {
			return appErr.ErrQueueTimeout
		}
		lastRank = rank
	}
}

// tryAdmit runs the atomic admission check/attempt for token.
func (q *RedisZSetQueue) tryAdmit(ctx context.Context, token Token) (admitted bool, rank int64, err error) {
	res, err := zsetAdmitScript.Run(ctx, q.rdb,
		[]string{q.waitZKey, q.procZKey, fmt.Sprintf(q.tokenFmt, token)},
		string(token), q.admissionWindow, time.Now().UnixMilli(),
		q.processingSlotTTL.Milliseconds(), q.waitLeaseTTL.Milliseconds(),
		admissionGCBatchSize, q.tokenKeyPrefix, q.userKeyPrefix,
	).Int64Slice()
	if err != nil {
		return false, -1, err
	}
	return res[0] == 1, res[1], nil
}

// Leave removes token from both the waiting and processing sets and deletes
// its dedup + reverse-lookup keys. Idempotent: ZREM/DEL on an absent
// member/key are no-ops, so unlike the old dispatcher-based design, no
// doneOnce/mutex bookkeeping is needed to guard against double-release.
func (q *RedisZSetQueue) Leave(token Token) {
	q.releaseToken(token)
}

// releaseToken is the shared cleanup used by Leave (normal completion) and
// WaitTurn's ctx-cancellation path (giving up).
func (q *RedisZSetQueue) releaseToken(token Token) {
	ctx := context.Background()
	tokenKey := fmt.Sprintf(q.tokenFmt, token)
	userID, _ := q.rdb.Get(ctx, tokenKey).Result()

	pipe := q.rdb.Pipeline()
	pipe.ZRem(ctx, q.waitZKey, string(token))
	pipe.ZRem(ctx, q.procZKey, string(token))
	if userID != "" {
		pipe.Del(ctx, fmt.Sprintf(q.userFmt, userID))
	}
	pipe.Del(ctx, tokenKey)
	pipe.Exec(ctx) //nolint:errcheck // best-effort cleanup, mirrors old cleanupRedisKeys
}

// Close shuts down the queue. Every in-flight WaitTurn is an independent
// polling loop selecting on q.ctx.Done() -- not a shared in-process signal
// like the old dispatcher-based design -- so cancelling the context is
// sufficient and there is no dispatcher goroutine to wait for. main.go's
// shutdown ordering already drains in-flight HTTP requests before calling
// Close(), so in practice no WaitTurn call is still running when this fires.
func (q *RedisZSetQueue) Close() {
	q.cancel()
}
