// Paging depth: engineers read all work orders of their base page by page, most urgent first.
//
//   k6 run loadtest/k6/paging.js
//
// Env: READERS (engineers reading at the same time, default 2), PAGE_SIZE (1000), PAGES (200, at most per engineer),
// DEEP_FROM (100: pages from here on count as deep), P95_FIRST_MS (300, page 1), P95_DEEP_MS (300).
// Every reader is another engineer. A page that repeats an object of the page before fails the checks.
import http from 'k6/http';
import { check, fail } from 'k6';
import exec from 'k6/execution';
import { Counter, Trend } from 'k6/metrics';
import { ONTOLOGY, QUERY_URL, headers, num, users } from './lib.js';

const READERS = num('READERS', 2);
const PAGES = num('PAGES', 200);
const DEEP_FROM = num('DEEP_FROM', 100);

const first = new Trend('page_first', true);
const middle = new Trend('page_middle', true);
const deep = new Trend('page_deep', true);
const read = new Counter('objects_read');

export const options = {
  scenarios: { read: { executor: 'per-vu-iterations', vus: READERS, iterations: 1, maxDuration: '30m' } },
  thresholds: {
    page_first: [`p(95)<${num('P95_FIRST_MS', 300)}`],
    page_deep: [`p(95)<${num('P95_DEEP_MS', 300)}`],
    checks: ['rate==1'],
  },
};

const engineers = [];
for (let i = 0; i < users.length; i++) {
  if (users[i].role === 'engineer') engineers.push(users[i]);
}

export default function () {
  const u = engineers[(exec.vu.idInTest - 1) % engineers.length];
  let pageToken = '';
  let last = {};
  for (let page = 1; page <= PAGES; page++) {
    const body = JSON.stringify({
      where: { eq: { field: 'status', value: 'OPEN' } },
      orderBy: [{ field: 'priority', direction: 'desc' }],
      pageSize: num('PAGE_SIZE', 1000),
      pageToken: pageToken,
    });
    const res = http.post(`${QUERY_URL}/api/v1/ontologies/${ONTOLOGY}/objects/WorkOrder/search`, body, {
      headers: headers(u.id),
      tags: { name: 'page' },
    });
    if (!check(res, { 'page 200': (r) => r.status === 200 })) fail(`page ${page}: ${res.status} ${res.body}`);
    (page === 1 ? first : page < DEEP_FROM ? middle : deep).add(res.timings.duration);
    const answer = res.json();
    const seen = {};
    for (const o of answer.data) seen[o.pk] = true;
    check(answer, { 'no object repeated': (a) => a.data.every((o) => !last[o.pk]) });
    read.add(answer.data.length);
    last = seen;
    pageToken = answer.nextPageToken;
    if (!pageToken) return;
  }
}
