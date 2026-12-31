'use strict';
const $ = (selector) => document.querySelector(selector);
const all = (selector) => [...document.querySelectorAll(selector)];
const settings = $('#settings');
const providers = { google: 'Google', github: 'GitHub', gitlab: 'GitLab' };
let state = null, screen = '', nextLine = 0, timer = 0, touched = 0, portEdited = false, startedAt = 0;
// What the form holds stays there: whether it was filled, is being changed, and which review it led to.
let filled = false, editing = false, reviewed = '';

// textContent only: nothing the server returns is ever treated as HTML.
function element(tag, text = '', attributes = {}) {
  const node = document.createElement(tag);
  node.textContent = text;
  for (const [name, value] of Object.entries(attributes)) node.setAttribute(name, value);
  return node;
}

async function call(path, body) {
  const options = body ? { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) } : {};
  let response;
  try {
    response = await fetch(path, options);
  } catch {
    throw { offline: true, error: 'The server did not answer. Check your connection and try again.' };
  }
  const value = await response.json().catch(() => ({ error: 'The server gave an unexpected answer. Try again.' }));
  if (!response.ok) throw { ...value, status: response.status };
  return value;
}

function show(name, focus = true) {
  if (screen === name) return;
  screen = name;
  for (const section of all('[data-screen]')) section.hidden = section.dataset.screen !== name;
  $('#progress').hidden = !['form', 'review', 'install'].includes(name);
  for (const item of all('#progress li')) {
    if (item.dataset.stage === name) item.setAttribute('aria-current', 'step');
    else item.removeAttribute('aria-current');
  }
  scrollTo(0, 0);
  if (focus) $(`[data-screen="${name}"] h1`).focus();
}

function locked(message) {
  clearTimeout(timer);
  state = null;
  if (message) $('#unlock-note').textContent = message;
  show('unlock');
  $('#code').focus();
}

// Buttons

async function busy(button, action) {
  if (button.disabled) return;
  const label = button.textContent;
  button.disabled = true;
  if (button.dataset.busy) button.textContent = button.dataset.busy;
  try { await action(); } finally { button.disabled = false; button.textContent = label; }
}

function report(selector, problem) {
  if (problem.status === 401) return locked('This page is no longer signed in. Enter the newest setup code from your terminal.');
  $(selector).textContent = problem.error || 'Something went wrong. Reload the page.';
  $(selector).hidden = false;
}

// Form

function fieldError(name, message) {
  const input = document.getElementById(name);
  if (!input) return false;
  const field = input.closest('.field');
  field.append(element('p', message, { class: 'error-text', id: name + '-error' }));
  input.setAttribute('aria-invalid', 'true');
  input.dataset.described ??= input.getAttribute('aria-describedby') || '';
  input.setAttribute('aria-describedby', `${name}-error ${input.dataset.described}`.trim());
  if (input.closest('details')) input.closest('details').open = true;
  return true;
}

function clearFieldError(input) {
  document.getElementById(input.id + '-error')?.remove();
  input.removeAttribute('aria-invalid');
  if (input.dataset.described) input.setAttribute('aria-describedby', input.dataset.described);
  else input.removeAttribute('aria-describedby');
}

function clearErrors(root) {
  for (const input of root.querySelectorAll('[aria-invalid]')) clearFieldError(input);
  for (const node of root.querySelectorAll('.notice.error')) node.hidden = true;
}

// Hidden by an answer inside the form, not because another screen is open.
function skipped(input) {
  const hidden = input.closest('[hidden]');
  return Boolean(hidden && input.form.contains(hidden));
}

function missing(form) {
  const empty = [...form.elements].filter((input) => input.required && !input.value.trim() && !skipped(input)
    && !(input.dataset.secret && state?.saved?.includes(input.dataset.secret)));
  for (const input of empty) fieldError(input.id, 'Fill in this field.');
  empty[0]?.focus();
  return empty.length > 0;
}

const chosen = (name) => settings.elements[name].value;

function refresh() {
  for (const node of all('[data-when]')) {
    node.hidden = !node.dataset.when.split(' ').every((rule) => {
      const [name, values] = rule.split('=');
      return values.split('|').includes(chosen(name));
    });
  }
  const https = chosen('dashboard_mode') === 'https';
  $('#email-field').hidden = chosen('acme') === 'off' && !(https && chosen('dashboard_certificate') === 'letsencrypt');
  if (!portEdited && state) $('#dashboard_port').value = state.ports[https ? 'https' : 'ssh'];
  $('[data-port]').textContent = $('#dashboard_port').value;
  const origin = https ? `https://${$('#dashboard_host').value.trim() || 'hakopod.example.com'}:${$('#dashboard_port').value}` : `http://localhost:${$('#dashboard_port').value}`;
  for (const input of all('[data-secret]')) input.placeholder = state?.saved?.includes(input.dataset.secret) ? 'Saved. Leave empty to keep it.' : '';
  for (const node of all('[data-callback]')) node.textContent = `${origin}/api/v1/auth/oauth/${node.dataset.callback}/callback`;
}

function fill() {
  const values = { ...state.defaults, dashboard_mode: 'https', dashboard_certificate: 'letsencrypt', dashboard_port: '', ...state.answers };
  if (values.dashboard_mode === 'ssh') values.dashboard_certificate = 'letsencrypt';
  const list = $('#addresses');
  list.replaceChildren(...state.addresses.map((address, index) => {
    const label = element('label', '', { class: 'choice' });
    const text = element('span');
    text.append(element('b', address));
    if (!index && state.addresses.length > 1) text.append(element('small', 'Used for connections to the internet.'));
    label.append(element('input', '', { type: 'radio', name: 'node_ip', value: address }), text);
    return label;
  }));
  if (!state.addresses.includes(values.node_ip)) values.node_ip = state.addresses[0];
  portEdited = Boolean(state.answers.dashboard_port) && !Object.values(state.ports).includes(state.answers.dashboard_port);
  for (const input of settings.elements) {
    if (!input.name || !(input.name in values)) continue;
    const value = values[input.name];
    if (input.type === 'radio') input.checked = input.value === value;
    else if (input.type === 'checkbox') input.checked = value === true;
    else input.value = Array.isArray(value) ? value.join(', ') : value;
  }
  for (const name of Object.keys(providers)) $(`#${name}_id`).value = state.answers.oauth?.[name]?.client_id || '';
  filled = true;
  refresh();
}

function edit() {
  if (filled) refresh(); else fill();
  show('form');
}

function answers() {
  const number = (text) => (/^\d+$/.test(text.trim()) ? Number(text) : text.trim());
  const value = { oauth: {} };
  for (const input of settings.elements) {
    if (!input.name || skipped(input) || (input.type === 'radio' && !input.checked)) continue;
    if (input.type === 'checkbox') value[input.name] = input.checked;
    else if (input.dataset.type === 'number') value[input.name] = number(input.value);
    else if (input.dataset.type === 'ports') value[input.name] = input.value.split(',').filter((part) => part.trim()).map(number);
    else value[input.name] = input.value.trim();
  }
  if (value.dashboard_mode === 'ssh') value.dashboard_certificate = 'provided';
  for (const name of Object.keys(providers)) {
    value.oauth[name] = { client_id: $(`#${name}_id`).value.trim(), client_secret: $(`#${name}_secret`).value.trim() };
  }
  return value;
}

async function review(button) {
  clearErrors(settings);
  if (missing(settings)) { show('form', false); return; }
  await busy(button, async () => {
    try {
      const result = await call('/api/review', answers());
      for (const input of all('[data-secret]')) input.value = '';
      editing = false;
      reviewed = result.review.id;
      render(result);
      $('#review-title').focus();
    } catch (problem) {
      show('form', false);
      if (problem.status === 409) await poll();
      if (started()) return;
      if (problem.field && fieldError(problem.field, problem.error)) {
        const input = document.getElementById(problem.field);
        input.focus();
        input.scrollIntoView({ block: 'center' });
      } else { report('#form-error', problem); $('#form-error').scrollIntoView({ block: 'center' }); }
    }
  });
}

// Review

function notice(kind, title, detail) {
  const node = element('div', '', { class: 'notice ' + kind });
  node.append(element('strong', title));
  if (detail) node.append(element('p', detail));
  return node;
}

function row(...cells) {
  const node = element('tr');
  node.append(...cells.map((cell) => element('td', cell)));
  return node;
}

function renderReview() {
  const { problems, notes, dns, ports, plan } = state.review;
  $('#problems').replaceChildren(...problems.map((problem) => notice('error', problem.message, problem.fix)));
  $('#ready').replaceChildren(...problems.length ? [] : [element('p', 'This server is ready. Nothing has been installed yet.', { class: 'notice success' })]);
  $('#notes').replaceChildren(...notes.map((text) => element('p', text, { class: 'notice warning' })));
  $('#dns').replaceChildren(...dns.map((record) => row(record.name, record.type, record.value)));
  $('#ports').replaceChildren(...ports.map((port) => row(port.port, port.source, port.use)));
  $('#plan').replaceChildren(...plan.map((line) => element('li', line)));
  $('#install').hidden = problems.length > 0;
  $('#recheck').hidden = problems.length === 0;
  $('#install-error').hidden = true;
}

// Installation

const clock = (seconds) => `${Math.floor(seconds / 60)}:${String(Math.floor(seconds % 60)).padStart(2, '0')}`;

function nextStep(line) {
  const node = element('li');
  const command = line.match(/^(.*?):\s((?:sudo|ssh) .+)$/);
  const link = line.match(/^(.*?)(https?:\/\/\S+)$/);
  if (command) {
    const box = element('div', '', { class: 'command' });
    box.append(element('code', command[2]));
    if (navigator.clipboard) {
      const copy = element('button', 'Copy', { type: 'button' });
      copy.addEventListener('click', async () => {
        try { await navigator.clipboard.writeText(command[2]); copy.textContent = 'Copied'; } catch { copy.textContent = 'Select it'; }
      });
      box.append(copy);
    }
    node.append(command[1] + ':', box);
  } else if (link) {
    node.append(link[1], element('a', link[2], { href: link[2], target: '_blank', rel: 'noopener noreferrer' }));
  } else node.textContent = line;
  return node;
}

function renderInstall() {
  const { phase, steps, log } = state;
  const words = { done: 'Done', running: 'Running', failed: 'Stopped', waiting: 'Waiting' };
  $('#steps').replaceChildren(...steps.map((step) => {
    const node = element('li', step.label, { 'data-state': step.state });
    node.append(element('span', words[step.state]));
    return node;
  }));
  const current = steps.findIndex((step) => step.state === 'running');
  const announcement = phase === 'installing' && current >= 0 ? `Step ${current + 1} of ${steps.length}: ${steps[current].label}` : phase === 'done' ? 'Hakopod is installed.' : '';
  if ($('#announce').textContent !== announcement) $('#announce').textContent = announcement;
  startedAt = Date.now() - state.elapsed * 1000;
  $('#elapsed').textContent = clock(state.elapsed);
  const box = $('#log');
  const follow = box.scrollTop + box.clientHeight >= box.scrollHeight - 20;
  if (log.first !== nextLine) box.textContent = '';
  if (log.lines.length) box.append(log.lines.join('\n') + '\n');
  nextLine = log.next;
  if (follow) box.scrollTop = box.scrollHeight;

  const title = { installing: 'Installing Hakopod', failed: 'The installation stopped', done: 'Hakopod is running' }[phase];
  if ($('#install-title').textContent !== title) { $('#install-title').textContent = title; scrollTo(0, 0); $('#install-title').focus(); }
  $('#install-note').hidden = phase !== 'installing';
  $('#failure').hidden = $('#failure-actions').hidden = phase !== 'failed';
  if (phase === 'failed') {
    $('#failure-message').textContent = state.failure.message;
    $('#failure-fix').textContent = state.failure.fix || 'Read the end of the log below. Solve the cause, then retry.';
    $('#edit-failed').hidden = !state.failure.can_edit;
  }
  $('#closing').hidden = phase !== 'done';
  if (phase === 'done' && !$('#next-steps').children.length) {
    $('#next-steps').replaceChildren(...state.closing.map(nextStep));
    $('#closing-note').textContent = `This setup page closes by itself in ${Math.ceil(state.closes_in / 60)} minutes. Then close port ${state.port} in your firewall.`;
  }
}

function render(value) {
  state = value;
  for (const id of ['#connection', '#resume-error', '#retry-error']) $(id).hidden = true;
  $('[data-web-port]').textContent = state.port;
  if (state.phase === 'form') edit();
  else if (state.phase === 'review') {
    if (state.review.id !== reviewed) { fill(); editing = false; reviewed = state.review.id; }  // reviewed in another tab
    renderReview();
    if (editing) edit(); else show('review');
  }
  else if (state.phase === 'resume') {
    const facts = { 'Application domain': state.resume.domain, Dashboard: state.resume.dashboard, 'Hakopod version': state.resume.version };
    $('#resume-facts').replaceChildren(...Object.entries(facts).flatMap(([name, text]) => [element('dt', name), element('dd', text)]));
    show('resume');
  } else {
    show('install');  // before the log is filled: a hidden box cannot scroll to its end
    renderInstall();
    clearTimeout(timer);
    if (state.phase === 'installing') timer = setTimeout(poll, 2000);
  }
}

async function poll(code = '') {
  clearTimeout(timer);
  try {
    render(await call('/api/state?after=' + nextLine));
  } catch (problem) {
    if (problem.status === 401 && code) return unlock(code);
    if (problem.status === 401) return locked(screen ? 'This page is no longer signed in. Enter the newest setup code from your terminal.' : '');
    $('#connection').hidden = false;
    timer = setTimeout(() => poll(code), 3000);
  }
}

const started = () => ['installing', 'done'].includes(state?.phase);

async function start(button, errors) {
  $(errors).hidden = true;
  nextLine = -1; // a new attempt starts a new log
  await busy(button, async () => {
    try { render(await call('/api/install', { review: state.review?.id })); } catch (problem) {
      // Another tab may have started it, or only the answer was lost: show what is really going on.
      if (problem.status === 409 || problem.offline) await poll();
      if (!started() && $('#connection').hidden) report(errors, problem);
    }
  });
}

// Wiring

for (const [name, label] of Object.entries(providers)) {
  const box = element('div', '', { class: 'provider' });
  const callback = element('p', 'Callback: ', { class: 'help' });
  callback.append(element('code', '', { 'data-callback': name }));
  const pair = element('div', '', { class: 'pair' });
  for (const [kind, text, type] of [['id', 'client ID', 'text'], ['secret', 'client secret', 'password']]) {
    const field = element('div', '', { class: 'field' });
    const input = element('input', '', { id: `${name}_${kind}`, type, autocomplete: 'off', spellcheck: 'false', class: 'mono' });
    if (kind === 'secret') input.dataset.secret = name + '-secret';
    field.append(element('label', `${label} ${text}`, { for: input.id }), input);
    pair.append(field);
  }
  box.append(element('h3', label), callback, pair);
  $('#providers').append(box);
}

settings.addEventListener('input', (event) => {
  if (event.target.id === 'dashboard_port') portEdited = true;
  const invalid = event.target.closest('[aria-invalid]');
  if (invalid) clearFieldError(invalid);
  refresh();
  // Typing counts as activity, so the page does not close while someone fills it in.
  if (Date.now() - touched > 60000) { touched = Date.now(); call('/api/state').catch(() => {}); }
});
settings.addEventListener('submit', (event) => { event.preventDefault(); review(event.submitter || settings.querySelector('[type=submit]')); });
$('#recheck').addEventListener('click', (event) => review(event.currentTarget));
for (const id of ['#edit', '#edit-failed']) $(id).addEventListener('click', () => { editing = true; edit(); });
$('#install').addEventListener('click', (event) => start(event.currentTarget, '#install-error'));
$('#resume').addEventListener('click', (event) => start(event.currentTarget, '#resume-error'));
$('#retry').addEventListener('click', (event) => start(event.currentTarget, '#retry-error'));
$('#close').addEventListener('click', (event) => busy(event.currentTarget, async () => {
  await call('/api/close', {}).catch(() => {});
  show('closed');
}));

async function unlock(code) {
  clearErrors($('#unlock-form'));
  try {
    await call('/api/unlock', { code });
    $('#code').value = '';
    await poll();
  } catch (problem) {
    show('unlock');
    fieldError('code', problem.error);
    $('#code').focus();
  }
}
$('#unlock-form').addEventListener('submit', (event) => {
  event.preventDefault();
  clearErrors(event.currentTarget);
  if (!missing(event.currentTarget)) busy(event.submitter || event.currentTarget.querySelector('button'), () => unlock($('#code').value));
});
setInterval(() => { if (state?.phase === 'installing') $('#elapsed').textContent = clock((Date.now() - startedAt) / 1000); }, 1000);

// The code arrives in the fragment, which browsers never send. Remove it from the address and history.
// A browser that is already signed in does not need it, so an old link still opens the page.
function arrive() {
  const code = new URLSearchParams(location.hash.slice(1)).get('code') || '';
  if (location.hash) history.replaceState(null, '', location.pathname);
  if (code || !state) poll(code);
}
addEventListener('hashchange', arrive);
arrive();
