// Query latency with permissions: engineers read work orders of their base.
//
//   k6 run loadtest/k6/query.js
//
// Env: RATE_GET (default 50/s), RATE_SEARCH (20/s), RATE_AGG (5/s), DURATION (1m),
// P95_GET_MS (100), P95_SEARCH_MS (300), P95_AGG_MS (500), PAGE_SIZE (50),
// CONSISTENCY=HIGHER_CONSISTENCY to bypass the visible-set cache.
// Run it once against a query service with ONTO_QUERY_PUSHDOWN=on and once with =off to compare
// the strategies; the "visibility" field of the responses is counted per value.
import http from 'k6/http';
import { check } from 'k6';
import { Counter } from 'k6/metrics';
import { ONTOLOGY, QUERY_URL, arrival, byBase, headers, num, pick, users, workOrders } from './lib.js';

export const options = {
  scenarios: {
    get: arrival('getObject', num('RATE_GET', 50)),
    search: arrival('search', num('RATE_SEARCH', 20)),
    aggregate: arrival('aggregate', num('RATE_AGG', 5)),
  },
  thresholds: {
    'http_req_duration{name:get}': [`p(95)<${num('P95_GET_MS', 100)}`],
    'http_req_duration{name:search}': [`p(95)<${num('P95_SEARCH_MS', 300)}`],
    'http_req_duration{name:aggregate}': [`p(95)<${num('P95_AGG_MS', 500)}`],
    checks: ['rate>0.99'],
  },
};

// SharedArray supports index access only, so copy what we need with a plain loop.
const engineers = [];
for (let i = 0; i < users.length; i++) {
  if (users[i].role === 'engineer') engineers.push(users[i]);
}
const ordersByBase = byBase(workOrders);
const visibility = new Counter('query_visibility');
const base = `${QUERY_URL}/api/v1/ontologies/${ONTOLOGY}/objects/WorkOrder`;

function record(res) {
  try {
    const v = res.json('visibility');
    if (v) visibility.add(1, { strategy: v });
  } catch (e) {
    // not JSON
  }
}

export function getObject() {
  const u = pick(engineers);
  const wo = pick(ordersByBase[u.base]);
  const res = http.get(`${base}/${wo.id}`, { headers: headers(u.id), tags: { name: 'get' } });
  check(res, { 'get 200': (r) => r.status === 200 });
}

export function search() {
  const u = pick(engineers);
  const body = JSON.stringify({
    where: { eq: { field: 'status', value: 'OPEN' } },
    orderBy: [{ field: 'priority', direction: 'desc' }],
    pageSize: num('PAGE_SIZE', 50),
  });
  const res = http.post(`${base}/search`, body, { headers: headers(u.id), tags: { name: 'search' } });
  record(res);
  check(res, { 'search 200': (r) => r.status === 200 });
}

export function aggregate() {
  const u = pick(engineers);
  const body = JSON.stringify({ groupBy: ['status'], metrics: [{ op: 'count' }, { op: 'avg', field: 'priority' }] });
  const res = http.post(`${base}/aggregate`, body, { headers: headers(u.id), tags: { name: 'aggregate' } });
  record(res);
  check(res, { 'aggregate 200': (r) => r.status === 200 });
}
