// k6 refresh-token scenario (R-26): throughput/latency/DB-load characterization
// for POST /v1/refresh. There is no "before" build to compare against here --
// unlike status-cache.js's R-15 comparison, /v1/refresh is a brand-new
// endpoint, not an optimization of an existing one. This script instead
// answers a narrower question: what does the endpoint itself cost, standalone,
// under paced and burst load, and does 15m-access-TTL-driven refresh traffic
// pose any throughput/latency/error-rate risk.
//
// Each iteration rotates the VU's current refresh token and must carry the
// *new* token into the next iteration -- presenting an already-rotated token
// is treated as reuse (401, and revokes the whole session), so this script
// cannot reuse the same token across iterations the way status-cache.js
// reuses the same (never-consumed) JWT across GetMe calls.
//
//   # paced (default): 50 VUs, 5m, sleep(0.1) -- demand-bound steady state
//   BASE_URL=http://localhost:8080 k6 run loadtest/refresh.js
//
//   # burst: no think-time, driven to the throughput ceiling
//   VUS=200 DURATION=30s SLEEP=0 BASE_URL=http://localhost:8080 k6 run loadtest/refresh.js
import { check, sleep } from 'k6';
import { Counter, Trend } from 'k6/metrics';
import { register, loginFull, refresh } from './utils.js';

const VUS = Number(__ENV.VUS) || 50;
const DURATION = __ENV.DURATION || '5m';
const SLEEP = Number(__ENV.SLEEP) !== undefined ? Number(__ENV.SLEEP) : 0.1;

const refreshLatency = new Trend('refresh_latency', true);
const refresh200 = new Counter('refresh_200_ok');
const refreshOther = new Counter('refresh_other');

export const options = {
  scenarios: {
    refresh: {
      executor: 'constant-vus',
      vus: VUS,
      duration: DURATION,
    },
  },
  summaryTrendStats: ['avg', 'med', 'p(90)', 'p(95)', 'p(99)', 'max'],
  thresholds: {
    http_req_failed: ['rate<0.01'],
  },
};

const PASSWORD = 'LoadTest123!';

export function setup() {
  const refreshTokens = [];
  for (let i = 0; i < VUS; i++) {
    const email = `refresh-${i}-${Date.now()}@loadtest.test`;
    register(email, PASSWORD);
    const tokens = loginFull(email, PASSWORD);
    if (!tokens) throw new Error(`setup: login failed for VU ${i}`);
    refreshTokens.push(tokens.refreshToken);
  }
  return { refreshTokens };
}

// Per-VU mutable state carrying the current refresh token forward across
// iterations. k6 gives each VU its own JS context, so a module-level `let`
// mutated only inside this VU's own iterations behaves as VU-local state.
let currentToken = null;

export default function (data) {
  if (currentToken === null) {
    currentToken = data.refreshTokens[__VU - 1];
  }

  const res = refresh(currentToken);

  if (res.status === 200) {
    refresh200.add(1);
    refreshLatency.add(res.timings.duration);
    currentToken = res.json('refresh_token');
  } else {
    refreshOther.add(1);
    // On any rejection, this VU's token chain is dead (reuse-detection would
    // otherwise permanently poison every later iteration with a guaranteed
    // 401) -- re-login to get a fresh chain rather than stalling the VU for
    // the rest of the run.
    const email = `refresh-recover-${__VU}-${Date.now()}@loadtest.test`;
    register(email, PASSWORD);
    const tokens = loginFull(email, PASSWORD);
    currentToken = tokens ? tokens.refreshToken : null;
  }
  check(res, { 'refresh 200': (r) => r.status === 200 });

  if (SLEEP > 0) sleep(SLEEP);
}
