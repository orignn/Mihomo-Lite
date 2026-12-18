'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const crypto = require('node:crypto');
const { fixture } = require('./frontend-harness.cjs');

// VM coverage checks state and event semantics only. Real Edge owns visual QA.
const markup = fs.readFileSync(path.join(__dirname, '../cmd/mihomolite/single-file.html'), 'utf8').split('<script>')[0];
const themeKey = 'mihomolite.appearance.v1';
const selectedID = 'a'.repeat(64), runningID = 'b'.repeat(64);
const base = { version: 'SIMULATED', busy: false, running: false, proxyEnabled: false, hasConfig: true, configName: 'SIMULATED selected', profileCount: 2, coreReady: true, panelReady: true, canConnect: true, canDisconnect: false, profilePending: false };
const online = { ...base, running: true, proxyEnabled: true, runningProfileId: runningID, runningProfileName: 'SIMULATED running', canConnect: false, canDisconnect: true };
const render = (ui, patch = {}) => ui.context.render({ ...base, ...patch });
const segmentValue = (ui, id) => { const checked = ui.get(id).querySelectorAll('input[type="radio"]').filter(input => input.checked); assert.equal(checked.length, 1); return checked[0].value; };
const setSegment = (ui, id, value) => { for (const input of ui.get(id).querySelectorAll('input[type="radio"]')) input.checked = input.value === value; };
const modeDisabled = ui => { const inputs = ui.get('connectionMode').querySelectorAll('input[type="radio"]'); assert.equal(inputs.length, 2); assert.equal(inputs.every(input => input.disabled), inputs.some(input => input.disabled)); const disabled = inputs.every(input => input.disabled); assert.equal(ui.get('connectionMode')['aria-disabled'], String(disabled)); return disabled; };
const pref = (ui, preference, theme) => { assert.equal(segmentValue(ui, 'themeToggle'), preference); assert.equal(ui.root.dataset.appearance, preference); assert.equal(ui.root.dataset.theme, theme); };
const choose = (ui, value) => { setSegment(ui, 'themeToggle', value); ui.get('themeToggle').onchange(); };
const tag = id => { const found = markup.match(new RegExp('<[^>]+\\bid="' + id + '"[^>]*>')); assert.ok(found, 'stable markup ID ' + id); return found[0]; };

test('mica landmarks, native radio groups and navigation keep their accessible markup', () => {
 assert.match(tag('themeToggle'), /^<div\b.*role="radiogroup".*aria-label="外观主题"/);
 assert.deepEqual([...markup.matchAll(/<input type="radio" name="themePreference" value="([^"]+)"/g)].map(match => match[1]), ['system','light','dark']);
 for (const id of ['emptyStart','quickAddSubscription','quickImport','connectionProfileLabel','connectionProfileName','nextProfileFact','selectedProfileName','pagePicker','pagePickerToggle','mainTabs','connectionStateLabel','connectionFacts','connectionDetails','connectionDetailText','diagnosePrimary','profileSection','profileTools','reconnectDetail','footerSummary']) assert.equal([...markup.matchAll(new RegExp('\\bid="' + id + '"','g'))].length,1,id+' must be unique');
 assert.match(tag('quickAddSubscription'), /class="primary"/); assert.match(tag('quickImport'), /class="secondary accent"/);
 assert.match(tag('connectionFacts'), /aria-live="polite"/);
 assert.match(tag('pagePicker'), /^<div\b.*class="nav-wrap"/);
 assert.match(tag('pagePickerToggle'), /^<button\b.*aria-expanded="false".*aria-controls="mainTabs"/);
 assert.match(tag('statusText'), /^<h2\b/); assert.match(tag('connectionDetails'), /^<details\b/); assert.match(tag('profileTools'), /^<details\b/);
 assert.match(markup, /id="connectionDetails"[^>]*><summary>连接详情与诊断<\/summary>/);
 assert.match(markup, /id="profileTools"[^>]*><summary>管理配置<\/summary>/);
 assert.doesNotMatch(tag('connectionDetails'), /\bopen(?:=|\s|>)/); assert.doesNotMatch(tag('profileTools'), /\bopen(?:=|\s|>)/);
 const tools=markup.slice(markup.indexOf('id="profileTools"'),markup.indexOf('id="profileTools"')+1100);
 for(const id of ['choose','paste','edit','addSubscription'])assert.ok(tools.includes('id="'+id+'"'));
 const card=markup.slice(markup.indexOf('id="connectionView"'),markup.indexOf('id="profileSection"'));
 assert.ok(card.indexOf('id="panel"')<card.indexOf('id="connectionDetails"'),'panel shortcut is outside collapsed details');
 assert.match(tag('panel'), /target="_blank".*rel="noreferrer".*hidden/);
 const logo=markup.match(/<svg class="mark"[\s\S]*?<\/svg>/)?.[0];
 assert.ok(logo && Buffer.byteLength(logo)<1024); assert.match(logo,/role="img".*aria-label=/);
 assert.doesNotMatch(markup,/data:image\/png;base64,/);
});

for (const mediaDark of [false, true]) test('theme defaults to system with OS ' + (mediaDark ? 'dark' : 'light'), () => {
 const ui = fixture({ mediaDark }); ui.context.initializeTheme(); pref(ui, 'system', mediaDark ? 'dark' : 'light'); assert.equal(ui.storage.has(themeKey), false); assert.equal(typeof ui.get('themeToggle').onchange, 'function');
});

for (const saved of ['light', 'dark']) test('legacy ' + saved + ' preference survives initialization and reload', () => {
 const storage = new Map([[themeKey, saved]]), ui = fixture({ mediaDark: saved === 'light', storage });
 ui.context.initializeTheme(); pref(ui, saved, saved);
 const reloaded = fixture({ mediaDark: saved === 'light', storage }); reloaded.context.initializeTheme(); pref(reloaded, saved, saved); assert.equal(storage.get(themeKey), saved);
});

test('global applyTheme changes appearance without writing storage', () => {
 const ui = fixture({ mediaDark: true, storage: new Map([[themeKey, 'light']]) });
 assert.equal(typeof ui.context.applyTheme, 'function');
 for (const value of ['dark', 'light', 'system']) { ui.context.applyTheme(value); pref(ui, value, value === 'system' ? 'dark' : value); assert.equal(ui.storage.get(themeKey), 'light'); }
 for (const invalid of [null, undefined, '', 'sepia']) { ui.context.applyTheme(invalid); pref(ui, 'system', 'dark'); }
});

test('radio group change persists all three preferences and reload resolves system anew', () => {
 const ui = fixture({ mediaDark: true }); ui.context.initializeTheme();
 for (const value of ['light', 'dark', 'system']) { choose(ui, value); pref(ui, value, value === 'system' ? 'dark' : value); assert.equal(ui.storage.get(themeKey), value); }
 const reloaded = fixture({ storage: ui.storage, mediaDark: false }); reloaded.context.initializeTheme(); pref(reloaded, 'system', 'light');
});

for (const legacyMedia of [false, true]) test('OS change affects only system preference (' + (legacyMedia ? 'addListener' : 'change event') + ')', () => {
 const ui = fixture({ legacyMedia }); ui.context.initializeTheme(); ui.setMediaDark(true); pref(ui, 'system', 'dark'); ui.setMediaDark(false); pref(ui, 'system', 'light');
 choose(ui, 'light'); ui.setMediaDark(true); pref(ui, 'light', 'light');
 choose(ui, 'dark'); ui.setMediaDark(false); pref(ui, 'dark', 'dark');
 choose(ui, 'system'); pref(ui, 'system', 'light'); ui.setMediaDark(true); pref(ui, 'system', 'dark'); assert.equal(ui.storage.get(themeKey), 'system');
});

test('storage changes synchronize preference, clear restores system, unrelated keys are ignored', () => {
 const ui = fixture({ mediaDark: true }); ui.context.initializeTheme();
 const storageEvent = (key, newValue) => ui.eventListeners.get('storage')({ key, newValue });
 storageEvent(themeKey, 'light'); pref(ui, 'light', 'light'); storageEvent('unrelated', 'dark'); pref(ui, 'light', 'light');
 storageEvent(themeKey, 'dark'); pref(ui, 'dark', 'dark'); storageEvent(themeKey, 'system'); pref(ui, 'system', 'dark');
 storageEvent(themeKey, null); pref(ui, 'system', 'dark'); storageEvent(themeKey, 'light'); storageEvent(null, null); pref(ui, 'system', 'dark');
 ui.setMediaDark(false); pref(ui, 'system', 'light'); storageEvent(themeKey, 'invalid'); pref(ui, 'system', 'light'); assert.equal(ui.storage.has(themeKey), false, 'storage event must not write back');
});

test('disabled storage still initializes from OS and allows every preference', () => {
 const ui = fixture({ mediaDark: true, storageDisabled: true }); assert.doesNotThrow(() => ui.context.initializeTheme()); pref(ui, 'system', 'dark');
 for (const value of ['light', 'dark', 'system']) { assert.doesNotThrow(() => choose(ui, value)); pref(ui, value, value === 'system' ? 'dark' : value); assert.match(ui.get('toast').textContent, /无法保存偏好/); }
 ui.setMediaDark(false); pref(ui, 'system', 'light'); assert.equal(ui.storage.has(themeKey), false);
});

test('theme events preserve an unsaved YAML draft and never open its guard', async () => {
 const ui = fixture(); await ui.context.loadProfiles(); ui.context.initializeTheme();
 ui.context.openYAMLEditor(ui.profiles[0].content, selectedID); ui.get('config').value = '# SIMULATED unsaved draft'; ui.get('config').oninput();
 const before = { value: ui.get('config').value, status: ui.get('yamlDraftStatus').textContent, draft: ui.storage.get('mihomolite.drafts.v1') };
 choose(ui, 'dark'); choose(ui, 'system'); ui.setMediaDark(true); ui.eventListeners.get('storage')({ key: null, newValue: null });
 assert.deepEqual({ value: ui.get('config').value, status: ui.get('yamlDraftStatus').textContent, draft: ui.storage.get('mihomolite.drafts.v1') }, before); assert.equal(ui.get('draftDecision').open, false); assert.equal(ui.requests.some(request => request.method && request.method !== 'GET'), false);
});

test('empty homepage shows onboarding and hides connection toggle', () => {
 const ui = fixture({ profiles: [] }); render(ui, { hasConfig: false, configName: '', profileCount: 0, canConnect: false });
 assert.equal(ui.get('statusText').textContent, '添加第一份配置'); assert.equal(ui.get('connectionStateLabel').textContent, '未连接'); assert.equal(ui.get('connectionFacts').hidden, true); assert.equal(ui.get('connectionDetails').hidden, true); assert.equal(ui.get('profileSection').hidden, true); assert.equal(ui.get('diagnosePrimary').hidden, true);
 assert.equal(ui.get('connectionProfileLabel').textContent, '已选配置'); assert.equal(ui.get('connectionProfileName').textContent, '尚未添加配置'); assert.equal(ui.get('emptyStart').hidden, false); assert.equal(ui.get('toggle').hidden, true); assert.equal(ui.get('nextProfileFact').hidden, true); assert.equal(ui.get('selectedProfileName').textContent, ''); assert.equal(ui.get('restart').style.display, 'none');
});

test('quick onboarding actions reuse existing add and file-import flows', async () => {
 const ui = fixture({ profiles: [] }); ui.get('subscriptionForm').style.display = 'none';
 await ui.get('quickAddSubscription').click(); assert.equal(ui.get('subscriptionForm').style.display, 'block'); assert.equal(ui.get('subscriptionFormTitle').textContent, '添加订阅 URL'); assert.deepEqual(ui.requests, []);
 let chosen = 0; ui.get('file').onclick = () => chosen++; await ui.get('quickImport').click(); assert.equal(chosen, 1); assert.deepEqual(ui.requests, []);
 ui.run('profileBusy=true'); ui.context.syncProfileControls(); assert.equal(ui.get('quickAddSubscription').disabled, true); assert.equal(ui.get('quickImport').disabled, true);
 ui.run('profileBusy=false;state.busy=false'); ui.context.syncProfileControls(); assert.equal(ui.get('quickAddSubscription').disabled, false); assert.equal(ui.get('quickImport').disabled, false);
 ui.run('state.busy=true'); ui.context.syncProfileControls(); assert.equal(ui.get('quickAddSubscription').disabled, true); assert.equal(ui.get('quickImport').disabled, true);
});

test('offline configured homepage shows selected name and a primary connect action', () => {
 const ui = fixture(); render(ui); assert.equal(ui.get('statusText').textContent, '准备连接'); assert.equal(ui.get('connectionStateLabel').textContent, '未连接'); assert.equal(ui.get('description').hidden, true); assert.equal(ui.get('connectionDetails').hidden, false); assert.equal(ui.get('connectionDetails').open, false); assert.equal(ui.get('profileSection').hidden, false); assert.equal(ui.get('profileTools').open, false); assert.equal(ui.get('diagnosePrimary').hidden, true); assert.equal(ui.get('connectionProfileLabel').textContent, '已选配置'); assert.equal(ui.get('connectionProfileName').textContent, base.configName); assert.equal(ui.get('emptyStart').hidden, true); assert.equal(ui.get('toggle').hidden, false); assert.equal(ui.get('toggle').textContent, '连接'); assert.equal(ui.get('toggle').classList.contains('primary'), true); assert.equal(ui.get('toggle').disabled, false);
});

test('healthy running homepage uses running snapshot and secondary disconnect', () => {
 const ui = fixture(); render(ui, online); assert.equal(ui.get('connectionStateLabel').textContent, '已连接'); assert.equal(ui.get('description').hidden, true); assert.equal(ui.get('connectionDetails').open, false); assert.equal(ui.get('restart').style.display, 'none'); assert.equal(ui.get('reconnectDetail').hidden, false); assert.equal(ui.get('diagnosePrimary').hidden, true); assert.equal(ui.get('connectionProfileLabel').textContent, '生效配置'); assert.equal(ui.get('connectionProfileName').textContent, online.runningProfileName); assert.notEqual(ui.get('connectionProfileName').textContent, base.configName); assert.equal(ui.get('toggle').classList.contains('secondary'), true); assert.equal(ui.get('toggle').textContent, '断开连接'); assert.equal(ui.get('nextProfileFact').hidden, true); assert.equal(ui.get('selectedProfileName').textContent, '');
});

for (const running of [false, true]) test('proxy recovery error stays uncertain and gives diagnosis guidance (running=' + running + ')', () => {
 const ui = fixture(); render(ui, { ...(running ? online : base), proxyError: 'SIMULATED proxy recovery failed' });
 assert.equal(ui.get('connectionStateLabel').textContent, '需要处理'); assert.equal(ui.get('diagnosePrimary').hidden, false); assert.equal(ui.get('description').hidden, false); assert.equal(ui.get('toggle').classList.contains('secondary'), true);
 assert.equal(ui.get('statusText').textContent, '系统代理待检查'); assert.match(ui.get('description').textContent, /系统代理状态异常/); assert.match(ui.get('description').textContent, /连接诊断.*恢复结果/); assert.doesNotMatch(ui.get('statusText').textContent, /已开启|未开启/);
});

test('busy connection and failed connection describe the action and diagnosis', () => {
 const ui = fixture(); render(ui, { ...online, busy: true, proxyError: 'SIMULATED older error' });
 assert.equal(ui.get('statusText').textContent, '正在处理连接…'); assert.match(ui.get('description').textContent, /准备或结束当前连接/);
 render(ui, { connectionError: 'SIMULATED connection failure' }); assert.equal(ui.get('statusText').textContent, '连接未成功'); assert.match(ui.get('description').textContent, /未能建立连接.*连接诊断/);
});

test('pending selection separates running and next names and promotes reconnect', () => {
 const ui = fixture(); render(ui, { ...online, profilePending: true });
 assert.equal(ui.get('connectionProfileName').textContent, online.runningProfileName); assert.equal(ui.get('nextProfileFact').hidden, false); assert.equal(ui.get('selectedProfileName').textContent, base.configName); assert.equal(ui.get('restart').textContent, '应用配置并重连'); assert.equal(ui.get('restart').classList.contains('primary'), true); assert.equal(ui.get('toggle').classList.contains('secondary'), true);
});

test('same-name saved changes remain pending instead of being called effective', () => {
 const ui = fixture(); render(ui, { ...online, runningProfileName: base.configName, profilePending: true });
 assert.equal(ui.get('connectionProfileName').textContent, base.configName); assert.equal(ui.get('nextProfileFact').hidden, false); assert.equal(ui.get('selectedProfileName').textContent, '同名配置的最新内容与设置'); assert.equal(ui.get('restart').textContent, '应用配置并重连');
});

for (const profilePending of [false, true]) test('missing running name never falls back to selected name (pending=' + profilePending + ')', () => {
 const ui = fixture(); render(ui, { ...online, runningProfileName: '', runningProfileId: selectedID, profilePending });
 assert.equal(ui.get('connectionProfileName').textContent, '名称待确认'); assert.notEqual(ui.get('connectionProfileName').textContent, base.configName);
 if (profilePending) { assert.equal(ui.get('selectedProfileName').textContent, base.configName); }
});

test('stopped snapshot clears pending state and returns to selected configuration', () => {
 const ui = fixture(); render(ui, { ...online, profilePending: true }); render(ui, { profilePending: true });
 assert.equal(ui.get('connectionProfileLabel').textContent, '已选配置'); assert.equal(ui.get('connectionProfileName').textContent, base.configName); assert.equal(ui.get('nextProfileFact').hidden, true); assert.equal(ui.get('selectedProfileName').textContent, ''); assert.equal(ui.get('restart').style.display, 'none');
});

test('service unavailable removes stale certainty and disables connection actions until fresh state', () => {
 const ui = fixture(); render(ui, { ...online, profilePending: true }); ui.context.setServiceUnavailable(true);
 assert.equal(ui.get('statusText').textContent, '状态待确认'); assert.equal(ui.get('connectionProfileName').textContent, '名称待确认'); assert.match(ui.get('description').textContent, /无法确认/); assert.equal(ui.get('nextProfileFact').hidden, true); assert.equal(ui.get('selectedProfileName').textContent, ''); assert.equal(ui.get('emptyStart').hidden, true);
 for (const id of ['toggle', 'restart', 'reconnectDetail', 'cancelConnectionRetry', 'diagnosePrimary']) assert.equal(ui.get(id).disabled, true, id);
 render(ui, { ...online, profilePending: true }); assert.equal(ui.get('connectionProfileName').textContent, '名称待确认'); assert.equal(ui.get('nextProfileFact').hidden, true);
 ui.context.setServiceUnavailable(false); render(ui, online); assert.equal(ui.get('connectionProfileName').textContent, online.runningProfileName); assert.equal(ui.get('toggle').disabled, false); assert.equal(ui.get('restart').disabled, false);
});

test('profile badges distinguish selected and running by stable ID, even with equal names', async () => {
 const ui = fixture({ profiles: [{ id: selectedID, name: 'SIMULATED same name', active: true, source: 'local', size: 100 }, { id: runningID, name: 'SIMULATED same name', active: false, source: 'local', size: 100 }] });
 render(ui, online); await ui.context.loadProfiles();
 const [selected, running] = ui.get('profileList').children; assert.match(selected.textContent, /已选配置/); assert.doesNotMatch(selected.textContent, /生效中/); assert.match(running.textContent, /生效中/); assert.doesNotMatch(running.textContent, /已选配置/);
 render(ui); await ui.context.loadProfiles(); assert.equal(ui.get('profileList').textContent.includes('生效中'), false);
});

test('approved homepage preview remains byte-for-byte fixed for visual comparison', () => {
 const reference = fs.readFileSync(path.join(__dirname, 'fixtures/home-preview-opt039.html'));
 assert.equal(crypto.createHash('sha256').update(reference).digest('hex'), '5db2a7e1f559b96b5e8ff2cbe4179541b05818d56f7fafda513af9baad49c5dd');
});

test('empty profile section reappears before subscription or YAML focus and hides after closing', async () => {
 const ui = fixture({ profiles: [] }); render(ui, { hasConfig: false, configName: '', profileCount: 0, canConnect: false }); await ui.context.loadProfiles();
 assert.equal(ui.get('profileSection').hidden, true);
 await ui.get('quickAddSubscription').click(); assert.equal(ui.get('profileSection').hidden, false); assert.equal(ui.get('subscriptionForm').style.display, 'block');
 await ui.get('cancelSubscription').click(); assert.equal(ui.get('profileSection').hidden, true);
 ui.context.openYAMLEditor(''); assert.equal(ui.get('profileSection').hidden, false); ui.context.closeYAMLEditor(); assert.equal(ui.get('profileSection').hidden, true);
 ui.context.openYAMLEditor(''); ui.get('config').value = '# SIMULATED persisted draft'; ui.get('config').oninput(); ui.context.closeYAMLEditor(); assert.equal(ui.get('profileSection').hidden, false, 'saved browser drafts remain reachable without profiles');
});

test('loaded-profile to empty transition clears stale profileNames before hiding section', async () => {
 const ui = fixture(); render(ui); await ui.context.loadProfiles(); assert.equal(ui.get('profileSection').hidden, false);
 ui.profiles.splice(0); render(ui, { hasConfig: false, configName: '', profileCount: 0, canConnect: false }); await ui.context.loadProfiles();
 assert.equal(ui.get('profileSection').hidden, true); assert.equal(ui.get('connectionFacts').hidden, true); assert.equal(ui.get('connectionDetails').hidden, true);
});

test('diagnosis is an explicit primary action and background updates preserve collapsed details', async () => {
 const ui = fixture({ request: async route => route === '/api/diagnostics' ? { ok: true, json: async () => ({ core: { status: 'ok', detail: 'SIMULATED' }, port: { status: 'ok', detail: 'SIMULATED' }, proxy: { status: 'ok', detail: 'SIMULATED' }, actions: [] }) } : undefined }); render(ui, { ...online, proxyEnabled: false });
 assert.equal(ui.get('connectionStateLabel').textContent, '需要处理'); assert.equal(ui.get('diagnosePrimary').hidden, false); assert.equal(ui.get('connectionDetails').open, false); assert.equal(ui.get('toggle').classList.contains('secondary'), true);
 await ui.context.runDiagnosis(); assert.equal(ui.get('connectionDetails').open, false, 'background diagnosis cannot force details open');
 await ui.get('diagnosePrimary').click(); assert.equal(ui.get('connectionDetails').open, true); assert.equal(ui.get('diagnostics').hidden, false); assert.ok(ui.requests.some(request => request.route === '/api/diagnostics'));
 assert.equal(ui.requests.some(request => /connect|reconnect|proxy/.test(request.route) && request.route !== '/api/diagnostics'), false);
});

// OPT-040: semantic intent survives dynamic reconstruction without changing actions.
const roleOfTag = id => tag(id).match(/class="([^"]+)"/)[1].split(' ');
const actionButton = (container, label) => container.querySelectorAll('button').find(button => button.textContent === label);

test('OPT040 static actions distinguish primary, supporting, neutral, warning and destructive intents', () => {
 const groups = {
  primary: ['quickAddSubscription','toggle','confirmSubscription','confirmSubscriptionPolicy','save','addRule','confirmRule','saveRules','saveOverride','saveConnectionPolicy','savePortSettings','draftSave'],
  accent: ['quickImport','choose','paste','edit','addSubscription','diagnose','panel','importRules','bulkEnable','ruleTestButton','loadOverride','draftKeep'],
  warning: ['reconnectDetail','cancelConnectionRetry','bulkDisable','exportBackup','importBackup'],
  danger: ['bulkDelete','draftDiscard'],
 };
 for (const [intent, ids] of Object.entries(groups)) for (const id of ids) {
  const classes = roleOfTag(id); assert.ok(classes.includes(intent), id+' has '+intent);
  assert.equal(['primary','accent','warning','danger'].filter(role => classes.includes(role)).length, 1, id+' has exactly one semantic color');
 }
 for (const id of ['cancel','cancelSubscription','cancelSubscriptionPolicy','cancelRule','draftCancel','copySecret','copyPorts','exportRules']) {
  const classes = roleOfTag(id); assert.ok(classes.includes('secondary')); assert.equal(classes.some(role => ['primary','accent','warning','danger'].includes(role)), false, id+' remains neutral');
 }
});

test('OPT040 connection colors persist across running, retry, pending, failure and offline rerenders', () => {
 const ui = fixture();
 for (const patch of [online,{...online,profilePending:true},{connectionRetry:{active:true}},{proxyError:'SIMULATED'},{connectionError:'SIMULATED'}]) {
  render(ui, patch); assert.equal(ui.get('toggle').classList.contains('warning'), true); assert.equal(ui.get('toggle').classList.contains('primary'), false);
  if (patch.profilePending) assert.equal(ui.get('restart').classList.contains('primary'), true, 'pending apply remains the main action');
 }
 render(ui); assert.equal(ui.get('toggle').className, 'primary'); assert.equal(ui.get('toggle').textContent, '连接');
 ui.run('serviceUnavailable=true'); render(ui, online); assert.equal(ui.get('toggle').disabled, true); assert.equal(ui.get('toggle').classList.contains('warning'), true);
 ui.run('serviceUnavailable=false'); render(ui); assert.equal(ui.get('toggle').disabled, false); assert.equal(ui.get('toggle').className, 'primary');
 assert.equal(ui.requests.length, 0, 'color/state rendering must not issue an action');
});

test('OPT040 diagnosis assigns intent by stable action ID, preserves whitelist and busy guards', async () => {
 const ids = ['retry','repairProxy','restart','restoreProxy','keepCurrentProxy','stopLeftoverCore','import','logs','windowsProxy','__proto__'];
 const ui = fixture({request: async route => route === '/api/diagnostics' ? {ok:true,json:async()=>({core:{status:'ok',detail:'SIMULATED'},port:{status:'ok',detail:'SIMULATED'},proxy:{status:'ok',detail:'SIMULATED'},actions:ids.map(id=>({id,label:id==='retry'?'删除':id}))})} : undefined});
 render(ui); await ui.context.runDiagnosis();
 const expected = {retry:'primary',repairProxy:'warning',restart:'warning',restoreProxy:'warning',keepCurrentProxy:'danger',stopLeftoverCore:'danger',import:'accent',logs:'secondary',windowsProxy:'secondary'};
 const check = busy => {
  const buttons = new Map(ui.get('diagnosticActions').children.map(button => [button.dataset.action,button])); assert.equal(buttons.size,9); assert.equal(buttons.has('__proto__'),false);
  for (const [id,intent] of Object.entries(expected)) { assert.ok(buttons.get(id).classList.contains(intent),id); assert.equal(buttons.get(id).disabled,busy&&['retry','repairProxy','restart','restoreProxy','keepCurrentProxy','stopLeftoverCore'].includes(id),id+' busy guard'); }
  assert.equal(buttons.get('retry').textContent,'删除','labels are not used to guess danger intent');
 };
 check(false); ui.run('connectionActionBusy=true'); await ui.context.runDiagnosis(); check(true);
 assert.equal(ui.requests.every(request=>request.route==='/api/diagnostics'),true,'no repair/stop/proxy action is exercised');
});

test('OPT040 rule intents and accessible names survive enable toggles and true loading disable', async () => {
 const rules=[{id:'one',type:'DOMAIN',value:'one.example',policy:'DIRECT',enabled:true},{id:'two',type:'DOMAIN',value:'two.example',policy:'REJECT',enabled:false}];
 const ui=fixture({rules}); await ui.context.loadRules();
 const check=()=>{
  const rows=ui.get('rulesList').children; assert.equal(rows.length,2);
  for(const row of rows){const disabled=row.classList.contains('disabled');assert.ok(actionButton(row,disabled?'启用':'停用').classList.contains(disabled?'accent':'warning'));assert.ok(actionButton(row,'编辑').classList.contains('accent'));assert.ok(actionButton(row,'删除').classList.contains('danger'));assert.equal(actionButton(row,'↑')['aria-label'],'上移规则');assert.equal(actionButton(row,'↓')['aria-label'],'下移规则');}
  return rows;
 };
 let rows=check();assert.equal(actionButton(rows[1],'启用').disabled,false,'inactive rule still has usable controls');assert.equal(actionButton(rows[0],'↑').disabled,true);assert.equal(actionButton(rows[1],'↓').disabled,true);
 await actionButton(rows[0],'停用').click();rows=check();assert.equal(rows[0].classList.contains('disabled'),true);assert.equal(actionButton(rows[0],'启用').disabled,false);
 ui.run('rulesLoading=true');ui.context.renderRules();rows=check();assert.equal(rows.every(row=>row.querySelectorAll('button').every(button=>button.disabled)),true,'only true loading disables controls');
});

test('OPT040 profile factories preserve intent through failed update, refresh and busy state', async () => {
 const profiles=[{id:selectedID,name:'SIMULATED local',source:'local',active:true,content:'SIMULATED'},{id:runningID,name:'SIMULATED subscription',source:'subscription',active:false,lastUpdate:{status:'failed'},traffic:null,autoUpdateHours:24}];
 const ui=fixture({profiles});await ui.context.loadProfiles();
 let row=ui.get('profileList').children[1];assert.ok(actionButton(row,'切换').classList.contains('accent'));assert.ok(actionButton(row,'重试更新').classList.contains('warning'));assert.ok(actionButton(row,'删除').classList.contains('danger'));assert.ok(actionButton(row,'删除').classList.contains('profile-more-item'));assert.ok(actionButton(row,'重命名').classList.contains('accent'));
 profiles[1].lastUpdate.status='updated';await ui.context.loadProfiles();row=ui.get('profileList').children[1];assert.ok(actionButton(row,'更新').classList.contains('accent'));assert.ok(actionButton(row,'删除').classList.contains('danger'));
 ui.run('profileBusy=true');ui.context.syncProfileControls();assert.equal(row.querySelectorAll('button').every(button=>button.disabled),true);assert.ok(actionButton(row,'删除').classList.contains('danger'));
 assert.equal(ui.requests.every(request=>!request.method||request.method==='GET'),true,'visual intent must not alter profiles');
});

function profileMenuAt(ui,index){
 const details=ui.get('profileList').children[index].querySelector('.profile-more');
 return {details,trigger:details.querySelector('summary'),items:details.querySelector('.profile-more-menu')};
}
const menuEvent = (props = {}) => ({preventDefault(){this.defaultPrevented=true},stopPropagation(){this.stopped=true},...props});

test('OPT044 desktop menus are exclusive and keep decorative icons out of action names', async () => {
 const ui=fixture({profiles:[{id:selectedID,name:'Demo Local',source:'local',active:true},{id:runningID,name:'Demo Subscription',source:'subscription',hasUpdateDiff:true}]});
 await ui.context.loadProfiles();
 const first=profileMenuAt(ui,0),second=profileMenuAt(ui,1);
 assert.deepEqual(second.items.children.map(item=>item.textContent),['修改订阅地址','订阅下载设置','查看更新对比','重命名','删除']);
 for(const item of second.items.children){const [svg,label]=item.children;assert.equal(svg.tag,'svg');assert.equal(svg['aria-hidden'],'true');assert.equal(svg.focusable,'false');assert.equal(svg.stroke,'currentColor');assert.equal(label.tag,'span');assert.ok(svg.children.length>0)}
 first.trigger.onclick(menuEvent());second.trigger.focus();second.trigger.onclick(menuEvent());
 assert.equal(first.details.open,false);assert.equal(second.details.open,true);assert.equal(ui.get('profileMoreSheet').open,false);
 const move=menuEvent({key:'ArrowUp'});second.trigger.listeners.get('keydown')(move);
 assert.equal(move.defaultPrevented,true);assert.equal(ui.context.document.activeElement,second.items.children.at(-1));
 ui.eventListeners.get('keydown')(menuEvent({key:'Escape'}));
 assert.equal(second.details.open,false);assert.equal(ui.context.document.activeElement,second.trigger);
 assert.equal(ui.requests.length,1,'opening and dismissing sends no mutation');
});

test('OPT044 coarse narrow backdrop requires a complete outside tap and restores the same action nodes', async () => {
 const ui=fixture({coarseNarrow:true});await ui.context.loadProfiles();
 const menu=profileMenuAt(ui,1),sheet=ui.get('profileMoreSheet');
 menu.trigger.focus();menu.trigger.onclick(menuEvent());
 assert.equal(sheet.open,true);assert.equal(menu.details.open,true);assert.equal(menu.details.contains(menu.items),false);
 assert.equal(sheet.children[0],menu.items);assert.equal(ui.get('profileMoreSheetName').textContent,'Synthetic B');
 sheet.getBoundingClientRect=()=>({left:12,right:388,top:540,bottom:790});
 const pointer=(name,x,y)=>{const event=menuEvent({target:sheet,isPrimary:true,button:0,pointerId:2,clientX:x,clientY:y});sheet.listeners.get(name)(event);return event};
 pointer('pointerdown',20,560);pointer('pointerup',20,460);pointer('click',20,460);assert.equal(sheet.open,true,'starting inside never dismisses');
 pointer('pointerdown',20,460);pointer('pointercancel',20,460);pointer('click',20,460);assert.equal(sheet.open,true,'cancelled gesture never dismisses');
 pointer('pointerdown',20,460);pointer('pointerup',20,460);const tap=pointer('click',20,460);
 assert.equal(tap.stopped,true);assert.equal(sheet.open,false);assert.equal(menu.details.open,false);
 assert.equal(menu.details.querySelector('.profile-more-menu'),menu.items);assert.equal(sheet.contains(menu.items),false);
 assert.equal(ui.context.document.activeElement,menu.trigger);assert.equal(ui.requests.length,1);
});

test('OPT044 touch sheet gutters stay inert despite native touch target adjustment', async () => {
 const ui=fixture({coarseNarrow:true});await ui.context.loadProfiles();
 const menu=profileMenuAt(ui,1),sheet=ui.get('profileMoreSheet');menu.trigger.onclick(menuEvent());
 const button=menu.items.children[0];
 sheet.getBoundingClientRect=()=>({left:12,right:388,top:540,bottom:790});
 ui.context.document.elementFromPoint=(x)=>x===15?sheet:button.children[1];
 const release=(x,y,cancelable=true)=>{const event=menuEvent({target:button,cancelable,changedTouches:[{clientX:x,clientY:y}]});sheet.listeners.get('touchend')(event);return !!event.defaultPrevented};
 assert.equal(release(15,600),true,'raw gutter coordinates override retargeted action');
 assert.equal(release(35,600),false,'a tap on the label still activates its button');
 assert.equal(release(15,600,false),false,'normal scroll completion is not cancelled');
 assert.equal(release(15,460),false,'outside tap remains available to dismiss');
 button.disabled=true;assert.equal(release(35,600),true,'disabled rows cannot retarget to another action');
 assert.equal(sheet.open,true);assert.equal(ui.requests.length,1);
});

test('OPT044 rerender closes the touch sheet and restores focus by profile identity; busy prevents reopening', async () => {
 const ui=fixture({coarseNarrow:true});await ui.context.loadProfiles();
 const old=profileMenuAt(ui,1),sheet=ui.get('profileMoreSheet');old.trigger.onclick(menuEvent());assert.equal(sheet.open,true);
 await ui.context.loadProfiles();const fresh=profileMenuAt(ui,1);assert.notEqual(fresh.trigger,old.trigger);
 assert.equal(sheet.open,false);assert.equal(old.trigger.isConnected,false);assert.equal(ui.context.document.activeElement,fresh.trigger);
 fresh.trigger.onclick(menuEvent());assert.equal(sheet.open,true);ui.run('state.busy=true');ui.context.syncProfileControls();
 assert.equal(sheet.open,false);fresh.trigger.onclick(menuEvent());assert.equal(sheet.open,false);assert.equal(fresh.details.open,false);
 assert.ok(fresh.items.children.every(button=>button.disabled));assert.equal(ui.requests.length,2);
});

const tunOffline = { ...base, connectionMode: 'tun', tunEnabled: false, panelReady: false };
const tunOnline = { ...tunOffline, running: true, tunEnabled: true, canConnect: false, canDisconnect: true };
const mockJSON = (body, ok = true) => ({ ok, json: async () => body });
const pickMode = (ui, mode) => { setSegment(ui, 'connectionMode', mode); return ui.get('connectionMode').onchange(); };
const mutations = ui => ui.requests.filter(request => request.method && request.method !== 'GET').map(request => [request.method, request.route, request.body === undefined ? undefined : JSON.parse(request.body)]);

test('first-use TUN setup is explicit, works before import and does not connect', async () => {
 let finish;
 const ui = fixture({request: route => route === '/api/tun/setup' ? new Promise(resolve => { finish = resolve; }) : undefined});
 render(ui);
 assert.equal(ui.get('tunSetupControls').hidden, true);
 const offline = {...tunOffline, hasConfig:false, coreReady:false, canRepairTun:true};
 render(ui, offline);
 assert.equal(ui.get('tunSetupControls').hidden, false);
 assert.equal(ui.get('tunSetup').disabled, false);
 assert.equal(ui.get('emptyStart').hidden, false);
 assert.deepEqual(mutations(ui), []);
 const rejected = ui.get('tunSetup').click();
 assert.match(ui.get('uiDialogMessage').textContent, /签名.*不会启动 TUN/);
 ui.answerDialog('取消'); await rejected;
 assert.deepEqual(mutations(ui), []);
 const approved = ui.get('tunSetup').click();
 ui.answerDialog('检查并准备'); await new Promise(setImmediate);
 assert.equal(ui.get('tunSetup').disabled, true);
 await ui.get('tunSetup').click();
 assert.deepEqual(mutations(ui), [['POST','/api/tun/setup',undefined]]);
 ui.server.state = offline;
 finish(mockJSON({message:'TUN 组件已就绪，未启动 TUN。'})); await approved;
 assert.match(ui.get('tunSetupStatus').textContent, /已就绪.*未启动 TUN/);
 assert.equal(ui.get('toggle').hidden, true);
 assert.equal(ui.get('tunSetup').disabled, false);
 assert.deepEqual(mutations(ui), [['POST','/api/tun/setup',undefined]]);
});

test('TUN setup cancels a stale confirmation and kept-busy server state is not connection startup', async () => {
 const ui = fixture();
 render(ui, {...tunOffline, canRepairTun:true});
 const stale = ui.get('tunSetup').click();
 ui.eventSource.onerror();
 assert.equal(ui.get('tunSetup').disabled, true);
 ui.answerDialog('检查并准备'); await stale;
 assert.deepEqual(mutations(ui), []);
 ui.emit({...tunOffline, canRepairTun:false, busy:true, tunSetupRunning:true, canDisconnect:false});
 assert.equal(ui.get('tunSetup').disabled, true);
 assert.match(ui.get('statusText').textContent, /正在准备 TUN 组件/);
 assert.doesNotMatch(ui.get('toggle').textContent, /取消 TUN/);
});

test('TUN mode is launcher-scoped and selecting it never starts a connection', async () => {
 assert.match(tag('connectionModeLabel'), /^<span\b/);
 assert.match(tag('connectionMode'), /role="radiogroup".*aria-labelledby="connectionModeLabel".*aria-describedby="connectionModeHint".*aria-disabled="true"/);
 let finish;
 const ui = fixture({ request: route => route === '/api/connection-mode' ? new Promise(resolve => { finish = resolve; }) : undefined });
 render(ui, { connectionMode: 'future-mode' });
 assert.equal(segmentValue(ui, 'connectionMode'), 'system');
 assert.equal(modeDisabled(ui), false);
 const choosing = pickMode(ui, 'tun');
 assert.equal(modeDisabled(ui), true);
 assert.equal(ui.get('toggle').disabled, true);
 await ui.get('toggle').click(); await pickMode(ui, 'tun');
 assert.deepEqual(mutations(ui), [['PUT', '/api/connection-mode', { mode: 'tun' }]]);
 finish(mockJSON(tunOffline)); await choosing;
 assert.equal(segmentValue(ui, 'connectionMode'), 'tun');
 assert.equal(modeDisabled(ui), false);
 assert.equal(ui.get('toggle').disabled, false, 'TUN can connect without a panel');
 assert.match(ui.get('connectionModeHint').textContent, /仅手动连接.*UAC.*不会修改 Windows 系统代理.*不会自动重连.*下次启动/);
 assert.equal(ui.storage.size, 0, 'no browser persistence');
 render(ui);
 assert.equal(segmentValue(ui, 'connectionMode'), 'system', 'missing mode on the next launcher falls back to system');
 assert.equal(ui.get('toggle').textContent, '连接');
});

test('mode selector is locked during connection, activity, and service loss; rejected PUT preserves server-confirmed mode', async () => {
 const ui = fixture({ request: route => route === '/api/connection-mode' ? mockJSON({ error: 'SIMULATED mode refused' }, false) : undefined });
 for (const patch of [online, { busy: true }, { connectionRetry: { active: true } }]) {
  render(ui, patch);
  assert.equal(modeDisabled(ui), true); await pickMode(ui, 'tun');
  assert.equal(segmentValue(ui, 'connectionMode'), 'system');
 }
 render(ui); ui.eventSource.onerror();
 assert.equal(modeDisabled(ui), true); await pickMode(ui, 'tun');
 assert.deepEqual(mutations(ui), []);
 ui.emit(base); await pickMode(ui, 'tun');
 assert.deepEqual(mutations(ui), [['PUT', '/api/connection-mode', { mode: 'tun' }]]);
 assert.match(ui.get('toast').textContent, /SIMULATED mode refused/);
 assert.equal(segmentValue(ui, 'connectionMode'), 'system');
 assert.equal(modeDisabled(ui), false);
 assert.equal(ui.get('toggle').disabled, false);
});

test('TUN readiness and explicit connect/disconnect do not depend on Windows proxy or panel', async () => {
 const ui = fixture({ request: route => {
  if (route === '/api/connect') { ui.server.state = tunOnline; return mockJSON({}); }
  if (route === '/api/disconnect') { ui.server.state = tunOffline; return mockJSON({}); }
 } });
 render(ui, { ...online, hasPanelURL: true, panelURL: '/simulated-panel' });
 assert.equal(ui.get('panel').hidden, false);
 render(ui, { ...tunOnline, tunEnabled: false, proxyEnabled: true, hasPanelURL: true, panelURL: '/simulated-panel' });
 assert.equal(ui.get('statusText').textContent, 'TUN 未就绪');
 assert.equal(ui.get('connectionStateLabel').textContent, '需要处理');
 assert.equal(ui.get('panel').hidden, true); assert.equal(ui.get('panel').href, '#');
 render(ui, { ...tunOnline, hasPanelURL: true, panelURL: '/simulated-tun-panel' });
 assert.equal(ui.get('panel').hidden, false);
 assert.equal(ui.get('panel').href, '/simulated-tun-panel');
 render(ui, { ...tunOffline, connectionRetry: { active: true, waiting: true } });
 assert.equal(ui.get('cancelConnectionRetry').hidden, true);
 assert.equal(ui.get('connectionRetryStatus').textContent, '');
 assert.equal(ui.get('toggle').textContent, '连接 TUN'); await ui.get('toggle').click();
 assert.equal(ui.get('statusText').textContent, 'TUN 已连接');
 assert.equal(ui.get('connectionStateLabel').textContent, '已连接');
 assert.equal(modeDisabled(ui), true);
 render(ui, { ...tunOnline, profilePending: true });
 assert.equal(ui.get('nextProfileLabel').textContent, '下次手动连接使用');
 assert.equal(ui.get('restart').style.display, 'none'); assert.equal(ui.get('reconnectDetail').hidden, true);
 await ui.get('restart').click(); await ui.get('reconnectDetail').click(); await ui.get('cancelConnectionRetry').click(); await ui.get('copySecret').click();
 assert.equal(ui.get('toggle').textContent, '断开 TUN'); await ui.get('toggle').click();
 assert.equal(ui.get('statusText').textContent, '准备连接 TUN');
 assert.deepEqual(mutations(ui), [['POST', '/api/connect', {}], ['POST', '/api/disconnect', {}]]);
 assert.equal(ui.requests.some(request => request.route === '/api/panel-secret'), false);
});

test('TUN startup can be cancelled manually while the explicit connect request is pending', async () => {
 let finishConnect, finishCancel;
 const ui = fixture({ request: route => {
  if (route === '/api/connect') return new Promise(resolve => { finishConnect = resolve; });
  if (route === '/api/disconnect') return new Promise(resolve => { finishCancel = resolve; });
 } });
 render(ui, tunOffline);
 const connecting = ui.get('toggle').click();
 ui.emit({ ...tunOffline, busy: true, canConnect: false, canDisconnect: true });
 assert.equal(ui.get('toggle').textContent, '取消 TUN 连接');
 assert.equal(ui.get('toggle').disabled, false); assert.equal(modeDisabled(ui), true);
 const cancelling = ui.get('toggle').click();
 assert.equal(ui.get('toggle').disabled, true); await ui.get('toggle').click();
 assert.deepEqual(mutations(ui), [['POST', '/api/connect', {}], ['POST', '/api/disconnect', {}]]);
 ui.emit(tunOffline); finishCancel(mockJSON({})); finishConnect(mockJSON({})); await Promise.all([connecting, cancelling]);
 assert.equal(ui.get('toggle').textContent, '连接 TUN'); assert.equal(ui.get('toggle').disabled, false);
});

test('TUN diagnosis does not show system proxy checks or reconnect and repair actions', async () => {
 const allActions = ['retry', 'restart', 'repairProxy', 'restoreProxy', 'windowsProxy', 'logs', 'import'];
 const ui = fixture({ request: route => route === '/api/diagnostics' ? mockJSON({ core: { status: 'ok' }, port: { status: 'ok' }, proxy: { status: 'error' }, actions: allActions.map(id => ({ id, label: id })) }) : undefined });
 render(ui, tunOnline); await ui.context.runDiagnosis();
 assert.equal(ui.get('diagnosticProxyRow').hidden, true);
 assert.equal(ui.get('statusText').textContent, 'TUN 已连接');
 assert.deepEqual(ui.get('diagnosticActions').children.map(button => button.dataset.action), ['logs', 'import']);
 assert.deepEqual(mutations(ui), []);
});

const tunRecheckPath = '/api/tun/recheck-cleanup';
const tunCleanupLocked = { ...tunOffline, canConnect: false, connectionError: 'SIMULATED cleanup unconfirmed' };
const tunDiag = (reason, status, ids = []) => ({ reason, core: { status, detail: reason }, port: { status: 'ok', detail: 'SIMULATED' }, proxy: { status: 'ok', detail: 'SIMULATED' }, actions: ids.map(id => ({ id, label: id })) });
const cleanupButton = ui => ui.get('diagnosticActions').children.find(button => button.dataset.action === 'recheck-tun-cleanup');
const setupCleanup = ui => {
 ui.context.AbortController = AbortController;
 ui.server.state = { ...tunCleanupLocked };
 render(ui, tunCleanupLocked);
 return ui.get('diagnosePrimary').click();
};
const onlyCleanupPost = ui => {
 const posts = ui.requests.filter(request => request.method && request.method !== 'GET');
 assert.deepEqual(posts.map(({ method, route, body }) => [method, route, body]), [['POST', tunRecheckPath, undefined]]);
};

test('TUN cleanup recheck is explicit and single-flight, refreshes state, and renders the retained success reason', async () => {
 let finish, diagnostic = tunDiag('SIMULATED locked', 'error', ['recheck-tun-cleanup', 'retry', 'repairProxy', 'windowsProxy']);
 const ui = fixture({ request: route => {
  if (route === '/api/diagnostics') return mockJSON(diagnostic);
  if (route === tunRecheckPath) return new Promise(resolve => { finish = resolve; });
 } });
 await setupCleanup(ui);
 assert.equal(ui.get('toggle').disabled, true);
 assert.deepEqual(ui.get('diagnosticActions').children.map(button => button.dataset.action), ['recheck-tun-cleanup']);
 const button = cleanupButton(ui);
 assert.equal(button.textContent, '重新检查清理'); assert.equal(button.disabled, false);
 assert.deepEqual(mutations(ui), []);
 const recheck = button.click();
 assert.equal(button.disabled, true);
 assert.match(ui.get('diagnosticReason').textContent, /正在重新检查/);
 await button.click(); await ui.get('diagnose').click();
 assert.deepEqual(ui.requests.map(({ route }) => route), ['/api/diagnostics', tunRecheckPath]);
 ui.server.state = { ...tunOffline };
 diagnostic = tunDiag('SIMULATED cleanup verified', 'ok');
 finish(mockJSON(diagnostic)); await recheck;
 assert.deepEqual(ui.requests.map(({ route }) => route), ['/api/diagnostics', tunRecheckPath, '/api/state', '/api/diagnostics']);
 assert.equal(ui.get('diagnosticReason').textContent, diagnostic.reason);
 assert.equal(ui.get('diagnosticCore').dataset.status, 'ok');
 assert.equal(cleanupButton(ui), undefined);
 assert.equal(ui.get('toggle').disabled, false, 'refresh exposes only the normal manual connect control');
 await button.click(); onlyCleanupPost(ui);
});

for (const [kind, response] of [['remaining adapter', true], ['query failure', true], ['HTTP conflict', false]]) test('TUN cleanup recheck keeps fresh diagnosis and the manual retry after ' + kind, async () => {
 let diagnostic = tunDiag('SIMULATED locked', 'error', ['recheck-tun-cleanup']);
 const ui = fixture({ request: route => {
  if (route === '/api/diagnostics') return mockJSON(diagnostic);
  if (route === tunRecheckPath) {
   diagnostic = tunDiag('SIMULATED ' + kind, 'error', ['recheck-tun-cleanup']);
   return response ? mockJSON(diagnostic) : mockJSON({ error: 'SIMULATED POST refused' }, false);
  }
 } });
 await setupCleanup(ui);
 await cleanupButton(ui).click();
 assert.deepEqual(ui.requests.map(({ route }) => route), ['/api/diagnostics', tunRecheckPath, '/api/state', '/api/diagnostics']);
 assert.equal(ui.get('diagnosticReason').textContent, diagnostic.reason);
 assert.equal(ui.get('diagnosticCore').dataset.status, 'error');
 assert.equal(cleanupButton(ui).disabled, false);
 assert.equal(ui.get('toggle').disabled, true);
 assert.equal(ui.get('toast').textContent, response ? '' : 'SIMULATED POST refused');
 onlyCleanupPost(ui);
});

test('TUN cleanup UI ignores an older state GET after a new SSE mode anchor', async () => {
 let finishState, refreshStarted;
 const started = new Promise(resolve => { refreshStarted = resolve; });
 const ui = fixture({ request: route => {
  if (route === '/api/diagnostics') return mockJSON(tunDiag('SIMULATED ' + ui.server.state.connectionMode, 'error', ['recheck-tun-cleanup']));
  if (route === tunRecheckPath) return mockJSON(tunDiag('SIMULATED stale POST result', 'ok'));
  if (route === '/api/state') return new Promise(resolve => { finishState = resolve; refreshStarted(); });
 } });
 await setupCleanup(ui);
 const button = cleanupButton(ui), recheck = button.click();
 await started;
 ui.emit({ ...base, connectionMode: 'system', connectionError: '' });
 finishState(mockJSON(tunCleanupLocked)); await recheck;
 assert.equal(segmentValue(ui, 'connectionMode'), 'system');
 assert.equal(ui.get('diagnosticReason').textContent, 'SIMULATED system');
 assert.equal(cleanupButton(ui), undefined, 'not trusted in system proxy mode');
 await button.click(); onlyCleanupPost(ui);
});

test('TUN cleanup POST timeout refreshes indicators and does not retry the mutation', async () => {
 let signalled;
 const diagnostic = tunDiag('SIMULATED still locked', 'error', ['recheck-tun-cleanup']);
 const ui = fixture({ request: (route, request) => {
  if (route === '/api/diagnostics') return mockJSON(diagnostic);
  if (route === tunRecheckPath) return new Promise((_, reject) => {
   signalled = request.signal;
   signalled.addEventListener('abort', () => reject(signalled.reason), { once: true });
  });
 } });
 await setupCleanup(ui);
 const recheck = cleanupButton(ui).click();
 assert.equal(signalled.aborted, false);
 const timer = [...ui.timers.values()].find(({ delay }) => delay === 8000);
 assert.ok(timer); timer.callback(); await recheck;
 assert.equal(signalled.aborted, true);
 assert.match(ui.get('toast').textContent, /复查请求超时/);
 assert.equal(ui.get('diagnosticReason').textContent, diagnostic.reason);
 assert.equal(cleanupButton(ui).disabled, false);
 assert.deepEqual(ui.requests.map(({ route }) => route), ['/api/diagnostics', tunRecheckPath, '/api/state', '/api/diagnostics']);
 onlyCleanupPost(ui);
});

test('mica CSS keeps intent tokens, focus, disabled distinction and inactive rule actions', () => {
 const css=markup.match(/<style>([\s\S]*?)<\/style>/)[1];
 for(const role of ['primary','accent','warning','danger'])assert.match(css,new RegExp('[.]'+role+'[^{}]*[{][^}]*--buttonBg:'));
 assert.match(css,/button\.icon-button\s*{/); assert.match(css,/\.nav-wrap > button\.nav-toggle\s*{\s*display: none/);
 assert.match(css,/\.rule-row\.disabled\s*{\s*opacity: 1/);
 assert.match(css,/button:disabled, a\.button\[aria-disabled="true"\]\s*{\s*opacity: 0\.45/);
 assert.match(css,/outline: 2px solid var\(--accent\)/); assert.match(css,/outline-color: Highlight/);
 assert.match(css,/@media \(forced-colors: active\)/);
 assert.match(css,/@media \(max-width: 820px\)/);
});
test('consecutive toasts cancel the old dismissal and preserve the newest text', () => {
 const ui=fixture(); ui.context.toast('first'); const first=[...ui.timers.keys()];
 ui.context.toast('second'); assert.equal(first.every(id=>!ui.timers.has(id)),true);
 const current=[...ui.timers.values()].filter(timer=>timer.delay===2600); assert.equal(current.length,1);
 assert.equal(ui.get('toast').textContent,'second'); assert.equal(ui.get('toast').classList.contains('show'),true);
 current[0].callback(); assert.equal(ui.get('toast').classList.contains('show'),false);
});
test('mobile navigation syncs ARIA, closes outside/Escape, and preserves a canceled draft', async () => {
 const ui=fixture(); ui.get('pagePickerToggle').onclick(); assert.equal(ui.context.isPagePickerOpen(),true); assert.equal(ui.get('pagePickerToggle')['aria-expanded'],'true');
 ui.eventListeners.get('click')({target:ui.get('pagePicker')}); assert.equal(ui.context.isPagePickerOpen(),true);
 ui.eventListeners.get('click')({target:ui.get('pageTitle')}); assert.equal(ui.context.isPagePickerOpen(),false); assert.equal(ui.get('pagePickerToggle')['aria-expanded'],'false');
 ui.get('pagePickerToggle').onclick(); let prevented=false; ui.eventListeners.get('keydown')({key:'Escape',preventDefault(){prevented=true}});
 assert.equal(prevented,true); assert.equal(ui.context.isPagePickerOpen(),false); assert.equal(ui.get('pagePickerToggle').focused,true);
 await ui.context.loadProfiles(); ui.context.openYAMLEditor(ui.profiles[0].content,selectedID); ui.get('config').value='SIMULATED unsaved';ui.get('config').oninput();
 const draftDialog=ui.get('draftDecision'),cancel=ui.get('draftCancel');draftDialog.append(cancel);
 ui.get('pagePickerToggle').onclick();const leaving=ui.tabs[3].onclick();assert.equal(draftDialog.open,true);
 const decision=cancel.onclick();assert.equal(draftDialog.open,false);
 // The button closes its dialog before the same click bubbles to the window.
 ui.eventListeners.get('click')({target:cancel});await decision;await leaving;
 assert.equal(ui.context.isPagePickerOpen(),true);assert.equal(ui.run('activeView'),'connectionView');assert.equal(ui.get('config').value,'SIMULATED unsaved');
 const switching=ui.tabs[3].onclick();await ui.get('draftDiscard').onclick();await switching;
 assert.equal(ui.run('activeView'),'settingsView');assert.equal(ui.context.isPagePickerOpen(),false);
});
test('panel availability and mode footer reflect current state and hide stale links on service loss', () => {
 const ui=fixture();render(ui,{...online,hasPanelURL:true,panelURL:'/simulated-panel'});
 assert.equal(ui.get('panel').hidden,false);assert.match(ui.get('footerSummary').textContent,/系统代理模式/);
 render(ui,{...tunOnline,hasPanelURL:true,panelURL:'/simulated-tun'});assert.match(ui.get('footerSummary').textContent,/TUN 模式.*UAC/);
 ui.context.setServiceUnavailable(true);assert.equal(ui.get('panel').hidden,true);assert.equal(ui.get('panel').href,'#');
});
for(const [label,source,lastUpdate,hasUpdateDiff,want] of [
 ['first failed update','subscription',{status:'failed'},false,false],['old retained comparison after failure','subscription',{status:'failed'},true,true],['successful first metadata','subscription',{status:'success'},false,false],['existing comparison','subscription',undefined,true,true],['local file','local',{status:'success'},true,false]
])test('comparison menu follows server availability: '+label,async()=>{
 const ui=fixture({profiles:[{id:selectedID,name:'SIMULATED',source,active:true,lastUpdate,hasUpdateDiff}]});
 await ui.context.loadProfiles();const button=ui.get('profileList').querySelectorAll('button').find(button=>button.textContent==='查看更新对比');
 assert.equal(!!button,want);assert.equal(ui.requests.some(request=>request.route.includes('update-diff')),false);
});
test('comparison menu opens existing dialog with a read request and no profile mutation',async()=>{
 const route='/api/profiles/'+selectedID+'/update-diff';
 const ui=fixture({profiles:[{id:selectedID,name:'SIMULATED',source:'subscription',active:true,hasUpdateDiff:true}],request:path=>path===route?mockJSON({before:'mode: rule',after:'mode: direct',at:'2030-01-01T00:00:00Z'}):undefined});
 await ui.context.loadProfiles();const button=ui.get('profileList').querySelectorAll('button').find(button=>button.textContent==='查看更新对比');
 await button.onclick();assert.equal(ui.get('subscriptionDiff').open,true);assert.equal(ui.get('subscriptionDiffContent').hidden,false);
 assert.match(ui.get('subscriptionBefore').textContent,/mode: rule/);assert.match(ui.get('subscriptionAfter').textContent,/mode: direct/);
 assert.deepEqual(mutations(ui),[]);assert.equal(ui.requests.filter(request=>request.route===route).length,1);
});

// OPT-044 cloud-mica polish: exercise the shipped handlers against synthetic data.
const polishRule = (id, value) => ({ id,type:'DOMAIN',value,policy:'DIRECT',enabled:true,note:'',noResolve:false });
const flushPolish = () => new Promise(setImmediate);
const openRuleImport = (ui,text) => {
 const target={value:'selected',files:[{name:'synthetic.json',text}]};
 const pending=ui.get('importRulesFile').onchange({target});
 assert.equal(target.value,'','the same file can be selected again');
 return pending;
};

test('rule import Cancel and Escape preserve rule order, selection, form draft and storage without reading the file',async()=>{
 const ui=fixture({rules:[polishRule('existing','saved.example')]});
 await ui.tabs[1].onclick();ui.get('ruleSelectAll').onchange({target:{checked:true}});
 await ui.get('addRule').onclick();ui.get('ruleValue').value='draft.example';ui.get('ruleValue').oninput();
 const snapshot=()=>[ui.run('JSON.stringify(rules)'),ui.run('JSON.stringify([...selectedRules])'),ui.get('ruleValue').value,[...ui.storage],ui.requests.length];
 const before=snapshot();
 for(const escape of [false,true]){
  const pending=openRuleImport(ui,()=>assert.fail('Cancelled file is never read'));
  assert.deepEqual(ui.get('uiDialogActions').children.map(button=>button.textContent),['取消','合并到现有规则','覆盖现有规则']);
  assert.equal(ui.context.document.activeElement.textContent,'取消');
  assert.equal(ui.get('uiDialog').role,'alertdialog');
  if(escape){let prevented=false;ui.get('uiDialog').listeners.get('cancel')({preventDefault(){prevented=true}});assert.equal(prevented,true)}else ui.answerDialog('取消');
  await pending;assert.deepEqual(snapshot(),before);assert.equal(ui.context.document.activeElement,ui.get('importRules'));
 }
});

test('rule import merge keeps order and unique IDs, while overwrite replaces only the draft until save',async()=>{
 const initial=polishRule('same','original.example'),ui=fixture({rules:[initial]});await ui.tabs[1].onclick();
 const incoming=[polishRule('same','first.example'),polishRule('same','second.example')];
 let pending=openRuleImport(ui,async()=>JSON.stringify(incoming));ui.answerDialog('合并到现有规则');await pending;
 const merged=JSON.parse(ui.run('JSON.stringify(rules)'));
 assert.deepEqual(merged.map(rule=>rule.value),['original.example','first.example','second.example']);assert.equal(new Set(merged.map(rule=>rule.id)).size,3);assert.equal(merged[0].id,initial.id);
 pending=openRuleImport(ui,async()=>JSON.stringify(incoming.slice(0,1)));ui.answerDialog('覆盖现有规则');await pending;
 assert.deepEqual(JSON.parse(ui.run('JSON.stringify(rules)')),incoming.slice(0,1));assert.equal(ui.get('saveRules').disabled,false);
 assert.deepEqual(ui.server.rules(),[initial]);assert.deepEqual(mutations(ui),[]);assert.equal(ui.get('rulesDraftBanner').hidden,false);
});

test('rule import rejects invalid files and does not apply a delayed choice to a newer editor generation',async()=>{
 const ui=fixture({rules:[polishRule('initial','saved.example')]});await ui.tabs[1].onclick();
 const original=ui.run('JSON.stringify(rules)');
 for(const data of ['invalid JSON','{}','[null]']){
  const pending=openRuleImport(ui,async()=>data);ui.answerDialog('覆盖现有规则');await pending;
  assert.equal(ui.run('JSON.stringify(rules)'),original);assert.equal(ui.get('toast').dataset.type,'error');
 }
 let reply;
 const pending=openRuleImport(ui,()=>new Promise(resolve=>{reply=resolve}));ui.answerDialog('覆盖现有规则');await flushPolish();
 await ui.get('addRule').onclick();ui.get('ruleValue').value='newer.example';ui.get('ruleValue').oninput();
 reply('[]');await pending;
 assert.equal(ui.run('JSON.stringify(rules)'),original);assert.equal(ui.get('ruleValue').value,'newer.example');assert.match(ui.get('toast').textContent,/已变化/);
});

test('rule overwrite confirmation does not overwrite a second external change while the dialog is open',async()=>{
 const ui=fixture({rules:[polishRule('initial','saved.example')]});await ui.tabs[1].onclick();
 await ui.get('addRule').onclick();ui.get('ruleValue').value='draft.example';ui.get('ruleValue').oninput();
 ui.server.setRules([polishRule('new','remote.example')]);
 const pending=ui.get('saveRules').onclick();await flushPolish();assert.equal(ui.get('uiDialog').open,true);
 ui.server.setRules([polishRule('newer','remote-again.example')]);ui.answerDialog('覆盖并保存');assert.equal(await pending,false);
 assert.deepEqual(mutations(ui),[]);assert.equal(ui.server.rules()[0].value,'remote-again.example');assert.match(ui.get('rulesError').textContent,/再次变化/);assert.equal(ui.run('rulesDirty'),true);
});

test('shared prompt validates inline, ignores composition and repeated Enter, and restores focus',async()=>{
 const ui=fixture(),origin=ui.get('addRule');origin.focus();
 const pending=ui.context.uiPrompt('名称','默认',{validate:value=>value.trim()?'':'名称不能为空'});
 const input=ui.get('uiDialogInput');assert.equal(ui.context.document.activeElement,input);assert.equal(input.selected,true);
 input.value=' ';ui.answerDialog('保存');assert.equal(ui.get('uiDialog').open,true);assert.equal(input['aria-invalid'],'true');
 input.value='中文';input.oninput();assert.equal(input['aria-invalid'],undefined);
 for(const patch of [{isComposing:true},{keyCode:229},{repeat:true}]){
  input.onkeydown({key:'Enter',preventDefault(){},...patch});assert.equal(ui.get('uiDialog').open,true);
 }
 input.onkeydown({key:'Enter',preventDefault(){}});assert.equal(await pending,'中文');assert.equal(ui.context.document.activeElement,origin);
});

test('hash startup canonicalizes invalid fragments and only polls a visible settings view',async()=>{
 const invalid=fixture({hash:'#__proto__'});invalid.context.startManagementPage();await flushPolish();
 assert.equal(invalid.context.location.hash,'#connectionView');assert.equal(invalid.requests.some(r=>r.route==='/api/settings'),false);
 const ui=fixture({hash:'#settingsView',request:route=>route==='/api/settings'?mockJSON({}):undefined});
 ui.context.startManagementPage();await flushPolish();const reads=()=>ui.requests.filter(r=>r.route==='/api/settings').length;
 const poll=ui.intervals.get(1500);assert.equal(ui.run('activeView'),'settingsView');assert.equal(reads(),1);
 ui.context.document.hidden=true;await poll();assert.equal(reads(),1);
 ui.context.document.hidden=false;await poll();assert.equal(reads(),2);
 await ui.tabs[0].onclick();assert.equal(ui.context.location.hash,'#connectionView');await poll();assert.equal(reads(),2);
 await ui.tabs[3].onclick();assert.equal(ui.context.location.hash,'#settingsView');assert.equal(reads(),3);
});

test('opening core logs preloads saved rules without opening the editor, highlights only saved values and reuses the snapshot',async()=>{
 const saved=polishRule('saved','saved.example'),draft=polishRule('draft','draft.example');
 const storage=new Map([['mihomolite.drafts.v1:rules',JSON.stringify({rules:[draft],dirty:true})]]);
 const ui=fixture({rules:[saved],storage,request:route=>route==='/api/core-logs'?mockJSON({text:'saved.example\ndraft.example',file:'mihomo-fixture.log'}):undefined});
 ui.context.showView('maintenanceView');await ui.context.pollVisibleLogs();assert.deepEqual(ui.requests,[]);
 ui.get('logsDetails').open=true;await ui.context.pollVisibleLogs();
 assert.deepEqual(ui.requests.map(request=>request.route),['/api/rules','/api/core-logs']);assert.equal(ui.run('rulesLoaded'),false);
 assert.deepEqual(ui.get('logViewport').firstChild.children.map(line=>line.classList.contains('core-log-hit')),[true,false]);
 await ui.context.pollVisibleLogs();assert.equal(ui.requests.filter(r=>r.route==='/api/rules').length,1);
});

test('clipboard fallback handles denied async access, cleans temporary input and uses an accessible toast',async()=>{
 const ui=fixture(),doc=ui.context.document,origin=ui.get('copyPorts');origin.focus();
 ui.context.navigator={clipboard:{writeText:async()=>{throw new Error('denied')}}};
 doc.execCommand=command=>{assert.equal(command,'copy');assert.equal(doc.activeElement.value,'synthetic copy');assert.equal(doc.activeElement.selected,true);return true};
 assert.equal(await ui.context.copy('synthetic copy'),true);assert.equal(doc.body.children.length,0);assert.equal(doc.activeElement,origin);assert.equal(ui.get('toast').dataset.type,'success');
 doc.execCommand=()=>false;assert.equal(await ui.context.copy('synthetic copy'),false);assert.equal(ui.get('toast').dataset.type,'error');
 assert.match(tag('toast'),/role="status" aria-live="polite" aria-atomic="true"/);
 const toast=ui.get('toast');toast.listeners.get('mouseenter')();assert.equal(ui.timers.size,0);
 ui.context.toast('still visible');assert.equal(ui.timers.size,0);
 toast.listeners.get('mouseleave')();assert.equal([...ui.timers.values()].filter(timer=>timer.delay===2600).length,1);
});

test('OPT044 embedded icon and tab title track confirmed, busy, attention, and unknown states', () => {
 const ui=fixture(), name=/<title>([^<]+)<\/title>/.exec(markup)[1];
 assert.match(markup, /<link rel="icon" type="image\/svg\+xml" href="data:image\/svg\+xml,%3Csvg/);
 const title=prefix=>assert.equal(ui.context.document.title,prefix+' · '+name);
 render(ui); title('○ 未连接');
 render(ui,online); title('● 已连接');
 render(ui,{...online,connectionMode:'tun',proxyEnabled:false,tunEnabled:true}); title('● TUN 已连接');
 render(ui,{...online,proxyError:'synthetic attention'}); title('⚠ 待检查');
 render(ui,{...online,busy:true,proxyError:'synthetic attention'}); title('… 处理中');
 ui.eventSource.onerror(); title('⚠ 待确认');
 ui.emit(online); title('● 已连接');
});

test('TUN cleanup pending shows recycling state instead of connection failure, while blocked escalates clearly', () => {
 const ui=fixture();
 render(ui,{...tunCleanupLocked,tunCleanupPending:true,tunCleanupBlocked:false,lastError:tunCleanupLocked.connectionError});
 assert.equal(ui.get('statusText').textContent,'正在回收 TUN 虚拟网卡…');
 assert.match(ui.get('description').textContent,/后台自动确认/);
 assert.equal(ui.get('connection').className,'connection busy');
 assert.equal(ui.get('error').textContent,'');
 assert.equal(ui.get('toggle').disabled,true);
 render(ui,{...tunCleanupLocked,tunCleanupPending:false,tunCleanupBlocked:true,lastError:tunCleanupLocked.connectionError});
 assert.equal(ui.get('statusText').textContent,'TUN 清理未确认');
 assert.match(ui.get('description').textContent,/清理尚未确认/);
 assert.equal(ui.get('connection').className,'connection attention');
 assert.equal(ui.get('error').textContent,tunCleanupLocked.connectionError);
 assert.equal(ui.get('toggle').disabled,true);
});

test('diff view folds exactly ±3 lines even when replacing one line with two, and preserves its bounded fallback',()=>{
 const ui=fixture(),prefix=['far-start','before3','before2','before1'],suffix=['after1','after2','after3','far-end'];
 const model=ui.context.analyzeSubscriptionDiff([...prefix,'old',...suffix].join('\n'),[...prefix,'new','extra',...suffix].join('\n'));
 assert.equal(model.removed.size,1);assert.equal(model.added.size,2);
 ui.context.renderSubscriptionDiff(model,true);
 for(const id of ['subscriptionBefore','subscriptionAfter']){
  const side=ui.get(id);assert.doesNotMatch(side.textContent,/far-start|far-end/);assert.match(side.textContent,/before3.*after3/);
  assert.equal(side.firstChild.children.filter(row=>row.className==='diff-fold').length,2);
 }
 ui.context.renderSubscriptionDiff(model,false);assert.match(ui.get('subscriptionAfter').textContent,/far-start.*far-end/);
 assert.equal(ui.context.analyzeSubscriptionDiff('old\n'.repeat(800),'new\n'.repeat(800)),null);
});
