'use strict';

// Run through TestUIMicaPolishBrowser, which assigns this process to its Windows
// Job before writing the private loopback manifest to stdin. No npm packages.
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { createHash } = require('node:crypto');
const fs = require('node:fs');
const path = require('node:path');
const { setTimeout: delay } = require('node:timers/promises');

const results = { checks: [], failures: [], observations: {}, screenshots: [] };
function pass(description) {
  results.checks.push(description);
  console.log('PASS ' + description);
}

async function until(probe, description, timeout = 8000) {
  const deadline = performance.now() + timeout;
  do {
    const value = await probe();
    if (value) return value;
    await delay(40);
  } while (performance.now() < deadline);
  throw new Error('Timed out: ' + description);
}

async function readFixture() {
  assert.equal(process.env.MIHOMOLITE_TEST_UI_MICA_POLISH_BROWSER, '1', 'requires the opt-in Go runner');
  const run = path.resolve(process.cwd());
  assert.match(run, /[\\/]\.cache[\\/]tests[\\/]ui-mica-polish[\\/]run-\d+$/i);
  let input = '';
  for await (const chunk of process.stdin.setEncoding('utf8')) {
    input += chunk;
    assert.ok(input.length <= 16384, 'oversized fixture manifest');
  }
  const fixture = JSON.parse(input);
  assert.match(fixture.url, /^http:\/\/127\.0\.0\.1:\d{1,5}$/);
  assert.ok(Number(new URL(fixture.url).port) > 0 && new URL(fixture.url).port !== '17653');
  assert.match(fixture.token, /^[a-f0-9]{64}$/);
  assert.ok(path.isAbsolute(fixture.edge) && /^msedge\.exe$/i.test(path.basename(fixture.edge)));
  assert.equal(fixture.profiles.length, 2);
  return fixture;
}

// Reuse Go's owned process/manifest runner; the existing Node suites are
// standalone entry points and don't export their CDP clients.
async function connect(profile, stopped) {
  const url = await until(() => {
    if (stopped()) throw new Error('Edge exited before opening its debugging socket');
    try {
      const [port, socket] = fs.readFileSync(path.join(profile, 'DevToolsActivePort'), 'utf8').trim().split(/\r?\n/);
      if (/^\d{1,5}$/.test(port) && Number(port) > 0 && Number(port) <= 65535 && port !== '17653' &&
          /^\/devtools\/browser\/[a-f0-9-]+$/i.test(socket)) return 'ws://127.0.0.1:' + port + socket;
    } catch (error) {
      if (error.code !== 'ENOENT') throw error;
    }
    return null;
  }, 'owned Edge debugging port');
  const socket = new WebSocket(url);
  await new Promise((resolve, reject) => {
    const timer = setTimeout(() => { socket.close(); reject(new Error('Edge debug socket did not open')); }, 5000);
    socket.addEventListener('open', () => { clearTimeout(timer); resolve(); }, { once: true });
    socket.addEventListener('error', () => { clearTimeout(timer); reject(new Error('Edge debug socket error')); }, { once: true });
  });
  let id = 0;
  const waiting = new Map();
  const events = new Map();
  socket.addEventListener('message', event => {
    const msg = JSON.parse(String(event.data));
    if (msg.id) {
      const pending = waiting.get(msg.id);
      if (!pending) return;
      waiting.delete(msg.id);
      clearTimeout(pending.timer);
      if (msg.error) pending.reject(new Error(pending.method + ': ' + msg.error.message));
      else pending.resolve(msg.result);
    } else {
      Promise.resolve().then(() => events.get(msg.method)?.(msg.params, msg.sessionId)).catch(error => {
        if (!cdp.closing) results.failures.push(error.message);
      });
    }
  });
  socket.addEventListener('close', () => {
    for (const { method, timer, reject } of waiting.values()) {
      clearTimeout(timer);
      reject(new Error('Edge disconnected during ' + method));
    }
    waiting.clear();
  });
  const cdp = {
    socket, events, closing: false,
    send(method, params = {}, sessionId) {
      return new Promise((resolve, reject) => {
        if (socket.readyState !== WebSocket.OPEN) return reject(new Error('Edge debugging socket is closed'));
        const next = ++id;
        const timer = setTimeout(() => {
          waiting.delete(next);
          reject(new Error('CDP command timed out: ' + method));
        }, 7000);
        waiting.set(next, { method, timer, resolve, reject });
        socket.send(JSON.stringify({ id: next, method, params, sessionId }));
      });
    },
  };
  return cdp;
}

const keyCodes = { Tab: 9, Enter: 13, Escape: 27, Backspace: 8, ArrowLeft: 37, ArrowUp: 38, ArrowRight: 39, ArrowDown: 40, a: 65, s: 83 };
const outageError = 'net::ERR_INTERNET_DISCONNECTED';
class Page {
  constructor(cdp, session, fixture, scenario) {
    this.cdp = cdp;
    this.session = session;
    this.requests = new Map();
    this.choosers = [];
    this.intercepts = new Map();
    this.outageRequests = new Set();
    this.consoleErrors = [];
    this.scriptErrors = [];
    this.fixtureHeaders = { 'X-Mihomo-Draft-Browser-Fixture': fixture.token, 'X-Mihomo-Mica-Fixture-Scenario': scenario };
  }
  send(method, params) { return this.cdp.send(method, params, this.session); }
  async eval(fn, ...args) {
    const { result, exceptionDetails } = await this.send('Runtime.evaluate', {
      expression: '(' + fn.toString() + ')(...' + JSON.stringify(args) + ')', returnByValue: true, awaitPromise: true,
    });
    if (exceptionDetails) throw new Error(result.description || exceptionDetails.text);
    return result.value;
  }
  async goto(url) {
    const { errorText } = await this.send('Page.navigate', { url });
    assert.ok(!errorText, errorText);
  }
  viewport(width, height, mobile = false) {
    return this.send('Emulation.setDeviceMetricsOverride', { width, height, deviceScaleFactor: 1, mobile });
  }
  inputMetrics() {
    return this.eval(() => ({ width: innerWidth, height: innerHeight, touchPoints: navigator.maxTouchPoints,
      pointer: ['fine', 'coarse', 'none'].find(type => matchMedia(`(pointer: ${type})`).matches) }));
  }
  async pointerViewport(width, height, coarse) {
    await this.send('Emulation.setTouchEmulationEnabled', coarse ? { enabled: true, maxTouchPoints: 1 } : { enabled: false });
    await this.viewport(width, height, coarse);
    const pointer = coarse ? 'coarse' : 'fine';
    let actual;
    await until(async () => {
      actual = await this.inputMetrics();
      // A hybrid Windows host can expose real touch points even with a fine primary pointer.
      return actual.width === width && actual.height === height && actual.pointer === pointer && (!coarse || actual.touchPoints > 0);
    }, `${width}×${height} viewport with ${pointer} pointer`).catch(error => {
      throw new Error(`${error.message}; Edge reported ${JSON.stringify(actual)}`);
    });
  }
  media(overrides = {}) {
    const features = { 'prefers-reduced-motion': 'no-preference', 'prefers-reduced-transparency': 'no-preference', 'forced-colors': 'none', ...overrides };
    return this.send('Emulation.setEmulatedMedia', { features: Object.entries(features).map(([name, value]) => ({ name, value })) });
  }
  async point(selector, label = null, scroll = true) {
    return until(() => this.eval((selector, label, scroll) => {
      const el = [...document.querySelectorAll(selector)].find(el =>
        (label === null || el.textContent.trim() === label) && !el.disabled && el.getClientRects().length);
      if (!el) return null;
      if (scroll) el.scrollIntoView({ block: 'center', inline: 'nearest', behavior: 'instant' });
      const r = el.getBoundingClientRect();
      const x = (r.left + r.right) / 2, y = (r.top + r.bottom) / 2;
      return el.contains(document.elementFromPoint(x, y)) ? { x, y } : null;
    }, selector, label, scroll), 'pointer hit target ' + selector + (label ? ' (' + label + ')' : ''));
  }
  async clickAt(point) {
    await this.send('Input.dispatchMouseEvent', { type: 'mousePressed', ...point, button: 'left', clickCount: 1 });
    await this.send('Input.dispatchMouseEvent', { type: 'mouseReleased', ...point, button: 'left', clickCount: 1 });
  }
  async click(selector, label = null, scroll = true) { await this.clickAt(await this.point(selector, label, scroll)); }
  move(point) { return this.send('Input.dispatchMouseEvent', { type: 'mouseMoved', ...point }); }
  async tapAt(point) {
    await this.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [point] });
    await this.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] });
  }
  async swipe(from, to) {
    await this.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [from] });
    for (let i = 1; i <= 6; i++) {
      const y = from.y + (to.y - from.y) * i / 6;
      await this.send('Input.dispatchTouchEvent', { type: 'touchMove', touchPoints: [{ x: from.x, y }] });
    }
    await this.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] });
  }
  async key(key, modifiers = 0) {
    const code = key.length === 1 ? 'Key' + key.toUpperCase() : key;
    const params = { key, code, windowsVirtualKeyCode: keyCodes[key], modifiers };
    // Enter needs its character phase for default activation on a native summary.
    const down = key === 'Enter' && !modifiers ? { type: 'keyDown', text: '\r', unmodifiedText: '\r' } : { type: 'rawKeyDown' };
    await this.send('Input.dispatchKeyEvent', { ...down, ...params });
    await this.send('Input.dispatchKeyEvent', { type: 'keyUp', ...params });
  }
  async fill(selector, text) {
    await until(async () => {
      await this.click(selector);
      return this.eval(selector => document.activeElement.matches(selector), selector);
    }, 'pointer focuses editable field ' + selector);
    await this.key('a', 2);
    if (text) await this.send('Input.insertText', { text });
    else await this.key('Backspace');
    assert.equal(await this.eval(selector => document.querySelector(selector).value, selector), text, selector);
  }
  visible(selector) {
    return this.eval(selector => !!document.querySelector(selector)?.getClientRects().length, selector);
  }
  async tab(view) {
    if (!await this.visible('#mainTabs')) await this.click('#pagePickerToggle');
    await this.click(`button[data-view="${view}"]`);
  }
  calls(method, pathname) {
    return [...this.requests.values()].filter(request => request.method === method && request.pathname === pathname);
  }
  async afterRequest(method, pathname, previous) {
    const request = await until(() => this.calls(method, pathname)[previous]?.status &&
      this.calls(method, pathname)[previous], method + ' ' + pathname + ' response');
    assert.equal(request.status, 200, method + ' ' + pathname);
    assert.equal(this.calls(method, pathname).length, previous + 1, 'exactly one request for this action');
    return request;
  }
  async setFixtureState(state) {
    await this.send('Network.setExtraHTTPHeaders', { headers: { ...this.fixtureHeaders, 'X-Mihomo-Mica-Fixture-State': state } });
    // Exercise the normal visibility-driven HTTP refresh, not the title renderer directly.
    await this.eval(() => document.dispatchEvent(new Event('visibilitychange')));
  }
  async fulfillJSON(requestId, body) {
    await this.send('Fetch.fulfillRequest', { requestId, responseCode: 200,
      responseHeaders: [{ name: 'Content-Type', value: 'application/json' }],
      body: Buffer.from(JSON.stringify(body), 'utf8').toString('base64') });
  }
  async responseJSON(request) {
    await until(() => request.finished, `response completed for ${request.pathname}`);
    const { body, base64Encoded } = await this.send('Network.getResponseBody', { requestId: request.id });
    return JSON.parse(base64Encoded ? Buffer.from(body, 'base64').toString('utf8') : body);
  }
  async screenshot(name, visual = false) {
    const file = name + '.png';
    let viewport;
    if (visual) {
      const { pointer } = await this.inputMetrics();
      if (pointer !== 'coarse') await this.move({ x: 1, y: 1 }); // Nothing hoverable behind the corner.
      viewport = await this.eval(async () => {
        await document.fonts.ready;
        await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
        return { width: innerWidth, height: innerHeight, theme: document.documentElement.dataset.theme };
      });
      viewport.pointer = pointer;
    }
    const { data } = await this.send('Page.captureScreenshot', { format: 'png' });
    const png = Buffer.from(data, 'base64');
    if (visual) {
      assert.equal(png.subarray(0, 8).toString('hex'), '89504e470d0a1a0a', file + ' is a real PNG');
      assert.deepEqual([png.readUInt32BE(16), png.readUInt32BE(20)], [viewport.width, viewport.height]);
      results.screenshots.push({ file, ...viewport, bytes: png.length, sha256: createHash('sha256').update(png).digest('hex') });
    }
    fs.writeFileSync(file, png, { flag: 'wx' });
  }
  visual(label) { return this.screenshot(`v${results.appVersion}-${label}`, true); }
}

async function newPage(cdp, fixture, browserContextId, scenario) {
  const { targetId } = await cdp.send('Target.createTarget', { url: 'about:blank', browserContextId });
  const { sessionId } = await cdp.send('Target.attachToTarget', { targetId, flatten: true });
  const page = new Page(cdp, sessionId, fixture, scenario);
  const on = (event, listener) => cdp.events.set(event, (params, owner) => {
    if (!cdp.closing && owner === sessionId) return listener(params);
  });
  on('Fetch.requestPaused', async ({ requestId, networkId, request }) => {
    const url = new URL(request.url);
    if (url.origin !== fixture.url || !request.url.startsWith(fixture.url + '/')) {
      await page.send('Fetch.failRequest', { requestId, errorReason: 'BlockedByClient' });
      results.failures.push('Blocked out-of-fixture HTTP traffic: ' + url.origin);
      return;
    }
    const key = `${request.method} ${url.pathname}`;
    const intercept = page.intercepts.get(key);
    if (intercept) await intercept(requestId, networkId);
    else await page.send('Fetch.continueRequest', { requestId });
  });
  on('Page.javascriptDialogOpening', async ({ type, message }) => {
    results.failures.push('Unexpected native dialog (' + type + '): ' + message);
    await page.send('Page.handleJavaScriptDialog', { accept: false });
  });
  on('Runtime.exceptionThrown', ({ exceptionDetails }) => {
    page.scriptErrors.push(exceptionDetails.exception?.description || exceptionDetails.text);
  });
  on('Runtime.consoleAPICalled', ({ type, args }) => {
    if (type === 'error' || type === 'assert') {
      page.scriptErrors.push('JavaScript console.' + type + ': ' + args.map(arg => arg.value ?? arg.description).join(' '));
    }
  });
  on('Log.entryAdded', ({ entry }) => { if (entry.level === 'error') page.consoleErrors.push(entry); });
  on('Page.fileChooserOpened', event => page.choosers.push(event));
  on('Network.requestWillBeSent', ({ requestId, request }) => {
    const url = new URL(request.url);
    if (url.origin !== fixture.url) return;
    page.requests.set(requestId, { id: requestId, method: request.method, pathname: url.pathname, query: url.search, body: request.postData });
  });
  on('Network.responseReceived', ({ requestId, response }) => {
    const request = page.requests.get(requestId);
    if (request) {
      request.status = response.status;
      if (response.status >= 400) results.failures.push(`${request.method} ${request.pathname} → HTTP ${response.status}`);
    }
  });
  on('Network.loadingFinished', ({ requestId }) => {
    const request = page.requests.get(requestId);
    if (request) request.finished = true;
  });
  on('Network.loadingFailed', ({ requestId, errorText, canceled }) => {
    const request = page.requests.get(requestId);
    if (request) request.failed = { errorText, canceled };
  });
  cdp.events.set('Browser.downloadWillBegin', () => results.failures.push('Unexpected browser download'));
  await cdp.send('Browser.setDownloadBehavior', { behavior: 'deny', eventsEnabled: true, browserContextId });
  for (const domain of ['Page', 'Runtime', 'Log', 'DOM', 'Fetch']) await page.send(domain + '.enable');
  await page.send('Network.enable', { maxPostDataSize: 4096 });
  await page.send('Network.setExtraHTTPHeaders', { headers: page.fixtureHeaders });
  await page.send('Page.setInterceptFileChooserDialog', { enabled: true });
  if (scenario === 'settings-and-logs') {
    // Observe the live timer without changing its schedule or the function it calls.
    // Verifies Resume dispatched a new read before the next periodic opportunity.
    const observePollTicks = () => {
      const nativeSetInterval = window.setInterval;
      window.micaLogPollTicks = 0;
      window.setInterval = (fn, ms, ...args) => nativeSetInterval.call(window, fn?.name === 'pollVisibleLogs'
        ? (...callArgs) => { window.micaLogPollTicks++; fn(...callArgs); }
        : fn, ms, ...args);
    };
    await page.send('Page.addScriptToEvaluateOnNewDocument', { source: `(${observePollTicks.toString()})()` });
  }
  await page.viewport(1280, 1100);
  await page.send('Page.bringToFront');
  return page;
}

const optionButtons = '#uiDialogActions button';
const dialog = '#uiDialog:modal';
const activeText = page => page.eval(() => document.activeElement?.textContent.trim());
const ruleValues = page => page.eval(() => [...document.querySelectorAll('#rulesList .rule-value')].map(el => el.firstChild.textContent));
const ruleSnapshot = page => page.eval(() => ({
  rows: [...document.querySelectorAll('#rulesList .rule-row')].map(row => ({ text: row.textContent, selected: row.querySelector('input').checked })),
  storage: Object.entries(localStorage).filter(([key]) => key.endsWith(':rules')),
  saveDisabled: document.querySelector('#saveRules').disabled,
}));

async function chooseFixtureFile(page, trigger, filename) {
  const previous = page.choosers.length;
  await page.click(trigger);
  const file = await until(() => page.choosers[previous], 'Edge file chooser for ' + trigger);
  assert.ok(file.backendNodeId, 'file chooser attached to an actual Edge input');
  await page.send('DOM.setFileInputFiles', { files: [filename], backendNodeId: file.backendNodeId });
}

async function checkImportChoices(page) {
  await until(() => page.visible(dialog), 'rule import choices in the shared modal');
  assert.deepEqual(await page.eval(selector => [...document.querySelectorAll(selector)].map(b => b.textContent.trim()), optionButtons),
    ['取消', '合并到现有规则', '覆盖现有规则']);
  assert.equal(await activeText(page), '取消');
}

async function openImport(page, filename) {
  await chooseFixtureFile(page, '#importRules', filename);
  await checkImportChoices(page);
}

async function closedImport(page) {
  await until(() => page.eval(() => !document.querySelector('#uiDialog').open && !document.querySelector('#importRulesFile').files.length), 'import dialog close and input reset');
}

async function dropFiles(page, selector, files) {
  // Scripted DataTransfer in real Edge, not a native Explorer drag session.
  const events = await page.eval((selector, files) => {
    const target = document.querySelector(selector);
    const dataTransfer = new DataTransfer();
    for (const { name, text, size } of files) {
      const padding = size === undefined ? '' : 'x'.repeat(size - new TextEncoder().encode(text).length);
      dataTransfer.items.add(new File([text, padding], name));
    }
    const dispatch = type => !target.dispatchEvent(new DragEvent(type, { dataTransfer, bubbles: true, cancelable: true }));
    const dragover = dispatch('dragover');
    const highlight = target.classList.contains('drag-over');
    dispatch('dragleave');
    const leaveClears = !target.classList.contains('drag-over');
    dispatch('dragover');
    const drop = dispatch('drop');
    return [dragover, highlight, leaveClears, drop, !target.classList.contains('drag-over')];
  }, selector, files);
  assert.deepEqual(events, [true, true, true, true, true], `${selector}: file drop is intercepted and highlight is cleared`);
}

function expectToast(page, pattern) {
  return until(() => page.eval((source, flags) => {
    const toast = document.querySelector('#toast.show');
    return toast && new RegExp(source, flags).test(toast.textContent);
  }, pattern.source, pattern.flags), 'toast ' + pattern);
}

function backdropPoint(page) {
  return page.eval(() => {
    const r = document.querySelector('#uiDialog').getBoundingClientRect();
    return [{ x: 8, y: 8 }, { x: innerWidth - 8, y: innerHeight - 8 }].find(({ x, y }) =>
      x < r.left || x > r.right || y < r.top || y > r.bottom);
  });
}

async function smokeRules(page, fixture) {
  await page.tab('rulesView');
  const seed = fixture.rule.value;
  await until(async () => (await ruleValues(page))[0] === seed, 'saved synthetic rule row');
  await page.click('#rulesList .rule-row input[type="checkbox"]');
  const clean = await ruleSnapshot(page);
  assert.equal(clean.storage.length, 0);
  const writeNum = page.calls('PUT', '/api/rules').length;
  const domains = ['fixture-merge-one.invalid', 'fixture-merge-two.invalid'];
  const importFile = path.resolve('fixture-rules.json');
  const json = JSON.stringify(domains.map((value, i) => ({
    id: 'mica-rule-' + i, value, type: 'DOMAIN', policy: 'DIRECT', enabled: true,
  })));
  fs.writeFileSync(importFile, json, { flag: 'wx' });
  const dropRuleFile = { name: 'synthetic.JSON', text: json };
  for (const [files, error] of [
    [[{ ...dropRuleFile, name: 'rules.txt' }], /仅支持.*\.json/],
    [[dropRuleFile, dropRuleFile], /只能导入一个文件/],
  ]) {
    await dropFiles(page, '#rulesView', files);
    await expectToast(page, error);
    assert.equal(await page.visible(dialog), false);
    assert.deepEqual(await ruleSnapshot(page), clean);
  }
  await dropFiles(page, '#rulesView', [{ name: 'invalid.json', text: '{not json' }]);
  await checkImportChoices(page);
  await page.click(optionButtons, '覆盖现有规则');
  await expectToast(page, /导入失败/);
  await closedImport(page);
  assert.deepEqual(await ruleSnapshot(page), clean);
  await openImport(page, importFile);
  await page.screenshot('rules-import-choices');
  await page.click(optionButtons, '取消');
  await closedImport(page);
  assert.deepEqual(await ruleSnapshot(page), clean);
  assert.equal(await page.visible('#rulesDraftBanner'), false);
  pass('Rule drop rejects wrong extensions, multiple files and malformed JSON; the picker still opens the three choices and Cancel preserves all state');

  await dropFiles(page, '#rulesView', [dropRuleFile]);
  await checkImportChoices(page);
  await page.click(optionButtons, '合并到现有规则');
  await closedImport(page);
  await until(async () => (await ruleValues(page)).length === domains.length + 1, 'merged rule rows');
  assert.deepEqual(await ruleValues(page), [seed, ...domains]);
  assert.equal(await page.visible('#rulesDraftBanner'), true);
  const dirty = await ruleSnapshot(page);
  assert.ok(dirty.storage.length === 1 && !dirty.saveDisabled, 'merged unsaved draft retained in browser');
  pass('Merge appends both imported rules in order and exposes an unsaved draft banner');

  await dropFiles(page, '#rulesView', [dropRuleFile]);
  await checkImportChoices(page);
  await page.key('Escape');
  await closedImport(page);
  assert.deepEqual(await ruleSnapshot(page), dirty);
  pass('Escape from a dropped rule import preserves the existing dirty rule draft byte-for-byte');

  await dropFiles(page, '#rulesView', [dropRuleFile]);
  await checkImportChoices(page);
  await page.click(optionButtons, '覆盖现有规则');
  await closedImport(page);
  await until(async () => (await ruleValues(page)).length === domains.length, 'overwritten rule rows');
  assert.deepEqual(await ruleValues(page), domains);
  assert.equal(page.calls('PUT', '/api/rules').length, writeNum, 'import choices never save to the backend');
  pass('Overwrite replaces the full in-browser list and neither import mode saves it silently');

  await smokeToast(page);
  await page.click('#rulesList .rule-actions button.delete');
  await until(() => page.visible(dialog), 'destructive dialog');
  const { root } = await page.send('DOM.getDocument');
  const { nodeId } = await page.send('DOM.querySelector', { nodeId: root.nodeId, selector: '#uiDialog' });
  const { nodes } = await page.send('Accessibility.getPartialAXTree', { nodeId, fetchRelatives: false });
  assert.ok(nodes.some(node => !node.ignored && node.role?.value === 'alertdialog' && node.name?.value), 'named alertdialog in Edge accessibility tree');
  assert.equal(await activeText(page), '取消');
  const outside = await backdropPoint(page);
  assert.ok(outside, 'tested pointer is physically on the backdrop');
  await page.clickAt(outside);
  assert.equal(await page.visible(dialog), true, 'backdrop cannot dismiss destructive alertdialog');
  assert.deepEqual(await ruleValues(page), domains);
  await page.screenshot('rule-delete-alertdialog');
  await page.key('Escape');
  await until(async () => !await page.visible(dialog), 'Escape dismisses destructive confirmation');
  assert.deepEqual(await ruleValues(page), domains);
  pass('Dangerous delete exposes a named alertdialog, focuses Cancel, ignores a backdrop click and Escape does not delete');

  const beforeTest = page.calls('GET', '/api/rules/test').length;
  await page.fill('#ruleTestInput', seed);
  await imeEnter(page, '#ruleTestInput');
  assert.equal(page.calls('GET', '/api/rules/test').length, beforeTest, 'IME cannot trigger rule simulation');
  await page.key('Enter');
  const test = await page.afterRequest('GET', '/api/rules/test', beforeTest);
  assert.deepEqual(Object.fromEntries(new URLSearchParams(test.query)), { q: seed, kind: 'destination' });
  await until(() => page.eval(() => document.querySelector('#ruleTestResult').textContent.includes('模拟命中')), 'ordinary Enter rendered rule result');
  pass('Rule simulator ignores both IME Enter signals and ordinary Enter issues one correctly bound GET');

  for (const field of ['#ruleValue', '#ruleNote']) {
    const value = field.slice(1).toLowerCase() + '.invalid';
    await page.click('#addRule');
    await page.fill('#ruleValue', value);
    if (field === '#ruleNote') await page.fill(field, 'Mica IME synthetic note');
    const before = await ruleSnapshot(page);
    await imeEnter(page, field);
    assert.ok(await page.visible('#ruleForm'));
    assert.deepEqual(await ruleSnapshot(page), before);
    await page.key('Enter');
    await until(async () => (await ruleValues(page)).includes(value) && !await page.visible('#ruleForm'), field + ' plain Enter commits the local form');
  }
  pass('Rule value and note fields both ignore IME Enter and ordinary Enter commits their form without an HTTP save');
  assert.equal(page.calls('PUT', '/api/rules').length, writeNum);
  await page.tab('connectionView');
  await page.click('#draftDiscard');
  await until(() => page.visible('#connectionView.active'), 'discarding only the synthetic draft');
}

async function smokeRuleSearch(page, fixture) {
  await page.tab('rulesView');
  const initial = [fixture.rule.value, '192.0.2.0/24', 'tail.browser-fixture.invalid'];
  await until(async () => (await ruleValues(page)).length === initial.length, 'three saved search fixtures');
  assert.deepEqual(await ruleValues(page), initial);
  const writeNum = page.calls('PUT', '/api/rules').length;
  for (const [query, values] of [
    [' DOMAIN-SUFFIX ', [initial[2]]], ['IPv4 网段', [initial[1]]],
    ['TAIL.BROWSER-FIXTURE', [initial[2]]], ['reject', [initial[1]]],
    ['专用 marker', [initial[2]]], ['not-in-any-rule', []],
  ]) {
    await page.fill('#ruleSearch', query);
    assert.deepEqual(await ruleValues(page), values, 'matching ' + query);
    const snapshot = await ruleSnapshot(page);
    assert.deepEqual(snapshot.storage, []);
    assert.ok(snapshot.saveDisabled, 'search does not mark the list as modified');
  }
  assert.equal(page.calls('PUT', '/api/rules').length, writeNum);
  pass('Case-insensitive rule search filters display by raw/localized type, value, policy and note without edits');

  await page.fill('#ruleSearch', 'marker');
  assert.deepEqual(await ruleValues(page), [initial[2]]);
  await page.viewport(1100, 754);
  await page.fill('#ruleTestInput', 'preview.example.invalid'); // Display only reserved fixture domains, not the default example.
  await page.click('#rulesView h2', '自定义规则'); // Remove the edit caret without changing the filtered state.
  await page.eval(() => scrollTo(0, 0));
  await page.visual('rules-filter-pin');
  await page.click('#rulesList .rule-row button[aria-label="置顶"]'); // Shown at index 0, actually index 2.
  await page.fill('#ruleSearch', '');
  const reordered = [initial[2], initial[0], initial[1]];
  assert.deepEqual(await ruleValues(page), reordered);
  assert.deepEqual(await page.eval(() => [...document.querySelectorAll('#rulesList button[aria-label="置顶"]')].map(b => b.disabled)), [true, false, false]);
  const draft = await ruleSnapshot(page);
  assert.ok(!draft.saveDisabled && draft.storage.length === 1 && await page.visible('#rulesDraftBanner'));
  assert.deepEqual(JSON.parse(draft.storage[0][1]).rules.map(rule => rule.value), reordered);
  assert.equal(page.calls('PUT', '/api/rules').length, writeNum);
  await page.click('#saveRules');
  const saved = await page.afterRequest('PUT', '/api/rules', writeNum);
  assert.deepEqual(JSON.parse(saved.body).rules.map(rule => rule.value), reordered);
  await until(async () => (await ruleSnapshot(page)).saveDisabled && !await page.visible('#rulesDraftBanner'), 'explicit rule save clears the draft');
  await page.tab('connectionView');
  await page.tab('rulesView');
  await until(async () => (await ruleValues(page)).join() === reordered.join(), 'reordered rules read back from fixture');
  pass('Filtered 置顶 moves the correct original row; only Save writes the full order and clears the draft');

  const value = 'unsaved-form.browser-fixture.invalid';
  const note = '暂存合成表单';
  await page.click('#addRule');
  await page.fill('#ruleValue', value);
  await page.fill('#ruleNote', note);
  await page.tab('connectionView');
  await page.click('#draftKeep');
  await until(() => page.visible('#connectionView.active'), 'leave Rules with form retained');
  await page.tab('rulesView');
  await until(() => page.visible('#rulesDraftBanner'), 'rule draft banner visible on return');
  const form = () => page.eval(() => [document.querySelector('#ruleValue').value, document.querySelector('#ruleNote').value]);
  assert.ok(await page.visible('#ruleForm'), 'the kept in-progress form is still open on return');
  assert.deepEqual(await form(), [value, note]);
  // Explicitly park the form to exercise the banner recovery button as well.
  await page.click('#cancelRule');
  await page.click('#draftKeep');
  await until(async () => !await page.visible('#ruleForm'), 'form parked without discarding');
  await page.click('#rulesDraftBanner button', '恢复表单草稿 1');
  assert.ok(await page.visible('#ruleForm'));
  assert.deepEqual(await form(), [value, note]);
  assert.deepEqual(await ruleValues(page), reordered);
  assert.equal(page.calls('PUT', '/api/rules').length, writeNum + 1);
  await page.screenshot('rules-restored-form');
  pass('Rule form survives leaving and returning; after parking it, the top-of-page action restores both fields without saving');
}

async function smokeProfileDrop(page) {
  const content = '# Synthetic picker / drop fixture\nmode: rule\nrules: [MATCH,DIRECT]\n# ';
  const yaml = { name: 'fixture.YAML', text: content };
  const yml = { name: 'fixture.yml', text: content };
  const limit = 4 * 1024 * 1024;
  const count = page.calls('POST', '/api/import').length;
  for (const [files, error] of [
    [[{ ...yaml, name: 'fixture.txt' }], /仅支持.*\.ya?ml/],
    [[yaml, yml], /只能导入一个文件/],
    [[{ ...yaml, size: limit + 1 }], /文件超过 4 MiB/],
    [[{ ...yaml, size: limit }], /请求超过 4 MiB/],
  ]) {
    await dropFiles(page, '#profileSection', files);
    await expectToast(page, error);
    assert.equal(page.calls('POST', '/api/import').length, count);
  }
  pass('YAML drop rejects wrong extensions, multiple files, raw bytes over 4 MiB, and an exact-4-MiB raw file whose JSON envelope exceeds 4 MiB');

  // A kept rule draft exercises the same guard before dropping and picking YAML.
  await page.tab('rulesView');
  await page.click('#addRule');
  await page.fill('#ruleValue', 'guarded-drop.invalid');
  await page.key('Enter');
  await page.tab('connectionView');
  await page.click('#draftKeep');
  await until(() => page.visible('#connectionView.active'), 'kept rule draft on Home');
  await dropFiles(page, '#profileSection', [yaml]);
  await page.click('#draftCancel');
  assert.equal(page.calls('POST', '/api/import').length, count);
  const pickerPath = path.resolve('fixture-picker.yml');
  fs.writeFileSync(pickerPath, content, { flag: 'wx' });
  await page.click('#profileTools > summary');
  await chooseFixtureFile(page, '#choose', pickerPath);
  await page.click('#draftCancel');
  assert.equal(page.calls('POST', '/api/import').length, count);
  assert.ok(await page.eval(() => document.querySelector('#file').files.length === 0));
  pass('Both YAML drop and picker invoke the existing unsaved-draft guard; Cancel does not post or leave the file input selected');

  // Use the exact encoded JSON limit (a padded comment, not real config data).
  const size = limit - Buffer.byteLength(JSON.stringify({ content })) + Buffer.byteLength(content);
  await dropFiles(page, '#profileSection', [{ ...yaml, size }]);
  await page.click('#draftDiscard');
  assert.equal((await page.responseJSON(await page.afterRequest('POST', '/api/import', count))).fixtureBytes, size);
  await expectToast(page, /配置已导入并选中/);
  await until(() => page.eval(() => !document.querySelector('#choose').disabled), 'large import operation settled');
  await dropFiles(page, '#profileSection', [yml]);
  assert.equal(JSON.parse((await page.afterRequest('POST', '/api/import', count + 1)).body).content, content);
  await until(() => page.eval(() => !document.querySelector('#choose').disabled), 'second import operation settled');
  await page.click('#profileTools > summary');
  await chooseFixtureFile(page, '#choose', pickerPath); // Same file that was canceled.
  assert.equal(JSON.parse((await page.afterRequest('POST', '/api/import', count + 2)).body).content, content);
  await until(() => page.eval(() => document.querySelector('#file').files.length === 0), 'reused picker reset');
  results.observations.largestYAMLImport = { rawBytes: size, requestBytes: limit };
  pass('Drops accept .YAML at the encoded 4 MiB boundary and normal .yml; the actual Edge picker remains reusable');
}

async function smokeToast(page) {
  const shown = '#toast.show';
  await until(() => page.visible(shown), 'successful rule import toast');
  assert.deepEqual(await page.eval(() => ['role', 'aria-live', 'aria-atomic'].map(name => document.querySelector('#toast').getAttribute(name))),
    ['status', 'polite', 'true']);
  const at = await page.point(shown, null, false);
  await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', ...at });
  await until(() => page.eval(() => document.querySelector('#toast').matches(':hover')), 'toast hover entered');
  await delay(2900); // Cross the specified automatic dismissal threshold.
  assert.ok(await page.visible(shown), 'toast remains while pointer is over it');
  await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: 2, y: 2 });
  await until(async () => !await page.visible(shown), 'toast auto-dismiss after hover ends');
  pass('Import toast is status/polite/atomic and stays shown while hovered, then auto-dismisses');
}

// Separately fire the two DOM cases; these are not a Windows keyboard/IME session.
// Plain Enter and shortcuts below use trusted Edge CDP input events instead.
async function imeEnter(page, selector) {
  for (const [isComposing, keyCode] of [[true, 13], [false, 229]]) {
    const data = await page.eval((selector, isComposing, keyCode) => {
      const el = document.querySelector(selector);
      const event = new KeyboardEvent('keydown', { bubbles: true, cancelable: true, key: 'Enter', code: 'Enter', isComposing, keyCode });
      el.dispatchEvent(event);
      return { focus: document.activeElement === el, isComposing: event.isComposing, keyCode: event.keyCode };
    }, selector, isComposing, keyCode);
    assert.deepEqual(data, { focus: true, isComposing, keyCode }, selector + ' synthetic IME event flags');
  }
}

async function checkBrowserBaseline(page) {
  await until(() => page.eval(() => document.readyState === 'complete'), 'baseline load');
  const icon = await page.eval(async () => {
    const links = [...document.head.querySelectorAll('link[rel~="icon"]')];
    if (links.length !== 1 || !links[0].href.startsWith('data:image/svg+xml,')) return null;
    const img = new Image();
    img.src = links[0].href;
    await img.decode();
    return [links[0].type, img.naturalWidth, img.naturalHeight];
  });
  assert.equal(icon?.[0], 'image/svg+xml');
  assert.ok(icon[1] > 0 && icon[2] > 0);
  assert.equal(page.calls('GET', '/favicon.ico').length, 0, 'no implicit favicon resource request');
  pass('The compiled embedded console starts in installed Edge and decodes an inline SVG favicon');
}

async function smokeTitles(page) {
  const observed = results.observations.titles = [];
  const expectTitle = async (prefix, home) => {
    const value = await until(() => page.eval((prefix, home) => {
      const heading = document.querySelector('#statusText').textContent;
      return document.title.startsWith(prefix + ' · ') && heading === home && { title: document.title, heading };
    }, prefix, home), `${prefix} title with matching Home presentation`);
    observed.push(value);
  };
  await expectTitle('○ 未连接', '准备连接');
  for (const [scenario, prefix, home] of [
    ['busy', '… 处理中', '正在处理连接…'], ['attention', '⚠ 待检查', '系统代理未开启'],
    ['system', '● 已连接', '系统代理已开启'], ['tun', '● TUN 已连接', 'TUN 已连接'],
  ]) {
    await page.setFixtureState(scenario);
    await expectTitle(prefix, home);
  }
  pass('Tab title follows each of the five disconnected, busy, attention, system-connected and TUN-connected Home states');

  await page.setFixtureState('busy');
  await expectTitle('… 处理中', '正在处理连接…');
  page.intercepts.set('GET /api/state', (requestId, networkId) => {
    assert.ok(networkId, 'outage correlates with an actual network request');
    page.outageRequests.add(networkId);
    return page.send('Fetch.failRequest', { requestId, errorReason: 'InternetDisconnected' });
  });
  await page.setFixtureState('busy');
  await expectTitle('⚠ 待确认', '状态待确认');
  assert.ok(await page.visible('#serviceStatus'));
  assert.ok(await page.eval(() => document.querySelector('#toggle').disabled && document.querySelector('#panel').hidden));
  await until(() => [...page.outageRequests].some(id => page.requests.get(id)?.failed?.errorText === outageError), 'recorded injected transport failure');
  await page.screenshot('synthetic-management-outage');
  page.intercepts.delete('GET /api/state');
  await page.setFixtureState('system');
  await expectTitle('● 已连接', '系统代理已开启');
  assert.equal(await page.visible('#serviceStatus'), false);
  pass('An injected loopback state transport failure overrides Busy with ⚠ 待确认 and disables controls; the next successful read recovers');
}

async function smokeKeyboardSegments(page) {
  const tabTo = async selector => {
    // Start from the current browser focus. Do not focus the input via JS.
    for (let i = 0; i < 24; i++) {
      await page.key('Tab');
      if (await page.eval(selector => document.activeElement.matches(selector), selector)) return;
    }
    assert.fail('not keyboard-reachable: ' + selector);
  };
  const selected = id => page.eval(id => document.querySelector(`#${id} input:checked`).value, id);
  await tabTo('#themeToggle input[value="system"]');
  for (const [key, theme] of [['ArrowRight', 'light'], ['ArrowRight', 'dark'], ['ArrowLeft', 'light']]) {
    await page.key(key);
    assert.equal(await selected('themeToggle'), theme);
    assert.equal(await page.eval(() => document.documentElement.dataset.theme), theme);
  }
  pass('Tab reaches the native theme group and trusted arrows select/apply the light and dark modes');

  await tabTo('#connectionMode input[value="system"]');
  const route = '/api/connection-mode';
  for (const [key, mode] of [['ArrowRight', 'tun'], ['ArrowLeft', 'system']]) {
    const count = page.calls('PUT', route).length;
    await page.key(key);
    assert.deepEqual(JSON.parse((await page.afterRequest('PUT', route, count)).body), { mode });
    await until(() => page.eval(mode => {
      const radio = document.querySelector(`#connectionMode input[value="${mode}"]`);
      return radio.checked && !radio.disabled;
    }, mode), `enabled ${mode} radio after fixture reply`);
    if (mode === 'tun' && !await page.eval(() => document.activeElement.matches('#connectionMode input:checked'))) {
      // Native focus may be cleared while the PUT disables the fieldset; it must be re-enterable.
      await tabTo('#connectionMode input[value="tun"]');
    }
  }
  pass('Tab and trusted arrows operate both connection-mode radios, posting only the selected synthetic mode');
}

async function smokeViewportNav(page) {
  const metrics = results.observations.viewports = {};
  for (const width of [1280, 820, 680]) {
    const narrow = width <= 820;
    await page.viewport(width, 900);
    assert.equal(await page.visible('#pagePickerToggle'), narrow);
    assert.equal(await page.visible('#mainTabs'), !narrow);
    if (narrow) await page.click('#pagePickerToggle');
    const layout = await page.eval(() => {
      const header = document.querySelector('header.topbar');
      const nav = document.querySelector('#mainTabs');
      const toggle = document.querySelector('#pagePickerToggle');
      const panel = document.querySelector('#panel');
      const rect = el => { const { top, right, bottom, left } = el.getBoundingClientRect(); return { top, right, bottom, left }; };
      return { width: innerWidth, client: document.documentElement.clientWidth, scroll: document.documentElement.scrollWidth,
        sticky: getComputedStyle(header).position, header: rect(header), nav: rect(nav), toggle: rect(toggle),
        expanded: toggle.getAttribute('aria-expanded'), panel: { label: panel.textContent.trim(), shown: !!panel.getClientRects().length },
        tabs: [...nav.querySelectorAll('button')].map(button => {
          const r = rect(button);
          return { ...r, hit: button.contains(document.elementFromPoint((r.left + r.right) / 2, (r.top + r.bottom) / 2)) };
        }) };
    });
    metrics[width] = layout;
    assert.equal(layout.width, width);
    assert.ok(layout.scroll <= layout.client, `${width}px has no page-level horizontal overflow`);
    assert.equal(layout.sticky, 'sticky');
    assert.ok(layout.tabs.length === 5 && layout.tabs.every(tab => tab.hit), `${width}px navigation not covered`);
    if (narrow) {
      assert.equal(layout.expanded, 'true');
      assert.ok(layout.toggle.left > (layout.header.left + layout.header.right) / 2, 'picker is on the right');
      assert.ok(layout.nav.top >= layout.toggle.bottom && Math.abs(layout.nav.right - layout.toggle.right) <= 2);
      assert.ok(layout.nav.left >= 0 && layout.nav.right <= layout.client);
      assert.ok(layout.tabs.every((tab, i) => i === 0 || tab.top >= layout.tabs[i - 1].bottom), 'stacked menu items');
    } else {
      const center = ({ left, right }) => (left + right) / 2;
      assert.ok(Math.abs(center(layout.nav) - center(layout.header)) <= 48, 'desktop capsule is centered in the header');
      const centers = layout.tabs.map(tab => (tab.top + tab.bottom) / 2);
      assert.ok(Math.max(...centers) - Math.min(...centers) <= 2, 'desktop tabs occupy one aligned row');
      assert.deepEqual(layout.panel, { label: '打开节点面板 ↗', shown: true });
      await page.point('#panel', '打开节点面板 ↗', false); // Never launch the panel.
    }
    await page.screenshot('viewport-' + width);
    if (narrow) {
      await page.key('Escape');
      await until(async () => !await page.visible('#mainTabs'), 'picker closed on Escape');
    }
    pass(`${width}px: ${narrow ? 'right-hand dropdown opens in bounds' : 'centered single-row sticky nav and exposed panel action'} without horizontal overflow`);
  }
}

const lastMenu = '#profileList .profile-card:last-child .profile-more';
const lastSummary = lastMenu + ' > summary';
const desktopMenu = lastMenu + '[open] .profile-more-menu';
const menuItem = lastMenu + ' .profile-more-menu .profile-more-item';
const sheet = '#profileMoreSheet';
const sheetMenu = sheet + ':modal .profile-more-menu';
const menuLabels = ['修改订阅地址', '订阅下载设置', '查看更新对比', '重命名', '删除'];

async function tabTo(page, selector) {
  for (let i = 0; i < 48; i++) {
    await page.key('Tab');
    if (await page.eval(selector => document.activeElement.matches(selector), selector)) return;
  }
  assert.fail('not keyboard-reachable: ' + selector);
}

function focusStyle(page, selector) {
  return page.eval(selector => {
    const el = document.querySelector(selector), css = getComputedStyle(el);
    return { focused: document.activeElement === el, visible: el.matches(':focus-visible'),
      width: parseFloat(css.outlineWidth), outline: css.outlineStyle, color: css.outlineColor };
  }, selector);
}

async function renderedMenu(page, selector) {
  return until(() => page.eval((selector, lastSummary, modalSelector) => {
    const el = document.querySelector(selector);
    if (!el || !el.getClientRects().length) return null;
    const modal = el.closest(modalSelector), bounds = modal || el;
    if ([el, bounds].some(node => node.getAnimations().some(animation => animation.playState === 'running'))) return null;
    const rect = element => {
      const { left, right, top, bottom, width, height } = element.getBoundingClientRect();
      return { left, right, top, bottom, width, height };
    };
    const items = [...el.querySelectorAll('.profile-more-item')].map(item => {
      const r = rect(item);
      const hit = [r.top + 4, r.top + r.height / 2, r.bottom - 4].every(y =>
        [r.left + 9, r.left + r.width / 2, r.right - 9].every(x => item.contains(document.elementFromPoint(x, y))));
      const icons = [...item.querySelectorAll('svg')].map(svg => {
        const css = getComputedStyle(svg);
        return { hidden: svg.getAttribute('aria-hidden'), width: css.width, height: css.height,
          decorative: svg.matches(':not([tabindex="0"])') && svg.children.length > 0 && Number(css.opacity) > 0 };
      });
      return { ...r, label: item.textContent.trim(), hit, disabled: item.disabled, icons };
    });
    const danger = el.querySelector('.profile-more-item.danger');
    const before = danger && getComputedStyle(danger, '::before');
    const divider = before && { content: before.content, position: before.position, top: parseFloat(before.top),
      line: Math.max(parseFloat(before.borderTopWidth) || 0, parseFloat(before.height) || 0),
      foreground: parseFloat(before.borderTopWidth) ? before.borderTopColor : before.backgroundColor,
      pointer: before.pointerEvents };
    return { items, divider, box: rect(bounds), trigger: rect(document.querySelector(lastSummary)),
      belowSection: rect(el).bottom - rect(document.querySelector('#profileSection')).bottom,
      width: innerWidth, height: innerHeight, client: document.documentElement.clientWidth,
      scroll: document.documentElement.scrollWidth, pageY: scrollY,
      surface: modal?.matches(':modal') ? 'sheet' : el.closest('details')?.open ? 'details' : 'other' };
  }, selector, lastSummary, sheet), `painted profile popup: ${selector}`);
}

function checkMenuItems(geometry, { touch = false, allHit = true } = {}) {
  const { items, divider, box, height, client, scroll } = geometry;
  assert.deepEqual(items.map(item => item.label), menuLabels);
  assert.ok(items.every(item => !item.disabled && item.icons.length === 1 && item.icons[0].decorative &&
    item.icons[0].hidden === 'true' && item.icons[0].width === '15px' && item.icons[0].height === '15px'), 'each original label has exactly one visible decorative 15px SVG');
  assert.ok(divider && divider.content !== 'none' && divider.position === 'absolute' && divider.top < 0 &&
    divider.pointer === 'none' && divider.line >= 1 && colorAlpha(divider.foreground) > 0, 'visible, non-intercepting divider above Delete');
  assert.ok(scroll <= client && box.left >= -1 && box.right <= client + 1 && box.top >= -1 && box.bottom <= height + 1,
    'popup stays in viewport without page overflow: ' + JSON.stringify({ box, height, client, scroll }));
  if (touch) assert.ok(items.every(item => item.height >= 44), 'all actions are at least 44 CSS px tall');
  if (allHit) assert.ok(items.every(item => item.hit), 'all edge/center sample points hit their action: ' + JSON.stringify(items));
}

function checkBubble(geometry) {
  assert.equal(geometry.surface, 'details');
  checkMenuItems(geometry);
  const { box, trigger } = geometry;
  const gap = Math.min(Math.abs(box.top - trigger.bottom), Math.abs(box.bottom - trigger.top));
  assert.ok(gap <= 10 && box.right >= trigger.left - 1 && box.left <= trigger.right + 1,
    'bubble is anchored immediately above or below its actual trigger: ' + JSON.stringify({ box, trigger }));
}

function colorAlpha(color) {
  if (color.startsWith('rgb(')) return 1;
  return Number(/^rgba\(.+,\s*([\d.]+)\)$/.exec(color)?.[1]);
}

function popupPaint(page, selector) {
  return page.eval((selector, sheet) => {
    const menu = document.querySelector(selector);
    const modal = menu.closest(sheet);
    const surface = getComputedStyle(modal || menu);
    const backdrop = modal && getComputedStyle(modal, '::backdrop');
    const arrow = getComputedStyle(document.querySelector('#profileTools > summary'), '::after');
    const palette = document.createElement('span');
    palette.style.cssText = 'visibility:hidden;position:fixed;forced-color-adjust:none;color:CanvasText';
    document.body.append(palette);
    const canvasText = getComputedStyle(palette).color;
    palette.remove();
    return { motion: matchMedia('(prefers-reduced-motion: reduce)').matches,
      transparency: matchMedia('(prefers-reduced-transparency: reduce)').matches, forced: matchMedia('(forced-colors: active)').matches,
      animation: surface.animationName, blur: surface.backdropFilter, background: surface.backgroundColor,
      border: surface.borderTopColor, canvasText,
      arrow: { mask: arrow.maskImage, fill: arrow.backgroundColor, transition: arrow.transitionDuration },
      backdrop: backdrop && { blur: backdrop.backdropFilter, background: backdrop.backgroundColor } };
  }, selector, sheet);
}

async function checkPopupEffects(page, selector, touch = false) {
  const normal = await popupPaint(page, selector);
  assert.ok(colorAlpha(normal.background) >= 0.9 && normal.animation !== 'none', 'normal menu has highly opaque paint and animates');
  const glass = paint => touch ? paint.backdrop : paint;
  assert.match(glass(normal).blur, /blur\(/);
  if (touch) assert.ok(colorAlpha(normal.backdrop.background) > 0 && colorAlpha(normal.backdrop.background) < 1);
  await page.media({ 'prefers-reduced-motion': 'reduce' });
  const reducedMotion = await popupPaint(page, selector);
  assert.ok(reducedMotion.motion);
  assert.equal(reducedMotion.animation, 'none');
  assert.ok(reducedMotion.arrow.transition.split(',').every(duration => parseFloat(duration) === 0));
  if (touch) assert.equal(reducedMotion.backdrop.blur, 'none');
  await page.media({ 'prefers-reduced-transparency': 'reduce' });
  const reducedTransparency = await popupPaint(page, selector);
  assert.ok(reducedTransparency.transparency);
  assert.equal(glass(reducedTransparency).blur, 'none');
  assert.equal(colorAlpha(glass(reducedTransparency).background), 1);
  await page.media({ 'forced-colors': 'active' });
  const forced = await popupPaint(page, selector);
  assert.ok(forced.forced);
  assert.equal(forced.border, forced.canvasText, 'popup surface retains a system-ink border');
  assert.equal(forced.arrow.fill, forced.canvasText, 'masked chevron uses effective system ink rather than Canvas');
  assert.match(forced.arrow.mask, /^url\("?data:image\/svg\+xml/);
  await page.media();
  results.observations[touch ? 'touchPopupPaint' : 'finePopupPaint'] = { normal, reducedMotion, reducedTransparency, forced };
  pass(`${touch ? 'Native sheet/backdrop' : 'Fine bubble'} has opaque fallback paint, drops reduced effects and preserves forced-color borders and mask ink`);
}

async function smokeProfileMenu(page, fixture) {
  for (const [width, height] of [[1280, 1100], [430, 1020], [360, 1020]]) {
    await page.pointerViewport(width, height, false);
    await page.click(lastSummary);
    // No scrolling or styling after open: sample the actual edge and center hit targets.
    const geometry = await renderedMenu(page, desktopMenu);
    results.observations['menu' + width] = geometry;
    checkBubble(geometry);
    if (width === 1280) assert.ok(geometry.belowSection > 1, 'desktop fixture exercises popup that protrudes beyond its section');
    await page.screenshot('last-profile-menu-' + width);
    for (const [key, label] of [['ArrowDown', menuLabels[0]], ['ArrowUp', menuLabels.at(-1)], ['ArrowDown', menuLabels[0]], ['ArrowDown', menuLabels[1]], ['ArrowUp', menuLabels[0]]]) {
      await page.key(key);
      assert.equal(await activeText(page), label, `menu ${key} at width ${width}`);
    }
    await page.key('Escape');
    assert.ok(await page.eval(selector => document.activeElement === document.querySelector(selector) && !document.activeElement.parentElement.open, lastSummary));
    pass(`Last-profile ellipsis is visually hit-testable at ${width}px; ArrowUp/Down wrap and Escape restores summary focus`);
  }

  await page.pointerViewport(480, 900, false);
  await page.click('#themeToggle label', '深色');
  const trigger = await page.point(lastSummary);
  await page.move(trigger);
  await page.clickAt(trigger);
  assert.equal(await page.visible(sheet + ':modal'), false);
  const narrow = await renderedMenu(page, desktopMenu);
  results.observations.menu480Fine = narrow;
  checkBubble(narrow);
  const mouseFocus = await focusStyle(page, lastSummary);
  assert.ok(!mouseFocus.visible && (mouseFocus.outline === 'none' || mouseFocus.width === 0), 'mouse does not leave a focus ring');
  await page.visual('menu-bubble-dark-fine-480');
  await page.click('.topbar .brand', null, false);
  assert.equal(await page.visible(desktopMenu), false);
  assert.equal(page.calls('POST', '/api/profiles').length, 0);
  pass('480px fine mouse retains the anchored details bubble, all five decorative icons and the Delete divider; outside pointer dismisses without a write or residual outline');

  await tabTo(page, lastSummary);
  const keyboardFocus = await focusStyle(page, lastSummary);
  assert.ok(keyboardFocus.focused && keyboardFocus.visible && keyboardFocus.outline !== 'none' && keyboardFocus.width >= 2);
  await page.key('Enter');
  await renderedMenu(page, desktopMenu);
  await page.key('ArrowDown');
  assert.equal(await activeText(page), menuLabels[0]);
  const keyboardItem = await focusStyle(page, menuItem + ':focus');
  assert.ok(keyboardItem.visible && keyboardItem.outline !== 'none' && keyboardItem.width >= 2);
  await page.key('Escape');
  const restored = await focusStyle(page, lastSummary);
  assert.ok(restored.focused && restored.visible && !await page.visible(desktopMenu));
  results.observations.menuFocus = { mouse: mouseFocus, keyboard: keyboardFocus, item: keyboardItem, restored };
  pass('Trusted Tab and Enter reach the fine trigger with a real focus-visible ring; menu action focus and Escape return are visible');

  await page.pointerViewport(480, 600, false);
  await page.eval(selector => {
    const el = document.querySelector(selector);
    scrollTo(0, scrollY + el.getBoundingClientRect().bottom - innerHeight + 32);
  }, lastSummary);
  await page.click(lastSummary, null, false);
  const nearBottom = await renderedMenu(page, desktopMenu);
  checkBubble(nearBottom);
  assert.ok(nearBottom.trigger.bottom >= nearBottom.height - 44 && nearBottom.box.bottom <= nearBottom.trigger.top, 'near-bottom trigger opens safely above');
  await page.send('Input.dispatchMouseEvent', { type: 'mouseWheel', x: 6, y: 400, deltaX: 0, deltaY: 45 });
  await until(() => page.eval(y => scrollY > y, nearBottom.pageY), 'trusted wheel moves the page with its menu open');
  const scrolled = await renderedMenu(page, desktopMenu);
  checkBubble(scrolled);
  results.observations.scrolledBubble = { nearBottom, scrolled };
  await page.key('Escape');
  pass('Fine bubble flips above a near-bottom trigger and every edge hit follows that trigger after real page wheel scrolling');

  await page.viewport(1280, 1100);
  await page.click(lastSummary);
  await renderedMenu(page, desktopMenu);
  await checkPopupEffects(page, desktopMenu);
  await page.click(menuItem, '删除', false);
  await until(() => page.visible(dialog), 'profile delete alertdialog');
  assert.equal(await activeText(page), '取消');
  const outside = await backdropPoint(page);
  assert.ok(outside, 'backdrop outside profile confirmation');
  await page.clickAt(outside);
  assert.ok(await page.visible(dialog));
  await page.click(optionButtons, '取消');
  assert.equal(await page.visible(dialog), false);
  assert.equal(page.calls('POST', '/api/profiles').length, 0);
  assert.equal(await page.eval(() => document.querySelectorAll('#profileList .profile-card').length), 2);
  pass('Delete-profile dialog focuses Cancel, ignores backdrop clicks and sends no delete when canceled');

  await page.click(lastMenu + ' > summary');
  await page.click(menuItem, '订阅下载设置', false);
  await page.click('#subscriptionPolicyAdvanced > summary');
  await page.fill('#subscriptionPolicyUA', 'MicaFixturePolicy/1');
  const before = page.calls('POST', '/api/profiles').length;
  await imeEnter(page, '#subscriptionPolicyUA');
  assert.equal(page.calls('POST', '/api/profiles').length, before);
  assert.ok(await page.visible('#profileEditorDialog:modal'));
  await page.key('Enter');
  const saved = JSON.parse((await page.afterRequest('POST', '/api/profiles', before)).body);
  assert.equal(saved.action, 'update-policy');
  assert.equal(saved.id, fixture.profiles[1].id);
  assert.equal(saved.policy.userAgent, 'MicaFixturePolicy/1');
  await until(async () => !await page.visible('#profileEditorDialog:modal'), 'successful synthetic subscription policy submit');
  pass('Subscription policy UA is reachable from the real last-profile menu; IME Enter is inert, plain Enter posts the bound policy');
}

async function smokeTouchSheetGutters(page) {
  await page.pointerViewport(560, 820, true);
  await page.tapAt(await page.point(lastSummary));
  const { box } = await renderedMenu(page, sheetMenu);
  const point = { x: box.left + 3, y: box.top + box.height / 2 };
  await page.eval((sheet, point) => {
    const panel = document.querySelector(sheet);
    window.micaGutter = { exactHit: document.elementFromPoint(point.x, point.y) === panel, events: [] };
    for (const name of ['pointerdown', 'touchstart', 'pointerup', 'touchend', 'click']) {
      document.addEventListener(name, event => {
        const touch = event.changedTouches?.[0];
        const kind = target => target === panel ? 'dialog' : target?.closest('.profile-more-item')?.textContent.trim() || target?.localName;
        window.micaGutter.events.push({ type: event.type, trusted: event.isTrusted, target: kind(event.target),
          x: touch?.clientX ?? event.clientX, y: touch?.clientY ?? event.clientY, touchTarget: kind(touch?.target) });
      }, { capture: true, passive: true, once: true });
    }
    document.addEventListener('touchend', event => { window.micaGutter.touchEndCanceled = event.defaultPrevented; }, { passive: true, once: true });
  }, sheet, point);
  await page.tapAt(point);
  await until(() => page.eval(() => Object.hasOwn(window.micaGutter, 'touchEndCanceled')), 'trusted touch ends at the blank dialog side gutter');
  const tap = await page.eval(async () => {
    await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
    return { ...window.micaGutter, dialogs: [...document.querySelectorAll('dialog[open]')].map(dialog => dialog.id) };
  });
  results.observations.sheetGutterTap = { point, ...tap };
  assert.ok(tap.exactHit && tap.events.some(event => event.type === 'touchstart' && event.trusted));
  assert.deepEqual(tap.dialogs, ['profileMoreSheet'], 'only the sheet stays open: ' + JSON.stringify(results.observations.sheetGutterTap));
  assert.equal([...page.requests.values()].filter(request => request.method !== 'GET').length, 0);
  pass('560px coarse touch at the native sheet’s precise blank side gutter neither selects an adjacent action nor dismisses');
}

async function smokeTouchMenu(page, fixture) {
  const modal = sheet + ':modal';
  const subscription = fixture.profiles[1];
  const touch = async (selector, label = null, scroll = true) => page.tapAt(await page.point(selector, label, scroll));
  const openDialogs = () => page.eval(() => [...document.querySelectorAll('dialog[open]')].map(el => el.id));
  const noAction = async () => {
    assert.deepEqual([...page.requests.values()].filter(request => request.method !== 'GET').map(request => request.pathname), []);
    assert.equal(page.calls('GET', '/api/profiles/' + subscription.id + '/update-diff').length, 0);
  };
  const rememberMenu = () => page.eval(selector => {
    window.micaMenuOrigin = document.querySelector(selector);
    window.micaMenuNode = window.micaMenuOrigin.querySelector('.profile-more-menu');
    return !!window.micaMenuNode;
  }, lastMenu);
  const checkClosed = async () => {
    await until(() => page.eval(selector => {
      const node = document.querySelector(selector);
      return !node.open && window.micaMenuOrigin.contains(window.micaMenuNode) &&
        document.activeElement === window.micaMenuOrigin.querySelector('summary');
    }, sheet), 'closed sheet restores the original menu and trigger focus');
    assert.deepEqual(await openDialogs(), []);
    await noAction();
  };
  const checkSheet = async ({ clipped = false } = {}) => {
    const geometry = await renderedMenu(page, sheetMenu);
    const native = await page.eval((selector, name) => {
      const node = document.querySelector(selector);
      const label = document.getElementById(node.getAttribute('aria-labelledby'))?.textContent.trim();
      return { native: node instanceof HTMLDialogElement && node.matches(':modal'),
        originalMenu: node.contains(window.micaMenuNode) && !window.micaMenuOrigin.contains(window.micaMenuNode),
        label, showsProfile: node.textContent.includes(name), scrollTop: node.scrollTop,
        clientHeight: node.clientHeight, scrollHeight: node.scrollHeight, focusedInside: node.contains(document.activeElement),
        closeHeight: document.querySelector('#profileMoreSheetClose').getBoundingClientRect().height };
    }, sheet, subscription.name);
    assert.ok(native.native && native.originalMenu && native.label === '配置操作' && native.showsProfile && native.focusedInside,
      'named native modal contains the original menu and owns focus: ' + JSON.stringify(native));
    assert.ok(native.closeHeight >= 44, 'the native sheet close button is at least 44 CSS px tall');
    assert.equal(geometry.surface, 'sheet');
    assert.deepEqual(await openDialogs(), ['profileMoreSheet']);
    checkMenuItems(geometry, { touch: true, allHit: !clipped });
    assert.ok(geometry.box.left >= 0 && geometry.box.right - geometry.box.left >= geometry.width * 0.85 &&
      geometry.height - geometry.box.bottom <= 32 && geometry.box.height <= geometry.height * 0.7 + 2,
    'touch panel is inset at the bottom and bounded in height');
    return { geometry, native };
  };
  async function openByTap() {
    assert.ok(await rememberMenu(), 'before opening, the menu lives in the exact subscription details');
    await touch(lastSummary);
  }

  await page.pointerViewport(560, 820, true);
  await page.media();
  await touch('#themeToggle label', '深色');
  // Pick a point that would change themes without a genuine modal backdrop.
  const trigger = await page.point(lastSummary);
  const outside = await page.point('#themeToggle label', '浅色', false);
  assert.ok(await rememberMenu());
  await page.tapAt(trigger);
  const boundary = await checkSheet();
  const { box } = boundary.geometry;
  assert.ok(outside.y < box.top, 'backdrop point lies physically above the dialog border box');
  const inside = await page.eval(({ left, right, top, bottom }, selector) => {
    const panel = document.querySelector(selector);
    const y = (top + bottom) / 2;
    return [left + 3, right - 3].map(x => ({ x, y })).find(({ x, y }) => document.elementFromPoint(x, y) === panel);
  }, box, sheet);
  assert.ok(inside, 'an inert padding point hits the dialog itself, like the backdrop event target');
  // A direct mouse hit on padding and a trusted touch in the blank header both
  // stay inside. Avoid letting Chromium's nearby-control touch adjustment turn
  // a synthetic contact just a few pixels from a button into a hit on that button.
  await page.clickAt(inside);
  assert.deepEqual(await openDialogs(), ['profileMoreSheet']);
  const blankHeader = await page.eval(() => {
    const header = document.querySelector('.profile-more-sheet-head');
    const rect = header.getBoundingClientRect(), close = document.querySelector('#profileMoreSheetClose').getBoundingClientRect();
    const point = { x: (rect.left + rect.width / 2), y: rect.top + 21 };
    return close.left - point.x >= 32 && document.elementFromPoint(point.x, point.y) === header && point;
  });
  assert.ok(blankHeader, 'blank sheet header is well away from every interactive control');
  await page.tapAt(blankHeader);
  assert.deepEqual(await openDialogs(), ['profileMoreSheet']);
  await noAction();
  await checkPopupEffects(page, sheetMenu, true);
  await page.tapAt(outside);
  await checkClosed();
  assert.equal(await page.eval(() => document.documentElement.dataset.theme), 'dark', 'touch cannot click through the backdrop');
  results.observations.touchBoundary560 = { ...boundary, inside, outside };
  pass('560px coarse touch opens a real native sheet with the same five 44px actions; inert padding stays open while an actual backdrop tap dismisses with no click-through or action');

  await tabTo(page, lastSummary);
  assert.ok(await rememberMenu());
  await page.key('Enter');
  await checkSheet();
  await page.key('Tab');
  assert.ok(await page.eval(selector => document.querySelector(selector).contains(document.activeElement), sheet));
  await page.eval(selector => {
    window.micaTrustedCancel = false;
    document.querySelector(selector).addEventListener('cancel', event => { window.micaTrustedCancel = event.isTrusted; }, { once: true });
  }, sheet);
  await page.key('Escape');
  await checkClosed();
  assert.ok(await page.eval(() => window.micaTrustedCancel), 'Escape emitted a trusted native dialog cancel event');
  const keyboard = await focusStyle(page, lastSummary);
  assert.ok(keyboard.focused && keyboard.visible && keyboard.width >= 2 && keyboard.outline !== 'none');
  results.observations.touchEscapeFocus = keyboard;
  pass('Trusted keyboard opens/navigates the touch sheet; native Escape emits cancel and restores its exact trigger with keyboard focus visible');

  await page.pointerViewport(561, 820, true);
  await touch(lastSummary);
  assert.deepEqual(await openDialogs(), []);
  const beyondBoundary = await renderedMenu(page, desktopMenu);
  checkBubble(beyondBoundary);
  await page.key('Escape');
  assert.equal(await page.visible(desktopMenu), false);
  results.observations.touchBoundary561 = beyondBoundary;
  pass('561px keeps coarse primary-pointer emulation but routes the actual touch to the details bubble, not the sheet');

  for (const [width, height, theme, label] of [[390, 844, 'dark', '深色'], [412, 810, 'light', '浅色']]) {
    await page.pointerViewport(width, height, true);
    await touch('#themeToggle label', label);
    await openByTap();
    results.observations['touchSheet' + width] = await checkSheet();
    await page.visual(`menu-sheet-${theme}-coarse-${width}`);
    await touch(sheet + ' button', '关闭', false);
    await checkClosed();
  }
  pass('390px dark and 412px light touch layouts show all five actions; the dedicated Close button only dismisses');

  await page.pointerViewport(320, 360, true);
  await openByTap();
  const short = await checkSheet({ clipped: true });
  assert.ok(short.native.scrollHeight > short.native.clientHeight && !short.geometry.items.at(-1).hit, 'short sheet initially clips the danger action');
  const { left, width, top, bottom } = short.geometry.box, x = left + width / 2;
  await page.swipe({ x, y: bottom - 23 }, { x, y: top + 50 });
  const scrolled = await until(async () => {
    const layout = await checkSheet({ clipped: true });
    return layout.native.scrollTop > 0 && layout.geometry.items.at(-1).hit && layout;
  }, 'trusted swipe scrolls to an intact danger hit target');
  assert.equal(scrolled.geometry.pageY, short.geometry.pageY, 'sheet scroll does not leak to the page below');
  await touch(sheetMenu + ' .profile-more-item', '删除', false);
  await until(() => page.visible(dialog), 'real Delete hit opens its own confirmation from the sheet');
  assert.deepEqual(await openDialogs(), ['uiDialog']);
  assert.equal(await activeText(page), '取消');
  assert.ok(await page.eval(name => document.querySelector('#uiDialog').textContent.includes(name), subscription.name));
  await touch(optionButtons, '取消');
  await until(async () => !(await openDialogs()).length, 'canceled destructive action');
  await noAction();
  results.observations.shortTouchSheet = { initialScroll: short.native, finalScroll: scrolled.native, danger: scrolled.geometry.items.at(-1) };
  pass('320×360px native sheet scrolls independently under a real touch swipe; unoccluded Delete opens its bound Cancel-first confirmation and cancel writes nothing');
}

async function smokeSubscriptions(page, fixture) {
  for (const field of ['#subscriptionName', '#subscriptionURL', '#subscriptionUA']) {
    await page.click('#profileTools > summary');
    await page.click('#addSubscription');
    await until(() => page.visible('#profileEditorDialog:modal'), 'add subscription form');
    assert.equal(await page.eval(() => document.querySelector('#profileTools').open), false);
    const url = fixture.url + '/fixture-unused';
    await page.fill('#subscriptionName', 'Mica Fixture');
    await page.fill('#subscriptionURL', url);
    await page.click('#subscriptionAdvanced > summary');
    await page.fill('#subscriptionUA', 'MicaFixtureSubscribe/1');
    // Re-evaluate the real hit target if dialog layout/focus is still settling.
    await until(async () => {
      await page.click(field);
      return page.eval(field => document.activeElement.matches(field), field);
    }, `pointer focus in ${field}`, 2000);
    const before = page.calls('POST', '/api/profiles').length;
    await imeEnter(page, field);
    assert.equal(page.calls('POST', '/api/profiles').length, before, field + ' IME key cannot submit');
    assert.ok(await page.visible('#profileEditorDialog:modal'));
    await page.key('Enter');
    const added = JSON.parse((await page.afterRequest('POST', '/api/profiles', before)).body);
    assert.equal(added.action, 'add-url');
    assert.equal(added.name, 'Mica Fixture');
    assert.equal(added.url, url);
    assert.equal(added.policy.userAgent, 'MicaFixtureSubscribe/1');
    await until(async () => !await page.visible('#profileEditorDialog:modal'), 'successful mock subscription submit');
  }
  pass('Subscription name, URL and UA each reject IME Enter and submit exactly once on plain Enter; profile tools closes');
}

async function saveByShortcut(page, editor, modifier, route, bodyKey, expected) {
  const before = page.calls('POST', route).length;
  await page.fill(editor, expected);
  await page.key('a', 2);
  assert.deepEqual(await page.eval(selector => {
    const el = document.querySelector(selector);
    return [getComputedStyle(el).userSelect, el.value.slice(el.selectionStart, el.selectionEnd)];
  }, editor), ['text', expected], 'Ctrl+A actually selects the YAML editor text');
  await page.eval(selector => {
    delete window.micaSaveKeyEvent;
    const handler = event => {
      if (event.target !== document.querySelector(selector) || event.key !== 's') return;
      window.removeEventListener('keydown', handler, true);
      setTimeout(() => { window.micaSaveKeyEvent = [event.isTrusted, event.defaultPrevented, event.ctrlKey, event.metaKey]; });
    };
    window.addEventListener('keydown', handler, true);
  }, editor);
  await page.key('s', modifier);
  assert.deepEqual(await until(() => page.eval(() => window.micaSaveKeyEvent), 'CDP shortcut default behavior'),
    [true, true, modifier === 2, modifier === 4]);
  assert.equal(JSON.parse((await page.afterRequest('POST', route, before)).body)[bodyKey], expected);
}

async function smokeShortcuts(page) {
  for (const [modifier, level] of [[2, 'warning'], [4, 'error']]) {
    await page.click('#profileTools > summary');
    await page.click('#paste');
    assert.equal(await page.eval(() => document.querySelector('#profileTools').open), false);
    await saveByShortcut(page, '#config', modifier, '/api/import', 'content', 'log-level: ' + level + '\nrules: [MATCH,DIRECT]\n');
    await until(async () => !await page.visible('#config'), 'YAML editor closed after submit');
  }
  pass('Ctrl+S and Meta+S from YAML use trusted keyboard events, prevent the default and send one import body each');

  await page.tab('overridesView');
  await page.click('#overrideAdvanced > summary');
  for (const [modifier, level] of [[2, 'info'], [4, 'debug']]) {
    await saveByShortcut(page, '#overrideYAML', modifier, '/api/overrides', 'yaml', 'log-level: ' + level + '\n');
    await until(() => page.eval(() => !document.querySelector('#saveOverride').disabled && document.querySelector('#overrideStatus').textContent.includes('已保存')), 'overrides save completed');
  }
  pass('Ctrl+S and Meta+S from advanced overrides prevent default and send one override YAML body each');
}

async function smokeDiff(page) {
  await page.viewport(1100, 730);
  await page.click(lastSummary);
  await page.click(menuItem, '查看更新对比', false);
  await until(() => page.eval(() => document.querySelector('#subscriptionDiff').open && !document.querySelector('#diffOnlyChanges').disabled), 'synthetic subscription diff ready');
  const diff = await page.eval(() => ({
    checked: document.querySelector('#diffOnlyChanges').checked,
    status: document.querySelector('#subscriptionDiffStatus').textContent,
    before: document.querySelector('#subscriptionBefore').innerText,
    after: document.querySelector('#subscriptionAfter').innerText,
  }));
  assert.ok(diff.checked);
  assert.match(diff.status, /\+\s*2/);
  assert.match(diff.status, /[-−]\s*1/);
  for (const side of [diff.before, diff.after]) {
    for (const context of ['# before-3', '# before-2', '# before-1', '# after-1', '# after-2', '# after-3']) assert.ok(side.includes(context), context);
    assert.ok(!side.includes('# far-'), 'filtered diff hides context beyond three lines');
  }
  assert.match(diff.before, /log-level: warning/);
  assert.match(diff.after, /log-level: info\s+mode: rule/);
  await page.screenshot('subscription-diff');
  await page.visual('subscription-diff');
  await page.click('#diffOnlyChanges');
  assert.ok(await page.eval(() => ['subscriptionBefore', 'subscriptionAfter'].every(id => document.getElementById(id).innerText.includes('# far-after'))));
  await page.key('Escape');
  await until(async () => !await page.visible('#subscriptionDiff:modal'), 'close diff');
  pass('Subscription diff defaults to ±3 context with +2/−1 counts and can reveal the complete YAML');
}

async function smokeBackgroundViews(page, fixture) {
  // Measure over more than one configured 1.5 s polling interval.
  const settings = () => page.calls('GET', '/api/settings').length;
  const idle = settings();
  await delay(1750);
  assert.equal(settings(), idle, 'connection view must not poll settings');
  await page.tab('settingsView');
  await until(() => settings() >= idle + 2, 'first load and periodic settings fetch while visible');
  await page.click('#portSettingsDetails > summary');
  for (const field of ['proxy', 'backend', 'panel', 'web']) {
    const selector = '#' + field + 'Port';
    await page.click(selector);
    const inspected = await page.eval(selector => {
      const input = document.querySelector(selector);
      window.micaWheel = null;
      input.addEventListener('wheel', event => { window.micaWheel = event.isTrusted; }, { once: true });
      return [input.type, input.inputMode, input.value, input === document.activeElement];
    }, selector);
    assert.deepEqual(inspected.slice(0, 2), ['text', 'numeric']);
    assert.ok(/^\d+$/.test(inspected[2]) && inspected[3]);
    const pos = await page.point(selector, null, false);
    await page.send('Input.dispatchMouseEvent', { type: 'mouseWheel', ...pos, deltaX: 0, deltaY: -120 });
    await until(() => page.eval(() => window.micaWheel), 'trusted wheel delivered to ' + selector);
    assert.equal(await page.eval(selector => document.querySelector(selector).value, selector), inspected[2]);
    // Let Chromium end this wheel transaction before changing coordinates;
    // otherwise a second event can stay latched to the first scroll target.
    await delay(600);
  }
  assert.equal(page.calls('PUT', '/api/settings').length, 0);
  pass('All four fixed ports use numeric text and a real wheel event preserves their values without a save');
  // Open logs without ever visiting Rules. The first log read must highlight the
  // saved synthetic rule even if Rules data was not loaded by initial navigation.
  await page.tab('maintenanceView');
  const left = settings();
  await page.click('#logsDetails > summary');
  await until(() => page.eval(rule => [...document.querySelectorAll('#logViewport .core-log-hit')].some(el => el.textContent.includes(rule)), fixture.rule.value), 'rule-highlighted core log without opening Rules');
  assert.equal(await page.eval(() => document.querySelectorAll('#logViewport .core-log-hit').length), 1);
  await delay(1750);
  assert.equal(settings(), left, 'settings polling stops after leaving the view');
  pass('Settings polls only on the visible settings view, not on connection or maintenance');
  pass('First synthetic core-log display highlights the saved rule without first opening the Rules tab');
  await smokeCoreLogControls(page);
  await page.tab('connectionView');
}

async function smokeCoreLogControls(page) {
  const route = '/api/core-logs';
  const key = 'GET ' + route;
  const calls = () => page.calls('GET', route);
  const ticks = () => page.eval(() => window.micaLogPollTicks);
  const logView = () => page.eval(() => ({
    messages: [...document.querySelectorAll('#logViewport .log-msg')].map(row => row.textContent),
    file: document.querySelector('#activeLogFile').textContent,
    status: document.querySelector('#activeLogStatus').textContent,
    pause: document.querySelector('#logPauseBtn').textContent,
  }));
  const original = (await page.responseJSON(calls()[0])).text;
  assert.ok(original.includes('\r\n') && original.includes('\n\n') && original.endsWith('\n'), 'copy fixture contains CRLF, blank lines and terminal newline');
  const fields = await page.eval(() => ({
    policies:[...document.querySelectorAll('#logViewport .log-policy')].map(e=>[e.className,e.textContent,getComputedStyle(e).color]),
    times:[...document.querySelectorAll('#logViewport > .log-row .log-time')].slice(0,2).map(e=>[e.textContent,e.title]),
    proc:document.querySelector('#logViewport .log-proc').textContent,
    provider:document.querySelector('#logViewport .log-fold > summary').textContent,
    folded:!document.querySelector('#logViewport .log-fold').open,
    errorLabel:(()=>{const e=document.querySelector('#logViewport .log-row.is-error .log-lvl');return {text:e.textContent,width:e.getBoundingClientRect().width}})(),
    messageColumns:['.log-row:not(.is-error)','.log-row.is-error'].map(selector=>document.querySelector('#logViewport '+selector+' .log-msg').getBoundingClientRect().left),
  }));
  assert.equal(fields.errorLabel.text,'ERROR');
  assert.ok(fields.errorLabel.width>20,'ERROR badge is actually visible, not just present in the DOM');
  assert.equal(...fields.messageColumns,'ERROR and INFO messages occupy the same desktop column');
  assert.deepEqual(fields.policies.map(e=>e.slice(0,2)),[['log-policy direct','DIRECT'],['log-policy reject','Block[REJECT]'],['log-policy proxy','Proxy[Synthetic node]']]);
  assert.equal(new Set(fields.policies.map(e=>e[2])).size,3);
  assert.deepEqual(fields.times,[['00:30:05','00:30:05.001'],['00:30:06','2026-12-11T00:30:06.123456789+08:00']]);
  assert.equal(fields.proc,'(client.exe)');assert.match(fields.provider,/3 个/);assert.equal(fields.folded,true);
  await page.click('#logViewport .log-fold > summary');
  assert.equal(await page.eval(()=>document.querySelector('#logViewport .log-fold').open),true);
  await page.click('#logViewport .log-fold > summary');
  await page.fill('#logSearch', '  synthetic gamma  ');
  assert.deepEqual((await logView()).messages,['Start initial compatible provider synthetic gamma']);
  await page.fill('#logSearch', '  eRrOr  ');
  assert.deepEqual((await logView()).messages,['synthetic Error connecting to fixture']);
  pass('OPT048 shows exact useful connection fields, true severities, distinct policy colors and full time on hover; keyword search reaches folded providers');
  await page.eval(() => {
    // Capture the exact Clipboard API input without altering the system clipboard.
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { async writeText(text) { window.micaRawLog = text; } } });
  });
  await page.click('#logCopyBtn');
  assert.equal(await until(() => page.eval(() => window.micaRawLog), 'raw clipboard payload'), original);
  await page.click('#logRawToggle');
  assert.equal(await page.eval(()=>document.querySelector('#logViewport .log-raw').textContent),original);
  assert.equal(await page.eval(()=>document.querySelector('#logSearch').disabled),true);
  await page.click('#logRawToggle');
  assert.deepEqual((await logView()).messages,['synthetic Error connecting to fixture']);
  pass('Raw and Copy preserve the selected unfiltered disk-text snapshot including CRLF, blank lines and terminal newline');

  async function holdPoll(label) {
    let held;
    page.intercepts.set(key, (id, networkId) => {
      assert.ok(!held && networkId, 'one held core-log request identifiable in the network trace');
      held = { id, networkId };
    });
    return until(() => held, label);
  }
  async function releaseLate(held) {
    await page.fulfillJSON(held.id, { text: 'ERROR stale response (must not paint)', file: 'fixture-stale.log' });
    await until(() => page.requests.get(held.networkId)?.finished, 'stale response fully delivered to Edge');
    await page.eval(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  }
  const firstHeld = await holdPoll('periodic request in flight before pause');
  await page.click('#logPauseBtn', '暂停刷新');
  const paused = await logView();
  assert.equal(paused.pause, '恢复刷新');
  assert.match(paused.status, /已暂停/);
  const count = calls().length;
  page.intercepts.delete(key);
  await releaseLate(firstHeld);
  const tick = await ticks();
  await until(async () => await ticks() > tick, 'periodic callback still ticks during pause');
  assert.equal(calls().length, count, 'pause suspends HTTP polling even when visible');
  assert.deepEqual(await logView(), paused, 'late reply does not alter rows, file, or status');
  await page.fill('#logSearch', 'warning');
  assert.deepEqual((await logView()).messages, [
    'synthetic Warning DNS fallback for docs.example.invalid  ',
    'synthetic Warning policy returned DIRECT for status.example.invalid',
    'synthetic Warning cached resolution for assets.example.invalid',
  ]);
  await page.viewport(1100, 710);
  await page.click('#maintenanceView h2', '备份与还原');
  await page.eval(() => scrollTo(0, 0));
  await until(() => page.eval(() => Number(getComputedStyle(document.querySelector('#toast')).opacity) === 0), 'earlier copy toast fades before log capture');
  await page.visual('core-logs-paused-filtered');
  assert.match(await dragVisibleText(page, '#logViewport .log-msg'), /synthetic.*Warning/);
  assert.equal(await dragVisibleText(page, '.topbar .brand'), '', 'dragging UI chrome does not select its heading');
  pass('A trusted text drag can select filtered log text but not the noneditable topbar chrome');
  await page.eval(() => { delete window.micaRawLog; });
  await page.click('#logCopyBtn');
  assert.equal(await until(() => page.eval(() => window.micaRawLog), 'paused raw snapshot'), original);
  await page.screenshot('core-log-paused-filtered');
  pass('Pause keeps display and raw copy frozen despite a completed stale reply and a live polling tick; filtering remains usable');

  // Resume returns the old snapshot for the next setup, then pause with a second
  // request pending to prove a fresh read need not wait for that stale request.
  await page.click('#logPauseBtn', '恢复刷新');
  await page.afterRequest('GET', route, count);
  await page.fill('#logSearch', 'error');
  const secondHeld = await holdPoll('second periodic core-log request');
  await page.click('#logPauseBtn', '暂停刷新');
  const fresh = { text: '00:30:14.000  ERROR  fresh synthetic log after Resume\n00:30:15.000  WARN   other line\n', file: 'fixture-resumed.log' };
  page.intercepts.set(key, id => page.fulfillJSON(id, fresh));
  const before = calls().length;
  const beforeTick = await ticks();
  const start = performance.now();
  await page.click('#logPauseBtn', '恢复刷新');
  const reply = await page.afterRequest('GET', route, before);
  const measured = Math.round(performance.now() - start);
  assert.equal(await ticks(), beforeTick, 'fresh read began before the interval could fire again');
  assert.ok(!page.requests.get(secondHeld.networkId).finished, 'fresh response arrived before the old request was released');
  assert.deepEqual(await page.responseJSON(reply), fresh);
  await until(async () => (await logView()).file.includes(fresh.file), 'fresh response rendered while stale remains in flight');
  await releaseLate(secondHeld);
  assert.deepEqual((await logView()).messages, ['fresh synthetic log after Resume']);
  assert.match((await logView()).file, /fixture-resumed\.log/);
  results.observations.logResume = { responseMs: measured, periodicTicksWhileWaiting: 0, oldReplyStillPending: true };
  pass('Visible Resume starts a fresh read before the next periodic tick even with an older response pending; older response still cannot repaint');

  page.intercepts.delete(key);
  await page.fill('#logSearch', '');
  await page.click('#logLevelError');
  const coreCount=calls().length;
  await page.click('#logSourceLauncher + span');
  await until(async()=>(await logView()).file.includes('fixture-launcher.log'),'launcher source and filename');
  assert.deepEqual((await logView()).messages,['启动器合成：连接失败 | error=fixture']);
  await page.click('#logLevelInfo');
  assert.deepEqual((await logView()).messages,['启动器合成：已就绪']);
  assert.equal(calls().length,coreCount,'inactive core must not be read');
  await page.click('#logLevelAll');
  await page.click('#logSourceCore + span');
  await until(async()=>(await logView()).file.includes('fixture-core.log'),'return to structured core fixture');
  const settleLogCapture=()=>page.eval(async()=>{
    document.querySelector('#logViewport').scrollTop=0;
    document.querySelector('#logsDetails').scrollIntoView({block:'nearest'});
    await new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve)));
    await Promise.allSettled(document.getAnimations().filter(a=>a instanceof CSSTransition).map(a=>a.finished));
  });
  await until(()=>page.eval(()=>Number(getComputedStyle(document.querySelector('#toast')).opacity)===0),'clipboard toast clears before visual evidence');
  await page.viewport(1200, 920);
  await page.click('#themeToggle label', '深色');
  assert.equal(await page.eval(()=>getComputedStyle(document.querySelector('#logViewport')).backgroundColor),'rgb(13, 18, 26)');
  await settleLogCapture();
  await page.visual('opt048-log-workbench-dark');
  await page.click('#themeToggle label', '浅色');
  await page.viewport(412, 915);
  assert.ok(await page.eval(()=>{const el=document.querySelector('#logViewport');return el.scrollWidth<=el.clientWidth+1&&document.documentElement.scrollWidth<=innerWidth}),'structured logs fit a narrow viewport');
  await settleLogCapture();
  await page.visual('opt048-log-workbench-light-412');
  await page.viewport(1100, 710);
  pass('OPT048 source switching and true level filters work for launcher logs; dark and 412px light panels render without horizontal overflow');
}

async function dragVisibleText(page, selector) {
  const [from, to] = await page.eval(selector => {
    const element = document.querySelector(selector);
    element.scrollIntoView({ block: 'nearest' });
    const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
    const range = document.createRange();
    for (let text = walker.nextNode(); text; text = walker.nextNode()) {
      const start = text.data.search(/\S/);
      if (start < 0) continue;
      range.setStart(text, start);
      range.setEnd(text, text.length);
      const rect = range.getClientRects()[0];
      if (!rect || rect.width < 10) continue;
      getSelection().removeAllRanges();
      const y = rect.top + rect.height / 2;
      return [{ x: rect.left + 1, y }, { x: rect.right - 1, y }];
    }
    throw new Error('no visible text range: ' + selector);
  }, selector);
  await page.move(from);
  await page.send('Input.dispatchMouseEvent', { type: 'mousePressed', button: 'left', buttons: 1, clickCount: 1, ...from });
  await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', button: 'left', buttons: 1, ...to });
  await page.send('Input.dispatchMouseEvent', { type: 'mouseReleased', button: 'left', buttons: 0, clickCount: 1, ...to });
  const selected = await page.eval(() => {
    const selection = getSelection(), text = selection.toString();
    selection.removeAllRanges();
    return text;
  });
  return selected;
}

async function checkChevron(page, detail, degrees, leaveOpen = false) {
  const summary = detail + ' > summary';
  const sample = () => page.eval((detail, summary, pseudo) => {
    const el = document.querySelector(summary), css = getComputedStyle(el, pseudo);
    const matrix = new DOMMatrixReadOnly(css.transform === 'none' ? undefined : css.transform);
    return { open: document.querySelector(detail).open, angle: Math.atan2(matrix.b, matrix.a) * 180 / Math.PI,
      width: css.width, height: css.height, mask: css.maskImage, marker: getComputedStyle(el).listStyleType,
      ink: css.backgroundColor, opacity: Number(css.opacity) };
  }, detail, summary, degrees === 180 ? '::after' : '::before');
  const before = await sample();
  assert.equal(before.open, false, detail + ' starts collapsed');
  await page.click(summary);
  const after = await until(async () => {
    const opened = await sample();
    const rotation = (opened.angle - before.angle + 360) % 360;
    return opened.open && Math.abs(rotation - degrees) < 0.5 && opened;
  }, detail + ' vector rotates ' + degrees + ' degrees');
  for (const probe of [before, after]) {
    assert.deepEqual([probe.width, probe.height, probe.marker], ['14px', '14px', 'none']);
    assert.match(probe.mask, /^url\("?data:image\/svg\+xml/);
    assert.ok(probe.opacity > 0 && colorAlpha(probe.ink) > 0);
  }
  if (!leaveOpen) {
    await page.click(summary);
    await until(async () => {
      const closed = await sample();
      return !closed.open && Math.abs(closed.angle - before.angle) < 0.5;
    }, detail + ' vector rotates back when collapsed');
  }
  results.observations.disclosureChevrons ??= {};
  results.observations.disclosureChevrons[detail] = { before, after };
}

async function smokeAppearance(page) {
  const media = features => page.send('Emulation.setEmulatedMedia', { features: Object.entries(features).map(([name, value]) => ({ name, value })) });
  const normal = { 'prefers-reduced-motion': 'no-preference', 'prefers-reduced-transparency': 'no-preference', 'forced-colors': 'none' };
  await media(normal);
  await page.pointerViewport(1280, 1010, false);
  await page.click('#themeToggle label', '浅色');
  await checkChevron(page, '#profileTools', 180);
  await checkChevron(page, '#profileList .profile-card:last-child .subscription-details', 90);
  await checkChevron(page, '#connectionDetails', 90, true);
  pass('Management and ordinary disclosures use masked 14px vectors, hide the native marker and rotate 180°/90° respectively');
  const selection = await page.eval(() => {
    const read = selectors => Object.fromEntries(selectors.map(selector => [selector, getComputedStyle(document.querySelector(selector)).userSelect]));
    return { chrome: read(['.topbar', '.tabs', '#themeToggle', '#profileTools > summary', '#toggle', '.profile-more-menu']),
      content: read(['.profile-name', 'footer', '#ruleSearch', '#config', '#overrideYAML', '#logViewport']) };
  });
  assert.ok(Object.values(selection.chrome).every(value => value === 'none'));
  assert.ok(Object.values(selection.content).every(value => ['auto', 'text'].includes(value)));
  results.observations.userSelect = selection;
  pass('Topbar, tabs, segments, summaries, buttons and popup chrome suppress selection without disabling data, rule search, YAML or logs');
  await page.eval(() => scrollTo(0, 0));
  await page.visual('home-light-connected');
  await page.viewport(1280, 1100);
  await page.click('#connectionInfo > summary');
  const computed = await page.eval(() => {
    const style = selector => getComputedStyle(document.querySelector(selector));
    const css = style('#restart'); // The synthetic pending configuration exposes a primary action while connected.
    const q = document.querySelector('.subscription-quota-progress');
    return { theme: document.documentElement.dataset.theme, fg: css.color, bg: css.backgroundImage,
      status: style('#status').backgroundColor, port: style('#copyPorts').backgroundColor,
      progress: [q.position, getComputedStyle(q).appearance, q.getAttribute('aria-label')] };
  });
  assert.equal(computed.theme, 'light');
  assert.match(computed.bg, /linear-gradient/);
  const rgb = /rgb\(\s*(\d+),\s*(\d+),\s*(\d+)\)/g;
  const luminance = channels => channels.map(Number).map(v => v / 255).map(v => v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4)
    .reduce((sum, channel, i) => sum + channel * [0.2126, 0.7152, 0.0722][i], 0);
  const fg = luminance([...computed.fg.matchAll(rgb)][0].slice(1));
  const ratios = [...computed.bg.matchAll(rgb)].map(match => {
    const bg = luminance(match.slice(1));
    return (Math.max(fg, bg) + 0.05) / (Math.min(fg, bg) + 0.05);
  });
  assert.ok(ratios.length >= 2 && ratios.every(ratio => ratio >= 4.5), 'light primary button text contrast against every gradient stop: ' + ratios);
  assert.deepEqual(computed.progress, [0.4, 'none', '已使用套餐流量']);
  assert.equal(computed.fg, 'rgb(255, 255, 255)');
  assert.notEqual(computed.status, computed.port, 'status capsule and port chip use distinct paints');
  assert.ok(await page.visible('#copyPorts'));
  results.observations.lightPrimaryGradientStopContrast = ratios;
  await page.screenshot('appearance-light');
  pass('Light gradient has white text at 4.5:1 or better per stop, with distinct status/port chips and named custom quota progress');

  await page.click('#themeToggle label', '深色');
  const dark = await page.eval(() => {
    const active = document.querySelector('#profileList .profile-card.active');
    const border = getComputedStyle(active);
    const strip = getComputedStyle(active, '::before');
    const scrollbar = el => {
      const s = getComputedStyle(el);
      return { width: s.scrollbarWidth, colors: s.scrollbarColor };
    };
    return { theme: document.documentElement.dataset.theme, border: border.borderTopWidth,
      strip: { width: strip.width, left: strip.left, background: strip.backgroundImage },
      rootScrollbar: scrollbar(document.documentElement), editorScrollbar: scrollbar(document.querySelector('#config')) };
  });
  results.observations.darkStyle = dark;
  assert.equal(dark.theme, 'dark');
  assert.equal(dark.border, '1px');
  assert.ok(parseFloat(dark.strip.width) > 0 && dark.strip.left === '0px' && dark.strip.background.includes('gradient'));
  assert.deepEqual(dark.rootScrollbar, dark.editorScrollbar);
  assert.equal(dark.rootScrollbar.width, 'thin');
  assert.match(dark.rootScrollbar.colors, /rgba?\(.+\) rgba\(0, 0, 0, 0\)/);
  await page.screenshot('appearance-dark');
  pass('Dark uses a thin transparent-track scrollbar and a one-pixel active-card edge with a colored left strip');

  await page.click(lastMenu + ' > summary');
  await page.click(menuItem, '删除', false);
  await until(() => page.visible(dialog), 'alertdialog for backdrop media styles');
  const glass = () => page.eval(() => {
    const top = getComputedStyle(document.querySelector('header.topbar'));
    const behind = getComputedStyle(document.querySelector('#uiDialog'), '::backdrop');
    return { matches: matchMedia('(prefers-reduced-transparency: reduce)').matches,
      top: { blur: top.backdropFilter, background: top.backgroundColor },
      backdrop: { blur: behind.backdropFilter, background: behind.backgroundColor } };
  });
  const normalGlass = await glass();
  assert.equal(normalGlass.matches, false);
  for (const style of [normalGlass.top, normalGlass.backdrop]) {
    assert.match(style.blur, /blur\(/);
    assert.match(style.background, /^rgba\(/);
  }
  await media({ ...normal, 'prefers-reduced-transparency': 'reduce' });
  const reduced = await until(async () => { const s = await glass(); return s.matches && s; }, 'reduced-transparency media active');
  for (const style of [reduced.top, reduced.backdrop]) {
    assert.equal(style.blur, 'none');
    assert.match(style.background, /^rgb\(/, 'opaque fallback paint');
  }
  results.observations.reducedTransparency = { normal: normalGlass, reduced };
  await page.screenshot('appearance-reduced-transparency');
  await page.click(optionButtons, '取消');
  pass('CDP-emulated reduced transparency replaces topbar and modal-backdrop blur with opaque paint');

  await media({ ...normal, 'forced-colors': 'active' });
  const forcedStyle = () => page.eval(() => {
    if (!matchMedia('(forced-colors: active)').matches) return null;
    // Resolve these system keywords in the same forced-colors palette.
    const probe = document.createElement('span');
    probe.style.cssText = 'position:fixed;visibility:hidden;forced-color-adjust:none;color:HighlightText;background:Highlight;border:1px solid CanvasText';
    document.body.append(probe);
    const p = getComputedStyle(probe);
    const palette = { highlight: p.backgroundColor, highlightText: p.color, canvasText: p.borderTopColor };
    probe.remove();
    const chosen = getComputedStyle(document.querySelector('#themeToggle input:checked + span'));
    const other = getComputedStyle(document.querySelector('#themeToggle input:not(:checked) + span'));
    const borders = ['header.topbar', '.connection-card', '#profileSection', '#themeToggle'].map(selector => {
      const s = getComputedStyle(document.querySelector(selector));
      return [s.borderTopWidth, s.borderTopStyle, s.borderTopColor];
    });
    return { palette, chosen: [chosen.backgroundColor, chosen.color], other: [other.backgroundColor, other.color], borders,
      scrollbar: [getComputedStyle(document.documentElement).scrollbarWidth, getComputedStyle(document.documentElement).scrollbarColor] };
  });
  const hc = await until(async () => {
    const measured = await forcedStyle();
    if (!measured) return null;
    results.observations.forcedColors = measured;
    // A matching media query precedes completion of the color transition.
    return measured.chosen[0] === measured.palette.highlight && measured.chosen[1] === measured.palette.highlightText && measured;
  }, 'selected segment settles on the effective system highlight palette', 2000);
  assert.deepEqual(hc.scrollbar, ['auto', 'auto']);
  assert.notDeepEqual(hc.chosen, hc.other);
  assert.ok(hc.borders.every(([width, style, color]) => width === '1px' && style === 'solid' && color === hc.palette.canvasText));
  await page.tab('settingsView');
  const startupControls = await page.eval(() => ({
    retired: !!document.querySelector('#closeToTray'),
    label: document.querySelector('label[for="silentStart"] .setting-name').textContent,
    footer: document.querySelector('footer').textContent,
  }));
  assert.equal(startupControls.retired, false);
  assert.equal(startupControls.label, '启动时不打开管理页');
  assert.match(startupControls.footer, /关闭管理页不会断开连接/);
  pass('runtime settings remove the CMD closure toggle and describe the browser startup preference and tray exit');
  const checkbox = await page.eval(() => {
    const el = document.querySelector('#silentStart');
    const r = el.getBoundingClientRect();
    return { appearance: getComputedStyle(el).appearance, thumb: getComputedStyle(el, '::before').display,
      visible: r.width > 0 && r.height > 0, checked: el.checked };
  });
  assert.deepEqual(checkbox, { appearance: 'auto', thumb: 'none', visible: true, checked: true });
  results.observations.forcedColors.switch = checkbox;
  await page.screenshot('appearance-forced-colors');
  pass('CDP-emulated forced colors exposes a distinct system Highlight selection, CanvasText card borders, and a visible native switch');
}

async function smokeHelp(page) {
  const collapse = async (selector, label, excerpt) => {
    const opened = () => page.eval(selector => document.querySelector(selector).open, selector);
    const content = () => page.eval(selector => document.querySelector(selector).innerText, selector);
    assert.equal(await opened(), false);
    assert.ok(!(await content()).includes(excerpt), 'additional help is not in collapsed rendered text');
    await page.click(selector + ' > summary', label);
    assert.ok(await opened() && (await content()).includes(excerpt));
    await page.click(selector + ' > summary', label);
    assert.equal(await opened(), false);
  };
  await page.tab('rulesView');
  await collapse('#ruleTesterHelp', '查看模拟范围说明', 'DNS 查询');
  await page.tab('connectionView');
  await page.click('#profileTools > summary');
  await page.click('#addSubscription');
  await page.click('#subscriptionAdvanced > summary');
  await collapse('#subscriptionAdvancedHelp', '支持格式与退避策略说明', 'ETag');
  await page.click('#cancelSubscription');
  await page.tab('settingsView');
  await page.click('#connectionPolicyDetails > summary');
  await collapse('#connectionPolicyHelp', '查看自动连接与重试说明', '60 秒');
  await page.tab('maintenanceView');
  assert.match(await page.eval(() => document.querySelector('#backupSection').innerText), /备份含明文订阅与密钥/);
  await collapse('#backupHelp', '备份内容与安全说明', '端口偏好');
  pass('All four supplemental help sections default collapsed, reveal details on demand, and close again; backup plaintext warning remains visible');
}

async function smokeClipboard(page) {
  await page.click('#connectionDetails > summary');
  await page.click('#connectionInfo > summary');
  await page.eval(() => {
    Object.defineProperty(navigator, 'clipboard', { value: undefined, configurable: true });
    document.addEventListener('copy', event => {
      const input = document.activeElement;
      window.micaCopy = {
        trusted: event.isTrusted,
        selected: input instanceof HTMLTextAreaElement && input.value.slice(input.selectionStart, input.selectionEnd),
      };
      window.micaCopyInput = input;
      event.preventDefault(); // Never alter the actual system clipboard.
    }, { capture: true, once: true });
  });
  await page.click('#copyPorts');
  assert.deepEqual(await until(() => page.eval(() => window.micaCopy), 'trusted fallback copy event'),
    { trusted: true, selected: '127.0.0.1:27890' });
  assert.ok(await page.eval(() => document.activeElement.id === 'copyPorts' && !window.micaCopyInput.isConnected));
  pass('Without Clipboard API, clicking Copy selects the synthetic address for a trusted copy event, removes the temporary field and restores focus');
}

async function smokeHash(page, fixture) {
  await page.tab('rulesView');
  assert.equal(await page.eval(() => location.hash), '#rulesView');
  const origin = await page.eval(() => performance.timeOrigin);
  await page.send('Page.reload', { ignoreCache: true });
  await until(() => page.eval(origin => performance.timeOrigin !== origin && document.querySelector('#rulesView.active')?.getClientRects().length, origin), 'rules view restored in a fresh document');
  await until(async () => (await ruleValues(page))[0] === fixture.rule.value, 'rules loaded on hash restore');
  pass('Rule navigation writes a valid view hash and real Edge reload restores it with its saved data');
}

async function main() {
  const fixture = await readFixture();
  results.appVersion = fixture.version;
  results.limitations = [
    'Real isolated headless Edge serves compiled indexHTML against synthetic loopback APIs; no launcher, core, TUN, real subscription, or external network.',
    'Theming preferences use CDP emulation, not Windows settings or registry changes.',
    'IME guards and file drops use browser synthetic events; no manual Windows Chinese IME or Explorer drag session.',
    'Management outage and late log replies are controlled transport faults; no daily service stopped. Clipboard capture does not write to the system clipboard.',
  ];
  const profile = path.resolve('edge-profile');
  fs.mkdirSync(profile);
  const browser = spawn(fixture.edge, [
    '--headless=new', '--disable-gpu', '--disable-background-networking', '--disable-component-update',
    '--no-first-run', '--no-default-browser-check', '--disable-extensions', '--disable-sync', '--disable-domain-reliability',
    '--no-proxy-server', '--dns-prefetch-disable', '--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1',
    // Headless may report pointer:none without a device. Blink's fine/hover defaults
    // make the mouse cases explicit; CDP touch emulation overrides them on mobile.
    '--blink-settings=primaryPointerType=4,availablePointerTypes=4,primaryHoverType=2,availableHoverTypes=2',
    '--remote-debugging-port=0', '--remote-debugging-address=127.0.0.1', '--user-data-dir=' + profile, 'about:blank',
  ], { stdio: 'ignore', windowsHide: true });
  let cdp, browserError, exited;
  const requestCounts = results.httpCounts = {};
  const health = results.observations.resourceHealth = {};
  browser.once('error', error => { browserError = error; });
  browser.once('exit', () => { exited = true; });
  async function lane(name, check) {
    const { browserContextId } = await cdp.send('Target.createBrowserContext');
    let page;
    try {
      page = await newPage(cdp, fixture, browserContextId, name);
      await page.goto(fixture.url + '/');
      await until(() => page.eval((version, name) => document.querySelector('#version')?.textContent === 'v' + version &&
        document.querySelector('#connectionProfileName')?.textContent === name &&
        document.querySelectorAll('#profileList .profile-card').length === 2, fixture.version, fixture.profiles[0].name), 'embedded console and synthetic profiles');
      await check(page);
    } catch (error) {
      results.failures.push(name + ': ' + error.message);
      console.error(name, error);
      if (page) {
        try { await page.screenshot('failure-' + name); } catch { /* disconnected page */ }
      }
    } finally {
      // Disposing this owned context does not invoke a dirty tab's beforeunload.
      await cdp.send('Target.disposeBrowserContext', { browserContextId });
      if (page) {
        const report = health[name] = { scriptErrors: page.scriptErrors.length, unexpectedBrowserLogErrors: 0,
          http404: 0, httpErrorResponses: 0, injectedTransportFailures: 0, expectedOutageLogEntries: 0 };
        for (const request of page.requests.values()) {
          const { id, method, pathname, status, failed } = request;
          const key = method + ' ' + pathname;
          requestCounts[key] = (requestCounts[key] || 0) + 1;
          if (status === 404) report.http404++;
          if (status >= 400) report.httpErrorResponses++;
          if (page.outageRequests.has(id) && failed?.errorText === outageError) report.injectedTransportFailures++;
        }
        for (const text of page.scriptErrors) results.failures.push(name + ': ' + text);
        for (const entry of page.consoleErrors) {
          const injected = entry.source === 'network' && entry.text.includes(outageError) &&
            (page.outageRequests.has(entry.networkRequestId) ||
              (report.injectedTransportFailures > 0 && entry.url === fixture.url + '/api/state'));
          if (injected) report.expectedOutageLogEntries++;
          else {
            report.unexpectedBrowserLogErrors++;
            results.failures.push(`${name}: browser ${entry.source} error: ${entry.text}`);
          }
        }
      }
    }
  }
  try {
    cdp = await connect(profile, () => exited || browserError);
    const version = await cdp.send('Browser.getVersion');
    results.edge = version.userAgent.match(/\bEdg\/([\d.]+)/)?.[1] || version.product;
    assert.match(version.userAgent, /\bEdg\//, 'requires installed Microsoft Edge');
    await lane('baseline', checkBrowserBaseline);
    await lane('titles', smokeTitles);
    await lane('viewports', smokeViewportNav);
    await lane('rules', page => smokeRules(page, fixture));
    await lane('rule-search', page => smokeRuleSearch(page, fixture));
    await lane('profile-menu', page => smokeProfileMenu(page, fixture));
    await lane('profile-menu-edge-touch', smokeTouchSheetGutters);
    await lane('profile-menu-touch', page => smokeTouchMenu(page, fixture));
    await lane('profile-drop', smokeProfileDrop);
    await lane('subscription-fields', page => smokeSubscriptions(page, fixture));
    await lane('shortcuts', smokeShortcuts);
    await lane('keyboard', smokeKeyboardSegments);
    await lane('settings-and-logs', page => smokeBackgroundViews(page, fixture));
    await lane('appearance', smokeAppearance);
    await lane('help', smokeHelp);
    await lane('diff', smokeDiff);
    await lane('clipboard', smokeClipboard);
    await lane('hash', page => smokeHash(page, fixture));
    if (health.baseline && Object.values(health).every(report =>
      report.scriptErrors === 0 && report.unexpectedBrowserLogErrors === 0 && report.httpErrorResponses === 0)) {
      pass('Baseline and all exercised pages have no uncaught JavaScript, console errors or HTTP errors including 404, excluding only the identified injected state outage');
    }
  } catch (error) {
    results.failures.push((browserError || error).message);
    console.error(browserError || error);
  } finally {
    if (cdp) {
      cdp.closing = true;
      try { await cdp.send('Browser.close'); } catch { /* Edge can disconnect during shutdown */ }
      cdp.socket.close();
    }
    try { await until(() => exited || browserError, 'owned Edge shutdown', 4000); } catch (error) {
      browser.kill();
      results.failures.push(error.message);
    }
    fs.writeFileSync('results.json', JSON.stringify(results, null, 2) + '\n');
    console.log(`${results.checks.length} checks passed; ${results.failures.length} failures`);
    if (results.failures.length) process.exitCode = 1;
  }
}
main().catch(error => { console.error(error); process.exitCode = 1; });
