// k6 queue-full scenario (R-05): measures how fast the API rejects requests
// when the reservation queue is saturated (429 latency) and how the
// server-side retries distribute over time.
//
// Requires: a seeded admin (loadtest/seed) and a small queue, e.g. the API
// started with QUEUE_SIZE=30.
//
//   BASE_URL=http://localhost:8080 \
//   ADMIN_EMAIL=admin@loadtest.test ADMIN_PASSWORD=AdminLoad123! \
//   k6 run loadtest/queue-full.js
import http from 'k6/http';
import { Counter, Trend } from 'k6/metrics';
import { BASE_URL, register, login, createActivity } from './utils.js';

const rejectLatency = new Trend('queue_reject_latency', true); // 429 only
const successLatency = new Trend('reserve_success_latency', true); // 201 only
const status201 = new Counter('res_201_created');
const status408 = new Counter('res_408_timeout');
const status429 = new Counter('res_429_rejected');
const status409 = new Counter('res_409_conflict');
const status5xx = new Counter('res_5xx');
const statusOther = new Counter('res_other');

export const options = {
  scenarios: {
    hammer: {
      executor: 'ramping-vus',
      startVUs: 0,
      stages: [
        { duration: '10s', target: 120 }, // ramp softens the bcrypt register burst
        { duration: '80s', target: 120 },
      ],
      gracefulRampDown: '5s',
      gracefulStop: '30s', // pre-R-05 rejects take ~20s; let them finish
    },
  },
  summaryTrendStats: ['avg', 'med', 'p(90)', 'p(95)', 'p(99)', 'max'],
};

const PASSWORD = 'LoadTest123!';

export function setup() {
  const adminToken = login(__ENV.ADMIN_EMAIL, __ENV.ADMIN_PASSWORD);
  if (!adminToken) throw new Error('admin login failed — run loadtest/seed against this DB first');
  const activity = createActivity(`queue-full-${Date.now()}`, 1000000, adminToken);
  if (!activity) throw new Error('create activity failed');
  return { activityId: activity.id, tierId: activity.tierId };
}

let token = null; // per-VU: each VU registers its own user once

export default function (data) {
  if (!token) {
    const email = `qf-${__VU}-${Date.now()}@loadtest.test`;
    register(email, PASSWORD);
    token = login(email, PASSWORD);
    if (!token) return;
  }

  const res = http.post(
    `${BASE_URL}/v1/reservations`,
    JSON.stringify({ activity_id: data.activityId, tier_id: data.tierId, quantity: 1 }),
    {
      headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${token}` },
      tags: { name: 'create_reservation' },
    },
  );

  if (res.status === 201) {
    status201.add(1);
    successLatency.add(res.timings.duration);
    // Cancel right away so this user can keep applying queue pressure
    // (an active reservation would block the next create with a 409).
    http.del(`${BASE_URL}/v1/reservations/${res.json('reservation_id')}`, null, {
      headers: { Authorization: `Bearer ${token}` },
      tags: { name: 'cancel_reservation' },
    });
  } else if (res.status === 429) {
    status429.add(1);
    rejectLatency.add(res.timings.duration);
  } else if (res.status === 408) {
    status408.add(1);
  } else if (res.status === 409) {
    status409.add(1);
  } else if (res.status >= 500) {
    status5xx.add(1);
  } else {
    statusOther.add(1);
  }
}
