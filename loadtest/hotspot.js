/**
 * Single-activity hot-row scenario — every reservation targets ONE activity,
 * so every create/cancel serializes on the same ticket_stock row.
 *
 * Unlike load.js, users are pre-registered and logged in inside setup(), so
 * bcrypt cost never pollutes the measurement window; iterations exercise only
 * the reservation path.
 *
 * Modes (MODE env var):
 *   churn (default) — POOL users loop reserve→cancel forever. Sustained
 *       hot-row UPDATE pressure with stock never exhausted; used for the
 *       COUNT(*)-vs-counter availability-check comparison (R-16 closure).
 *       If a cancel is ever lost, that user 409s until RESERVATION_TTL
 *       expires the orphan — self-healing, shows up as a 409 blip at most.
 *   sellout — small-stock activity, each user tries exactly once to
 *       reserve-and-hold. After stock runs out every remaining attempt must
 *       terminate with a clean 409 (no hangs, no 5xx). Used for the Phase 2
 *       oversell=0 / starvation=0 acceptance; verify afterwards in SQL that
 *       ticket_stock counters equal the actual reservation row counts.
 *   spike — open-model arrival flood: RATE new users/s for SPIKE_DURATION
 *       (total arrivals = RATE × SPIKE_DURATION), each trying exactly once,
 *       against unchanged production queue/timeout settings. Most arrivals
 *       are EXPECTED to get fast clean rejections (429 queue-full / 409 sold
 *       out / 408 queue-timeout) — the acceptance is 201 == stock exactly,
 *       zero 5xx, zero hung, and the backpressure staying bounded.
 *       Requires TOKENS_FILE with ≥ total-arrivals distinct users.
 *
 * Env vars:
 *   BASE_URL        single host or comma-separated replica list
 *   ADMIN_EMAIL     (default: admin@loadtest.test)
 *   ADMIN_PASSWORD  (default: AdminLoad123!)
 *   MODE            churn | sellout | spike    (default: churn)
 *   POOL            pre-registered users        (default: churn 50, sellout 400)
 *   TOTAL_TICKETS   activity stock              (default: churn 100000, sellout 200)
 *   DURATION        churn hold time             (default: 2m)
 *   VUS             sellout concurrency override (default: min(POOL, 100));
 *                   set VUS=POOL for a genuine POOL-way simultaneous burst
 *   TOKENS_FILE     JSON array of pre-minted access tokens; skips the
 *                   per-user register+login loop in setup() (mandatory for
 *                   spike, recommended for sellout POOL ≥ 1000 — 30k bcrypt
 *                   rounds would blow both setupTimeout and the JWT window)
 *   RATE            spike arrivals per second   (default: 400)
 *   SPIKE_DURATION  spike window                (default: 75s)
 *   PRE_VUS/MAX_VUS spike VU pool               (default: 2500/4500)
 *   ACTIVITY_ID     use this existing activity instead of creating one —
 *                   for runs that pre-populate rows against the activity
 *                   before measuring (e.g. R-16's 15k-active-row regime)
 *   TIER_ID         tier to reserve against when ACTIVITY_ID is set
 *                   (required together with ACTIVITY_ID; ignored otherwise)
 *
 * Run examples:
 *   k6 run loadtest/hotspot.js
 *   MODE=sellout BASE_URL=http://localhost:8080,http://localhost:8081 \
 *     k6 run loadtest/hotspot.js
 * (the script's thresholds are always-true display hooks — they cannot fail)
 */
import { sleep } from 'k6';
import http from 'k6/http';
import { Counter } from 'k6/metrics';
import { SharedArray } from 'k6/data';
import exec from 'k6/execution';
import { baseURL, login, createActivity, register, createReservation, cancelReservation } from './utils.js';

const MODE = __ENV.MODE || 'churn';
const POOL = Number(__ENV.POOL) || (MODE === 'sellout' ? 400 : 50);
const TOTAL_TICKETS = Number(__ENV.TOTAL_TICKETS) || (MODE === 'sellout' ? 200 : 100000);
const DURATION = __ENV.DURATION || '2m';

// Pre-minted tokens must live in a SharedArray (single copy across VUs);
// returning a 30k-token array from setup() would be re-serialized into every
// VU's JS runtime and multiply memory by the VU count.
const TOKENS_FILE = __ENV.TOKENS_FILE || '';
const sharedTokens = TOKENS_FILE
  ? new SharedArray('tokens', () => JSON.parse(open(TOKENS_FILE)))
  : null;

// Terminal outcome of each reserve attempt, labeled by HTTP status. The
// starvation check is "every attempt lands in exactly one of these buckets
// and the iteration count adds up" — a starved waiter would either hang the
// iteration or surface as status 0/timeout.
const reserveOutcome = new Counter('reserve_outcome');

export const options = {
  setupTimeout: '5m',
  // Always-true thresholds: k6 only breaks sub-metrics out in the end-of-run
  // summary when something references them, and these runs are read off the
  // summary. Nothing here can fail a run.
  thresholds: {
    'http_req_duration{name:create_reservation}': ['p(95)>=0'],
    'http_req_duration{name:cancel_reservation}': ['p(95)>=0'],
    'reserve_outcome{status:201}': ['count>=0'],
    'reserve_outcome{status:409}': ['count>=0'],
    'reserve_outcome{status:429}': ['count>=0'],
    'reserve_outcome{status:408}': ['count>=0'],
    'reserve_outcome{status:500}': ['count>=0'],
    'reserve_outcome{status:0}': ['count>=0'],
  },
  scenarios:
    MODE === 'sellout'
      ? {
          sellout: {
            executor: 'shared-iterations',
            // VUS=POOL turns the run into a genuine POOL-way simultaneous
            // burst (every user in flight at once, parked in the admission
            // queue); the default keeps the historical 100-VU cap.
            vus: Number(__ENV.VUS) || Math.min(POOL, 100),
            iterations: POOL,
            maxDuration: '5m',
            exec: 'sellout',
          },
        }
      : MODE === 'spike'
        ? {
            spike: {
              // Open model: arrivals keep coming at RATE/s no matter how
              // slow responses get — the honest shape of a sale-opening
              // flood. Iterations are dropped (dropped_iterations > 0) only
              // if MAX_VUS is exhausted; a clean run must show zero drops.
              executor: 'constant-arrival-rate',
              rate: Number(__ENV.RATE) || 400,
              timeUnit: '1s',
              duration: __ENV.SPIKE_DURATION || '75s',
              preAllocatedVUs: Number(__ENV.PRE_VUS) || 2500,
              maxVUs: Number(__ENV.MAX_VUS) || 4500,
              exec: 'sellout',
            },
          }
        : {
            churn: {
              executor: 'constant-vus',
              vus: POOL,
              duration: DURATION,
              exec: 'churn',
            },
          },
};

export function setup() {
  const adminEmail = __ENV.ADMIN_EMAIL || 'admin@loadtest.test';
  const adminPassword = __ENV.ADMIN_PASSWORD || 'AdminLoad123!';

  const adminToken = login(adminEmail, adminPassword);
  if (!adminToken) {
    throw new Error(`Admin login failed for ${adminEmail}`);
  }

  let activityId = Number(__ENV.ACTIVITY_ID) || 0;
  let tierId = Number(__ENV.TIER_ID) || 0;
  if (!activityId) {
    const activity = createActivity(`Hotspot ${MODE} ${Date.now()}`, TOTAL_TICKETS, adminToken);
    if (!activity) {
      throw new Error('Failed to create hotspot activity in setup()');
    }
    activityId = activity.id;
    tierId = activity.tierId;
  }
  if (!tierId) {
    throw new Error('TIER_ID is required when ACTIVITY_ID is set');
  }

  // With TOKENS_FILE the users already exist and are "logged in" — skip the
  // register+login loop entirely (it is the setup bottleneck at POOL ≥ 1000).
  const tokens = [];
  if (!sharedTokens) {
    const stamp = Date.now();
    const password = 'TestPass123!';
    for (let i = 0; i < POOL; i++) {
      const email = `hot-${stamp}-${i}@test.invalid`;
      const reg = register(email, password);
      if (reg.status !== 201) {
        throw new Error(`setup register failed (${reg.status}) for ${email}`);
      }
      const token = login(email, password);
      if (!token) {
        throw new Error(`setup login failed for ${email}`);
      }
      tokens.push(token);
    }
  }

  return { activityId, tierId, tokens };
}

// ── churn: reserve→cancel loop, stock never exhausted ────────────────────────

export function churn(data) {
  const token = data.tokens[(__VU - 1) % data.tokens.length];

  const resId = createReservation(data.activityId, data.tierId, token);
  if (!resId) {
    // Lost-cancel orphan (this user already holds an active reservation) —
    // wait out a slice of RESERVATION_TTL instead of hammering 409s.
    sleep(1);
    return;
  }
  cancelReservation(resId, token);
}

// ── sellout: reserve-and-hold exactly once per pooled user ───────────────────

export function sellout(data) {
  // iterationInTest is a unique 0..N-1 index in both shared-iterations and
  // arrival-rate executors, giving each pooled user exactly one attempt
  // regardless of which VU runs it.
  const pool = sharedTokens || data.tokens;
  const token = pool[exec.scenario.iterationInTest % pool.length];

  const res = createReservationRaw(data.activityId, data.tierId, token);
  reserveOutcome.add(1, { status: String(res.status) });
}

// The util helper collapses non-201 to null; the sellout acceptance needs the
// raw status to bucket outcomes, so it posts directly.
function createReservationRaw(activityId, tierId, token) {
  return http.post(
    `${baseURL()}/v1/reservations`,
    JSON.stringify({ activity_id: activityId, tier_id: tierId, quantity: 1 }),
    {
      headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${token}` },
      tags: { name: 'create_reservation' },
      // Outlive the server's REQUEST_TIMEOUT so a slow 408 comes back as a
      // real status instead of racing k6's default 60s into a status-0.
      timeout: '90s',
    },
  );
}
