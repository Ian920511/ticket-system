// k6 status-cache scenario (R-15): steady-state throughput/DB-load comparison
// for GET /v1/users/me, the endpoint RequireActive's user-status cache sits
// in front of. GetMe touches only the reservations/orders tables, so the
// only `users` table access per request is RequireActive's own status
// lookup — this isolates the cache's effect cleanly.
//
// Unlike the other scripts here, no ADMIN_EMAIL/ADMIN_PASSWORD or activity
// fixture is needed — GetMe never touches an activity. All VUs are
// registered and logged in once, up front, inside setup() (which k6 runs
// once, single-threaded) rather than lazily per-VU, so the measured window
// doesn't include bcrypt register/login cost and no ramp is needed to
// soften a registration burst.
//
//   BASE_URL=http://localhost:8080 k6 run loadtest/status-cache.js
import { check, sleep } from 'k6';
import { Counter, Trend } from 'k6/metrics';
import { register, login, getMe } from './utils.js';

const VUS = 100;

const okLatency = new Trend('get_me_latency', true);
const status200 = new Counter('me_200_ok');
const statusOther = new Counter('me_other');

export const options = {
  scenarios: {
    steady: {
      executor: 'constant-vus',
      vus: VUS,
      duration: '5m', // 10x the 30s default AUTH_STATUS_CACHE_TTL: several full cache cycles
    },
  },
  summaryTrendStats: ['avg', 'med', 'p(90)', 'p(95)', 'p(99)', 'max'],
  thresholds: {
    http_req_failed: ['rate<0.01'],
  },
};

const PASSWORD = 'LoadTest123!';

export function setup() {
  const tokens = [];
  for (let i = 0; i < VUS; i++) {
    const email = `sc-${i}-${Date.now()}@loadtest.test`;
    register(email, PASSWORD);
    const token = login(email, PASSWORD);
    if (!token) throw new Error(`setup: login failed for VU ${i}`);
    tokens.push(token);
  }
  return { tokens };
}

export default function (data) {
  const token = data.tokens[__VU - 1];
  const res = getMe(token);

  if (res.status === 200) {
    status200.add(1);
    okLatency.add(res.timings.duration);
  } else {
    statusOther.add(1);
  }
  check(res, { 'get me 200': (r) => r.status === 200 });

  sleep(0.1);
}
