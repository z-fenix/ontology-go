// Action throughput: assigns distinct OPEN work orders, each by a manager of the work order's base.
//
//   k6 run -e ACTION=assignWorkOrderLocal loadtest/k6/actions.js   # synchronous commit only
//   k6 run -e ACTION=assignWorkOrderMock  loadtest/k6/actions.js   # Temporal + webhook to mock-mro
//
// Env: ACTION, RATE (requests/s, default 20), DURATION (1m), P95_MS (default 500, or 1500 for the
// mock write-back), MAX_FAIL_RATE (0.01). Every iteration uses a different work order, so the seed
// needs at least RATE x duration work orders; run `make loadtest-reopen` between runs.
import http from 'k6/http';
import { check } from 'k6';
import exec from 'k6/execution';
import { Counter } from 'k6/metrics';
import { ACTION_URL, ONTOLOGY, arrival, byBase, headers, num, pick, technicians, users, workOrders } from './lib.js';

const ACTION = __ENV.ACTION || 'assignWorkOrderLocal';
const RATE = num('RATE', 20);
const P95 = num('P95_MS', ACTION === 'assignWorkOrderMock' ? 1500 : 500);

const pending = new Counter('action_writeback_pending');
const rejected = new Counter('action_rejected');
const exhausted = new Counter('action_seed_exhausted');

export const options = {
  scenarios: { apply: arrival('apply', RATE) },
  thresholds: {
    'http_req_duration{name:apply}': [`p(95)<${P95}`],
    'http_req_failed{name:apply}': [`rate<${num('MAX_FAIL_RATE', 0.01)}`],
    checks: ['rate>0.99'],
  },
};

const managers = byBase(users, (u) => u.role === 'manager');
const techs = byBase(technicians);

// The keys differ from run to run: a key used before would return the earlier result instead of running the action.
export function setup() {
  return { run: Date.now().toString(36) };
}

export function apply(data) {
  const i = exec.scenario.iterationInTest;
  if (i >= workOrders.length) {
    exhausted.add(1);
    return;
  }
  const wo = workOrders[i];
  const mgr = pick(managers[wo.base]);
  const tech = pick(techs[wo.base] || technicians);
  const body = JSON.stringify({ parameters: { workOrder: wo.id, technician: tech.id, note: 'load test' } });
  const res = http.post(`${ACTION_URL}/api/v1/ontologies/${ONTOLOGY}/actions/${ACTION}/apply`, body, {
    headers: headers(mgr.id, { 'Idempotency-Key': `lt-${data.run}-${ACTION}-${wo.id}` }),
    tags: { name: 'apply' },
  });
  if (res.status === 202) pending.add(1);
  if (res.status === 409 || res.status === 422) rejected.add(1);
  check(res, { 'committed (200) or pending (202)': (r) => r.status === 200 || r.status === 202 });
}
