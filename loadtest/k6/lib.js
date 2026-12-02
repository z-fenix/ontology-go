// Shared helpers for the k6 scenarios. Configuration comes from environment variables (k6 -e NAME=value).
import { SharedArray } from 'k6/data';

export const ONTOLOGY = __ENV.ONTOLOGY || 'mro';
export const QUERY_URL = __ENV.QUERY_URL || 'http://localhost:8082';
export const ACTION_URL = __ENV.ACTION_URL || 'http://localhost:8081';
export const DURATION = __ENV.DURATION || '1m';
const SEED = __ENV.SEED || '../data/seed.json';

// Each array is parsed once and shared read-only between VUs.
export const users = new SharedArray('users', () => JSON.parse(open(SEED)).users);
export const workOrders = new SharedArray('workOrders', () => JSON.parse(open(SEED)).workOrders);
export const technicians = new SharedArray('technicians', () => JSON.parse(open(SEED)).technicians);

export function num(name, fallback) {
  const v = __ENV[name];
  return v === undefined || v === '' ? fallback : Number(v);
}

// Identity: a bearer token (TOKEN) or the dev headers the services accept with ONTO_AUTH_DEV_HEADERS=true.
export function headers(userId, extra) {
  const h = Object.assign({ 'Content-Type': 'application/json' }, extra || {});
  if (__ENV.TOKEN) {
    h.Authorization = `Bearer ${__ENV.TOKEN}`;
  } else {
    h['X-Actor'] = userId;
    h['X-Actor-Kind'] = 'USER';
  }
  if (__ENV.CONSISTENCY) {
    h['X-Onto-Consistency'] = __ENV.CONSISTENCY;
  }
  return h;
}

export function pick(arr) {
  return arr[Math.floor(Math.random() * arr.length)];
}

export function byBase(arr, keep) {
  const out = {};
  for (let i = 0; i < arr.length; i++) {
    const x = arr[i];
    if (keep && !keep(x)) continue;
    (out[x.base] = out[x.base] || []).push(x);
  }
  return out;
}

// arrival builds a constant-arrival-rate scenario.
export function arrival(fn, rate) {
  return {
    executor: 'constant-arrival-rate',
    exec: fn,
    rate: rate,
    timeUnit: '1s',
    duration: DURATION,
    preAllocatedVUs: Math.max(5, Math.ceil(rate / 2)),
    maxVUs: Math.max(50, rate * 5),
  };
}
