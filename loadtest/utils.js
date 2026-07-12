import http from 'k6/http';

// BASE_URL accepts a comma-separated host list (e.g. for dual-replica runs:
// "http://localhost:8080,http://localhost:8081"). Iteration-phase requests
// spread VUs across hosts via baseURL(); BASE_URL stays the first (canonical)
// host for setup()-phase calls — cross-VU shared state such as the activity
// created in setup() must not depend on which replica handled it, but the
// setup traffic itself is pinned for determinism.
const HOSTS = (__ENV.BASE_URL || 'http://localhost:8080')
  .split(',')
  .map((s) => s.trim())
  .filter(Boolean);

export const BASE_URL = HOSTS[0];

// Host for the current VU. Must be evaluated per call, not at module init:
// __VU is 0 in the init/setup context (k6 assigns VU ids only inside
// iterations), so init-time evaluation would pin every VU to one host.
export function baseURL() {
  return __VU > 0 ? HOSTS[(__VU - 1) % HOSTS.length] : HOSTS[0];
}

const JSON_HEADERS = { 'Content-Type': 'application/json' };

function authHeaders(token) {
  return { 'Content-Type': 'application/json', Authorization: `Bearer ${token}` };
}

export function register(email, password) {
  return http.post(
    `${baseURL()}/v1/register`,
    JSON.stringify({ email, password }),
    { headers: JSON_HEADERS },
  );
}

// Returns JWT string on success, null otherwise.
export function login(email, password) {
  const res = http.post(
    `${baseURL()}/v1/login`,
    JSON.stringify({ email, password }),
    { headers: JSON_HEADERS },
  );
  if (res.status !== 200) return null;
  return res.json('token') || null;
}

// Returns { accessToken, refreshToken } on success, null otherwise (R-26).
export function loginFull(email, password) {
  const res = http.post(
    `${baseURL()}/v1/login`,
    JSON.stringify({ email, password }),
    { headers: JSON_HEADERS },
  );
  if (res.status !== 200) return null;
  const accessToken = res.json('access_token');
  const refreshToken = res.json('refresh_token');
  if (!accessToken || !refreshToken) return null;
  return { accessToken, refreshToken };
}

// Rotates a refresh token (R-26). Returns the raw k6 http response so callers
// can read status/timings/json('refresh_token') themselves -- unlike login(),
// callers need more than just the token on success (latency, and the new
// token to carry into the next iteration).
export function refresh(refreshToken) {
  return http.post(
    `${baseURL()}/v1/refresh`,
    JSON.stringify({ refresh_token: refreshToken }),
    { headers: JSON_HEADERS, tags: { name: 'refresh' } },
  );
}

// Returns { id, tierId } on success, null otherwise. totalTickets seeds the
// activity's single (default) tier — every tier-creating call accepts
// exactly one tier object, never an array (R-31).
export function createActivity(name, totalTickets, token) {
  const res = http.post(
    `${baseURL()}/v1/activities`,
    JSON.stringify({ name, tier: { name: 'General', total_tickets: totalTickets } }),
    { headers: authHeaders(token) },
  );
  if (res.status !== 201) return null;
  const id = res.json('id');
  const tiers = res.json('tiers');
  if (!id || !tiers || !tiers.length) return null;
  return { id, tierId: tiers[0].id };
}

// Returns reservation_id (UUID string) on success, null otherwise.
export function createReservation(activityId, tierId, token) {
  const res = http.post(
    `${baseURL()}/v1/reservations`,
    JSON.stringify({ activity_id: activityId, tier_id: tierId, quantity: 1 }),
    { headers: authHeaders(token), tags: { name: 'create_reservation' } },
  );
  if (res.status !== 201) return null;
  return res.json('reservation_id') || null;
}

export function confirmReservation(resId, token) {
  return http.post(
    `${baseURL()}/v1/reservations/${resId}/confirm`,
    null,
    { headers: { Authorization: `Bearer ${token}` } },
  );
}

export function cancelReservation(resId, token) {
  return http.del(
    `${baseURL()}/v1/reservations/${resId}`,
    null,
    { headers: { Authorization: `Bearer ${token}` }, tags: { name: 'cancel_reservation' } },
  );
}

export function getMe(token) {
  return http.get(`${baseURL()}/v1/users/me`, {
    headers: { Authorization: `Bearer ${token}` },
    tags: { name: 'get_me' },
  });
}
