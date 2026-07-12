/**
 * Smoke test — 1 VU, 30 s.
 *
 * Exercises all key endpoints and the full reservation flow at minimal load.
 * Fails if p95 latency exceeds 500 ms or error rate exceeds 1%.
 *
 * Required env vars:
 *   BASE_URL        (default: http://localhost:8080)
 *   ADMIN_EMAIL     (default: admin@loadtest.test)
 *   ADMIN_PASSWORD  (default: AdminLoad123!)
 *
 * Run:
 *   k6 run loadtest/smoke.js
 */
import { check, sleep } from 'k6';
import http from 'k6/http';
import { BASE_URL, login, createActivity, register, createReservation, confirmReservation } from './utils.js';

export const options = {
  vus: 1,
  duration: '30s',
  thresholds: {
    http_req_duration: ['p(95)<500'],
    http_req_failed: ['rate<0.01'],
  },
};

export function setup() {
  const adminEmail = __ENV.ADMIN_EMAIL || 'admin@loadtest.test';
  const adminPassword = __ENV.ADMIN_PASSWORD || 'AdminLoad123!';

  const token = login(adminEmail, adminPassword);
  if (!token) {
    throw new Error(`Admin login failed for ${adminEmail}`);
  }

  const activity = createActivity('Smoke Test Event', 100, token);
  if (!activity) {
    throw new Error('Failed to create activity in setup()');
  }

  return { activityId: activity.id, tierId: activity.tierId };
}

export default function (data) {
  // ── Health endpoints ────────────────────────────────────────────────────────
  const healthz = http.get(`${BASE_URL}/healthz`);
  check(healthz, { 'healthz 200': (r) => r.status === 200 });

  const readyz = http.get(`${BASE_URL}/readyz`);
  check(readyz, { 'readyz 200': (r) => r.status === 200 });

  // ── Public activity listing ─────────────────────────────────────────────────
  const list = http.get(`${BASE_URL}/v1/activities`);
  check(list, { 'list activities 200': (r) => r.status === 200 });

  // ── Full reservation flow ───────────────────────────────────────────────────
  const email = `smoke-${__VU}-${__ITER}-${Date.now()}@test.invalid`;
  const password = 'TestPass123!';

  const regRes = register(email, password);
  check(regRes, { 'register 201': (r) => r.status === 201 });

  const token = login(email, password);
  check({ ok: token !== null }, { 'login succeeds': (v) => v.ok });

  if (token) {
    const resId = createReservation(data.activityId, data.tierId, token);
    check({ ok: resId !== null }, { 'create reservation 201': (v) => v.ok });

    if (resId) {
      const confirmRes = confirmReservation(resId, token);
      check(confirmRes, { 'confirm reservation 200': (r) => r.status === 200 });
    }
  }

  sleep(1);
}
