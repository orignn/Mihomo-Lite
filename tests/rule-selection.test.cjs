'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { fixture } = require('./frontend-harness.cjs');

test('select all and clear all update row checkboxes immediately', async () => {
 const savedRules = [
  {id:'one',type:'DOMAIN',value:'one.example',policy:'DIRECT',enabled:true},
  {id:'two',type:'DOMAIN',value:'two.example',policy:'DIRECT',enabled:false},
 ];
 const ui=fixture({rules:savedRules}); await ui.context.loadRules();
 const master=ui.get('ruleSelectAll');
 const rowChecks=()=>ui.get('rulesList').children.map(row=>row.children[0]);
 const checkedRows=()=>rowChecks().map(check=>check.checked);
 const toggle=element=>{element.checked=!element.checked;element.onchange({target:element})};
 assert.deepEqual(checkedRows(),[false,false]);
 toggle(master);assert.deepEqual(checkedRows(),[true,true]);assert.equal(ui.get('ruleSelectedCount').textContent,'已选 2 条');assert.equal(ui.get('bulkDisable').disabled,false);
 toggle(rowChecks()[0]);assert.equal(master.checked,false);assert.equal(ui.get('ruleSelectedCount').textContent,'已选 1 条');
 toggle(master);assert.deepEqual(checkedRows(),[true,true]);toggle(master);assert.deepEqual(checkedRows(),[false,false]);
 assert.equal(ui.get('ruleSelectedCount').textContent,'');assert.equal(ui.get('bulkDisable').disabled,true);assert.equal(ui.get('saveRules').disabled,true);
 assert.deepEqual(savedRules.map(rule=>rule.enabled),[true,false]);assert.equal(ui.get('rulesError').textContent,'');
});

test('OPT044 live rule search is non-mutating and moving a filtered rule uses full-list indices', async () => {
  const source = [
    { id: 'a', type: 'DOMAIN', value: 'A.example', policy: 'DIRECT', enabled: true },
    { id: 'b', type: 'PROCESS-NAME', value: 'synthetic.exe', policy: 'DIRECT', enabled: true },
    { id: 'c', type: 'DOMAIN-SUFFIX', value: 'C.example', policy: 'REJECT', note: 'Synthetic NOTE', enabled: true },
  ];
  const ui = fixture({ rules: source });
  await ui.context.loadRules();
  const search = ui.get('ruleSearch'), list = ui.get('rulesList');
  const filter = q => { search.value = q; search.oninput(); };
  for (const q of [' DoMaIn-SuFfIx ', '域名后缀', 'C.Example', 'rEjEct', 'note']) {
    filter(q);
    assert.equal(list.children.length, 1);
    assert.equal(list.firstChild.dataset.ruleIndex, '2');
    assert.match(ui.get('ruleSearchStatus').textContent, /1 \/ 3/);
    assert.equal(ui.get('saveRules').disabled, true);
  }
  filter('no match'); assert.match(list.textContent, /没有匹配/);
  filter('note');
  const action = label => list.firstChild.children[4].children.find(button => button['aria-label'] === label);
  action('上移规则').onclick();
  assert.equal(list.firstChild.dataset.ruleIndex, '1');
  action('置顶').onclick();
  assert.equal(list.firstChild.dataset.ruleIndex, '0');
  assert.equal(action('置顶').disabled, true);
  filter('');
  assert.deepEqual(ui.server.rules().map(rule => rule.id), ['a', 'b', 'c']);
  assert.deepEqual(JSON.parse(ui.run('JSON.stringify(rules.map(rule=>rule.id))')), ['c', 'a', 'b']);
  assert.equal(await ui.get('saveRules').onclick(), true);
  assert.deepEqual(ui.server.rules().map(rule => rule.id), ['c', 'a', 'b']);
});

test('OPT044 filtered bulk actions never operate on hidden selections', async () => {
  const ui = fixture({ rules: [
    { id: 'a', type: 'DOMAIN', value: 'a.example', policy: 'DIRECT', enabled: true },
    { id: 'b', type: 'DOMAIN', value: 'b.example', policy: 'REJECT', enabled: true },
  ] });
  await ui.context.loadRules();
  const master = ui.get('ruleSelectAll'), search = ui.get('ruleSearch');
  master.checked = true; master.onchange({ target: master });
  search.value = 'reject'; search.oninput();
  assert.equal(master.checked, true);
  assert.match(ui.get('ruleSelectedCount').textContent, /筛选之外另选 1 条（本次不操作）/);
  ui.get('bulkDisable').onclick();
  assert.equal(ui.run('rules[0].enabled'), true);
  assert.equal(ui.run('rules[1].enabled'), false);
  const deleting = ui.get('bulkDelete').onclick();
  assert.match(ui.get('uiDialogMessage').textContent, /删除选中的 1 条/);
  ui.answerDialog('删除选中'); await deleting;
  assert.equal(ui.run('rules.length'), 1);
  assert.equal(ui.run('rules[0].id'), 'a');
  search.value = ''; search.oninput();
  assert.equal(ui.get('rulesList').firstChild.firstChild.checked, true);
});

test('OPT044 dropped JSON uses the same cancel and merge guards as the picker', async () => {
  const kept = { id: 'a', type: 'DOMAIN', value: 'kept.example', policy: 'DIRECT', enabled: true };
  const ui = fixture({ rules: [kept] });
  await ui.tabs[1].onclick();
  let reads = 0;
  const file = { name: 'synthetic.JSON', text: async () => { reads++; return JSON.stringify([{ ...kept, value: 'new.example' }]); } };
  const target = ui.get('rulesView');
  const event = files => ({ dataTransfer: { types: ['Files'], files }, preventDefault() { this.defaultPrevented = true; } });
  const drag = event([]);
  target.listeners.get('dragover')(drag);
  assert.equal(drag.defaultPrevented, true);
  assert.equal(target.classList.contains('drag-over'), true);
  const dropped = event([file]);
  const cancel = target.listeners.get('drop')(dropped);
  assert.equal(dropped.defaultPrevented, true);
  assert.equal(target.classList.contains('drag-over'), false);
  ui.answerDialog('取消'); await cancel;
  assert.equal(reads, 0);
  assert.equal(ui.run('rulesDirty'), false);
  const merge = target.listeners.get('drop')(event([file]));
  ui.answerDialog('合并到现有规则'); await merge;
  assert.equal(reads, 1);
  assert.deepEqual(JSON.parse(ui.run('JSON.stringify(rules.map(rule=>rule.value))')), ['kept.example', 'new.example']);
  assert.notEqual(ui.run('rules[1].id'), kept.id);
  assert.equal(ui.requests.filter(request => request.method === 'PUT').length, 0);
});

test('rule tester displays unknown instead of a false miss and names the saved-rule scope', async () => {
 const page = fs.readFileSync(path.join(__dirname, '..', 'cmd', 'mihomolite', 'single-file.html'), 'utf8');
 assert.match(page, /仅使用已保存的启用自定义规则/);
 assert.match(page, /不包含未保存草稿或原 YAML 规则链/);
 const result = { status: 'unknown', uncertainTypes: ['GEOSITE'], missingDatabases: ['GEOSITE'] };
 const ui = fixture({ request: async route => route.startsWith('/api/rules/test?') ? { ok: true, json: async () => result } : undefined });
 await ui.context.loadRules();
 ui.get('ruleTestKind').value = 'destination';
 ui.get('ruleTestInput').value = 'www.example.com';
 await ui.get('ruleTestButton').onclick();
 assert.match(ui.get('ruleTestResult').textContent, /无法模拟确定结果/);
 assert.match(ui.get('ruleTestResult').textContent, /GEOSITE/);
 assert.doesNotMatch(ui.get('ruleTestResult').textContent, /未命中任何/);
 assert.match(ui.requests.find(request => request.route.startsWith('/api/rules/test?')).route, /kind=destination/);
});

for (const response of [
 {status:'matched', matched:{type:'DOMAIN',value:'example.com',policy:'DIRECT'}},
 {status:'no-match'},
 {status:'unknown',uncertainTypes:['PROCESS-NAME'],possibleMatch:{type:'DOMAIN',value:'example.com',policy:'DIRECT'}},
]) test('rule tester renders '+response.status+' with its simulation boundary', async()=>{
 const ui=fixture({request:async route=>route.startsWith('/api/rules/test?')?{ok:true,json:async()=>response}:undefined});
 ui.get('ruleTestInput').value='example.com';ui.get('ruleTestKind').value='destination';
 await ui.get('ruleTestButton').onclick();
 const text=ui.get('ruleTestResult').textContent;
 if(response.status==='matched'){assert.match(text,/模拟命中（非内核结果）/);assert.match(text,/DIRECT/)}
 if(response.status==='no-match'){assert.match(text,/模拟未命中/);assert.match(text,/不代表.*内核/)}
 if(response.status==='unknown'){assert.match(text,/缺少连接元信息/);assert.match(text,/后续可能命中 DOMAIN/);assert.doesNotMatch(text,/确定命中/)}
 assert.equal(ui.get('ruleTestButton').disabled,false);
});

test('rule test input invalidates late responses and input-kind changes clear prior results',async()=>{
 let release;
 const slow=new Promise(resolve=>{release=resolve});
 const ui=fixture({request:async route=>{
  if(!route.startsWith('/api/rules/test?'))return undefined;
  const data=route.includes('first.example')?await slow:{status:'matched',matched:{type:'DOMAIN',value:'second.example',policy:'REJECT'}};
  return {ok:true,json:async()=>data};
 }});
 ui.get('ruleTestKind').value='destination';ui.get('ruleTestInput').value='first.example';
 const first=ui.get('ruleTestButton').onclick();
 assert.equal(ui.get('ruleTestButton').disabled,true);
 ui.get('ruleTestInput').value='second.example';ui.get('ruleTestInput').oninput();
 await ui.get('ruleTestButton').onclick();
 assert.match(ui.get('ruleTestResult').textContent,/second.example/);
 release({status:'no-match'});await first;
 assert.match(ui.get('ruleTestResult').textContent,/second.example/);
 ui.get('ruleTestKind').value='process';ui.get('ruleTestKind').onchange();
 assert.equal(ui.get('ruleTestResult').textContent,'');
 assert.match(ui.get('ruleTestInput').placeholder,/进程/);
});


test('saving rules invalidates displayed results and pending old-snapshot responses',async()=>{
 let release;const slow=new Promise(resolve=>{release=resolve});
 const oldRule={id:'one',type:'DOMAIN',value:'old.example',policy:'DIRECT',enabled:true};
 const ui=fixture({rules:[oldRule],request:async route=>route.startsWith('/api/rules/test?')?{ok:true,json:async()=>await slow}:undefined});
 await ui.context.loadRules();ui.get('ruleTestKind').value='destination';ui.get('ruleTestInput').value='old.example';
 const pending=ui.get('ruleTestButton').onclick();
 ui.run("rules=[{id:'new',type:'DOMAIN',value:'new.example',policy:'REJECT',enabled:true}];rulesDirty=true;rulesGeneration++");
 assert.equal(await ui.context.saveRulesDraft(),true);
 assert.equal(ui.get('ruleTestResult').textContent,'');
 release({status:'matched',matched:oldRule});await pending;
 assert.equal(ui.get('ruleTestResult').textContent,'');
 ui.get('ruleTestResult').textContent='old displayed result';
 ui.server.setRules([oldRule]);await ui.context.loadRules();
 assert.equal(ui.get('ruleTestResult').textContent,'');
});


test('first saved-rule load invalidates a test response from an older snapshot',async()=>{
 let releaseLoad,releaseTest;
 const loading=new Promise(resolve=>{releaseLoad=resolve}),testing=new Promise(resolve=>{releaseTest=resolve});
 const ui=fixture({request:async(route,request)=>{
  if(route==='/api/rules'&&request.method==='GET')return {ok:true,json:async()=>await loading};
  if(route.startsWith('/api/rules/test?'))return {ok:true,json:async()=>await testing};
  return undefined;
 }});
 const firstLoad=ui.context.loadRules();
 ui.get('ruleTestKind').value='destination';ui.get('ruleTestInput').value='example.com';
 const oldTest=ui.get('ruleTestButton').onclick();
 releaseLoad({rules:[{id:'new',type:'DOMAIN',value:'example.com',policy:'REJECT',enabled:true}],policies:['DIRECT','REJECT'],running:false});
 await firstLoad;
 releaseTest({status:'matched',matched:{type:'DOMAIN',value:'example.com',policy:'DIRECT'}});await oldTest;
 assert.equal(ui.get('ruleTestResult').textContent,'');
});

