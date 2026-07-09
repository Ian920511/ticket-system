import http from 'k6/http';

export const BASE_URL = __ENV.BASE_URL || 'http://localhost:8080';

const JSON_HEADERS = { 'Content-Type': 'application/json' };

function authHeaders(token) {
  return { 'Content-Type': 'application/json', Authorization: `Bearer ${token}` };
}

export function register(email, password) {
  return http.post(
    `${BASE_URL}/v1/register`,
    JSON.stringify({ email, password }),
    { headers: JSON_HEADERS },
  );
}

// Returns JWT string on success, null otherwise.
export function login(email, password) {
  const res = http.post(
    `${BASE_URL}/v1/login`,
    JSON.stringify({ email, password }),
    { headers: JSON_HEADERS },
  );
  if (res.status !== 200) return null;
  return res.json('token') || null;
}

// Returns activity id (number) on success, null otherwise.
export function createActivity(name, totalTickets, token) {
  const res = http.post(
    `${BASE_URL}/v1/activities`,
    JSON.stringify({ name, total_tickets: totalTickets }),
    { headers: authHeaders(token) },
  );
  if (res.status !== 201) return null;
  return res.json('id') || null;
}

// Returns reservation_id (UUID string) on success, null otherwise.
export function createReservation(activityId, token) {
  const res = http.post(
    `${BASE_URL}/v1/reservations`,
    JSON.stringify({ activity_id: activityId }),
    { headers: authHeaders(token) },
  );
  if (res.status !== 201) return null;
  return res.json('reservation_id') || null;
}

export function confirmReservation(resId, token) {
  return http.post(
    `${BASE_URL}/v1/reservations/${resId}/confirm`,
    null,
    { headers: { Authorization: `Bearer ${token}` } },
  );
}

export function getMe(token) {
  return http.get(`${BASE_URL}/v1/users/me`, {
    headers: { Authorization: `Bearer ${token}` },
    tags: { name: 'get_me' },
  });
}
