'use strict';

const deliveryTests = 'internal/delivery/postgres_test.go';
const scenarios = [
  { id: 'immediate', title: 'Immediate delivery', description: 'Two workers process a shared batch. This job records one attempt and the SMTP test server receives one copy.', source: deliveryTests },
  { id: 'scheduled', title: 'Scheduled delivery', description: 'The job has zero attempts before its scheduled time. A worker starts submission only once it becomes due.', source: deliveryTests },
  { id: 'idempotency', title: 'Replay and conflict', description: 'Concurrent matching requests return the same job ID. Reusing the key with different input returns HTTP 409.', source: 'api/postgres_test.go' },
  { id: 'retry', title: 'Retry after SMTP 451', description: 'A temporary rejection schedules a retry for 30 seconds later. The integration test checks that timestamp and advances the job’s due time to exercise the successful retry.', source: deliveryTests },
  { id: 'retry-exhausted', title: 'Retry limit reached', description: 'Repeated temporary failures schedule delays of 30 seconds, 2 minutes, and 10 minutes. The fourth failed attempt ends the job. The test checks each delay and advances the due time to exercise the next attempt.', source: 'internal/store/queue_test.go' },
  { id: 'permanent', title: 'Permanent SMTP rejection', description: 'An SMTP 550 reply ends the job after one attempt. The reply is saved with the failure event.', source: deliveryTests },
  { id: 'lost-reply', title: 'Lost final SMTP reply', description: 'The connection ends after the message body. The server could have accepted it, so the worker records delivery_unknown.', source: deliveryTests },
  { id: 'before-submission', title: 'Worker crash before SMTP', description: 'A worker is killed after claiming the job. A second worker reclaims it when the lease expires and sends it once.', source: deliveryTests },
  { id: 'after-acceptance', title: 'Worker crash after acceptance', description: 'A worker is killed after the SMTP server confirms acceptance. The expired lease becomes delivery_unknown and the attempt count stays at one.', source: deliveryTests }
];

const element = id => document.getElementById(id);
const dateTime = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'medium' });
const formatTime = value => dateTime.format(new Date(value));
const pretty = value => JSON.stringify(value, null, 2);
let loadVersion = 0;

function selection(container, items, label, initial, choose) {
  const buttons = items.map((item, index) => {
    const button = document.createElement('button');
    button.type = 'button';
    button.textContent = label(item);
    const activate = () => {
      for (const control of container.children) control.setAttribute('aria-pressed', String(control === button));
      choose(item);
    };
    button.setAttribute('aria-pressed', String(index === initial));
    button.addEventListener('click', activate);
    return button;
  });
  container.replaceChildren(...buttons);
  if (items[initial]) choose(items[initial]);
}

function showJob(job) {
  const badge = element('job-status');
  badge.textContent = job.status;
  badge.dataset.state = job.status;
  badge.hidden = false;
  const scheduledAt = job.next_retry_at || job.next_run_at;
  const label = job.next_retry_at ? 'Next retry' : 'Eligible at';
  element('attempts').textContent = `Attempts: ${job.attempt_count}${scheduledAt ? ` · ${label}: ${formatTime(scheduledAt)}` : ''}`;
  element('job-json').textContent = pretty(job);
  element('history').replaceChildren(...job.history.map(event => {
    const entry = document.createElement('li');
    const heading = document.createElement('strong');
    const date = document.createElement('time');
    heading.textContent = event.status;
    date.dateTime = event.at;
    date.textContent = `${formatTime(event.at)} · Attempt ${event.attempt_count}`;
    entry.append(heading, date);
    if (event.reason) {
      const reason = document.createElement('p');
      reason.textContent = event.reason;
      entry.append(reason);
    }
    return entry;
  }));
}

function showExchange(exchange) {
  const request = [`${exchange.method} ${exchange.path}`];
  if (exchange.idempotency_key) request.push(`Idempotency-Key: ${exchange.idempotency_key}`);
  if (exchange.request_body) request.push('Content-Type: application/json', '', pretty(exchange.request_body));
  const response = [`HTTP ${exchange.status}`];
  if (exchange.location) response.push(`Location: ${exchange.location}`);
  response.push('', pretty(exchange.response_body));
  element('request').textContent = request.join('\n');
  element('response').textContent = response.join('\n');
}

async function loadScenario(scenario) {
  const version = ++loadVersion;
  const url = new URL(window.location.href);
  url.searchParams.set('case', scenario.id);
  window.history.replaceState(null, '', url);
  element('case-title').textContent = scenario.title;
  element('case-description').textContent = scenario.description;
  element('test-source').href = `https://github.com/iamshreeyyy/mailflow1/blob/main/${scenario.source}`;
  element('job-status').hidden = true;
  element('case-content').hidden = true;
  const notice = element('load-status');
  notice.hidden = false;
  notice.textContent = 'Loading test records…';
  try {
    const response = await fetch(`./evidence/${scenario.id}.json`);
    if (!response.ok) throw new Error(`HTTP ${response.status}`);
    const evidence = await response.json();
    if (version !== loadVersion) return;
    const checkpoints = [...(evidence.checkpoints || []), { label: 'Final snapshot', job: evidence.job }];
    element('checkpoints').hidden = checkpoints.length === 1;
    selection(element('checkpoints'), checkpoints, item => item.label, checkpoints.length - 1, item => showJob(item.job));
    const exchanges = evidence.exchanges || [];
    element('exchange').hidden = exchanges.length === 0;
    selection(element('exchange-buttons'), exchanges, item => `${item.label} · ${item.status}`, 0, showExchange);
    notice.hidden = true;
    element('case-content').hidden = false;
  } catch {
    if (version === loadVersion) notice.textContent = 'The test record could not be loaded. Select the scenario again to retry.';
  }
}

const requested = new URLSearchParams(window.location.search).get('case');
const initial = Math.max(0, scenarios.findIndex(scenario => scenario.id === requested));
selection(element('case-list'), scenarios, item => item.title, initial, scenario => { void loadScenario(scenario); });

if (window.location.pathname === '/review/') {
  element('run-link').href = '/';
  element('run-link').textContent = 'Open the live demo';
}
