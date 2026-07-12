/**
 * Load test — two concurrent scenarios, ~5 minutes.
 *
 * Scenarios:
 *   browse           — BROWSE_VUS constant VUs browsing activity listings (read-heavy)
 *   reservation_flow — ramp 0→RESERVATION_VUS→RESERVATION_VUS→0 running the full
 *                      reservation flow (write-heavy)
 *
 * VU counts default to a light local sanity-check load. Override via env vars to
 * reproduce the pool-saturation scenario in experiments.md's DB Connection Pool
 * Sizing experiment (R-18).
 *
 * Thresholds:
 *   browse p95 < 300 ms, reservation_flow p95 < 1 000 ms, error rate < 5 %
 *   (at pool-saturation scale these are expected to fail for undersized pools —
 *   that's the phenomenon under measurement, not a broken script)
 *
 * Required env vars:
 *   BASE_URL        (default: http://localhost:8080)
 *   ADMIN_EMAIL     (default: admin@loadtest.test)
 *   ADMIN_PASSWORD  (default: AdminLoad123!)
 *
 * Optional env vars:
 *   BROWSE_VUS       constant VUs for the browse scenario   (default: 30)
 *   RESERVATION_VUS  peak ramp target for reservation_flow  (default: 10)
 *   TOTAL_TICKETS    stock of the activity created in setup (default: 17000)
 *
 * BASE_URL also accepts a comma-separated host list to spread VUs across
 * replicas (e.g. "http://localhost:8080,http://localhost:8081" for the
 * dual-replica acceptance run — see docker-compose.dual.yml).
 *
 * Run (default light load):
 *   k6 run loadtest/load.js
 *
 * Run (reproduce the 1,333-VU pool-saturation scenario):
 *   BROWSE_VUS=1000 RESERVATION_VUS=333 k6 run loadtest/load.js
 */
import { check, sleep } from 'k6';
import http from 'k6/http';
import { BASE_URL, baseURL, login, createActivity, register, createReservation, confirmReservation, getMe } from './utils.js';

const BROWSE_VUS = Number(__ENV.BROWSE_VUS) || 30;
const RESERVATION_VUS = Number(__ENV.RESERVATION_VUS) || 10;
const TOTAL_TICKETS = Number(__ENV.TOTAL_TICKETS) || 17000;

export const options = {
  scenarios: {
    browse: {
      executor: 'constant-vus',
      vus: BROWSE_VUS,
      duration: '5m',
      exec: 'browseActivities',
    },
    reservation_flow: {
      executor: 'ramping-vus',
      startVUs: 0,
      stages: [
        { duration: '1m', target: RESERVATION_VUS },  // ramp up
        { duration: '3m', target: RESERVATION_VUS },  // hold
        { duration: '1m', target: 0 },                  // ramp down
      ],
      exec: 'reservationFlow',
    },
  },
  thresholds: {
    'http_req_duration{scenario:browse}': ['p(95)<300'],
    'http_req_duration{scenario:reservation_flow}': ['p(95)<1000'],
    http_req_failed: ['rate<0.05'],
  },
};

// Shared state populated by setup().
let activityId;
let firstActivityId;

export function setup() {
  const adminEmail = __ENV.ADMIN_EMAIL || 'admin@loadtest.test';
  const adminPassword = __ENV.ADMIN_PASSWORD || 'AdminLoad123!';

  const token = login(adminEmail, adminPassword);
  if (!token) {
    throw new Error(`Admin login failed for ${adminEmail}`);
  }

  // Default 17,000 tickets: enough that the load test won't exhaust them.
  const activity = createActivity('Load Test Event', TOTAL_TICKETS, token);
  if (!activity) {
    throw new Error('Failed to create activity in setup()');
  }

  // Fetch the first page to grab an id for detail requests.
  const res = http.get(`${BASE_URL}/v1/activities`);
  let browsId = activity.id;
  if (res.status === 200) {
    const body = res.json();
    if (body && body.activities && body.activities.length > 0) {
      browsId = body.activities[0].id;
    }
  }

  return { activityId: activity.id, tierId: activity.tierId, firstActivityId: browsId };
}

// ── browse scenario ──────────────────────────────────────────────────────────

export function browseActivities(data) {
  const list = http.get(`${baseURL()}/v1/activities`);
  check(list, { 'list activities 200': (r) => r.status === 200 });

  const detail = http.get(`${baseURL()}/v1/activities/${data.firstActivityId}`);
  check(detail, { 'get activity 200': (r) => r.status === 200 });

  sleep(0.3);
}

// ── reservation_flow scenario ────────────────────────────────────────────────

export function reservationFlow(data) {
  const email = `load-${__VU}-${__ITER}-${Date.now()}@test.invalid`;
  const password = 'TestPass123!';

  const regRes = register(email, password);
  if (!check(regRes, { 'register 201': (r) => r.status === 201 })) {
    sleep(1);
    return;
  }

  const token = login(email, password);
  if (!token) {
    sleep(1);
    return;
  }

  const resId = createReservation(data.activityId, data.tierId, token);
  if (!resId) {
    // 409 Conflict (sold out or duplicate) is expected under load — not an error.
    sleep(1);
    return;
  }

  const meRes = getMe(token);
  check(meRes, { 'get_me 200': (r) => r.status === 200 });

  const confirmRes = confirmReservation(resId, token);
  check(confirmRes, { 'confirm 200': (r) => r.status === 200 });

  sleep(1);
}
