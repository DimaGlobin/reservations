import http from 'k6/http';
import { check } from 'k6';

const BASE = __ENV.BASE_URL || 'http://app:8000';
const JSON_HDR = { headers: { 'Content-Type': 'application/json' } };

// Open model (arrival-rate): RPS не падает, когда сервис тормозит → хвост не маскируется.
const PROFILES = {
  baseline: {
    executor: 'constant-arrival-rate',
    rate: 20, timeUnit: '1s', duration: '24h',
    preAllocatedVUs: 20, maxVUs: 200,
  },
  // TODO(B, трек В): пики ×5, подобрать stages под сценарий защиты №2
  aggressive: {
    executor: 'ramping-arrival-rate',
    startRate: 20, timeUnit: '1s',
    preAllocatedVUs: 50, maxVUs: 1000,
    stages: [
      { target: 100, duration: '30s' },
      { target: 100, duration: '5m' },
      { target: 20, duration: '30s' },
    ],
  },
};

export const options = { scenarios: { main: PROFILES[__ENV.PROFILE || 'baseline'] } };

const rnd = (n) => Math.floor(Math.random() * n);
const day = () => new Date(Date.now() + (1 + rnd(365)) * 86400e3).toISOString().slice(0, 10);

export default function () {
  const resource = 1 + rnd(5);

  if (Math.random() < 0.7) {
    const r = http.get(`${BASE}/resources/${resource}/availability?date=${day()}`, { tags: { name: 'availability' } });
    check(r, { 'availability 200': (x) => x.status === 200 });
    return;
  }

  // Общий слот даёт предсказуемые конфликты бронирования.
  const hot = Math.random() < 0.1;
  const start = hot ? '2030-01-01T10:00:00Z' : `${day()}T${String(9 + rnd(8)).padStart(2, '0')}:00:00Z`;
  const end = new Date(Date.parse(start) + 3600e3).toISOString();
  const r = http.post(`${BASE}/reservations`,
    JSON.stringify({ resource_id: hot ? 1 : resource, start, end, customer: `user-${rnd(1000)}` }),
    { ...JSON_HDR, tags: { name: 'create' } });
  check(r, { 'create 201/409': (x) => x.status === 201 || x.status === 409 });

  // Отменяем большинство броней, чтобы случайные слоты не исчерпались.
  if (r.status === 201 && !hot && Math.random() < 0.9) {
    http.del(`${BASE}/reservations/${r.json('id')}`, null, { tags: { name: 'cancel' } });
  }
}
