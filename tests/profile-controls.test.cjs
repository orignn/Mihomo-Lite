'use strict';

const assert = require('node:assert/strict');
const { fixture: subscriptionFixture } = require('./frontend-harness.cjs');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const page = fs.readFileSync(path.join(__dirname, '..', 'cmd', 'mihomolite', 'single-file.html'), 'utf8');
const script = page.split('<script>')[1].split('</script>')[0];
const startup = script.indexOf('\nstartManagementPage();');
assert.ok(startup > 0);
new vm.Script(script);

class Element {
  constructor(tag) {
    this.tag = tag;
    this.children = [];
    this.style = {};
    this.dataset = {};
    this.attributes = {};
    this.classList = { toggle() {}, add() {}, remove() {} };
    this.disabled = false;
    this.open = false;
    this.parentElement = null;
    this.listeners = new Map();
    this.dataset = this.dataset || {};
  }

  set textContent(text) {
    this.text = String(text);
    for (const child of this.children) if (child && typeof child === 'object') child.parentElement = null;
    this.children = [];
  }

  get textContent() { return (this.text || '') + this.children.map(child => typeof child === 'string' ? child : child.textContent).join(''); }

  focus() {}
  select() {}
  showModal() { this.open = true; }
  close() { this.open = false; this.listeners.get('close')?.({}); }
  contains(element) { return this===element || this.children.some(child => child?.contains?.(element)); }
  addEventListener(name, callback) { this.listeners ||= new Map(); this.listeners.set(name, callback); }
  setAttribute(name, value) { this[name] = value; this.attributes[name] = value; }
  removeAttribute(name) { delete this[name]; delete this.attributes[name]; }
  append(...children) { for (const child of children) { if (child && typeof child === 'object') child.parentElement = this; this.children.push(child); } }
  appendChild(child) { this.append(child); return child; }

  closest(selector) { for (let element = this; element; element = element.parentElement) if (selector[0] === '.' && (element.className || '').split(' ').includes(selector.slice(1))) return element; return null; }
  querySelectorAll(selector = '') {
    const selectors = selector ? selector.split(',').map(value => value.trim()) : ['button'];
    return this.children.flatMap(child => {
      if (!child || typeof child !== 'object') return [];
      const tokens = value => value.trim().split(/\s+/);
      const matches = selectors.some(value => { const parts=tokens(value);const matchesToken=(element,token)=>token[0]==='.'?(element.className||'').split(' ').includes(token.slice(1)):element.tag===token;let ancestor=child;if(!matchesToken(ancestor,parts.at(-1)))return false;for(let index=parts.length-2;index>=0;index--){ancestor=ancestor.parentElement;while(ancestor&&!matchesToken(ancestor,parts[index]))ancestor=ancestor.parentElement;if(!ancestor)return false;}return true; });
      return [...(matches ? [child] : []), ...child.querySelectorAll(selector)];
    });
  }
}

function harness(diagnostics, subscription = {}) {
  const elements = new Map();
  const listeners = new Map();
  const requests = [];
  const profiles = [
    { id: 'active', name: 'Active', source: 'subscription', active: true, size: 100, ...subscription },
    { id: 'other', name: 'Other', source: 'local', size: 100 },
  ];
  const get = id => {
    if (!elements.has(id)) elements.set(id, new Element('div'));
    return elements.get(id);
  };
  let serverState = { busy: false, running: true, coreReady: true, panelReady: true, profileCount: profiles.length };
  let readState = () => serverState;
  let finishUpdate;
  const update = new Promise(resolve => { finishUpdate = resolve; });
  const context = vm.createContext({
    TextEncoder,
    document: { getElementById: get, querySelector: selector => get('profileList').querySelectorAll(selector)[0] || null, querySelectorAll: () => [], createElement: tag => new Element(tag), createElementNS: (namespace, tag) => new Element(tag), createDocumentFragment: () => new Element('fragment') },
    EventSource: class { addEventListener(name, listener) { listeners.set(name, listener); } },
    setTimeout() {}, clearTimeout() {},
    prompt: () => assert.fail('Unexpected native prompt'),
    confirm: () => assert.fail('Unexpected native confirm'),
    fetch: async (route, options = {}) => {
      if (route === '/api/state') {
        const payload = await readState();
        return { ok: true, json: async () => payload };
      }
      if (diagnostics && route === '/api/diagnostics') return { ok: true, json: async () => diagnostics.report };
      if (diagnostics && route.startsWith('/api/recovery/')) {
        requests.push({ route, ...JSON.parse(options.body) });
        return { ok: true, json: async () => ({}) };
      }
      if (diagnostics && route === '/api/repair-proxy') {
        diagnostics.repairs++;
        diagnostics.report = diagnostics.success;
        serverState = { ...serverState, proxyEnabled: true, connectionError: '' };
        return { ok: true, json: async () => ({}) };
      }
      assert.ok(route === '/api/profiles' || route === '/api/import');
      if (options.method === 'POST') {
        const request = JSON.parse(options.body);
        requests.push(request);
        if (await update === false) return { ok: false, json: async () => ({ error: 'invalid YAML' }) };
        if (route === '/api/import' || request.action === 'add-url') {
          profiles[0].active = false;
          profiles.push({ id: 'new', name: 'New config', source: 'local', active: true, size: 100 });
          serverState = { ...serverState, profileCount: profiles.length };
        }
      }
      return { ok: true, json: async () => ({ profiles }) };
    },
  });
  vm.runInContext(script.slice(0, startup), context);
  const emit = (busy, patch = {}) => {
    serverState = { ...serverState, busy, ...patch };
    listeners.get('state')({ data: JSON.stringify(serverState) });
  };
  emit(false);
  const buttons = () => get('profileList').querySelectorAll('button');
  const assertDisabled = disabled => {
    assert.ok(buttons().length > 0);
    for (const button of buttons()) assert.equal(button.disabled, disabled, button.text);
  };
  function answerDialog(label) {
    assert.equal(get('uiDialog').open, true);
    const choice = get('uiDialogActions').children.find(item => item.textContent === label);
    assert.ok(choice, 'Expected dialog action: ' + label);
    choice.onclick();
  }
  return { context, get, emit, buttons, assertDisabled, requests, finishUpdate, answerDialog, setStateReader: fn => { readState = fn; } };
}

test('subscription update restores all controls when reconnect finishes after the response', async () => {
  const ui = harness();
  await ui.context.loadProfiles();
  ui.assertDisabled(false);
  const button = ui.buttons().find(button => button.text === '更新');
  const update = button.onclick();
  assert.equal(button.textContent, '更新中…');assert.equal(button.attributes['aria-busy'], 'true');
  ui.assertDisabled(true);
  ui.emit(true);
  ui.finishUpdate();
  await update;
  ui.assertDisabled(true);
  ui.emit(false);
  ui.assertDisabled(false);
  assert.deepEqual(ui.requests.map(request => request.action), ['update']);
});

test('a failed subscription shows its result and can be updated again', async () => {
  const ui = harness(undefined, { lastUpdate: { at: '2026-11-19T10:00:00Z', status: 'failed', message: '下载失败' } });
  await ui.context.loadProfiles();
  const [card] = ui.get('profileList').children;
  assert.match(text(classElement(card, 'subscription-update-status')), /手动更新.*最近更新失败.*下载失败/);
  const retry = ui.buttons().find(button => button.text === '重试更新');
  const result = retry.onclick();
  ui.finishUpdate();
  await result;
  assert.equal(ui.requests[0].action, 'update');
});

test('subscription interval starts off and uses the configured hour value', async () => {
  const ui = harness();
  await ui.context.loadProfiles();
  const [card] = ui.get('profileList').children;
  const select = classElement(card, 'subscription-schedule').children.find(child => child.tag === 'select');
  assert.equal(select.value, '0');
  select.value = '24';
  const result = select.onchange();
  ui.finishUpdate();
  await result;
  assert.deepEqual(ui.requests.map(({ action, hours }) => ({ action, hours })), [{ action: 'auto-update', hours: 24 }]);
});

test('subscription comparison highlights changed lines and all other text stays literal', () => {
  const ui = harness();
  const diff=ui.context.analyzeSubscriptionDiff('first\nold\nlast', 'first\n<b>new</b>\nadded\nlast');
  assert.equal(diff.added.size, 2);assert.equal(diff.removed.size, 1);ui.context.renderSubscriptionDiff(diff, false);
  const oldLines = ui.get('subscriptionBefore').children[0].children;
  const newLines = ui.get('subscriptionAfter').children[0].children;
  assert.deepEqual(oldLines.map(line => line.className), ['diff-line', 'diff-line diff-removed', 'diff-line']);
  assert.deepEqual(newLines.map(line => line.className), ['diff-line', 'diff-line diff-added', 'diff-line diff-added', 'diff-line']);
  assert.equal(newLines[1].text, '<b>new</b>');
});

test('cancelled rename and delete keep current buttons usable', async () => {
  const ui = harness();
  await ui.context.loadProfiles();
  for (const label of ['重命名', '删除']) {
    const pending=ui.buttons().find(button => button.textContent === label).onclick();ui.answerDialog('取消');await pending;
    ui.assertDisabled(false);
  }
  assert.deepEqual(ui.requests, []);
});

test('a late busy state fetch cannot override the reconnect completion event', async () => {
  const ui = harness();
  await ui.context.loadProfiles();
  ui.emit(true);
  let reply;
  ui.setStateReader(() => new Promise(resolve => { reply = resolve; }));
  const refresh = ui.context.refreshState();
  ui.emit(false);
  reply({ busy: true, running: true, coreReady: true, panelReady: true });
  await refresh;
  ui.assertDisabled(false);
});

test('connection failure opens diagnostics and proxy repair refreshes the checks', async () => {
  const healthy = { status: 'ok', detail: '正常' };
  const success = { core: healthy, port: healthy, proxy: healthy };
  const diagnostics = {
    repairs: 0,
    success,
    report: {
      ...success,
      proxy: { status: 'error', detail: '手动代理未开启' },
      reason: '系统代理启用失败',
      actions: [{ id: 'repairProxy', label: '修复系统代理' }],
    },
  };
  const ui = harness(diagnostics);
  ui.emit(false, { proxyEnabled: false, connectionError: '系统代理启用失败' });
  assert.equal(ui.get('diagnostics').hidden, false);
  assert.equal(ui.get('error').text, '系统代理启用失败');
  await new Promise(setImmediate);
  assert.match(ui.get('diagnosticProxy').text, /手动代理未开启/);
  const [repair] = ui.get('diagnosticActions').children;
  assert.equal(repair.text, '修复系统代理');
  await repair.onclick();
  await new Promise(setImmediate);
  assert.equal(diagnostics.repairs, 1);
  assert.equal(ui.get('statusText').text, '系统代理已开启');
  assert.equal(ui.get('diagnosticProxy').dataset.status, 'ok');
});


for (const [id, route] of [['keepCurrentProxy', '/api/recovery/keep-current-proxy'], ['stopLeftoverCore', '/api/recovery/stop-leftover-core']]) {
  test(id + ' requires confirmation and sends an explicit confirmed body', async () => {
    const healthy = { status: 'idle', detail: '隔离状态' };
    const diagnostics = { report: { core: healthy, port: healthy, proxy: healthy, actions: [{ id, label: id }] } };
    const ui = harness(diagnostics);
    ui.emit(false, { running: false });
    await ui.context.runDiagnosis();
    let action = ui.get('diagnosticActions').children[0];
    const cancel=action.onclick();ui.answerDialog('取消');await cancel;
    assert.equal(ui.requests.length, 0, 'cancel must not send recovery request');
    const accept=action.onclick();ui.answerDialog(id==='keepCurrentProxy'?'放弃旧快照':'结束内核');await accept;
    assert.deepEqual(ui.requests, [{ route, confirm: true }]);
    ui.emit(true, { running: false });
    await ui.context.runDiagnosis();
    for (const button of ui.get('diagnosticActions').children) assert.equal(button.disabled, true);
  });
}

const yaml = 'mode: rule';
const addOperations = {
  subscription(ui) {
    ui.get('subscriptionName').value = 'New config';
    ui.get('subscriptionURL').value = 'https://example.com/subscription';
    return ui.get('confirmSubscription').onclick();
  },
  file(ui) {
    const file = { name: 'synthetic.yaml', size: yaml.length, text: async () => yaml };
    return ui.get('file').onchange({ target: { files: [file] } });
  },
  paste(ui) {
    ui.get('paste').onclick();
    ui.get('config').value = yaml;
    return ui.get('save').onclick();
  },
};

for (const [name, add] of Object.entries(addOperations)) {
  test(name + ' refreshes the list and restores controls when adding succeeds', async () => {
    const ui = harness();
    await ui.context.loadProfiles();
    const addResult = add(ui);
    ui.assertDisabled(true);
    ui.emit(true);
    ui.finishUpdate(true);
    await addResult;
    ui.assertDisabled(true);
    ui.emit(false);
    ui.assertDisabled(false);
    const switchButtons = ui.buttons().filter(button => button.text === '切换');
    assert.equal(switchButtons.length, 2);
    await switchButtons[0].onclick();
    assert.equal(ui.requests[0].action || ui.requests[0].content, name === 'subscription' ? 'add-url' : yaml);
    assert.equal(ui.requests[1].action, 'switch');
  });

  test(name + ' restores controls when adding fails', async () => {
    const ui = harness();
    await ui.context.loadProfiles();
    const count = ui.buttons().length;
    const addResult = add(ui);
    ui.finishUpdate(false);
    await addResult;
    ui.assertDisabled(false);
    assert.equal(ui.buttons().length, count);
    if (name === 'paste') assert.equal(ui.get('config').value, yaml);
  });
}

function descendants(element) { return element.children.flatMap(child => child && typeof child === 'object' ? [child, ...descendants(child)] : []); }
function text(element) { return [element.text || '', ...element.children.map(child => typeof child === 'string' ? child : text(child))].filter(Boolean).join(' '); }
function classElement(root, name) { return descendants(root).find(element => (element.className || '').split(' ').includes(name)); }

function subscriptionUIProfile(traffic){return {id:'e'.repeat(64),name:'Synthetic subscription',source:'subscription',url:'https://synthetic.invalid/old?token=synthetic-only',active:true,size:1024,traffic}}
function usageRow(ui,card=ui.get('profileList').children[0]){return classElement(card,'subscription-traffic')}
function quotaDetails(ui,card=ui.get('profileList').children[0]){return classElement(usageRow(ui,card),'subscription-details')}

test('subscription quota shows used, remaining, upload, download, expiry and snapshot age without exposing URL',async()=>{
 const profile=subscriptionUIProfile({upload:1024,download:1024,total:8192,expire:1,checkedAt:'2026-11-22T00:00:00Z'});
 const ui=subscriptionFixture({profiles:[profile]});await ui.context.loadProfiles();
 const content=text(usageRow(ui));
 assert.match(content,/已用 2.00 KiB/);assert.match(content,/总额 8.00 KiB/);assert.match(content,/剩余 6.00 KiB/);assert.match(content,/上传 1.00 KiB/);assert.match(content,/下载 1.00 KiB/);assert.match(content,/已过期/);assert.match(content,/信息读取/);
 assert.doesNotMatch(text(ui.get('profileList').children[0]),/synthetic-only|synthetic.invalid/);
});

for(const [label,traffic,pattern] of [
 ['missing header',undefined,/套餐.*(?:暂不可识别|信息.*未知)/],
 ['partial counters',{upload:1,total:100},/剩余 未知.*已用 未知/],
 ['invalid counter',{upload:-1,download:2,total:100},/已用 未知/],
 ['unsafe integer',{upload:9007199254740992,download:1,total:9007199254740994},/剩余 未知.*已用 未知.*总额 未知/],
 ['unsafe sum',{upload:Number.MAX_SAFE_INTEGER,download:1,total:Number.MAX_SAFE_INTEGER},/剩余 未知.*已用 未知/],
 ['zero expiry',{upload:0,download:0,total:0,expire:0},/到期 未知/],
]) test('subscription metadata '+label+' stays honest',async()=>{
 const ui=subscriptionFixture({profiles:[subscriptionUIProfile(traffic)]});await ui.context.loadProfiles();assert.match(text(usageRow(ui)),pattern);
});

test('subscription editor preserves failed input, retries the same ID, and sends the chosen mode',async()=>{
 const profile=subscriptionUIProfile(),submitted=[];let fail=true;
 const ui=subscriptionFixture({profiles:[profile],request:async(route,request)=>{
  if(route!=='/api/profiles'||request.method!=='POST')return undefined;
  const body=JSON.parse(request.body);submitted.push(body);
  if(body.action!=='edit-url')return undefined;
  if(fail)return {ok:false,json:async()=>({error:'synthetic validation rejected; old data retained'})};
  profile.url=body.url;return {ok:true,json:async()=>({profiles:[profile],activeId:profile.id})};
 }});
 ui.context.document.querySelector=()=>({value:'proxy'});
 await ui.context.loadProfiles();
 const edit=policyButton(ui,'修改订阅地址');
 await edit.onclick();
 assert.equal(ui.get('subscriptionURL').value,profile.url);assert.equal(ui.get('subscriptionName').readOnly,true);
 ui.get('subscriptionURL').value='https://synthetic.invalid/new?token=synthetic-next';
 await ui.get('confirmSubscription').onclick();
 assert.equal(profile.url,'https://synthetic.invalid/old?token=synthetic-only');assert.equal(ui.get('subscriptionForm').style.display,'block');assert.match(ui.get('subscriptionError').textContent,/synthetic validation rejected/);assert.match(ui.get('subscriptionURL').value,/synthetic-next/);assert.equal(ui.get('confirmSubscription').disabled,false);
 fail=false;await ui.get('confirmSubscription').onclick();
 assert.equal(submitted.length,2);assert.ok(submitted.every(body=>body.action==='edit-url'&&body.id===profile.id&&body.mode==='proxy'));
 assert.equal(ui.get('subscriptionForm').style.display,'none');assert.equal(ui.get('subscriptionURL').value,'');
});

test('cancelled subscription edit clears the token and local profiles have no editor button',async()=>{
 const profile=subscriptionUIProfile(),local={id:'f'.repeat(64),name:'Synthetic local',source:'local',size:10,active:false};
 const ui=subscriptionFixture({profiles:[profile,local]});await ui.context.loadProfiles();
 ui.context.showSubscriptionForm(profile);ui.get('cancelSubscription').onclick();
 assert.equal(ui.get('subscriptionURL').value,'');assert.equal(ui.get('subscriptionForm').style.display,'none');
 assert.equal(ui.requests.filter(r=>r.method==='POST').length,0);
 assert.ok(classElement(ui.get('profileList').children[1],'profile-buttons').children.every(button=>button.textContent!=='修改订阅地址'));
 ui.get('addSubscription').onclick();assert.equal(ui.get('subscriptionName').readOnly,false);assert.equal(ui.get('subscriptionURL').value,'');assert.equal(ui.get('confirmSubscription').textContent,'下载并校验');
});

function policyUI(profile=subscriptionUIProfile(),options={}){
 const ui=subscriptionFixture({profiles:[profile],...options});
 const radios=['auto','direct','proxy'].map(value=>({value,checked:false,disabled:false}));
 const previous=ui.context.document.querySelectorAll;
 ui.context.document.querySelectorAll=selector=>selector==='input[name="downloadMode"]'?radios:previous(selector);
 ui.context.document.querySelector=selector=>selector==='input[name="downloadMode"]:checked'?radios.find(r=>r.checked):null;
 return {...ui,radios};
}
function policyButton(ui,label){return descendants(ui.get('profileList').children[0]).find(button=>button.tag==='button'&&button.textContent===label)}
function cardText(ui){return text(ui.get('profileList'))}

for(const prefix of ['subscription','subscriptionPolicy'])test(prefix+' download form uses plain labels and hides advanced controls in native details',()=>{
 const start=page.indexOf('<div class="subscription-form" id="'+prefix+'Form"');
 const end=page.indexOf(prefix==='subscription'?'<div class="subscription-form" id="subscriptionPolicyForm"':'<div class="profile-list" id="profileList"',start);
 const markup=page.slice(start,end),advanced=markup.match(/<details\b([^>]*)>([\s\S]*?)<\/details>/);
 assert.ok(advanced);assert.match(advanced[1],new RegExp('id="'+prefix+'Advanced"'));assert.doesNotMatch(advanced[1],/\bopen(?:\s|=|$)/);assert.match(advanced[1],/overflow-wrap:anywhere/);
 assert.match(advanced[2],new RegExp('<summary[^>]*id="'+prefix+'AdvancedSummary"[^>]*>高级选项<\/summary>'));
 for(const suffix of ['UA','Conditional','Backoff'])assert.match(advanced[2],new RegExp('id="'+prefix+suffix+'"'));
 const visible=markup.replace(advanced[0],'');assert.doesNotMatch(visible,/User-Agent|条件下载|失败退避|ETag|Last-Modified/);
 assert.match(visible,/不确定就选自动：连接时先用当前代理/);assert.match(visible,/选当前代理则不回退直连/);
 const labels=prefix==='subscription'?[...visible.matchAll(/<input\b[^>]*name="downloadMode"[^>]*value="([^"]+)"[^>]*>([^<]+)/g)]:[...visible.matchAll(/<option value="([^"]+)">([^<]+)<\/option>/g)];
 assert.deepEqual(labels.map(match=>[match[1],match[2]]),[['auto','自动（推荐）'],['direct','直连'],['proxy','当前代理']]);
 for(const control of markup.matchAll(/<(?:input|select)\b[^>]*>/g))assert.match(control[0],/autocomplete="off"/);
 if(prefix==='subscriptionPolicy'){assert.match(visible,/订阅下载设置/);assert.match(visible,/只保存下载设置，不会立即下载订阅或重新连接/);}
});

test('opening either editor always collapses advanced options and new subscriptions reset only to their own defaults',async()=>{
 const profile={...subscriptionUIProfile(),updatePolicy:{mode:'proxy',userAgent:'synthetic-saved/1',conditional:false,failureBackoff:false}},ui=policyUI(profile);
 await ui.context.loadProfiles();ui.context.showSubscriptionForm(profile);ui.get('subscriptionAdvanced').open=true;
 ui.context.showSubscriptionForm(profile);assert.equal(ui.get('subscriptionAdvanced').open,false);assert.equal(ui.get('subscriptionUA').value,profile.updatePolicy.userAgent);
 await policyButton(ui,'订阅下载设置').onclick();assert.equal(ui.get('subscriptionPolicyAdvanced').open,false);assert.match(ui.get('subscriptionPolicyTitle').textContent,/订阅下载设置/);
 ui.get('subscriptionPolicyAdvanced').open=true;ui.get('cancelSubscriptionPolicy').onclick();assert.equal(ui.get('subscriptionPolicyAdvanced').open,false);
 ui.get('addSubscription').onclick();assert.equal(ui.get('subscriptionAdvanced').open,false);assert.equal(ui.get('subscriptionAdvancedSummary').textContent,'高级选项');assert.equal(ui.get('subscriptionUA').value,'');assert.equal(ui.get('subscriptionConditional').checked,true);assert.equal(ui.get('subscriptionBackoff').checked,true);assert.equal(ui.radios.find(r=>r.checked).value,'auto');
 assert.equal(ui.requests.filter(r=>r.method==='POST').length,0);
});

for(const [label,overrides] of [['custom UA',{userAgent:'synthetic-private-UA/1'}],['conditional off',{conditional:false}],['backoff off',{failureBackoff:false}]])test('saved '+label+' has a safe advanced summary in both collapsed editors',async()=>{
 const profile={...subscriptionUIProfile(),updatePolicy:{mode:'auto',userAgent:'',conditional:true,failureBackoff:true,...overrides}},ui=policyUI(profile);await ui.context.loadProfiles();
 assert.match(cardText(ui),/已设置高级选项/);
 for(const prefix of ['subscription','subscriptionPolicy']){
  if(prefix==='subscription')ui.context.showSubscriptionForm(profile);else ui.context.showSubscriptionPolicyForm(profile);
  assert.equal(ui.get(prefix+'Advanced').open,false);assert.equal(ui.get(prefix+'AdvancedSummary').textContent,'高级选项 · 已设置高级选项');assert.doesNotMatch(ui.get(prefix+'AdvancedSummary').textContent,/private-UA|synthetic/);
  assert.equal(ui.get(prefix+'UA').value,profile.updatePolicy.userAgent);assert.equal(ui.get(prefix+'Conditional').checked,profile.updatePolicy.conditional);assert.equal(ui.get(prefix+'Backoff').checked,profile.updatePolicy.failureBackoff);
 }
});

test('an explicitly saved default UA is retained without claiming advanced customization',async()=>{
 const profile={...subscriptionUIProfile(),updatePolicy:{mode:'direct',userAgent:'clash-verge/v2.2.3',conditional:true,failureBackoff:true}},ui=policyUI(profile);await ui.context.loadProfiles();
 assert.doesNotMatch(cardText(ui),/已设置高级选项/);
 for(const prefix of ['subscription','subscriptionPolicy']){if(prefix==='subscription')ui.context.showSubscriptionForm(profile);else ui.context.showSubscriptionPolicyForm(profile);assert.equal(ui.get(prefix+'AdvancedSummary').textContent,'高级选项');assert.equal(ui.get(prefix+'UA').value,'clash-verge/v2.2.3');}
});

for(const [label,prefix,action] of [['settings','subscriptionPolicy','update-policy'],['URL editor','subscription','edit-url'],['new subscription','subscription','add-url']])test(label+' saves advanced values after collapse without resetting UA or switches',async()=>{
 const policy={mode:'proxy',userAgent:'synthetic-retained/1',conditional:false,failureBackoff:false},profile={...subscriptionUIProfile(),updatePolicy:policy},ui=policyUI(profile);await ui.context.loadProfiles();
 if(action==='update-policy')ui.context.showSubscriptionPolicyForm(profile);else if(action==='edit-url')ui.context.showSubscriptionForm(profile);else {ui.get('addSubscription').onclick();ui.get('subscriptionName').value='Synthetic new';ui.get('subscriptionURL').value='https://example.invalid/synthetic';}
 ui.get(prefix+'Advanced').open=true;ui.get(prefix+'UA').value=policy.userAgent;ui.get(prefix+'Conditional').checked=false;ui.get(prefix+'Backoff').checked=false;ui.get(prefix+'Advanced').open=false;
 if(prefix==='subscriptionPolicy')ui.get('subscriptionPolicyMode').value='direct';else ui.radios.forEach(r=>r.checked=r.value==='direct');
 await ui.get(prefix==='subscriptionPolicy'?'confirmSubscriptionPolicy':'confirmSubscription').onclick();
 const posts=ui.requests.filter(r=>r.method==='POST');assert.equal(posts.length,1);assert.equal(posts[0].route,'/api/profiles');const body=JSON.parse(posts[0].body);assert.equal(body.action,action);assert.deepEqual(body.policy,{...policy,mode:'direct'});
 if(action==='update-policy'){assert.equal(body.id,profile.id);assert.equal(body.mode,'');assert.equal(Object.hasOwn(body,'url'),false);assert.equal(profile.autoUpdateHours,undefined);}
});

test('collapsed policy controls retain strict mode validation',async()=>{
 const ui=policyUI();await ui.context.loadProfiles();ui.context.showSubscriptionPolicyForm(subscriptionUIProfile());ui.get('subscriptionPolicyAdvanced').open=false;ui.get('subscriptionPolicyMode').value='unexpected';await ui.get('confirmSubscriptionPolicy').onclick();assert.match(ui.get('subscriptionPolicyError').textContent,/有效的下载方式/);assert.equal(ui.requests.filter(r=>r.method==='POST').length,0);
});

test('node remaining alone shows an estimated source without inventing usage or a total',async()=>{
 const ui=policyUI(subscriptionUIProfile({remaining:1536,source:'nodes',checkedAt:'2026-11-22T00:00:00Z'}));await ui.context.loadProfiles();
 assert.match(text(usageRow(ui)),/剩余 1.50 KiB/);
 assert.match(text(usageRow(ui)),/节点提示（估算，GB按1024）/);assert.match(text(usageRow(ui)),/上传 未知.*下载 未知/);
});

test('valid header counters take precedence over derived node used and remaining',async()=>{
 const ui=policyUI(subscriptionUIProfile({upload:1024,download:1024,total:4096,used:9999,remaining:9999,source:'mixed',checkedAt:'2026-11-22T00:00:00Z'}));await ui.context.loadProfiles();
 assert.match(text(usageRow(ui)),/剩余 2.00 KiB.*已用 2.00 KiB.*总额 4.00 KiB/);assert.match(text(usageRow(ui)),/响应头优先/);
});

test('node expiry is a date hint and never presented as a precise timestamp',async()=>{
 const ui=policyUI(subscriptionUIProfile({expireDate:'2028-02-29',source:'nodes',checkedAt:'2026-11-22T00:00:00Z'}));await ui.context.loadProfiles();
 assert.match(text(usageRow(ui)),/到期 2028-02-29（日期提示，具体时刻未知）/);assert.doesNotMatch(text(usageRow(ui)),/已过期/);
 assert.equal(ui.context.validTrafficDate('2027-02-29'),false);assert.equal(ui.context.validTrafficDate('2028-02-30'),false);assert.equal(ui.context.validTrafficDate('<b>2028-02-29</b>'),false);
});

test('invalid new node fields remain unknown instead of rounding unsafe byte values',async()=>{
 const ui=policyUI(subscriptionUIProfile({used:-1,remaining:Number.MAX_SAFE_INTEGER+1,expireDate:'2026-13-01',source:'nodes'}));await ui.context.loadProfiles();
 assert.match(text(usageRow(ui)),/剩余 未知.*到期 未知/);assert.doesNotMatch(text(usageRow(ui)),/已用 未知|总额 未知/);
});

test('legacy subscriptions and the add form default to auto without enabling automatic updates',async()=>{
 const profile=subscriptionUIProfile();const ui=policyUI(profile);await ui.context.loadProfiles();
 assert.match(cardText(ui),/下载 自动（推荐）/);assert.doesNotMatch(cardText(ui),/UA|条件下载|失败退避|已设置高级选项/);
 await policyButton(ui,'订阅下载设置').onclick();assert.equal(ui.get('subscriptionPolicyMode').value,'auto');assert.equal(ui.get('subscriptionPolicyConditional').checked,true);assert.equal(ui.get('subscriptionPolicyBackoff').checked,true);
 assert.equal(ui.requests.filter(r=>r.method==='POST').length,0);assert.equal(profile.autoUpdateHours,undefined);
 ui.get('cancelSubscriptionPolicy').onclick();ui.get('addSubscription').onclick();assert.equal(ui.radios.find(r=>r.checked).value,'auto');assert.equal(ui.get('subscriptionConditional').checked,true);assert.equal(ui.get('subscriptionBackoff').checked,true);
});

test('saved policy preloads both editors and a custom UA is not exposed in card text',async()=>{
 const profile={...subscriptionUIProfile(),updatePolicy:{mode:'proxy',userAgent:'synthetic-private-UA/1',conditional:false,failureBackoff:false}};const ui=policyUI(profile);await ui.context.loadProfiles();
 assert.match(cardText(ui),/下载 当前代理.*已设置高级选项/);assert.doesNotMatch(cardText(ui),/UA 自定义|条件下载 关|失败退避 关/);assert.doesNotMatch(cardText(ui),/synthetic-private-UA|synthetic-only|synthetic.invalid/);
 await policyButton(ui,'订阅下载设置').onclick();assert.equal(ui.get('subscriptionPolicyUA').value,profile.updatePolicy.userAgent);assert.equal(ui.get('subscriptionPolicyConditional').checked,false);
 ui.get('cancelSubscriptionPolicy').onclick();assert.equal(ui.get('subscriptionPolicyUA').value,'');
 await policyButton(ui,'修改订阅地址').onclick();assert.equal(ui.radios.find(r=>r.checked).value,'proxy');assert.equal(ui.get('subscriptionUA').value,profile.updatePolicy.userAgent);assert.equal(ui.get('subscriptionBackoff').checked,false);
});

test('policy cancellation sends no request and reopening restores saved values',async()=>{
 const profile={...subscriptionUIProfile(),updatePolicy:{mode:'direct',conditional:true,failureBackoff:true}};const ui=policyUI(profile);await ui.context.loadProfiles();await policyButton(ui,'订阅下载设置').onclick();
 ui.get('subscriptionPolicyMode').value='proxy';ui.get('subscriptionPolicyUA').value='synthetic-unsaved/1';ui.get('cancelSubscriptionPolicy').onclick();
 assert.equal(ui.requests.filter(r=>r.method==='POST').length,0);assert.equal(profile.updatePolicy.mode,'direct');assert.equal(ui.get('subscriptionPolicyForm').style.display,'none');assert.equal(ui.get('subscriptionPolicyUA').value,'');
 await policyButton(ui,'订阅下载设置').onclick();assert.equal(ui.get('subscriptionPolicyMode').value,'direct');assert.equal(ui.get('subscriptionPolicyUA').value,'');
});

test('policy save failure preserves input and retry submits the same subscription without a URL',async()=>{
 const profile={...subscriptionUIProfile(),updatePolicy:{mode:'direct',conditional:true,failureBackoff:true}};const submitted=[];let fail=true;
 const ui=policyUI(profile,{request:async(route,request)=>{
  if(route!=='/api/profiles'||request.method!=='POST')return undefined;const body=JSON.parse(request.body);submitted.push(body);
  if(body.action!=='update-policy')return undefined;if(fail)return {ok:false,json:async()=>({error:'synthetic metadata write rejected'})};profile.updatePolicy=body.policy;return {ok:true,json:async()=>({profiles:[profile],activeId:profile.id})};
 }});await ui.context.loadProfiles();await policyButton(ui,'订阅下载设置').onclick();
 ui.get('subscriptionPolicyMode').value='proxy';ui.get('subscriptionPolicyUA').value='synthetic-UA/2';ui.get('subscriptionPolicyConditional').checked=false;
 await ui.get('confirmSubscriptionPolicy').onclick();assert.match(ui.get('subscriptionPolicyError').textContent,/metadata write rejected/);assert.equal(ui.get('subscriptionPolicyForm').style.display,'block');assert.equal(ui.get('subscriptionPolicyUA').value,'synthetic-UA/2');assert.equal(ui.get('confirmSubscriptionPolicy').disabled,false);assert.equal(profile.updatePolicy.mode,'direct');
 fail=false;await ui.get('confirmSubscriptionPolicy').onclick();assert.equal(submitted.length,2);assert.ok(submitted.every(body=>body.action==='update-policy'&&body.id===profile.id&&body.mode===''&&!Object.hasOwn(body,'url')));
 assert.deepEqual(submitted[1].policy,{mode:'proxy',userAgent:'synthetic-UA/2',conditional:false,failureBackoff:true});assert.equal(ui.get('subscriptionPolicyForm').style.display,'none');assert.equal(ui.get('subscriptionPolicyUA').value,'');
});

test('manual update leaves mode empty so the backend uses persisted policy despite connected UI state',async()=>{
 const profile={...subscriptionUIProfile(),updatePolicy:{mode:'direct',conditional:false,failureBackoff:true}};const ui=policyUI(profile);ui.emit({running:true});await ui.context.loadProfiles();await policyButton(ui,'更新').onclick();
 const request=ui.requests.find(r=>r.method==='POST');assert.equal(JSON.parse(request.body).action,'update');assert.equal(JSON.parse(request.body).mode,'');assert.equal(profile.updatePolicy.mode,'direct');
});

test('URL edits submit the selected policy together with the candidate address',async()=>{
 const profile={...subscriptionUIProfile(),updatePolicy:{mode:'proxy',userAgent:'synthetic-old/1',conditional:true,failureBackoff:true}};const ui=policyUI(profile);await ui.context.loadProfiles();await policyButton(ui,'修改订阅地址').onclick();
 ui.get('subscriptionURL').value='https://synthetic.invalid/new';ui.radios.forEach(r=>r.checked=r.value==='direct');ui.get('subscriptionUA').value='synthetic-new/1';ui.get('subscriptionBackoff').checked=false;
 await ui.get('confirmSubscription').onclick();const body=JSON.parse(ui.requests.find(r=>r.method==='POST').body);assert.equal(body.action,'edit-url');assert.equal(body.id,profile.id);assert.equal(body.mode,'direct');assert.equal(body.url,'https://synthetic.invalid/new');assert.deepEqual(body.policy,{mode:'direct',userAgent:'synthetic-new/1',conditional:true,failureBackoff:false});
});

for(const [name,value] of [['line break','valid\r\nX-Private: synthetic'],['control','valid\u0001'],['non-ASCII','测试UA'],['oversized','x'.repeat(513)]])test('unsafe UA '+name+' is rejected locally without sending a request',async()=>{
 const ui=policyUI();await ui.context.loadProfiles();await policyButton(ui,'订阅下载设置').onclick();ui.get('subscriptionPolicyUA').value=value;await ui.get('confirmSubscriptionPolicy').onclick();
 assert.match(ui.get('subscriptionPolicyError').textContent,/ASCII/);assert.equal(ui.requests.filter(r=>r.method==='POST').length,0);assert.equal(ui.get('subscriptionPolicyUA').value,value);assert.equal(ui.get('confirmSubscriptionPolicy').disabled,false);
});

test('busy policy save prevents duplicate requests and unlocks controls only after the finish event',async()=>{
 let reply;const ui=policyUI(subscriptionUIProfile(),{request:async(route,request)=>route==='/api/profiles'&&request.method==='POST'?new Promise(resolve=>{reply=resolve}):undefined});await ui.context.loadProfiles();await policyButton(ui,'订阅下载设置').onclick();
 const saving=ui.get('confirmSubscriptionPolicy').onclick();await new Promise(setImmediate);assert.equal(ui.get('subscriptionPolicyMode').disabled,true);assert.equal(ui.get('subscriptionPolicyUA').disabled,true);
 await ui.get('confirmSubscriptionPolicy').onclick();assert.equal(ui.requests.filter(r=>r.method==='POST').length,1);ui.emit({busy:true});reply({ok:true,json:async()=>({profiles:ui.profiles})});await saving;assert.equal(ui.get('confirmSubscriptionPolicy').disabled,true);ui.emit({busy:false});assert.equal(ui.get('confirmSubscriptionPolicy').disabled,false);assert.equal(ui.get('subscriptionPolicyUA').value,'');
});

test('OPT023 subscription details preserve their open state across profile rerenders',async()=>{
 const profile=subscriptionUIProfile({upload:1024,download:2048,total:8192}),ui=subscriptionFixture({profiles:[profile]});await ui.context.loadProfiles();const details=classElement(ui.get('profileList').children[0],'subscription-details');assert.equal(details.open,false);details.open=true;await ui.context.loadProfiles();assert.equal(classElement(ui.get('profileList').children[0],'subscription-details').open,true);
});

test('OPT023 compact header keeps the selected state without a duplicate subscription badge',async()=>{
 const profile={...subscriptionUIProfile(),active:true},ui=subscriptionFixture({profiles:[profile]});await ui.context.loadProfiles();const title=classElement(ui.get('profileList').children[0],'profile-title');assert.equal(classElement(title,'profile-type-badge'),undefined);assert.ok(classElement(title,'active'));assert.match(text(classElement(ui.get('profileList').children[0],'profile-subtitle')),/订阅配置/);
});

test('OPT023 remaining-first summary, honest percentage, and complete default-closed detail structure',async()=>{
 const profile={...subscriptionUIProfile({upload:1024,download:2048,total:8192,checkedAt:'2026-11-22T00:00:00Z'}),autoUpdateHours:24,lastUpdate:{status:'unchanged',auto:true,at:'2026-11-22T00:15:00Z',message:'内容未变化'},nextUpdateAt:'2026-11-23T00:15:00Z'};const ui=policyUI(profile);await ui.context.loadProfiles();const card=usageRow(ui);
 const summary=classElement(card,'subscription-numbers');assert.deepEqual(summary.children.map(cell=>cell.className.split(' ').at(-1)),['quota-remaining','quota-used','quota-total']);assert.deepEqual(summary.children.map(cell=>text(cell)),['剩余 5.00 KiB','已用 3.00 KiB 38%','总额 8.00 KiB']);
 const bar=classElement(card,'subscription-quota-progress');assert.equal(bar.tag,'progress');assert.equal(bar['aria-label'],'已使用套餐流量');assert.equal(bar.value,3072);assert.equal(bar.max,8192);
 const details=classElement(card,'subscription-details');assert.equal(details.tag,'details');assert.equal(details.open,false);assert.equal(details.children[0].textContent,'订阅详情');
 const breakdown=classElement(details,'subscription-quota-breakdown');assert.deepEqual(breakdown.children.map(child=>child.tag),['dt','dd','dt','dd','dt','dd','dt','dd','dt','dd']);assert.match(text(breakdown),/上传 1.00 KiB.*下载 2.00 KiB.*信息读取.*数据来源 订阅响应头/);
 const update=classElement(details,'subscription-update-status');assert.match(text(update),/自动更新.*内容无变化.*内容未变化/);assert.equal(classElement(details,'subscription-schedule').children.find(el=>el.tag==='select').value,'24');assert.equal(ui.requests.filter(r=>r.method==='POST').length,0);
});

for(const [name,profile,summaryText] of [
 ['missing data retains schedule access',{...subscriptionUIProfile(),autoUpdateHours:12},/套餐用量与到期信息暂不可识别.*暂无更新记录/],
 ['saved updates remain accurately labelled',{...subscriptionUIProfile({remaining:2048}),lastUpdate:{status:'saved',at:'2026-11-22T00:15:00Z',message:'candidate saved'}},/最近更新：配置已保存/],
 ['failed update with empty message stays readable',{...subscriptionUIProfile({remaining:2048}),lastUpdate:{status:'failed',at:'2026-11-22T00:15:00Z'}},/最近更新失败.*现有配置保持不变/],
])test('OPT023 '+name,async()=>{
 const ui=policyUI(profile);await ui.context.loadProfiles();const card=ui.get('profileList').children[0];assert.match(text(card),summaryText);assert.ok(classElement(card,'subscription-details'));assert.ok(classElement(card,'subscription-schedule'));assert.doesNotMatch(text(card),/undefined|synthetic-only|synthetic.invalid/);
});

test('OPT023 subscription more defaults closed and secondary actions stay recursively accessible',async()=>{
 const profile=subscriptionUIProfile(),local={id:'f'.repeat(64),name:'Synthetic local',source:'local',active:false,size:10};const ui=policyUI(profile,{profiles:[profile,local]});await ui.context.loadProfiles();
 const [card,localCard]=ui.get('profileList').children,buttons=classElement(card,'profile-buttons'),more=classElement(card,'profile-more');assert.equal(more.tag,'details');assert.equal(more.open,false);assert.equal(more.children[0].tag,'summary');assert.match(more.children[0].innerHTML,/<svg.*aria-hidden="true"/);assert.equal(more.children[0].title,'更多配置操作');assert.equal(more.children[0]['aria-label'],'更多配置操作：'+profile.name);
 const menu=classElement(more,'profile-more-menu');assert.deepEqual(menu.children.map(button=>button.textContent),['修改订阅地址','订阅下载设置','重命名']);assert.deepEqual(buttons.children.filter(el=>el.tag==='button').map(el=>el.textContent),['更新']);
 const localMore=classElement(localCard,'profile-more');assert.equal(localMore.tag,'details');assert.equal(localMore.open,false);assert.equal(localMore.children[0]['aria-label'],'更多配置操作：'+local.name);assert.deepEqual(classElement(localCard,'profile-buttons').children.filter(el=>el.tag==='button').map(el=>el.textContent),['切换']);assert.deepEqual(classElement(localMore,'profile-more-menu').children.map(el=>el.textContent),['重命名','删除']);
 more.open=true;await policyButton(ui,'订阅下载设置').onclick();assert.equal(more.open,false);assert.equal(ui.get('subscriptionPolicyForm').style.display,'block');assert.equal(ui.requests.filter(r=>r.method==='POST').length,0);
});

test('OPT023 busy update disables nested more actions and schedule without duplicate requests',async()=>{
 const ui=harness();await ui.context.loadProfiles();const card=ui.get('profileList').children[0],more=classElement(card,'profile-more'),menu=classElement(more,'profile-more-menu'),select=classElement(card,'subscription-schedule').children.find(el=>el.tag==='select');more.open=true;
 const update=ui.buttons().find(button=>button.textContent==='更新').onclick();ui.assertDisabled(true);assert.equal(select.disabled,true);assert.ok(menu.children.every(el=>el.disabled));
 await menu.children.find(el=>el.textContent==='修改订阅地址').onclick();assert.equal(more.open,false);assert.notEqual(ui.get('subscriptionForm').style.display,'block');assert.equal(ui.requests.length,1);
 ui.emit(true);ui.finishUpdate(true);await update;ui.assertDisabled(true);ui.emit(false);ui.assertDisabled(false);const restored=ui.get('profileList').children[0];assert.equal(classElement(restored,'profile-more').open,false);assert.ok(classElement(restored,'profile-more-menu').children.every(el=>!el.disabled));
});

test('OPT023 failed update restores nested menu actions and retry remains directly accessible',async()=>{
 const ui=harness(undefined,{lastUpdate:{status:'failed',message:'Synthetic failed download'}});await ui.context.loadProfiles();const retry=ui.buttons().find(el=>el.textContent==='重试更新');assert.equal(classElement(ui.get('profileList').children[0],'profile-buttons').children.includes(retry),true);
 const updating=retry.onclick();ui.assertDisabled(true);ui.finishUpdate(false);await updating;ui.assertDisabled(false);const card=ui.get('profileList').children[0];assert.equal(classElement(card,'profile-more').open,false);assert.ok(classElement(card,'profile-more-menu').children.every(el=>!el.disabled));assert.equal(classElement(card,'subscription-schedule').children.find(el=>el.tag==='select').disabled,false);
 assert.match(text(card),/Synthetic failed download/);assert.deepEqual(ui.requests.map(request=>request.action),['update']);
});

test('OPT044 YAML drop validates a single file before reading; cancelled draft guard does not import', async () => {
  const ui = subscriptionFixture(); await ui.context.loadProfiles();
  const section = ui.get('profileSection'), drops = section.listeners.get('drop');
  const event = (files, types = ['Files']) => ({ dataTransfer: { types, files }, preventDefault() { this.defaultPrevented = true; } });
  let reads = 0;
  const file = { name: 'synthetic.YML', size: 10, text: async () => { reads++; return 'mode: rule'; } };
  const imports = () => ui.requests.filter(request => request.route === '/api/import');
  const textDrag = event([], ['text/plain']); section.listeners.get('dragover')(textDrag);
  assert.equal(textDrag.defaultPrevented, undefined);
  for (const [files, error] of [[[file, file], /一个文件/], [[{ ...file, name: 'wrong.txt' }], /仅支持/], [[{ ...file, size: 4 * 1024 * 1024 + 1 }], /超过 4 MiB/]]) {
    await drops(event(files)); assert.match(ui.get('toast').textContent, error);
  }
  assert.equal(reads, 0); assert.equal(imports().length, 0);
  ui.context.openYAMLEditor(ui.profiles[0].content, ui.profiles[0].id);
  ui.get('config').value = 'synthetic unsaved YAML'; ui.get('config').oninput();
  const cancel = drops(event([file]));
  assert.equal(ui.get('draftDecision').open, true); assert.equal(reads, 0);
  await ui.get('draftCancel').onclick(); await cancel;
  assert.equal(imports().length, 0); assert.equal(ui.get('config').value, 'synthetic unsaved YAML');
  const accepted = drops(event([file]));
  await ui.get('draftKeep').onclick(); await accepted;
  assert.equal(reads, 1); assert.equal(imports().length, 1);
  assert.deepEqual(JSON.parse(imports()[0].body), { content: 'mode: rule' });
  assert.equal(ui.context.readDraftStore().yaml[ui.profiles[0].id].content, 'synthetic unsaved YAML');
});

test('OPT044 encoded JSON size check rejects a raw 4 MiB YAML without widening the API limit', async () => {
  const ui = subscriptionFixture();
  await assert.rejects(ui.context.importYAML('x'.repeat(4 * 1024 * 1024)), /配置编码后的请求超过 4 MiB/);
  assert.equal(ui.requests.length, 0);
});

test('local profiles have no update-policy action and retry metadata is visible without validator content',async()=>{
 const profile={...subscriptionUIProfile(),autoUpdateHours:6,nextUpdateAt:'2026-11-22T00:15:00Z',updateRetry:{consecutiveFailures:2,retryAt:'2026-11-22T00:15:00Z'}};const local={id:'f'.repeat(64),source:'local',name:'Synthetic local',size:10};const ui=policyUI(profile,{profiles:[profile,local]});await ui.context.loadProfiles();
 assert.match(cardText(ui),/退避重试.*连续自动更新失败 2 次/);assert.ok(classElement(ui.get('profileList').children[1],'profile-buttons').children.every(button=>button.textContent!=='订阅下载设置'));
});


