/**
 * Load test — two concurrent scenarios, ~5 minutes.
 *
 * Scenarios:
 *   browse           — 1000 constant VUs browsing activity listings (read-heavy)
 *   reservation_flow — ramp 0→333→333→0 VUs running the full reservation flow (write-heavy)
 *
 * Thresholds:
 *   browse p95 < 300 ms, reservation_flow p95 < 1 000 ms, error rate < 5 %
 *
 * Required env vars:
 *   BASE_URL        (default: http://localhost:8080)
 *   ADMIN_EMAIL     (default: admin@loadtest.test)
 *   ADMIN_PASSWORD  (default: AdminLoad123!)
 *
 * Run:
 *   k6 run loadtest/load.js
 */
import { check, sleep } from 'k6';
import http from 'k6/http';
import { BASE_URL, login, createActivity, register, createReservation, confirmReservation } from './utils.js';

export const options = {
  scenarios: {
    browse: {
      executor: 'constant-vus',
      vus: 1000,
      duration: '5m',
      exec: 'browseActivities',
    },
    reservation_flow: {
      executor: 'ramping-vus',
      startVUs: 0,
      stages: [
        { duration: '1m', target: 333 },  // ramp up
        { duration: '3m', target: 333 },  // hold
        { duration: '1m', target: 0 },    // ramp down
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

  // 500 tickets: enough that the load test won't exhaust them.
  const id = createActivity('Load Test Event', 17000, token);
  if (!id) {
    throw new Error('Failed to create activity in setup()');
  }

  // Fetch the first page to grab an id for detail requests.
  const res = http.get(`${BASE_URL}/v1/activities`);
  let browsId = id;
  if (res.status === 200) {
    const body = res.json();
    if (body && body.activities && body.activities.length > 0) {
      browsId = body.activities[0].id;
    }
  }

  return { activityId: id, firstActivityId: browsId };
}

// ── browse scenario ──────────────────────────────────────────────────────────

export function browseActivities(data) {
  const list = http.get(`${BASE_URL}/v1/activities`);
  check(list, { 'list activities 200': (r) => r.status === 200 });

  const detail = http.get(`${BASE_URL}/v1/activities/${data.firstActivityId}`);
  check(detail, { 'get activity 200': (r) => r.status === 200 });

  sleep(0.3);
}

// ── reservation_flow scenario ────────────────────────────────────────────────

export function reservationFlow(data) {
  const email = `load-${__VU}-${__ITER}-${Date.now()}@test.invalid`;
  const password = 'TestPass123!';

  const regRes = register(email, password);
  if (!check(regRes, { 'register 200': (r) => r.status === 200 })) {
    sleep(1);
    return;
  }

  const token = login(email, password);
  if (!token) {
    sleep(1);
    return;
  }

  const resId = createReservation(data.activityId, token);
  if (!resId) {
    // 409 Conflict (sold out or duplicate) is expected under load — not an error.
    sleep(1);
    return;
  }

  const confirmRes = confirmReservation(resId, token);
  check(confirmRes, { 'confirm 200': (r) => r.status === 200 });

  sleep(1);
}
