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

// Returns activity id (number) on success, null otherwise.
export function createActivity(name, totalTickets, token) {
  const res = http.post(
    `${baseURL()}/v1/activities`,
    JSON.stringify({ name, total_tickets: totalTickets }),
    { headers: authHeaders(token) },
  );
  if (res.status !== 201) return null;
  return res.json('id') || null;
}

// Returns reservation_id (UUID string) on success, null otherwise.
export function createReservation(activityId, token) {
  const res = http.post(
    `${baseURL()}/v1/reservations`,
    JSON.stringify({ activity_id: activityId }),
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
