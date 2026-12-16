import http from 'k6/http';
import { check } from 'k6';
import exec from 'k6/execution';
import { Counter } from 'k6/metrics';

const BASE = __ENV.BASE_URL || 'http://app:8000';
const BASELINE_RPS = positiveInt('BASELINE_RPS', 20);
const PEAK_RPS = positiveInt('AGGRESSIVE_RPS', 5 * BASELINE_RPS);
const MAX_VUS = positiveInt('AGGRESSIVE_MAX_VUS', 1000);
const RAMP = __ENV.AGGRESSIVE_RAMP || '30s';

const PROFILES = {
  baseline: {
    executor: 'constant-arrival-rate',
    rate: BASELINE_RPS, timeUnit: '1s', duration: __ENV.BASELINE_DURATION || '24h',
    preAllocatedVUs: BASELINE_RPS, maxVUs: Math.max(200, 2 * BASELINE_RPS),
  },
  aggressive: {
    executor: 'ramping-arrival-rate',
    startRate: BASELINE_RPS, timeUnit: '1s',
    preAllocatedVUs: Math.min(2 * PEAK_RPS, MAX_VUS), maxVUs: MAX_VUS,
    stages: [
      { target: PEAK_RPS, duration: RAMP },
      { target: PEAK_RPS, duration: __ENV.AGGRESSIVE_HOLD || '5m' },
      { target: BASELINE_RPS, duration: RAMP },
    ],
  },
};

const PROFILE = __ENV.PROFILE || 'baseline';
if (!Object.prototype.hasOwnProperty.call(PROFILES, PROFILE)) {
  throw new Error(`Unknown PROFILE: ${PROFILE}`);
}
export const options = { scenarios: { main: PROFILES[PROFILE] } };

const availabilityRequests = new Counter('availability_requests');
const createRequests = new Counter('create_requests');
const cancelRequests = new Counter('cancel_requests');
const createStatuses = http.expectedStatuses(201, 409);

// В каждой итерации один запрос. Создание для отмены и сама отмена попадают в один VU.
const MIX = ['availability', 'bookToCancel', 'availability', 'availability', 'cancel',
  'availability', 'availability', 'create', 'availability', 'availability'];
let reservationToCancel;

const HOUR = 3600e3;
const DAY = 24 * HOUR;
const SLOT = 5 * 60e3;
const SLOTS_PER_DAY = 9 * HOUR / SLOT;
const RESOURCE_COUNT = 5;

const rnd = (n) => Math.floor(Math.random() * n);

function positiveInt(name, fallback) {
  const value = Number(__ENV[name] || fallback);
  if (!Number.isSafeInteger(value) || value <= 0) {
    throw new Error(`${name} must be a positive integer`);
  }
  return value;
}

export function setup() {
  const today = Math.floor(Date.now() / DAY) * DAY;
  return { hotStart: today + DAY + 10 * HOUR, firstDay: today + (2 + rnd(365)) * DAY };
}

function availability({ firstDay }) {
  const resource = 1 + rnd(RESOURCE_COUNT);
  const date = new Date(firstDay + rnd(365) * DAY).toISOString().slice(0, 10);
  availabilityRequests.add(1);
  const r = http.get(`${BASE}/resources/${resource}/availability?date=${date}`, { tags: { name: 'availability' } });
  check(r, { 'availability 200': (x) => x.status === 200 });
}

function create({ firstDay, hotStart }, hot) {
  const iteration = exec.scenario.iterationInTest;
  const slot = Math.floor(iteration / RESOURCE_COUNT);
  // Внутри прогона обычные слоты уникальны. Горячий час делят все VU.
  const day = firstDay + Math.floor(slot / SLOTS_PER_DAY) * DAY;
  const start = hot ? hotStart : day + 9 * HOUR + (slot % SLOTS_PER_DAY) * SLOT;
  const body = {
    resource_id: hot ? 1 : 1 + iteration % RESOURCE_COUNT,
    start: new Date(start).toISOString(),
    end: new Date(start + (hot ? HOUR : SLOT)).toISOString(),
    customer: `user-${rnd(1000)}`,
  };
  createRequests.add(1);
  const r = http.post(`${BASE}/reservations`, JSON.stringify(body), {
    headers: { 'Content-Type': 'application/json' }, tags: { name: 'create' }, responseCallback: createStatuses,
  });
  check(r, { 'create 201/409': (x) => x.status === 201 || x.status === 409 });
  return r.status === 201 ? r.json('id') : undefined;
}

export default function (data) {
  switch (MIX[exec.vu.iterationInScenario % MIX.length]) {
    case 'availability':
      availability(data);
      break;
    case 'bookToCancel':
      reservationToCancel = create(data, false);
      break;
    case 'create':
      create(data, Math.random() < 0.2);
      break;
    case 'cancel':
      if (reservationToCancel !== undefined) {
        cancelRequests.add(1);
        const r = http.del(`${BASE}/reservations/${reservationToCancel}`, null, { tags: { name: 'cancel' } });
        check(r, { 'cancel 204': (x) => x.status === 204 });
      }
      break;
  }
}
