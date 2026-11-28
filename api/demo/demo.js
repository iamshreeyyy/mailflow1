'use strict';

const element = id => document.getElementById(id);
const keyInput = element('key');
const jobInput = element('job-id');
const feedback = element('compose-feedback');
const entries = [];
const finished = new Set(['smtp_accepted', 'failed', 'delivery_unknown']);
const timeFormat = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'medium' });
let lastAccepted;
let selectedEntry;
let generation = 0;
let timer;

function newKey() {
  const bytes = crypto.getRandomValues(new Uint8Array(8));
  keyInput.value = `demo-${Array.from(bytes, byte => byte.toString(16).padStart(2, '0')).join('')}`;
}

function setTag(tag, text, tone) {
  tag.hidden = !text;
  tag.textContent = text;
  tag.dataset.tone = tone || '';
}

function showExchange(entry) {
  selectedEntry = entry;
  element('http-request').textContent = entry.request;
  element('http-response').textContent = entry.response;
  setTag(element('response-status'), entry.status, entry.tone);
  for (const item of entries) {
    item.button.setAttribute('aria-pressed', String(item === entry));
  }
}

function recordExchange(exchange, automatic) {
  const existing = automatic && entries.find(entry => entry.automatic && entry.path === exchange.path);
  if (existing) {
    Object.assign(existing, exchange);
    existing.button.textContent = `${exchange.label} · ${exchange.status}`;
    if (selectedEntry === existing) showExchange(existing);
    return;
  }
  const button = document.createElement('button');
  button.type = 'button';
  button.textContent = `${exchange.label} · ${exchange.status}`;
  button.title = exchange.path;
  button.setAttribute('aria-pressed', 'false');
  const entry = { ...exchange, automatic, button };
  button.addEventListener('click', () => showExchange(entry));
  entries.unshift(entry);
  element('request-log').prepend(button);
  if (entries.length > 8) {
    const removed = entries.pop();
    removed.button.remove();
    if (selectedEntry === removed) selectedEntry = undefined;
  }
  if (!automatic || !selectedEntry) showExchange(entry);
}

async function exchange(method, path, { key, payload, label, automatic = false } = {}) {
  const headers = {};
  let request = `${method} ${path}`;
  let body;
  if (payload) {
    headers['Idempotency-Key'] = key;
    headers['Content-Type'] = 'application/json';
    body = JSON.stringify(payload, null, 2);
    request += `\nIdempotency-Key: ${key}\nContent-Type: application/json\n\n${body}`;
  }
  let result;
  let status;
  let response;
  let tone;
  try {
    const reply = await fetch(path, { method, headers, body, signal: AbortSignal.timeout(8000) });
    const text = await reply.text();
    let data;
    try { data = JSON.parse(text); } catch { /* Keep the raw response in the inspector. */ }
    status = String(reply.status);
    tone = reply.ok ? '' : 'error';
    const responseHeaders = ['Content-Type', 'Location'].flatMap(name => {
      const value = reply.headers.get(name);
      return value ? [`${name}: ${value}`] : [];
    });
    response = [`HTTP ${reply.status} ${reply.statusText}`.trimEnd(), ...responseHeaders, '', data ? JSON.stringify(data, null, 2) : text].join('\n');
    result = { ok: reply.ok, data };
  } catch (error) {
    status = 'Network error';
    tone = 'error';
    response = error.message;
    result = { ok: false, data: { error: 'Could not reach the MailFlow API.' } };
  }
  recordExchange({ path, label, request, response, status, tone }, automatic);
  return result;
}

function renderJob(job) {
  let summary = `Attempts: ${job.attempt_count}`;
  if (job.next_retry_at) summary += ` · Next retry: ${timeFormat.format(new Date(job.next_retry_at))}`;
  else if (job.next_run_at) summary += ` · Eligible at: ${timeFormat.format(new Date(job.next_run_at))}`;
  const tone = { failed: 'error', delivery_unknown: 'warn', retry_scheduled: 'warn' }[job.status];
  setTag(element('job-status'), job.status, tone);
  if (element('job-summary').textContent !== summary) element('job-summary').textContent = summary;
  const events = (job.history || []).map(event => {
    const item = document.createElement('li');
    const status = document.createElement('strong');
    const time = document.createElement('time');
    status.textContent = event.status;
    time.dateTime = event.at;
    time.textContent = `${timeFormat.format(new Date(event.at))} · Attempt ${event.attempt_count}`;
    item.append(status, time);
    if (event.reason) {
      const reason = document.createElement('p');
      reason.textContent = event.reason;
      item.append(reason);
    }
    return item;
  });
  element('timeline').replaceChildren(...events);
}

function watchJob(id, manual) {
  const token = ++generation;
  clearTimeout(timer);
  jobInput.value = id;
  const url = new URL(window.location.href);
  url.searchParams.set('job', id);
  window.history.replaceState(null, '', url);
  element('timeline').replaceChildren();
  setTag(element('job-status'), '');
  element('job-summary').textContent = 'Checking job status…';
  async function check(automatic) {
    const result = await exchange('GET', `/emails/${encodeURIComponent(id)}`, { label: 'GET status', automatic });
    if (token !== generation) return;
    if (!result.ok || !result.data) {
      element('job-summary').textContent = result.data?.error || 'Could not read this job.';
      return;
    }
    renderJob(result.data);
    if (!finished.has(result.data.status)) timer = setTimeout(() => check(true), 1250);
  }
  void check(!manual);
}

function setBusy(busy) {
  element('submit').disabled = busy;
  element('schedule').disabled = busy;
  element('replay').disabled = busy || !lastAccepted;
  element('conflict').disabled = busy || !lastAccepted;
}

async function submit(payload, key, kind) {
  const labels = { send: 'POST send', schedule: 'POST scheduled', replay: 'POST replay', conflict: 'POST conflict' };
  setBusy(true);
  feedback.textContent = 'Submitting…';
  feedback.classList.remove('error');
  try {
    const result = await exchange('POST', '/send-email', { key, payload, label: labels[kind] });
    if (result.ok && result.data?.id) {
      lastAccepted = { key, payload };
      feedback.textContent = kind === 'replay' ? 'Replay accepted with the existing job ID.' : 'Accepted. Follow this job in Delivery history.';
      if (keyInput.value === key) newKey();
      watchJob(result.data.id, false);
    } else {
      feedback.textContent = result.data?.error || 'The API did not return a job ID.';
      feedback.classList.add('error');
    }
  } finally {
    setBusy(false);
  }
}

element('compose-form').addEventListener('submit', event => {
  event.preventDefault();
  const payload = { to: element('to').value, subject: element('subject').value, body: element('body').value };
  const chosenTime = element('send-at').value;
  const quickSchedule = event.submitter === element('schedule');
  if (quickSchedule) payload.send_at = new Date(Date.now() + 15000).toISOString();
  else if (chosenTime) payload.send_at = new Date(chosenTime).toISOString();
  void submit(payload, keyInput.value, payload.send_at ? 'schedule' : 'send');
});

element('new-key').addEventListener('click', newKey);
element('replay').addEventListener('click', () => {
  void submit(lastAccepted.payload, lastAccepted.key, 'replay');
});
element('conflict').addEventListener('click', () => {
  const changed = { ...lastAccepted.payload, body: `${lastAccepted.payload.body}\nThis is a different payload.` };
  void submit(changed, lastAccepted.key, 'conflict');
});
element('lookup-form').addEventListener('submit', event => {
  event.preventDefault();
  const id = jobInput.value.trim();
  if (id) watchJob(id, true);
});

const mailpitURL = new URL(window.location.href);
if (['localhost', '127.0.0.1', '[::1]'].includes(mailpitURL.hostname) && mailpitURL.port === '8080') {
  mailpitURL.port = '8025';
  mailpitURL.pathname = '/';
} else {
  mailpitURL.pathname = '/mailpit/';
}
mailpitURL.search = '';
mailpitURL.hash = '';
element('mailpit').href = mailpitURL.href;
newKey();
setBusy(false);
element('lookup').disabled = false;
const initialJob = new URLSearchParams(window.location.search).get('job');
if (initialJob) watchJob(initialJob, true);
