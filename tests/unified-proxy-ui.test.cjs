'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { fixture } = require('./frontend-harness.cjs');
const goSource = fs.readFileSync(path.join(__dirname, '../cmd/mihomolite/unified_proxy.go'), 'utf8');
const unified = goSource.match(/const unifiedProxyName = "([^"]+)"/)[1];
function configured(data) { return fixture({ request: async route => route === '/api/rules' ? { ok: true, json: async () => data } : undefined }); }

test('offline new rule defaults to backend-published unified target', async () => {
 const {context,get} = configured({rules:[],policies:[unified,'DIRECT','REJECT'],unifiedPolicy:unified,running:false});
 await context.loadRules(); context.showRuleForm(); assert.equal(get('rulePolicy').value,unified);
});
test('editing an existing rule never migrates its policy implicitly', async () => {
 const {context,get} = configured({rules:[{id:'old',type:'DOMAIN',value:'example.test',policy:'OLD-SAVED-GROUP',enabled:true}],policies:[unified,'DIRECT','REJECT'],unifiedPolicy:unified,running:false});
 await context.loadRules(); context.showRuleForm(0); assert.equal(get('rulePolicy').value,'OLD-SAVED-GROUP');
});
test('missing stable policy leaves choice blank instead of defaulting DIRECT', async () => {
 const {context,get} = configured({rules:[],policies:['DIRECT','REJECT'],running:false});
 await context.loadRules(); context.showRuleForm(); assert.equal(get('rulePolicy').value,''); assert.equal(get('rulePolicy').selectedIndex,-1);
});
test('stable policy must actually appear among available targets', async () => {
 const {context,get} = configured({rules:[],policies:['DIRECT','REJECT'],unifiedPolicy:unified,running:true});
 await context.loadRules(); context.showRuleForm(); assert.equal(get('rulePolicy').value,'');
});

test('nodesView live logs tab renders TUN logs, filters level/query, and clears view', async () => {
 let logCalls = 0;
 const {context,get} = fixture({
  request: async route => {
   if (route === '/api/rules') return { ok: true, json: async () => ({ rules: [{ id: 'r1', type: 'DOMAIN-SUFFIX', value: 'github.com', policy: '统一代理', enabled: true }] }) };
   if (route.startsWith('/api/nodes/logs')) {
    logCalls++;
    if (logCalls === 1) {
     return {
      ok: true,
      json: async () => ({
       mode: 'tun',
       latestSeq: 2,
       reset: false,
       entries: [
        { seq: 1, time: '21:10:01.100', level: 'INFO', payload: '[TCP] 198.18.0.1:50000 --> api.github.com:443 match DOMAIN-SUFFIX(github.com) using 统一代理[香港 01]' },
        { seq: 2, time: '21:10:02.200', level: 'ERROR', payload: 'dial tcp 198.51.100.1:443: i/o timeout' }
       ]
      })
     };
    }
    return {
     ok: true,
     json: async () => ({
      mode: 'tun',
      latestSeq: 3,
      reset: false,
      entries: [
       { seq: 3, time: '21:10:03.300', level: 'WARN', payload: 'dns fallback activated' }
      ]
     })
    };
   }
   return undefined;
  }
 });
 context.applyState({ running: true, busy: false, connectionMode: 'tun', tunEnabled: true, hasPanelURL: true, panelURL: 'http://127.0.0.1:19090/tun-panel/' });
 context.showView('nodesView');
 get('nodesTabLogs').checked = true;
 get('nodesTabProxies').checked = false;
 get('nodesSubToggle').onchange();
 await new Promise(r => setImmediate(r));
 assert.equal(get('nodesLogsPane').hidden, false);
 assert.equal(get('nodesProxiesPane').hidden, true);
 assert.match(get('nodesLogSummary').textContent, /TUN 模式/);
 assert.match(get('nodesLogSummary').textContent, /共 2 条内核日志/);

 // Incremental poll appends seq 3
 await context.loadNodesLogs(false);
 assert.match(get('nodesLogSummary').textContent, /共 3 条内核日志/);
 assert.equal(get('nodesLogViewport').querySelectorAll('.log-row').length, 3);
 assert.equal(get('nodesLogViewport').querySelectorAll('.core-log-hit').length, 1);

 // Search filter narrows visible entries in both summary and DOM rows
 get('nodesLogSearch').value = 'github.com';
 get('nodesLogSearch').oninput();
 assert.match(get('nodesLogSummary').textContent, /匹配 1 \/ 3 条/);
 assert.equal(get('nodesLogViewport').querySelectorAll('.log-row').length, 1);

 // Level filter updates rendered DOM rows properly even with active custom rules
 get('nodesLogSearch').value = '';
 const errBtn = { dataset: { level: 'error' }, setAttribute() {} };
 get('nodesLogLevelFilter').onclick({ target: { closest: () => errBtn } });
 assert.match(get('nodesLogSummary').textContent, /匹配 1 \/ 3 条/);
 assert.equal(get('nodesLogViewport').querySelectorAll('.log-row').length, 1);
 const allBtn = { dataset: { level: 'all' }, setAttribute() {} };
 get('nodesLogLevelFilter').onclick({ target: { closest: () => allBtn } });
 assert.equal(get('nodesLogViewport').querySelectorAll('.log-row').length, 3);

 // Clear view hides entries <= latestSeq without deleting backend logs
 get('nodesLogClearBtn').onclick();
 assert.match(get('nodesLogSummary').textContent, /共 0 条内核日志/);
 assert.equal(get('nodesLogViewport').querySelectorAll('.log-row').length, 0);
});

test('nodesView rules tab loads active kernel rules with index and query filtering', async () => {
 const seenRoutes = [];
 const {context,get} = fixture({
  request: async route => {
   if (route.startsWith('/api/nodes/rules')) {
    seenRoutes.push(route);
    return {
     ok: true,
     json: async () => ({
      mode: 'tun',
      total: 3,
      matched: route.includes('q=openai') ? 1 : 3,
      truncated: false,
      types: ['DOMAIN-SUFFIX', 'MATCH', 'RULE-SET'],
      proxies: ['DIRECT', 'REJECT', '统一代理'],
      rules: route.includes('q=openai')
       ? [{ index: 2, type: 'DOMAIN-SUFFIX', payload: 'openai.com', proxy: '统一代理', size: 0 }]
       : [
          { index: 1, type: 'RULE-SET', payload: 'reject-list', proxy: 'REJECT', size: 1200 },
          { index: 2, type: 'DOMAIN-SUFFIX', payload: 'openai.com', proxy: '统一代理', size: 0 },
          { index: 3, type: 'MATCH', payload: '', proxy: 'DIRECT', size: 0 }
         ]
     })
    };
   }
   return undefined;
  }
 });
 context.applyState({ running: true, busy: false, connectionMode: 'tun', tunEnabled: true });
 context.showView('nodesView');
 get('nodesTabRules').checked = true;
 get('nodesTabProxies').checked = false;
 get('nodesSubToggle').onchange();
 await new Promise(r => setImmediate(r));
 assert.equal(get('nodesRulesPane').hidden, false);
 assert.match(get('nodesRulesSummary').textContent, /共 3 条生效规则/);
 const rowsAll = get('nodesRulesList').querySelectorAll('.nodes-rule-row');
 assert.equal(rowsAll.length, 3);
 assert.equal(rowsAll[0].children[0].textContent, '#1');

 get('nodesRuleSearch').value = 'openai';
 await context.loadNodesRules();
 assert.ok(seenRoutes.some(r => r.includes('q=openai')));
 assert.match(get('nodesRulesSummary').textContent, /匹配 1 \/ 3 条规则/);
 const rowsFiltered = get('nodesRulesList').querySelectorAll('.nodes-rule-row');
 assert.equal(rowsFiltered.length, 1);
 assert.equal(rowsFiltered[0].children[0].textContent, '#2');
});

test('nodesView proxies hides Selector badge and preserves all-collapsed state across refresh', async () => {
 const {context,get} = fixture({
  request: async route => {
   if (route === '/api/nodes/proxies') {
    return {
     ok: true,
     json: async () => ({
      mode: 'tun',
      groups: [
       { name: '统一代理', type: 'Selector', now: '香港 01', canSelect: true, all: [{ name: '香港 01', type: 'Shadowsocks', delay: 50 }] },
       { name: '自动选择', type: 'URLTest', now: '香港 01', canSelect: false, all: [{ name: '香港 01', type: 'Shadowsocks', delay: 50 }] }
      ]
     })
    };
   }
   return undefined;
  }
 });
 context.applyState({ running: true, busy: false, connectionMode: 'tun', tunEnabled: true });
 context.showView('nodesView');
 await context.loadNodesProxies();
 const groups = get('nodesGroupList').querySelectorAll('details.nodes-group');
 assert.equal(groups.length, 2);
 // Selector group should not render a redundant "手动选择" pill; URLTest keeps its type pill.
 const selectorPills = groups[0].querySelectorAll('.nodes-pill').map(el => el.textContent);
 assert.deepEqual(selectorPills, ['香港 01']);
 const autoPills = groups[1].querySelectorAll('.nodes-pill').map(el => el.textContent);
 assert.deepEqual(autoPills, ['香港 01', 'URLTest']);

 // Collapse every group, then refresh: all groups must stay collapsed.
 for (const details of groups) {
  details.open = false;
  details.ontoggle();
 }
 await context.loadNodesProxies();
 const afterRefresh = get('nodesGroupList').querySelectorAll('details.nodes-group');
 assert.equal(afterRefresh.length, 2);
 assert.equal(afterRefresh[0].open, false);
 assert.equal(afterRefresh[1].open, false);
});

test('OPT052 non-Selector node card renders interactive delay button and live logs preserve scrollTop', async () => {
 let delayCalls = [];
 let logPoll = 0;
 const {context,get} = fixture({
  request: async (route, opts) => {
   if (route === '/api/nodes/proxies') {
    return {
     ok: true,
     json: async () => ({
      mode: 'system',
      groups: [
       { name: '自动选择', type: 'URLTest', now: 'HK-1', canSelect: false, all: [{ name: 'HK-1', type: 'Shadowsocks', delay: 0 }] }
      ]
     })
    };
   }
   if (route === '/api/nodes/delay') {
    delayCalls.push(JSON.parse(opts.body));
    return { ok: true, json: async () => ({ kind: 'proxy', name: 'HK-1', delay: 88 }) };
   }
   if (route.startsWith('/api/nodes/logs')) {
    logPoll++;
    if (logPoll === 1) {
     return { ok: true, json: async () => ({ mode: 'system', latestSeq: 1, reset: false, entries: [{ seq: 1, time: '10:00:00.000', level: 'INFO', payload: 'hello' }] }) };
    }
    if (logPoll === 2) {
     return { ok: true, json: async () => ({ mode: 'system', latestSeq: 1, reset: false, entries: [] }) };
    }
    return { ok: true, json: async () => ({ mode: 'system', latestSeq: 2, reset: false, entries: [{ seq: 2, time: '10:00:01.000', level: 'INFO', payload: 'second' }] }) };
   }
   if (route === '/api/rules') return { ok: true, json: async () => ({ rules: [] }) };
   return undefined;
  }
 });
 context.applyState({ running: true, busy: false, connectionMode: 'system', proxyEnabled: true, hasPanelURL: true, panelURL: 'http://127.0.0.1:19090/ui/' });
 context.showView('nodesView');
 await new Promise(r => setImmediate(r));
 const cards = get('nodesGroupList').querySelectorAll('.node-card');
 assert.equal(cards.length, 1);
 assert.equal(cards[0].tag, 'div');
 assert.equal(cards[0].classList.contains('readonly'), true);
 assert.equal(cards[0].disabled, false);
 const delayBtn = cards[0].querySelector('.node-delay');
 assert.equal(delayBtn.tag, 'button');
 assert.equal(delayBtn.disabled, false);
 await delayBtn.onclick({ preventDefault() {}, stopPropagation() {} });
 assert.deepEqual(delayCalls, [{ kind: 'proxy', name: 'HK-1' }]);

 // Switch to live logs, scroll away from bottom, and verify empty poll skips rebuild while new log preserves scrollTop.
 get('nodesTabLogs').checked = true;
 get('nodesTabProxies').checked = false;
 get('nodesSubToggle').onchange();
 await new Promise(r => setImmediate(r));
 const vp = get('nodesLogViewport');
 vp.scrollHeight = 500;
 vp.clientHeight = 200;
 vp.scrollTop = 42;
 await context.loadNodesLogs(false); // empty poll
 assert.equal(vp.scrollTop, 42);
 await context.loadNodesLogs(false); // new entry poll
 assert.equal(vp.scrollTop, 42);
 // Clear view, then full refresh must restore entries.
 get('nodesLogClearBtn').onclick();
 assert.equal(vp.querySelectorAll('.log-row').length, 0);
 await context.loadNodesLogs(true);
 assert.equal(vp.querySelectorAll('.log-row').length, 1);
});

test('OPT052 tunCleanupPending keeps home context and title in busy state instead of attention', () => {
 const {context,get} = fixture();
 context.applyState({
  running: false, busy: false, connectionMode: 'tun',
  tunCleanupPending: true, tunCleanupBlocked: false,
  connectionError: 'waiting cleanup', lastError: 'waiting cleanup', hasConfig: true
 });
 assert.equal(get('connectionStateLabel').textContent, '正在处理');
 assert.equal(get('diagnosePrimary').hidden, true);
 assert.match(context.document.title, /处理中/);
});
