'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const sourceDir = path.join(__dirname, '../cmd/mihomolite');
const html = fs.readFileSync(path.join(sourceDir, 'tray.html'), 'utf8');
const script = new vm.Script(fs.readFileSync(path.join(sourceDir, 'tray.js'), 'utf8'), { filename: 'tray.js' });
const tags = [...html.matchAll(/<([a-z][\w-]*)\b([^<>]*\bid="([\w-]+)"[^<>]*)>/gi)];
const capability = 'a1'.repeat(32);
const themeKey = 'mihomolite.appearance.v1';
const colorScheme = '(prefers-color-scheme: dark)';
const forcedColors = '(forced-colors: active)';
const reduceTransparency = '(prefers-reduced-transparency: reduce)';
const sensitive = 'https://example.invalid/synthetic?token=test-not-a-real-secret';
const toggles = ['autoStart', 'silentStart'];
const stateActions = ['openPanel', 'toggleBtn', 'modeSystem', 'modeTun', 'tunSetupBtn', 'reconnectBtn', ...toggles];
const actions = [...stateActions, 'openLauncher', 'quitApp', 'confirmQuit', 'cancelQuit'];
const idle = {
  connectionRetry: { active: false, waiting: false, exhausted: false }, connectionMode: 'system',
  running: false, busy: false, canConnect: true, canDisconnect: false, version: '3.5.7',
  hasConfig: true, configName: 'Synthetic selected', profileRevision: 1,
  hasPanelURL: false, proxyEnabled: false, tunEnabled: false,
  autoStart: false, silentStart: false,
};
const connected = {
  running: true, canConnect: false, canDisconnect: true, hasPanelURL: true, panelURL: sensitive,
  proxyEnabled: true, runningProfileName: 'Synthetic in use', pid: 42, mixedPort: 7890,
};
const http = (status, body) => ({ status, ok: status >= 200 && status < 300, json: async () => structuredClone(body) });
const flush = () => new Promise(resolve => setImmediate(resolve));
function deferred() {
  let resolve;
  const promise = new Promise(ok => { resolve = ok; });
  return { promise, resolve };
}

class Target {
  listeners = new Map();
  addEventListener(type, fn, { once = false } = {}) {
    if (!this.listeners.has(type)) this.listeners.set(type, []);
    this.listeners.get(type).push({ fn, once });
  }
  emit(type, payload = {}) {
    const handlers = this.listeners.get(type) || [];
    this.listeners.set(type, handlers.filter(handler => !handler.once));
    return handlers.reduce((_, handler) => handler.fn(payload), undefined);
  }
}

// Run the shipped script; all DOM, transport, storage, layout and host actions are synthetic.
function fixture(options = {}) {
  const document = Object.assign(new Target(), { documentElement: { dataset: {} }, readyState: options.readyState || 'complete' });
  const elements = Object.fromEntries(tags.map(([, tag, markup, id]) => {
    const attrs = new Map([...markup.matchAll(/(?:^|\s)([\w-]+)="([^"]*)"/g)].map(([, key, value]) => [key, value]));
    const element = Object.assign(new Target(), {
      id, tag, attrs, dataset: {}, textContent: '',
      ...Object.fromEntries(['disabled', 'hidden', 'open', 'checked'].map(name => [name, new RegExp(`(?:^|\\s)${name}(?:\\s|$)`).test(markup)])),
      setAttribute(name, value) { attrs.set(name, value); },
      focus() { if (!element.disabled && !element.hidden) document.activeElement = element; },
    });
    return [id, element];
  }));
  document.getElementById = id => elements[id] || null;
  const el = id => elements[id];
  const requests = [], layout = [], replacements = [], storage = new Map(), timers = new Map(), media = new Map();
  if (options.appearance) storage.set(themeKey, options.appearance);
  const server = { state: { ...idle, ...options.state }, onRequest: options.request };
  const root = document.documentElement;
  const location = { pathname: '/tray', search: options.search || '', hash: options.hash ?? `#${capability}` };
  let height = 334.25, observer, observed, stream;
  el('trayCard').getBoundingClientRect = () => ({ height });
  const unexpectedDialog = () => assert.fail('unexpected native browser dialog');
  const window = Object.assign(new Target(), {
    location,
    history: {
      state: null,
      replaceState(value, title, url) {
        if (options.brokenHistory) throw new Error('history unavailable');
        replacements.push({ value, title, url });
        location.hash = '';
      },
    },
    chrome: options.preview ? {} : { webview: { postMessage: value => layout.push(structuredClone(value)) } },
    localStorage: {
      getItem(key) { if (options.brokenStorage) throw new Error('storage unavailable'); return storage.get(key); },
      setItem(key, value) { if (options.brokenStorage) throw new Error('storage unavailable'); storage.set(key, value); },
    },
    matchMedia(query) {
      if (!media.has(query)) media.set(query, Object.assign(new Target(), { matches: options.media?.[query] ?? false }));
      return media.get(query);
    },
    ResizeObserver: class {
      constructor(fn) { observer = fn; }
      observe(element) { observed = element; }
    },
    confirm: unexpectedDialog,
  });
  script.runInNewContext({
    window, document, AbortController, confirm: unexpectedDialog,
    EventSource: class extends Target { constructor(url) { super(); this.url = url; stream = this; } },
    setTimeout(callback, ms) { const timer = Symbol(); timers.set(timer, { callback, ms }); return timer; },
    clearTimeout(timer) { timers.delete(timer); },
    async fetch(url, init) {
      const { method, headers, signal, redirect, body } = init;
      const request = { url, method, headers: { ...headers }, redirect, body: body === undefined ? undefined : JSON.parse(body), signal };
      requests.push(request);
      const given = server.onRequest?.(request);
      if (given !== undefined) return given;
      if (url === '/api/state' && method === 'GET') return http(200, server.state);
      if (url === '/api/tray/action' && method === 'POST') return http(204);
      return http(500, { error: 'unexpected mock request' });
    },
  });
  return {
    el, root, window, location, layout, timers, replacements, requests, server, stream, storage,
    changes: () => requests.filter(request => request.method !== 'GET'),
    focus: () => document.activeElement?.id,
    state: () => el('pill').dataset.state,
    emit(state) { server.state = { ...server.state, ...state }; stream.emit('state', { data: JSON.stringify(server.state) }); },
    click(id, force = false) { if (force || !el(id).disabled) return el(id).emit('click'); },
    change(id, checked, force = false) {
      if (!force && el(id).disabled) return;
      if (id === 'modeSystem' && checked) el('modeTun').checked = false;
      if (id === 'modeTun' && checked) el('modeSystem').checked = false;
      el(id).checked = checked;
      return el(id).emit('change');
    },
    disclose(open = true) { el('settingsGroup').open = open; el('settingsGroup').emit('toggle'); },
    keydown(data) {
      let prevented = false;
      const result = document.emit('keydown', { ...data, preventDefault() { prevented = true; } });
      return { prevented, result };
    },
    load() { document.readyState = 'complete'; window.emit('load'); },
    resize(value) { height = value; observer?.(); },
    setHeight(value) { height = value; },
    observed: () => observed?.id,
    setMedia(query, matches) { const item = window.matchMedia(query); item.matches = matches; item.emit('change'); },
  };
}
const staysPrivate = f => {
  for (const [, , , id] of tags) {
    const element = f.el(id);
    const values = [element.textContent, ...element.attrs.values(), ...Object.values(element.dataset)];
    assert.ok(values.every(value => !value.includes(sensitive) && !value.includes(capability)), id);
  }
};

// This source check covers initial fail-closed markup, not computed browser layout.
test('HTML uses one same-origin script and starts read-only', () => {
  assert.deepEqual([...html.matchAll(/<script\b[^>]*>[\s\S]*?<\/script>/gi)].map(match => match[0]), ['<script src="/tray.js" defer></script>']);
  assert.doesNotMatch(html, /\son\w+=|<(?:img|iframe|dialog|link)\b|\b(?:src|href)="https?:/i);
  assert.match(html, /#trayCard\s*\{\s*width:\s*300px;\s*max-width:\s*100%/);
  assert.match(html, /<svg class="logo"/);
  assert.match(html, /<details id="settingsGroup">\s*<summary id="settingsSummary">/);
  assert.match(html, /id="quitConfirm"[^>]*\shidden>/);
  for (const id of actions) assert.match(tags.find(tag => tag[3] === id)[2], /\sdisabled(?:\s|$)/);
});

test('accepts only a lowercase fragment in WebView and clears it before using the bridge', async () => {
  const f = fixture({ search: '?preview=1' });
  await flush();
  assert.equal(f.location.hash, '');
  assert.deepEqual(f.replacements, [{ value: null, title: '', url: '/tray?preview=1' }]);
  assert.equal(f.root.dataset.trayMode, 'desktop');
  assert.equal(f.el('previewNotice').hidden, true);
  assert.equal(f.stream.url, '/api/events');
  assert.deepEqual(f.requests.map(r => [r.url, r.method, r.headers]), [['/api/state', 'GET', {}]]);
  assert.equal(f.el('ver').textContent, 'v3.5.7');
  assert.equal(f.state(), 'disconnected');
});

test('unprivileged, malformed or unstrippable fragments leave a usable read-only preview', async () => {
  for (const options of [{ preview: true }, { hash: '' }, { hash: '#' + 'a'.repeat(63) },
    { hash: `#${capability.toUpperCase()}` }, { hash: `#${capability}0` },
    { hash: `#trayKey=${capability}` }, { brokenHistory: true }]) {
    const f = fixture({ ...options, state: connected });
    await flush();
    assert.equal(f.root.dataset.trayMode, 'preview');
    assert.equal(f.el('previewNotice').hidden, false);
    assert.equal(f.state(), 'connected');
    assert.equal(f.replacements.length, 0);
    assert.equal(f.layout.length, 0);
    f.disclose();
    assert.ok(f.el('settingsGroup').open);
    for (const id of actions) assert.equal(f.el(id).disabled, true, id);
    for (const id of actions) await f.click(id, true);
    for (const id of toggles) await f.change(id, !f.el(id).checked, true);
    f.emit({ ...idle, hasPanelURL: false, proxyEnabled: false });
    await f.change('modeTun', true, true);
    assert.equal(f.el('modeSystem').checked, true);
    assert.equal(f.keydown({ key: 'Escape' }).prevented, false);
    assert.deepEqual(f.changes(), []);
    assert.equal(f.el('quitConfirm').hidden, true);
  }
});

test('renders effective profile and valid mixed port, never panel URL or raw diagnostics', async () => {
  const f = fixture({ state: { ...connected, profilePending: true } });
  await flush();
  assert.equal(f.el('profileLabel').textContent, '生效配置：');
  assert.equal(f.el('profileName').textContent, 'Synthetic in use');
  assert.equal(f.el('portInfo').textContent, '混合端口：127.0.0.1:7890');
  assert.equal(f.el('openPanel').disabled, false);
  f.emit({ proxyEnabled: false, proxyError: sensitive, connectionError: sensitive, lastError: sensitive,
    connectionRetry: { ...idle.connectionRetry, error: sensitive }, runningProfileName: '' });
  assert.equal(f.state(), 'attention');
  assert.equal(f.el('profileName').textContent, '名称待确认');
  assert.match(f.el('stateHint').textContent, /管理页.*诊断/);
  staysPrivate(f);
  f.emit({ connectionMode: 'tun', tunEnabled: false, mixedPort: 0, proxyError: '', connectionError: '', lastError: '' });
  assert.equal(f.state(), 'attention');
  assert.equal(f.el('openPanel').disabled, true);
  assert.match(f.el('portInfo').textContent, /TUN/);
  f.emit({ tunEnabled: true });
  assert.equal(f.state(), 'connected');
  assert.equal(f.el('openPanel').disabled, false);
  f.emit({ running: false, tunEnabled: false, canConnect: false, canDisconnect: false, connectionError: sensitive, lastError: sensitive, tunCleanupPending: true, tunCleanupBlocked: false });
  assert.equal(f.state(), 'busy');
  assert.equal(f.el('pillText').textContent, 'TUN 回收中…');
  assert.match(f.el('stateHint').textContent, /后台确认虚拟网卡回收/);
  staysPrivate(f);
  f.emit({ tunCleanupPending: false, tunCleanupBlocked: true });
  assert.equal(f.state(), 'attention');
  assert.equal(f.el('pillText').textContent, 'TUN 清理待确认');
  staysPrivate(f);
});

test('late bootstrap responses or errors cannot overwrite observed SSE', async () => {
  for (const status of [200, 500]) {
    const first = deferred();
    const f = fixture({ request: () => first.promise });
    assert.equal(f.state(), 'loading');
    f.emit(connected);
    first.resolve(http(status, idle));
    await flush();
    assert.equal(f.state(), 'connected');
    assert.equal(f.el('profileName').textContent, 'Synthetic in use');
  }
});

test('stream loss and malformed events show unknown state until a new valid state event', async () => {
  const first = deferred();
  const f = fixture({ request: () => first.promise });
  f.emit(connected);
  f.disclose();
  f.stream.emit('error');
  assert.equal(f.state(), 'unavailable');
  assert.match(f.el('stateHint').textContent, /勿据此判断代理已恢复/);
  assert.equal(f.el('profileName').textContent, '名称待确认');
  assert.doesNotMatch(f.el('portInfo').textContent, /7890/);
  for (const id of stateActions) assert.equal(f.el(id).disabled, true, id);
  first.resolve(http(200, idle));
  f.stream.emit('open');
  await flush();
  for (const id of ['toggleBtn', 'openPanel', 'reconnectBtn']) await f.click(id, true);
  await f.change('modeTun', true, true);
  await f.change('autoStart', true, true);
  assert.equal(f.state(), 'unavailable');
  assert.deepEqual(f.changes(), []);
  f.stream.emit('state', { data: '{' });
  f.stream.emit('state', { data: '{"running":false}' });
  assert.equal(f.state(), 'unavailable');
  f.emit({ ...idle, runningProfileName: '', mixedPort: 0 });
  assert.equal(f.state(), 'disconnected');
  assert.equal(f.el('toggleBtn').disabled, false);
});

test('a silent transport failure detected at click preflight cannot submit the old action', async () => {
  const f = fixture({ state: connected });
  await flush();
  f.server.onRequest = () => Promise.reject(new Error(sensitive));
  await f.click('toggleBtn');
  assert.equal(f.state(), 'unavailable');
  assert.match(f.el('actionStatus').textContent, /未发送操作/);
  assert.deepEqual(f.changes(), []);
  staysPrivate(f);
});

test('a delayed preflight from before stream loss cannot act even after reconnection', async () => {
  const f = fixture({ state: connected });
  await flush();
  const read = deferred();
  f.server.onRequest = () => read.promise;
  const click = f.click('toggleBtn');
  f.stream.emit('error');
  f.emit(connected);
  read.resolve(http(200, f.server.state));
  await click;
  assert.equal(f.state(), 'connected');
  assert.deepEqual(f.changes(), []);
});

test('stale disconnect intent neither disconnects a replacement PID nor turns into Connect', async () => {
  for (const replacement of [{ ...connected, pid: 43 }, idle]) {
    const f = fixture({ state: connected });
    await flush();
    f.server.state = { ...idle, ...replacement };
    await f.click('toggleBtn');
    assert.deepEqual(f.changes(), []);
    assert.equal(f.el('toggleBtn').dataset.action, replacement.running ? 'disconnect' : 'connect');
    assert.match(f.el('actionStatus').textContent, /状态已变化/);
  }
});

test('connect and disconnect reserve intent, honor accepted snapshots, and do not share native capability', async () => {
  const f = fixture();
  await flush();
  const first = deferred();
  f.server.onRequest = r => r.url === '/api/connect' ? first.promise : undefined;
  const connection = f.click('toggleBtn');
  assert.equal(f.el('toggleBtn').disabled, true);
  await f.click('toggleBtn', true);
  await flush();
  assert.deepEqual(f.changes().map(r => [r.url, r.method, r.body, r.headers]),
    [['/api/connect', 'POST', {}, { 'Content-Type': 'application/json', 'X-Mihomo-Lite': '1' }]]);
  first.resolve(http(202, { ...idle, busy: true, canConnect: false }));
  await connection;
  assert.equal(f.state(), 'busy');
  assert.equal(f.el('toggleBtn').disabled, true);
  f.emit(connected);
  assert.equal(f.el('toggleBtn').dataset.action, 'disconnect');
  f.server.onRequest = r => r.url === '/api/disconnect' ? http(202, idle) : undefined;
  await f.click('toggleBtn');
  assert.equal(f.changes().at(-1).url, '/api/disconnect');
  assert.equal(f.state(), 'disconnected');
});

test('waiting or running automatic reconnect can be cancelled even while busy', async () => {
  for (const waiting of [true, false]) {
    const f = fixture({ state: { busy: !waiting, canDisconnect: true, connectionRetry: { active: true, waiting } } });
    await flush();
    assert.equal(f.state(), waiting ? 'retry-waiting' : 'retrying');
    assert.equal(f.el('modeTun').disabled, true);
    assert.equal(f.el('toggleBtn').dataset.action, 'cancel-retry');
    assert.equal(f.el('toggleBtn').disabled, false);
    await f.change('modeTun', true, true);
    f.server.onRequest = r => r.url === '/api/disconnect' ? http(202, idle) : undefined;
    await f.click('toggleBtn');
    assert.deepEqual(f.changes().map(r => r.url), ['/api/disconnect']);
  }
});

test('a cancellable TUN start supersedes the in-flight connect reply', async () => {
  const f = fixture({ state: { connectionMode: 'tun' } });
  await flush();
  const connect = deferred();
  f.server.onRequest = r => r.url === '/api/connect' ? connect.promise : r.url === '/api/disconnect' ?
    http(202, { ...idle, connectionMode: 'tun' }) : undefined;
  const late = f.click('toggleBtn');
  await flush();
  f.emit({ busy: true, canConnect: false, canDisconnect: true });
  assert.equal(f.state(), 'tun-starting');
  assert.equal(f.el('toggleBtn').dataset.action, 'cancel-tun');
  assert.equal(f.el('toggleBtn').disabled, false);
  await f.click('toggleBtn');
  assert.deepEqual(f.changes().map(r => r.url), ['/api/connect', '/api/disconnect']);
  connect.resolve(http(409, { error: sensitive }));
  await late;
  assert.equal(f.state(), 'disconnected');
  assert.equal(f.el('actionStatus').textContent, '');
});

test('native mode radios switch only when disconnected and idle, and read back actual mode', async () => {
  const f = fixture();
  await flush();
  const change = deferred();
  f.server.onRequest = r => r.url === '/api/connection-mode' ? change.promise : undefined;
  const switchMode = f.change('modeTun', true);
  assert.equal(f.el('modeSystem').checked, true);
  assert.equal(f.el('modeTun').disabled, true);
  change.resolve(http(200, { ...idle, connectionMode: 'tun' }));
  await switchMode;
  assert.equal(f.el('modeTun').checked, true);
  assert.equal(f.el('modeSystem').checked, false);
  assert.deepEqual(f.changes().map(r => [r.url, r.method, r.body]), [['/api/connection-mode', 'PUT', { mode: 'tun' }]]);
  f.emit({ ...connected, connectionMode: 'tun', tunEnabled: true });
  assert.equal(f.el('modeSystem').disabled, true);
  await f.change('modeSystem', true, true);
  assert.equal(f.el('modeTun').checked, true);
  assert.equal(f.changes().length, 1);
});

test('card markup retains browser startup preference and no CMD controls', () => {
  assert.match(html, /启动时不打开管理页/);
  assert.doesNotMatch(html, /closeToTray|toggleConsole|切换控制台显示/);
});

test('two switches patch only their own key and honor partial readback or sanitized failure', async () => {
  const f = fixture();
  await flush();
  f.disclose();
  f.server.onRequest = r => {
    if (r.url !== '/api/settings') return;
    if ('silentStart' in r.body) return http(409, { error: sensitive });
    f.server.state = { ...f.server.state, ...r.body };
    return http(200, r.body);
  };
  await f.change('autoStart', true);
  assert.equal(f.el('autoStart').checked, true);
  await f.change('silentStart', true);
  assert.equal(f.el('silentStart').checked, false);
  assert.equal(f.el('silentStart').disabled, false);
  assert.match(f.el('actionStatus').textContent, /管理页.*诊断/);
  staysPrivate(f);
  assert.deepEqual(f.changes().map(r => [r.url, r.method, r.body]), [
    ['/api/settings', 'PUT', { autoStart: true }],
    ['/api/settings', 'PUT', { silentStart: true }],
  ]);
});

test('neither delayed settings writeback nor its follow-up GET can overwrite newer SSE', async () => {
  const f = fixture();
  await flush();
  f.disclose();
  const write = deferred(), read = deferred();
  f.server.onRequest = r => r.url === '/api/settings' ? write.promise : undefined;
  const it = f.change('autoStart', true);
  await flush();
  f.emit({ autoStart: true, silentStart: true });
  assert.equal(f.el('silentStart').checked, true);
  f.server.onRequest = r => r.url === '/api/state' ? read.promise : undefined;
  write.resolve(http(200, { autoStart: true, silentStart: false }));
  await flush();
  assert.equal(f.el('silentStart').checked, true);
  f.emit({ autoStart: false, silentStart: true });
  read.resolve(http(200, { ...idle, autoStart: true, silentStart: false }));
  await it;
  assert.deepEqual(toggles.map(id => f.el(id).checked), [false, true]);
});

test('system reconnect is secondary inside collapsed settings and unavailable in TUN mode', async () => {
  const f = fixture({ state: { ...connected, profilePending: true } });
  await flush();
  assert.equal(f.el('settingsGroup').open, false);
  assert.match(f.el('reconnectBtn').textContent, /应用配置/);
  await f.click('reconnectBtn', true);
  assert.deepEqual(f.changes(), []);
  f.disclose();
  f.server.onRequest = r => r.url === '/api/reconnect' ? http(202, { ...f.server.state, busy: true }) : undefined;
  await f.click('reconnectBtn');
  assert.deepEqual(f.changes().map(r => [r.url, r.method, r.body]), [['/api/reconnect', 'POST', {}]]);
  f.emit({ connectionMode: 'tun', tunEnabled: true, busy: false });
  assert.equal(f.el('reconnectBtn').hidden, true);
  await f.click('reconnectBtn', true);
  assert.equal(f.changes().length, 1);
});

test('desktop endpoints send only a named action and the capability header, with 204 success', async () => {
  const f = fixture({ state: connected });
  await flush();
  for (const id of ['openPanel', 'openLauncher']) await f.click(id);
  assert.deepEqual(f.changes().map(r => [r.url, r.method, r.body]), [
    ['/api/tray/action', 'POST', { action: 'open-panel' }],
    ['/api/tray/action', 'POST', { action: 'open-launcher' }],
  ]);
  for (const r of f.changes()) {
    assert.equal(r.headers['Content-Type'], 'application/json');
    assert.equal(r.headers['X-Mihomo-Lite'], '1');
    assert.equal(r.headers['X-Mihomo-Tray'], capability);
    assert.equal(r.redirect, 'error');
  }
  assert.equal(f.el('actionStatus').textContent, '');
  f.server.onRequest = () => http(409, { error: sensitive });
  await f.click('openLauncher');
  assert.match(f.el('actionStatus').textContent, /管理页.*诊断/);
  staysPrivate(f);
});

test('quit asks inline, focuses Cancel, resets on native hide or blur, and only submits after confirmation', async () => {
  const f = fixture();
  await flush();
  f.click('quitApp');
  assert.equal(f.el('quitConfirm').hidden, false);
  assert.equal(f.el('quitApp').attrs.get('aria-expanded'), 'true');
  assert.equal(f.focus(), 'cancelQuit');
  assert.deepEqual(f.changes(), []);
  f.click('cancelQuit');
  assert.equal(f.focus(), 'quitApp');
  for (const event of ['tray-hidden', 'blur']) {
    f.click('quitApp');
    f.window.emit(event);
    assert.equal(f.el('quitConfirm').hidden, true);
    await f.click('confirmQuit', true);
    assert.deepEqual(f.changes(), []);
  }
  f.click('quitApp');
  const escape = f.keydown({ key: 'Escape' });
  assert.equal(escape.prevented, true);
  assert.equal(f.keydown({ key: 'Escape', repeat: true }).prevented, false);
  assert.equal(f.el('quitConfirm').hidden, true);
  await escape.result;
  f.click('quitApp');
  const quit = f.click('confirmQuit');
  await f.click('confirmQuit', true);
  await quit;
  assert.deepEqual(f.changes().map(r => r.body.action), ['hide', 'quit']);
  assert.equal(f.state(), 'quitting');
});

test('desktop theme overrides local preference, caches only valid values, and follows system live', async () => {
  const f = fixture({ appearance: 'light', media: { [colorScheme]: true } });
  await flush();
  assert.equal(f.root.dataset.theme, 'light');
  f.emit({ trayAppearance: 'dark' });
  assert.equal(f.root.dataset.theme, 'dark');
  assert.equal(f.storage.get(themeKey), 'dark');
  f.emit({ trayAppearance: 'malformed' });
  assert.equal(f.storage.get(themeKey), 'dark');
  f.emit({ trayAppearance: 'system' });
  assert.equal(f.storage.get(themeKey), 'system');
  f.setMedia(colorScheme, false);
  assert.equal(f.root.dataset.theme, 'light');
  assert.equal(f.layout.at(-1).dark, false);
  f.setMedia(colorScheme, true);
  assert.equal(f.root.dataset.theme, 'dark');
  assert.equal(f.layout.at(-1).dark, true);
});

test('browser preview ignores shared preference and still responds to local and system changes', async () => {
  const f = fixture({ preview: true, appearance: 'system' });
  await flush();
  f.emit({ trayAppearance: 'dark' });
  assert.equal(f.root.dataset.theme, 'light');
  assert.equal(f.storage.get(themeKey), 'system');
  f.setMedia(colorScheme, true);
  assert.equal(f.root.dataset.theme, 'dark');
  f.storage.set(themeKey, 'light');
  f.window.emit('storage', { key: themeKey });
  assert.equal(f.root.dataset.theme, 'light');
  assert.deepEqual(f.layout, []);
  const noStorage = fixture({ brokenStorage: true, media: { [colorScheme]: true } });
  await flush();
  assert.equal(noStorage.root.dataset.theme, 'dark');
  noStorage.emit({ trayAppearance: 'light' });
  assert.equal(noStorage.root.dataset.theme, 'light');
});

test('layout measures natural height after load, tracks disclosure and resize, and clears acrylic for preferences', async () => {
  const f = fixture({ readyState: 'interactive' });
  await flush();
  f.setMedia(colorScheme, true);
  assert.deepEqual(f.layout, []);
  f.load();
  assert.equal(f.observed(), 'trayCard');
  const base = { type: 'layout', height: 335, dark: true, clearBackdrop: false };
  assert.deepEqual(f.layout, [base]);
  f.setHeight(463.1);
  f.disclose();
  f.resize(463.8);
  assert.deepEqual(f.layout.at(-1), { ...base, height: 464 });
  assert.equal(f.layout.length, 2);
  f.root.dataset.backdrop = 'acrylic';
  f.setMedia(forcedColors, true);
  f.setMedia(reduceTransparency, true);
  f.setMedia(forcedColors, false);
  assert.deepEqual(f.layout.at(-1), { ...base, height: 464, clearBackdrop: true });
  assert.equal(f.layout.length, 3);
  f.setMedia(reduceTransparency, false);
  assert.deepEqual(f.layout.at(-1), { ...base, height: 464 });
  f.setHeight(334.25);
  f.disclose(false);
  assert.deepEqual(f.layout.at(-1), base);
});

test('preflight has a bounded deadline and does not submit a mutation after transport timeout', async () => {
  const f = fixture();
  await flush();
  f.server.onRequest = ({ signal }) => new Promise((_, reject) => signal.addEventListener('abort', () => reject(new Error('synthetic timeout'))));
  const action = f.click('toggleBtn');
  assert.equal(f.timers.size, 1);
  const [{ callback, ms }] = f.timers.values();
  assert.equal(ms, 5000);
  callback();
  await action;
  assert.equal(f.state(), 'unavailable');
  assert.equal(f.timers.size, 0);
  assert.deepEqual(f.changes(), []);
});

test('TUN setup button follows Scheme 1 visibility, runs parameterless POST without 5s UAC abort, and keeps privacy', async () => {
  const pendingSetup = deferred();
  const f = fixture({
    state: { ...idle, connectionMode: 'system', canRepairTun: false },
    request(req) {
      if (req.url === '/api/tun/setup' && req.method === 'POST') return pendingSetup.promise;
    },
  });
  await flush();
  assert.equal(f.el('tunSetupBtn').hidden, true);
  assert.equal(f.el('tunSetupBtn').disabled, true);

  f.emit({ connectionMode: 'tun', canRepairTun: false, running: false, tunEnabled: false });
  assert.equal(f.el('tunSetupBtn').hidden, false);
  assert.equal(f.el('tunSetupBtn').disabled, true);

  f.emit({ canRepairTun: true, tunInstallRequired: true, connectionError: sensitive, lastError: sensitive });
  assert.equal(f.state(), 'attention');
  assert.equal(f.el('pillText').textContent, '需安装 TUN 组件');
  assert.match(f.el('stateHint').textContent, /安装／修复 TUN 组件/);
  assert.equal(f.el('tunSetupBtn').hidden, false);
  assert.equal(f.el('tunSetupBtn').disabled, false);
  assert.equal(f.el('tunSetupBtn').dataset.tone, 'warning');
  assert.equal(f.el('tunSetupText').textContent, '安装／修复 TUN 组件');
  staysPrivate(f);

  const run = f.click('tunSetupBtn');
  await flush();
  assert.equal(f.changes().length, 1);
  const req = f.changes()[0];
  assert.equal(req.url, '/api/tun/setup');
  assert.equal(req.method, 'POST');
  assert.equal(req.body, undefined);
  assert.deepEqual(req.headers, { 'X-Mihomo-Lite': '1' });
  assert.equal(f.timers.size, 0, 'in-flight UAC setup must not abort at 5s');
  assert.equal(f.el('tunSetupBtn').disabled, true);
  assert.equal(f.el('tunSetupBtn').dataset.tone, '');
  assert.equal(f.el('tunSetupText').textContent, '正在安装／修复 TUN 组件…');

  f.emit({ busy: true, tunSetupRunning: true, canRepairTun: false });
  assert.equal(f.state(), 'busy');
  assert.equal(f.el('pillText').textContent, '准备 TUN 组件…');
  assert.match(f.el('stateHint').textContent, /Windows 权限提示/);

  f.server.state = { ...f.server.state, busy: false, tunSetupRunning: false, tunInstallRequired: false, connectionError: '', lastError: '', canRepairTun: true };
  pendingSetup.resolve(http(200, { message: 'TUN 组件已就绪 ' + sensitive }));
  await run;
  assert.equal(f.state(), 'disconnected');
  assert.equal(f.el('tunSetupBtn').dataset.tone, '');
  assert.equal(f.el('actionStatus').textContent, 'TUN 组件已就绪，未启动 TUN。');
  assert.equal(f.el('tunSetupBtn').disabled, false);
  staysPrivate(f);

  f.emit({ running: true, tunEnabled: true, canRepairTun: false });
  assert.equal(f.el('tunSetupBtn').hidden, true);
});

test('TUN setup button aborts stale preflight and reports safe notice on 409 failure', async () => {
  const f = fixture({ state: { ...idle, connectionMode: 'tun', canRepairTun: true } });
  await flush();
  f.server.state = { ...f.server.state, connectionMode: 'system', canRepairTun: false };
  await f.click('tunSetupBtn');
  assert.deepEqual(f.changes(), []);
  assert.match(f.el('actionStatus').textContent, /状态已变化/);

  f.emit({ connectionMode: 'tun', canRepairTun: true });
  f.server.onRequest = req => {
    if (req.url === '/api/tun/setup' && req.method === 'POST') return http(409, { error: sensitive });
  };
  await f.click('tunSetupBtn');
  assert.equal(f.changes().length, 1);
  assert.match(f.el('actionStatus').textContent, /管理页.*诊断/);
  staysPrivate(f);
});
