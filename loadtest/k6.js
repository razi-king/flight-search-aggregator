// k6 load test: `k6 run loadtest/k6.js` (install k6 from https://k6.io).
// It ramps up to 50 virtual users who search a handful of popular routes.
// Because routes repeat, most requests should be cache hits — check
// cacheHitRate on /metrics afterwards.
import http from 'k6/http';
import { check, sleep } from 'k6';

const BASE = __ENV.BASE_URL || 'http://localhost:8080';
const ROUTES = [['BOM', 'DEL'], ['DEL', 'BLR'], ['BLR', 'MAA'], ['BOM', 'GOI'], ['DEL', 'DXB']];

export const options = {
  stages: [
    { duration: '20s', target: 50 }, // ramp up
    { duration: '40s', target: 50 }, // hold
    { duration: '10s', target: 0 },  // ramp down
  ],
  thresholds: {
    http_req_duration: ['p(95)<1500'], // 95% of searches under 1.5 s
    checks: ['rate>0.95'],
  },
};

// A date two weeks from today, as YYYY-MM-DD.
const date = new Date(Date.now() + 14 * 864e5).toISOString().slice(0, 10);

export default function () {
  const [from, to] = ROUTES[Math.floor(Math.random() * ROUTES.length)];
  // Each virtual user has its own fake IP so the per-IP rate limit is realistic.
  const res = http.get(`${BASE}/api/v1/search?from=${from}&to=${to}&date=${date}`, {
    headers: { 'X-Forwarded-For': `10.0.0.${__VU}` },
  });
  check(res, { 'status is 200 or 429': (r) => r.status === 200 || r.status === 429 });
  sleep(1);
}
