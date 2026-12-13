'use strict';
const assert=require('node:assert/strict');
const test=require('node:test');
const {fixture}=require('./frontend-harness.cjs');
const response=(value,headers={})=>({ok:true,headers:{get:name=>headers[name]||null},json:async()=>value});
const fail=message=>({ok:false,json:async()=>({error:message})});
const policy={startupConnect:false,crashReconnect:false,maxRetries:3,initialDelaySeconds:2,maxDelaySeconds:30};
function deferred(){let resolve;const promise=new Promise(done=>resolve=done);return {promise,resolve}}
function setup(handler=()=>undefined){return fixture({request:(route,request)=>{const result=handler(route,request);if(result!==undefined)return result;if(route==='/api/settings')return response({connectionPolicy:policy});}})}
async function load(h,scope='global',id='a'.repeat(64)){h.get('overrideScope').value=scope;h.get('overrideProfile').value=id;await h.context.loadOverride()}
test('global read/save omits target ID while preview explicitly identifies target',async()=>{const h=setup((route,request)=>{if(route.startsWith('/api/overrides?'))return response({yaml:'log-level: warning'});if(route==='/api/overrides')return response({requiresReconnect:true});if(route==='/api/config/preview')return response({yaml:'secret: <redacted-api-secret>',validated:true});});await load(h);assert.equal(h.requests[0].route,'/api/overrides?scope=global');h.get('overrideYAML').value='log-level: info';await h.context.saveOverride();assert.deepEqual(JSON.parse(h.requests.find(r=>r.route==='/api/overrides').body),{scope:'global',yaml:'log-level: info'});await h.context.previewOverride();assert.equal(JSON.parse(h.requests.find(r=>r.route==='/api/config/preview').body).profileId,'a'.repeat(64));assert.match(h.get('previewStatus').textContent,/校验通过/)});
test('failed overwrite preserves input and saved baseline, with retry message',async()=>{const h=setup((route)=>route.startsWith('/api/overrides?')?response({yaml:'log-level: warning'}):route==='/api/overrides'?fail('synthetic rejection'):undefined);await load(h,'profile');h.get('overrideYAML').value='log-level: invalid';await h.context.saveOverride();assert.equal(h.get('overrideYAML').value,'log-level: invalid');assert.equal(h.context.overrideDirty(),true);assert.match(h.get('overrideStatus').textContent,/输入保留/);assert.match(h.get('overrideError').textContent,/synthetic rejection/)});
test('per-profile scope uses stable ID and does not apply a global request',async()=>{const h=setup(route=>route.startsWith('/api/overrides?')?response({yaml:''}):route==='/api/overrides'?response({requiresReconnect:true}):undefined);await load(h,'profile','b'.repeat(64));h.get('overrideYAML').value='dns: {enable: true}';await h.context.saveOverride();const request=h.requests.find(r=>r.route==='/api/overrides');assert.equal(JSON.parse(request.body).profileId,'b'.repeat(64));assert.equal(JSON.parse(request.body).scope,'profile')});
test('cancel switching dirty scope restores both selectors and content',async()=>{const h=setup(route=>route.startsWith('/api/overrides?')?response({yaml:'log-level: warning'}):undefined);await load(h,'profile');h.get('overrideYAML').value='log-level: info';h.get('overrideProfile').value='b'.repeat(64);const pending=h.context.changeOverrideSelection();h.answerDialog('取消');await pending;assert.equal(h.get('overrideProfile').value,'a'.repeat(64));assert.equal(h.get('overrideYAML').value,'log-level: info');assert.equal(h.requests.length,1)});
test('late preview cannot resurrect a result invalidated by new input',async()=>{const wait=deferred();const h=setup(route=>route.startsWith('/api/overrides?')?response({yaml:''}):route==='/api/config/preview'?wait.promise:undefined);await load(h);const pending=h.context.previewOverride();h.get('overrideYAML').value='log-level: debug';h.get('overrideYAML').oninput();wait.resolve(response({yaml:'OLD-PREVIEW',validated:true}));await pending;assert.equal(h.get('finalConfigPreview').value,'');assert.match(h.get('previewStatus').textContent,/重新预览/)});
test('unvalidated preview is visibly not a kernel validation pass',async()=>{const h=setup(route=>route.startsWith('/api/overrides?')?response({yaml:''}):route==='/api/config/preview'?response({yaml:'mode: rule',validated:false,validation:'本地资源缺失',warning:'请勿分享'}):undefined);await load(h);await h.context.previewOverride();assert.match(h.get('previewStatus').textContent,/尚未通过/);assert.match(h.get('previewStatus').textContent,/本地资源缺失/);assert.match(h.get('previewStatus').textContent,/请勿分享/)});
test('dirty override participates in beforeunload protection',async()=>{const h=setup(route=>route.startsWith('/api/overrides?')?response({yaml:''}):undefined);await load(h);h.get('overrideYAML').value='log-level: info';let prevented=false;h.eventListeners.get('beforeunload')({preventDefault(){prevented=true}});assert.equal(prevented,true)});
test('connection policy defaults are opt-in and polls do not overwrite edits',()=>{const h=setup();h.context.applySettings({connectionPolicy:policy});assert.equal(h.get('startupConnect').checked,false);assert.equal(h.get('crashReconnect').checked,false);h.get('connectionMaxRetries').value='5';h.get('connectionMaxRetries').oninput();h.context.applySettings({connectionPolicy:{...policy,maxRetries:2}},true);assert.equal(h.get('connectionMaxRetries').value,'5');assert.equal(h.requests.length,0)});
test('focused connection policy input resists a poll before its first input event',()=>{const h=setup();h.context.applySettings({connectionPolicy:policy});h.get('connectionMaxRetries').onfocus();h.get('connectionMaxRetries').value='6';h.context.applySettings({connectionPolicy:{...policy,maxRetries:4}},true);assert.equal(h.get('connectionMaxRetries').value,'6')});
test('global preview target change keeps a dirty global candidate',async()=>{const h=setup(route=>route.startsWith('/api/overrides?')?response({yaml:'log-level: warning'}):undefined);await load(h);h.get('overrideYAML').value='log-level: info';h.get('overrideProfile').value='b'.repeat(64);await h.context.changeOverrideSelection();assert.equal(h.get('overrideYAML').value,'log-level: info');assert.equal(h.context.overrideDirty(),true);assert.equal(h.requests.length,1)});
test('invalid retry budget never reaches an API',async()=>{const h=setup();h.context.applySettings({connectionPolicy:policy});for(const invalid of ['0','6','-1','2.5','abc']){h.get('connectionMaxRetries').value=invalid;await h.get('saveConnectionPolicy').onclick();assert.match(h.get('connectionPolicyError').textContent,/范围/)}assert.equal(h.requests.length,0)});
test('connection policy save is a settings patch, not a connect or autostart call',async()=>{let saved;const h=setup((route,request)=>{if(route==='/api/settings'){if(request.method==='PUT')saved=JSON.parse(request.body).connectionPolicy;return response({connectionPolicy:saved||policy})}});h.context.applySettings({connectionPolicy:policy});h.get('startupConnect').checked=true;h.get('startupConnect').oninput();await h.get('saveConnectionPolicy').onclick();const put=h.requests.find(r=>r.method==='PUT');assert.deepEqual(Object.keys(JSON.parse(put.body)),['connectionPolicy']);assert.equal(saved.startupConnect,true);assert.equal(h.requests.some(r=>r.route==='/api/connect'),false)});
test('waiting retry exposes explicit cancellation and main toggle disconnects',async()=>{const h=setup(route=>route==='/api/disconnect'?response({}):undefined);h.emit({version:'0.6.16',hasConfig:true,canConnect:true,canDisconnect:true,connectionRetry:{active:true,waiting:true,attempt:1,maxRetries:3,nextRetryAt:new Date().toISOString()}});assert.equal(h.get('cancelConnectionRetry').hidden,false);assert.match(h.get('toggle').textContent,/取消/);await h.get('toggle').onclick();assert.equal(h.requests[0].route,'/api/disconnect')});
test('OPT-024 maintenance markup keeps backup/restore without dormant component UI',()=>{const fs=require('node:fs');const page=fs.readFileSync(require('node:path').join(__dirname,'../cmd/mihomolite/single-file.html'),'utf8');assert.match(page,/id="backupSection"/);assert.doesNotMatch(page,/componentUpdates|componentList|componentError|refreshComponents|\/api\/components|OPT-024/)});

test('OPT019 all static editable controls opt out of browser autocomplete',()=>{const source=require('node:fs').readFileSync(require('node:path').join(__dirname,'../cmd/mihomolite/single-file.html'),'utf8').split('<script>')[0];const tags=[...source.matchAll(/<(?:input|textarea|select)\b[^>]*>/g)].map(m=>m[0]);assert.ok(tags.length>30);for(const tag of tags)assert.match(tag,/autocomplete="off"/)});
test('OPT019 cancel clears transient subscription fields but does not touch saved profiles',()=>{const h=setup();h.context.showSubscriptionForm();h.get('subscriptionName').value='Temporary';h.get('subscriptionURL').value='https://example.invalid/';h.get('subscriptionUA').value='Temporary UA';h.get('subscriptionError').textContent='old';h.context.closeSubscriptionForm();for(const id of ['subscriptionName','subscriptionURL','subscriptionUA'])assert.equal(h.get(id).value,'');assert.equal(h.get('subscriptionError').textContent,'');h.context.showSubscriptionForm();assert.equal(h.get('subscriptionName').value,'');assert.equal(h.profiles[0].name,'Synthetic A')});
test('OPT019 editing a saved subscription explicitly pre-fills its current name and address',()=>{const h=setup();const profile={id:'a'.repeat(64),name:'Saved',url:'https://example.invalid/',updatePolicy:{mode:'direct',userAgent:'Saved-UA',conditional:false,failureBackoff:false}};h.context.showSubscriptionForm(profile);assert.equal(h.get('subscriptionName').value,'Saved');assert.equal(h.get('subscriptionName').readOnly,true);assert.equal(h.get('subscriptionURL').value,profile.url);h.context.closeSubscriptionForm();h.context.showSubscriptionForm();assert.equal(h.get('subscriptionName').value,'');assert.equal(h.get('subscriptionName').readOnly,false)});
test('OPT019 successful subscription add clears hidden name after submission',async()=>{const h=setup();h.context.showSubscriptionForm();h.get('subscriptionName').value='New synthetic';h.get('subscriptionURL').value='https://example.invalid/';await h.get('confirmSubscription').onclick();assert.equal(h.get('subscriptionName').value,'');assert.equal(h.get('subscriptionForm').style.display,'none');assert.equal(JSON.parse(h.requests.find(r=>r.route==='/api/profiles'&&r.method==='POST').body).name,'New synthetic')});
test('OPT019 new settings navigation obeys YAML cancel and keep guards',async()=>{const h=setup();await h.context.loadProfiles();h.context.openYAMLEditor(h.profiles[0].content,h.profiles[0].id);h.get('config').value='Synthetic unsaved YAML';h.get('config').oninput();let leave=h.tabs[3].onclick();await h.get('draftCancel').onclick();await leave;assert.equal(h.run('activeView'),'connectionView');leave=h.tabs[3].onclick();await h.get('draftKeep').onclick();await leave;assert.equal(h.run('activeView'),'settingsView');assert.equal(h.context.readDraftStore().yaml[h.profiles[0].id].content,'Synthetic unsaved YAML')});
test('OPT019 maintenance navigation keeps the original rule draft protection',async()=>{const h=setup();await h.context.loadRules();h.context.showView('rulesView');h.context.showRuleForm();h.get('ruleValue').value='synthetic.invalid';h.get('ruleValue').oninput();const leave=h.tabs[4].onclick();assert.equal(h.get('draftDecision').open,true);await h.get('draftKeep').onclick();await leave;assert.equal(h.run('activeView'),'maintenanceView');assert.equal(h.context.readDraftStore().rules.form.rule.value,'synthetic.invalid')});

test('OPT-024 component page actions are no longer defined or called',()=>{const h=setup();for(const name of ['loadComponents','renderComponents','componentAction'])assert.equal(h.run('typeof '+name),'undefined',name+' must not be defined');assert.equal(h.requests.length,0)});

const simple=(extra={})=>({logLevel:'',dnsServers:[],logEditable:true,dnsEditable:true,hasAdvanced:false,...extra});
test('OPT020 beginner controls default to inherit with advanced and preview closed',async()=>{const fs=require('node:fs');const html=fs.readFileSync(require('node:path').join(__dirname,'../cmd/mihomolite/single-file.html'),'utf8').split('<script>')[0];for(const id of ['overrideAdvanced','overridePreview']){const tag=html.match(new RegExp('<details[^>]*id="'+id+'"[^>]*>'))[0];assert.doesNotMatch(tag,/\bopen\b/)}assert.match(html,/配置设置/);for(const id of ['overrideLogLevel','overrideDNSMode','overrideDNSServers','overrideYAML'])assert.match(html.match(new RegExp('<(?:select|textarea)[^>]*id="'+id+'"[^>]*>'))[0],/\bdisabled\b/);const h=setup(route=>route.startsWith('/api/overrides?')?response({yaml:'',simple:simple()}):undefined);await load(h);assert.equal(h.get('overrideLogLevel').value,'');assert.equal(h.get('overrideDNSMode').value,'');assert.equal(h.get('overrideDNSServersField').hidden,true);assert.equal(h.get('overrideLogLevel').disabled,false);assert.equal(h.context.overrideDirty(),false)});
test('OPT020 simple log change submits only managed changed field and preserves advanced YAML',async()=>{const before='dns: {enable: false, nameserver: [192.0.2.53]}\nproxy-groups: []\n';const after=before+'log-level: warning\n';const h=setup((route,request)=>route.startsWith('/api/overrides?')?response({yaml:before,simple:simple({dnsServers:['192.0.2.53'],hasAdvanced:true})}):route==='/api/overrides/form'?response({yaml:after,simple:simple({logLevel:'warning',dnsServers:['192.0.2.53'],hasAdvanced:true})}):route==='/api/overrides'?response({requiresReconnect:true}):undefined);await load(h);h.get('overrideLogLevel').value='warning';h.get('overrideLogLevel').onchange();assert.equal(h.context.overrideDirty(),true);await h.context.saveOverride();assert.deepEqual(JSON.parse(h.requests.find(r=>r.route==='/api/overrides/form').body),{yaml:before,logLevel:'warning'});assert.equal(JSON.parse(h.requests.find(r=>r.route==='/api/overrides').body).yaml,after);assert.equal(h.context.overrideDirty(),false);assert.equal(h.requests.some(r=>r.route==='/api/connect'||r.route==='/api/disconnect'),false)});
test('OPT020 untouched advanced fields are not converted or reset on save',async()=>{const yaml='dns: {nameserver: [{advanced: true}]}\n';const h=setup(route=>route.startsWith('/api/overrides?')?response({yaml,simple:simple({dnsEditable:false,hasAdvanced:true})}):route==='/api/overrides'?response({requiresReconnect:true}):undefined);await load(h);assert.equal(h.get('overrideDNSMode').disabled,true);assert.match(h.get('overrideDNSHelp').textContent,/高级/);await h.context.saveOverride();assert.equal(h.requests.filter(r=>r.route==='/api/overrides/form').length,0);assert.equal(JSON.parse(h.requests.find(r=>r.route==='/api/overrides').body).yaml,yaml)});
test('OPT020 multiline DNS custom input is trimmed and inherit removes only nameserver',async()=>{const h=setup((route,request)=>route.startsWith('/api/overrides?')?response({yaml:'dns: {enable: false}',simple:simple({hasAdvanced:true})}):route==='/api/overrides/form'?response({yaml:'dns: {enable: false}',simple:simple({hasAdvanced:true})}):route==='/api/overrides'?response({requiresReconnect:true}):undefined);await load(h,'profile');h.get('overrideDNSMode').value='custom';h.get('overrideDNSMode').onchange();h.get('overrideDNSServers').value=' 192.0.2.53\n\nhttps://dns.example/dns-query ';h.get('overrideDNSServers').oninput();assert.equal(h.get('overrideDNSServersField').hidden,false);await h.context.saveOverride();assert.deepEqual(JSON.parse(h.requests.find(r=>r.route==='/api/overrides/form').body).dnsServers,['192.0.2.53','https://dns.example/dns-query']);h.get('overrideDNSMode').value='';h.get('overrideDNSMode').onchange();await h.context.saveOverride();assert.deepEqual(JSON.parse(h.requests.filter(r=>r.route==='/api/overrides/form').at(-1).body),{yaml:'dns: {enable: false}',dnsServers:[]});assert.match(h.get('overrideDNSInherit').textContent,/全局/)});
test('OPT020 empty custom DNS fails without any mutation request',async()=>{const h=setup(route=>route.startsWith('/api/overrides?')?response({yaml:'',simple:simple()}):undefined);await load(h);h.get('overrideDNSMode').value='custom';h.get('overrideDNSMode').onchange();await h.context.saveOverride();assert.equal(h.requests.length,1);assert.equal(h.context.overrideDirty(),true);assert.match(h.get('overrideError').textContent,/至少一个/)});
test('OPT020 failed conversion keeps simple inputs and original YAML for retry',async()=>{const h=setup(route=>route.startsWith('/api/overrides?')?response({yaml:'',simple:simple()}):route==='/api/overrides/form'?fail('地址格式不支持'):undefined);await load(h);h.get('overrideDNSMode').value='custom';h.get('overrideDNSMode').onchange();h.get('overrideDNSServers').value='invalid-dns';h.get('overrideDNSServers').oninput();await h.context.saveOverride();assert.equal(h.get('overrideDNSServers').value,'invalid-dns');assert.equal(h.get('overrideYAML').value,'');assert.equal(h.context.overrideDirty(),true);assert.equal(h.requests.some(r=>r.route==='/api/overrides'),false)});
test('OPT020 late form conversion cannot overwrite newer advanced input',async()=>{const wait=deferred();const h=setup(route=>route.startsWith('/api/overrides?')?response({yaml:'',simple:simple()}):route==='/api/overrides/form'?wait.promise:undefined);await load(h);h.get('overrideLogLevel').value='info';h.get('overrideLogLevel').onchange();const pending=h.context.saveOverride();h.get('overrideYAML').value='log-level: error';h.get('overrideYAML').oninput();wait.resolve(response({yaml:'log-level: info',simple:simple({logLevel:'info'})}));await pending;assert.equal(h.get('overrideYAML').value,'log-level: error');assert.equal(h.requests.some(r=>r.route==='/api/overrides'),false);assert.equal(h.context.overrideDirty(),true)});
test('OPT020 raw advanced edit disables stale form until read-only synchronization',async()=>{const h=setup(route=>route.startsWith('/api/overrides?')?response({yaml:'',simple:simple()}):route==='/api/overrides/form'?response({yaml:'log-level: error',simple:simple({logLevel:'error'})}):undefined);await load(h);h.get('overrideYAML').value='log-level: error';h.get('overrideYAML').oninput();assert.equal(h.get('overrideLogLevel').disabled,true);await h.context.syncOverrideForm();assert.equal(h.get('overrideLogLevel').value,'error');assert.equal(h.get('overrideLogLevel').disabled,false);assert.equal(h.context.overrideDirty(),true);assert.equal(h.requests.some(r=>r.route==='/api/overrides'),false)});
test('OPT020 simple dirty values survive cancelled scope switch and beforeunload',async()=>{const h=setup(route=>route.startsWith('/api/overrides?')?response({yaml:'',simple:simple()}):undefined);await load(h,'profile');h.get('overrideLogLevel').value='debug';h.get('overrideLogLevel').onchange();h.get('overrideScope').value='global';const pending=h.context.changeOverrideSelection();h.answerDialog('取消');await pending;assert.equal(h.get('overrideScope').value,'profile');assert.equal(h.get('overrideLogLevel').value,'debug');let prevented=false;h.eventListeners.get('beforeunload')({preventDefault(){prevented=true}});assert.equal(prevented,true);assert.equal(h.requests.length,1)});
test('OPT020 preview converts pending simple edits but never saves them',async()=>{const h=setup(route=>route.startsWith('/api/overrides?')?response({yaml:'',simple:simple()}):route==='/api/overrides/form'?response({yaml:'log-level: info',simple:simple({logLevel:'info'})}):route==='/api/config/preview'?response({yaml:'log-level: info',validated:false}):undefined);await load(h);h.get('overrideLogLevel').value='info';h.get('overrideLogLevel').onchange();await h.context.previewOverride();assert.match(h.get('finalConfigPreview').value,/info/);assert.equal(h.context.overrideDirty(),true);assert.equal(h.requests.some(r=>r.route==='/api/overrides'),false)});
test('OPT020 deleted profile retains original draft and blocks save instead of mapping to remaining profile',async()=>{const a='a'.repeat(64),b='b'.repeat(64);const h=setup(route=>route.startsWith('/api/overrides?')?response({yaml:'',simple:simple()}):route==='/api/profiles'?response({profiles:[{id:b,name:'Remaining B'}],activeId:b}):undefined);await load(h,'profile',a);h.get('overrideLogLevel').value='debug';h.get('overrideLogLevel').onchange();await h.context.openOverrides();assert.equal(h.get('overrideProfile').value,a);assert.equal(h.get('overrideLogLevel').value,'debug');assert.equal(h.get('saveOverride').disabled,true);assert.equal(h.get('previewOverride').disabled,true);await h.context.saveOverride();assert.equal(h.requests.some(r=>r.route==='/api/overrides'||r.route==='/api/overrides/form'),false);h.get('overrideProfile').value=b;const pending=h.context.changeOverrideSelection();h.answerDialog('取消');await pending;assert.equal(h.get('overrideProfile').value,a);assert.equal(h.context.overrideDirty(),true)});
test('OPT020 manually mismatched selection cannot apply or preview another profile draft',async()=>{const h=setup(route=>route.startsWith('/api/overrides?')?response({yaml:'log-level: info',simple:simple({logLevel:'info'})}):undefined);await load(h,'profile');h.get('overrideProfile').value='b'.repeat(64);h.context.renderOverrideControls();assert.equal(h.get('saveOverride').disabled,true);await h.context.saveOverride();await h.context.previewOverride();assert.equal(h.requests.length,1)});
test('OPT020 delayed simple input during conversion is retained, not replaced by old result',async()=>{const wait=deferred();const h=setup(route=>route.startsWith('/api/overrides?')?response({yaml:'',simple:simple()}):route==='/api/overrides/form'?wait.promise:undefined);await load(h);h.get('overrideLogLevel').value='info';h.get('overrideLogLevel').onchange();const pending=h.context.saveOverride();h.get('overrideLogLevel').value='error';h.get('overrideLogLevel').onchange();wait.resolve(response({yaml:'log-level: info',simple:simple({logLevel:'info'})}));await pending;assert.equal(h.get('overrideLogLevel').value,'error');assert.equal(h.context.overrideDirty(),true);assert.equal(h.requests.some(r=>r.route==='/api/overrides'),false)});
test('OPT020 conversion compares raw simple inputs before their first delayed change event',async()=>{const wait=deferred();const h=setup(route=>route.startsWith('/api/overrides?')?response({yaml:'',simple:simple()}):route==='/api/overrides/form'?wait.promise:undefined);await load(h);h.get('overrideLogLevel').value='info';h.get('overrideLogLevel').onchange();const pending=h.context.saveOverride();h.get('overrideLogLevel').value='error';wait.resolve(response({yaml:'log-level: info',simple:simple({logLevel:'info'})}));await pending;assert.equal(h.get('overrideLogLevel').value,'error');assert.equal(h.context.overrideDirty(),true);assert.equal(h.requests.some(r=>r.route==='/api/overrides'),false)});
test('OPT020 late profile list response cannot disturb a newly loaded binding',async()=>{const wait=deferred();const h=setup(route=>route.startsWith('/api/overrides?')?response({yaml:'log-level: info',simple:simple({logLevel:'info'})}):route==='/api/profiles'?wait.promise:undefined);await load(h,'profile');const pending=h.context.openOverrides();h.get('overrideProfile').value='b'.repeat(64);await h.context.changeOverrideSelection();wait.resolve(response({profiles:[{id:'a'.repeat(64),name:'Old A'}],activeId:'a'.repeat(64)}));await pending;assert.equal(h.get('overrideProfile').value,'b'.repeat(64));assert.equal(h.run('JSON.parse(overrideKey).profileId'),'b'.repeat(64))});
test('OPT020 delayed final save preserves a new simple draft after committing the old snapshot',async()=>{const wait=deferred(),started=deferred();const h=setup(route=>{if(route==='/api/overrides'){started.resolve();return wait.promise}return route.startsWith('/api/overrides?')?response({yaml:'',simple:simple()}):route==='/api/overrides/form'?response({yaml:'log-level: info',simple:simple({logLevel:'info'})}):undefined});await load(h);h.get('overrideLogLevel').value='info';h.get('overrideLogLevel').onchange();const pending=h.context.saveOverride();await started.promise;h.get('overrideLogLevel').value='error';h.get('overrideLogLevel').onchange();wait.resolve(response({requiresReconnect:true}));await pending;assert.equal(h.get('overrideLogLevel').value,'error');assert.equal(h.context.overrideDirty(),true);assert.match(h.get('overrideStatus').textContent,/尚未保存/);assert.equal(h.run('overrideBase'),'log-level: info')});
test('OPT020 sync with no pending patch still records delayed first simple input as dirty',async()=>{const wait=deferred();const h=setup(route=>route.startsWith('/api/overrides?')?response({yaml:'log-level: info',simple:simple({logLevel:'info'})}):route==='/api/overrides/form'?wait.promise:undefined);await load(h);const pending=h.context.syncOverrideForm();h.get('overrideLogLevel').value='error';wait.resolve(response({yaml:'log-level: info',simple:simple({logLevel:'info'})}));await pending;assert.equal(h.get('overrideLogLevel').value,'error');assert.equal(h.context.overrideDirty(),true);assert.equal(h.run('overrideFormChanges.logLevel'),'error');assert.equal(h.requests.some(r=>r.route==='/api/overrides'),false)});

function restoreFixture030() {
 let level = 'warning', restoreFailed = false, readFailed = false;
 const h = setup((route, request) => {
  if (route.startsWith('/api/overrides?')) return readFailed ? fail('synthetic override read failure') : response({yaml:'log-level: ' + level, simple:simple({logLevel:level})});
  if (route === '/api/backup' && request.method === 'POST') {
   if (restoreFailed) return fail('synthetic backup failure');
   level = 'error'; return response({localRecoveryJournal:'synthetic-recovery'});
  }
  if (route === '/api/overrides/form') {
   const {logLevel} = JSON.parse(request.body);
   return response({yaml:'log-level: ' + logLevel, simple:simple({logLevel})});
  }
  if (route === '/api/overrides' && request.method === 'POST') {
   level = JSON.parse(request.body).yaml.split(': ')[1]; return response({});
  }
 });
 return {h, level:()=>level, failRestore:()=>{restoreFailed=true}, failRead:value=>{readFailed=value},
  writes:()=>h.requests.filter(r=>r.route==='/api/overrides'&&r.method==='POST'),
  restore:async()=>{await h.tabs[4].onclick();const pending=h.get('backupFile').onchange({target:{files:[{size:2,text:async()=>'{}'}]}});h.answerDialog('还原备份');await pending}};
}
for (const scope of ['global','profile']) {
 test('OPT030 ' + scope + ' clean override rereads restored YAML before saving', async () => {
  const f=restoreFixture030(),{h}=f;await load(h,scope);await h.tabs[2].onclick();
  assert.equal(h.get('overrideLogLevel').value,'warning');
  await f.restore();await h.tabs[2].onclick();
  assert.equal(h.get('overrideLogLevel').value,'error');
  assert.equal(h.get('overrideYAML').value,'log-level: error');
  await h.get('saveOverride').onclick();assert.equal(f.level(),'error');
 });
 test('OPT030 ' + scope + ' dirty override survives restore and requires explicit resolution', async () => {
  const f=restoreFixture030(),{h}=f;await load(h,scope);await h.tabs[2].onclick();
  const simpleDraft=scope==='global';
  const input=h.get(simpleDraft?'overrideLogLevel':'overrideYAML'),draft=simpleDraft?'debug':'log-level: debug';
  input.value=draft;if(simpleDraft)input.onchange();else input.oninput();
  await f.restore();await h.tabs[2].onclick();
  const save=h.get('saveOverride').onclick();h.answerDialog('取消');await save;
  assert.equal(f.level(),'error','without explicit consent, the restored server value must remain');
  assert.equal(f.writes().length,0);assert.equal(input.value,draft);
  assert.equal(h.get('overrideRestoreConflict').hidden,false);
  if(simpleDraft){
   const write=h.get('saveOverride').onclick();assert.match(h.get('uiDialogMessage').textContent,/还原/);h.answerDialog('覆盖并保存');await write;assert.equal(f.level(),'debug');
  }else{
   f.failRead(true);let reload=h.get('loadOverride').onclick();h.answerDialog('放弃并重新读取');await reload;
   assert.equal(h.context.overrideDirty(),true,'a failed read cannot discard the conflicting draft');
   assert.equal(h.get('overrideRestoreConflict').hidden,false);assert.equal(input.value,draft);
   f.failRead(false);reload=h.get('loadOverride').onclick();h.answerDialog('放弃并重新读取');await reload;assert.equal(input.value,'log-level: error');assert.equal(f.writes().length,0);
  }
  assert.equal(h.get('overrideRestoreConflict').hidden,true);
 });
}

test('OPT030 failed restore never invalidates a dirty override', async () => {
 const f=restoreFixture030(),{h}=f;await load(h);await h.tabs[2].onclick();
 h.get('overrideLogLevel').value='debug';h.get('overrideLogLevel').onchange();
 f.failRestore();await f.restore();await h.tabs[2].onclick();
 assert.equal(h.context.overrideDirty(),true);assert.equal(h.get('overrideLogLevel').value,'debug');
 const save=h.get('saveOverride').onclick();assert.equal(h.get('uiDialog').open,false,'a failed restore must not require conflict confirmation');await save;assert.equal(f.level(),'debug');
});

const autoPorts025=()=>Object.fromEntries(['proxy','backend','panel','web'].map(field=>[field,{mode:'auto',port:0}]));
function unload025(h){let prevented=false;const event={preventDefault(){prevented=true}};h.eventListeners.get('beforeunload')(event);return prevented}
test('OPT026 runtime settings only warn for changed values or pending save',()=>{const h=setup();assert.equal(unload025(h),false);h.context.applySettings({ports:autoPorts025(),connectionPolicy:policy});h.get('connectionMaxRetries').onfocus();assert.equal(unload025(h),false);h.get('connectionMaxRetries').value='5';h.get('connectionMaxRetries').oninput();assert.equal(unload025(h),true);h.get('connectionMaxRetries').value='3';h.get('connectionMaxRetries').oninput();assert.equal(unload025(h),false);h.get('proxyPortMode').value='fixed';h.get('proxyPortMode').onchange();assert.equal(unload025(h),true);h.get('proxyPortMode').value='auto';h.get('proxyPortMode').onchange();assert.equal(unload025(h),false);h.run('settingsBusy=true');assert.equal(unload025(h),true)});
test('OPT026 external settings event cannot erase dirty form baseline',()=>{const h=setup();h.context.applySettings({connectionPolicy:policy});h.get('connectionMaxRetries').value='5';h.get('connectionMaxRetries').oninput();h.context.applySettings({connectionPolicy:{...policy,maxRetries:5}},true);assert.equal(h.get('connectionMaxRetries').value,'5');assert.equal(unload025(h),true)});
const flush025=()=>new Promise(resolve=>setImmediate(resolve));
const coreLogURL='/api/core-logs', launcherLogURL='/api/logs?format=text';
const coreFixtureFile='mihomo-2026-12-11_00-30-05.log', launcherFixtureFile='launcher-2026-12-11_00-30-00.log';
const coreLogResponse=(text,file=coreFixtureFile)=>response({text,file});
function logFixture025(handler=()=>undefined){return setup((route,request)=>{
  const result=handler(route,request);if(result!==undefined)return result;
  if(route===coreLogURL)return coreLogResponse('synthetic core log');
  if(route===launcherLogURL)return response({text:'00:30:00.200  INFO   synthetic launcher log\r\n',file:launcherFixtureFile});
})}
function openLogView(h){h.context.showView('maintenanceView');h.get('logsDetails').open=true;return h.context.pollVisibleLogs()}
function chooseLogSource(h,value){return h.get('logSourceToggle').listeners.get('change')({target:{value}})}
test('OPT027 startup registers only the visible logs poller',()=>{const source=require('node:fs').readFileSync(require('node:path').join(__dirname,'../cmd/mihomolite/single-file.html'),'utf8');assert.match(source,/setInterval\(pollVisibleLogs,2000\)/);assert.doesNotMatch(source,/setInterval\(load(?:Core)?Logs,/)});
test('OPT027 closed logs, non-maintenance and hidden tabs make no log requests',async()=>{
  const h=logFixture025();await h.context.pollVisibleLogs();h.context.showView('maintenanceView');await flush025();assert.equal(h.requests.length,0);
  h.get('logsDetails').open=true;h.context.document.hidden=true;await h.context.pollVisibleLogs();assert.equal(h.requests.length,0);
  h.context.document.hidden=false;h.context.showView('connectionView');await h.context.pollVisibleLogs();assert.equal(h.requests.length,0);
});
test('OPT043 and OPT048 switch viewport and basename together and read only the active source',async()=>{
  const h=logFixture025(), file=h.get('activeLogFile'), vp=h.get('logViewport');
  await openLogView(h);assert.equal(file.title,coreFixtureFile);assert.match(vp.textContent,/synthetic core/);
  assert.deepEqual(h.requests.map(r=>r.route),['/api/rules',coreLogURL]);
  await chooseLogSource(h,'launcher');assert.equal(file.title,launcherFixtureFile);assert.match(vp.textContent,/synthetic launcher/);
  assert.doesNotMatch(vp.textContent,/synthetic core/);assert.equal(h.get('logSourceLauncher').checked,true);
  h.documentListeners.get('visibilitychange')();await flush025();
  assert.equal(h.requests.filter(r=>r.route===launcherLogURL).length,2);assert.equal(h.requests.filter(r=>r.route===coreLogURL).length,1);
  const switched=chooseLogSource(h,'core');assert.equal(file.title,coreFixtureFile);assert.match(vp.textContent,/synthetic core/);await switched;
});
test('OPT027 slow logs do not overlap and late hidden response cannot repaint',async()=>{
  const wait=deferred();const h=logFixture025(route=>route===coreLogURL?wait.promise:undefined);
  const pending=openLogView(h);await flush025();assert.deepEqual(h.requests.map(r=>r.route),['/api/rules',coreLogURL]);
  await h.context.pollVisibleLogs();assert.equal(h.requests.length,2);h.context.showView('connectionView');
  wait.resolve(coreLogResponse('late synthetic log'));await pending;assert.equal(h.get('logViewport').textContent,'');
  h.context.showView('maintenanceView');await flush025();assert.match(h.get('logViewport').textContent,/late synthetic/);
});
test('OPT027 unchanged text skips DOM work and rule changes invalidate highlight cache',async()=>{
  const h=logFixture025(), vp=h.get('logViewport');await openLogView(h);const child=vp.firstChild;
  await h.context.pollVisibleLogs();assert.equal(vp.firstChild,child);
  h.run("coreLogRules=[{type:'DOMAIN',value:'synthetic',enabled:true,policy:'DIRECT'}]");
  await h.context.pollVisibleLogs();assert.notEqual(vp.firstChild,child);assert.ok(vp.querySelector('.core-log-hit'));
});
test('OPT027 preserves reader position, follows the bottom and resets on a new session',async()=>{
  let text='synthetic first',file=coreFixtureFile;
  const h=logFixture025(route=>route===coreLogURL?coreLogResponse(text,file):undefined), vp=h.get('logViewport');
  vp.scrollHeight=900;vp.clientHeight=100;await openLogView(h);vp.scrollTop=120;
  text='synthetic first and second';await h.context.pollVisibleLogs();assert.equal(vp.scrollTop,120);
  vp.scrollTop=800;text+=' and third';await h.context.pollVisibleLogs();assert.equal(vp.scrollTop,900);
  vp.scrollTop=120;file='mihomo-2026-12-11_00-30-06.log';await h.context.pollVisibleLogs();assert.equal(vp.scrollTop,900);
});
for(const source of ['core','launcher'])test('OPT044 pause, filter and exact copy freeze the '+source+' snapshot and resume immediately',async()=>{
  const route=source==='core'?coreLogURL:launcherLogURL, delayed=deferred(), raw='00:30:00.000  ERROR  synthetic warning\r\n\r\n00:30:00.100  INFO   synthetic normal\r\n';
  let reads=0;
  const h=logFixture025(path=>path!==route?undefined: (++reads===1?coreLogResponse(raw):reads===2?delayed.promise:coreLogResponse('00:30:01.000  ERROR  current synthetic snapshot')));
  const pause=h.get('logPauseBtn'), filter=h.get('logSearch'), vp=h.get('logViewport'), copy=h.get('logCopyBtn');
  await openLogView(h);if(source==='launcher')await chooseLogSource(h,source);
  const late=h.context.pollVisibleLogs();await flush025();pause.onclick();
  assert.equal(pause.textContent,'恢复刷新');assert.match(h.get('activeLogStatus').textContent,/已暂停/);
  await h.context.pollVisibleLogs();assert.equal(reads,2);
  filter.value=' NO MATCH ';filter.oninput();assert.match(vp.textContent,/没有匹配/);
  filter.value=' ERROR ';filter.oninput();assert.match(vp.textContent,/synthetic warning/);assert.doesNotMatch(vp.textContent,/synthetic normal/);
  const copies=[];h.context.navigator={clipboard:{writeText:async text=>{copies.push(text)}}};
  assert.equal(copy.disabled,false);assert.equal(await copy.onclick(),true);assert.deepEqual(copies,[raw]);
  h.get('logRawToggle').onclick();assert.equal(vp.querySelector('.log-raw').textContent,raw);assert.equal(filter.disabled,true);
  h.get('logRawToggle').onclick();assert.equal(filter.disabled,false);assert.doesNotMatch(vp.textContent,/synthetic normal/);
  await pause.onclick();assert.equal(pause.textContent,'暂停刷新');assert.equal(reads,3);
  delayed.resolve(coreLogResponse('00:30:02.000  ERROR  stale synthetic snapshot'));await late;
  assert.match(vp.textContent,/current synthetic/);assert.doesNotMatch(vp.textContent,/stale synthetic/);
});
test('OPT027 HTTP log error or malformed result retains the previous snapshot and filename',async()=>{
  let reply;const h=logFixture025(route=>route===coreLogURL?reply:undefined), status=h.get('activeLogStatus');await openLogView(h);
  for(const failure of [fail('synthetic error'),response({text:'wrong shape'})]){
    reply=failure;await h.context.pollVisibleLogs();assert.match(h.get('logViewport').textContent,/synthetic core/);
    assert.equal(h.get('activeLogFile').title,coreFixtureFile);assert.match(status.textContent,/无法读取/);
  }
  reply=undefined;await h.context.pollVisibleLogs();assert.equal(status.textContent,'');
});
test('OPT027 service loss is visible without inventing proxy recovery and SSE restores controls',()=>{const h=logFixture025();h.emit({running:true,proxyEnabled:true,canDisconnect:true,version:'synthetic'});h.eventSource.onerror();h.eventSource.onerror();assert.equal(h.run('state.running'),true);assert.equal(h.run('state.proxyEnabled'),true);assert.equal(h.get('serviceStatus').hidden,false);assert.match(h.get('statusText').textContent,/待确认/);assert.equal(h.get('toggle').disabled,true);assert.equal([...h.timers.values()].filter(timer=>timer.delay===1000).length,1);h.emit({running:true,proxyEnabled:true,canDisconnect:true});assert.equal(h.get('serviceStatus').hidden,true);assert.equal(h.get('statusText').textContent,'系统代理已开启');assert.equal(h.get('toggle').disabled,false)});
test('OPT027 late state failure cannot override a newer healthy SSE',async()=>{const wait=deferred();const h=logFixture025(route=>route==='/api/state'?wait.promise:undefined);const pending=h.context.refreshState();h.emit({running:true,proxyEnabled:true,canDisconnect:true});wait.resolve(fail('synthetic disconnected'));await pending;assert.equal(h.get('serviceStatus').hidden,true);assert.equal(h.get('statusText').textContent,'系统代理已开启')});
test('OPT027 latest state failure marks uncertainty and successful probe clears it',async()=>{let failed=true;const h=logFixture025(route=>route==='/api/state'?(failed?fail('synthetic unreachable'):response({...h.server.state,running:false})):undefined);await h.context.refreshState();assert.equal(h.get('serviceStatus').hidden,false);failed=false;await h.context.refreshState();assert.equal(h.get('serviceStatus').hidden,true)});

test('OPT026 save failure retains leave warning and retry success resets only the saved form',async()=>{let failSave=true,saved=autoPorts025();const h=setup((route,request)=>{if(route==='/api/settings'){if(request.method==='PUT'){if(failSave)return fail('synthetic settings failure');saved=JSON.parse(request.body).ports||saved}return response({ports:saved,connectionPolicy:policy})}});h.context.applySettings({ports:saved,connectionPolicy:policy});h.get('webPortMode').value='fixed';h.get('webPortMode').onchange();h.get('webPort').value='23456';h.get('webPort').oninput();h.get('connectionMaxRetries').value='5';h.get('connectionMaxRetries').oninput();await h.get('savePortSettings').onclick();assert.equal(unload025(h),true);assert.equal(h.get('webPort').value,'23456');failSave=false;await h.get('savePortSettings').onclick();assert.equal(h.run('portsDirty'),false);assert.equal(unload025(h),true,'unrelated policy edit stays dirty');h.get('connectionMaxRetries').value='3';h.get('connectionMaxRetries').oninput();assert.equal(unload025(h),false)});
test('OPT026 a pending settings PUT participates in actual beforeunload handler',async()=>{const wait=deferred();const h=setup((route,request)=>route==='/api/settings'&&request.method==='PUT'?wait.promise:undefined);h.context.applySettings({connectionPolicy:policy});h.get('startupConnect').checked=true;h.get('startupConnect').oninput();const pending=h.get('saveConnectionPolicy').onclick();assert.equal(unload025(h),true);wait.resolve(response({connectionPolicy:{...policy,startupConnect:true}}));await pending;assert.equal(unload025(h),false)});
test('OPT026 focusing and blurring untouched policy does not keep its form locked',()=>{const h=setup();h.context.applySettings({connectionPolicy:policy});h.get('connectionMaxRetries').onfocus();assert.equal(unload025(h),false);h.get('connectionMaxRetries').onblur();h.context.applySettings({connectionPolicy:{...policy,maxRetries:4}},true);assert.equal(h.get('connectionMaxRetries').value,'4');assert.equal(unload025(h),false)});
test('OPT027 hide and return cannot accept a response started before hiding',async()=>{
  const wait=deferred(), vpID='logViewport';let reads=0;
  const h=logFixture025(route=>route===coreLogURL?(++reads===1?wait.promise:coreLogResponse('current synthetic log')):undefined);
  const pending=openLogView(h);await flush025();assert.deepEqual(h.requests.map(r=>r.route),['/api/rules',coreLogURL]);
  h.context.document.hidden=true;h.documentListeners.get('visibilitychange')();
  h.context.document.hidden=false;h.documentListeners.get('visibilitychange')();
  wait.resolve(coreLogResponse('stale synthetic log'));await pending;await flush025();
  assert.doesNotMatch(h.get(vpID).textContent,/stale/);assert.match(h.get(vpID).textContent,/current/);
});
test('OPT027 a closed and reopened log invalidates the old in-flight read',async()=>{
  const old=deferred();let reads=0;
  const h=logFixture025(route=>route===coreLogURL?(++reads===1?old.promise:coreLogResponse('reopened synthetic fresh log')):undefined);
  const details=h.get('logsDetails'),toggle=details.listeners.get('toggle'),vp=h.get('logViewport');
  const pending=openLogView(h);await flush025();assert.deepEqual(h.requests.map(r=>r.route),['/api/rules',coreLogURL]);
  details.open=false;toggle();details.open=true;await toggle();
  assert.equal(reads,2);assert.match(vp.textContent,/reopened synthetic fresh/);
  old.resolve(coreLogResponse('closed synthetic old log'));await pending;
  assert.match(vp.textContent,/reopened synthetic fresh/);assert.doesNotMatch(vp.textContent,/closed synthetic old/);
});
test('OPT048 switching sources discards stale replies even when switching back',async()=>{
  const old=deferred();let coreReads=0;
  const h=logFixture025(route=>route===coreLogURL?(++coreReads===1?old.promise:coreLogResponse('new core text')):undefined);
  const pending=openLogView(h);await flush025();await chooseLogSource(h,'launcher');await chooseLogSource(h,'core');
  old.resolve(coreLogResponse('stale core text','stale.log'));await pending;
  assert.equal(h.get('activeLogFile').title,coreFixtureFile);assert.match(h.get('logViewport').textContent,/new core text/);
  assert.doesNotMatch(h.get('logViewport').textContent,/stale/);
});
test('OPT048 honors real severities across aligned, native and legacy input and highlights routes safely',async()=>{
  const raw=[
    '00:30:05.001  INFO   [TCP] 192.0.2.4:50123(client (x86).exe) --> example.invalid:443 match DomainSuffix(example.invalid) using DIRECT',
    'time="2026-12-11T00:30:07.456789+08:00" level=warning msg="[UDP] 192.0.2.4:123 --> reject.invalid:53 match Match using Block[REJECT]"',
    'time="2026-12-11T00:30:09Z" level=info msg="[TCP] 192.0.2.4:564 --> example.invalid:443 match Match using Proxy[MyDIRECT]"',
    '00:30:10.000  FATAL  diagnostic <img src=x>',
    'panic: literal raw stack',
  ].join('\r\n')+'\r\n';
  const oldLauncher='time=2026-12-11T00:34:00.111-05:00 level=INFO msg="停止已完成" pid=42\n00:34:01 出现异常\n';
  const h=logFixture025(route=>route===coreLogURL?coreLogResponse(raw):route===launcherLogURL?response({text:oldLauncher,file:launcherFixtureFile}):undefined),vp=h.get('logViewport');
  await openLogView(h);
  assert.deepEqual(vp.querySelectorAll('.log-time').map(e=>e.title),['00:30:05.001','2026-12-11T00:30:07.456789+08:00','2026-12-11T00:30:09Z','00:30:10.000']);
  const policies=vp.querySelectorAll('.log-policy');
  assert.deepEqual(policies.map(e=>e.className),['log-policy direct','log-policy reject','log-policy proxy']);
  assert.equal(vp.querySelector('.log-proc').textContent,'(client (x86).exe)');
  assert.match(vp.querySelector('.log-verbatim').textContent,/literal raw stack/);assert.equal(vp.querySelector('img'),null);
  h.get('logLevelWarn').click();assert.equal(h.get('logLevelWarn')['aria-pressed'],'true');assert.match(vp.textContent,/reject\.invalid/);assert.doesNotMatch(vp.textContent,/MyDIRECT/);
  h.get('logLevelError').click();assert.match(vp.textContent,/FATAL.*<img src=x>/);assert.doesNotMatch(vp.textContent,/literal raw stack/);
  await chooseLogSource(h,'launcher');assert.match(vp.textContent,/出现异常/);assert.doesNotMatch(vp.textContent,/停止已完成/);
  h.get('logLevelInfo').click();assert.match(vp.textContent,/INFO.*停止已完成 \| pid=42/);assert.doesNotMatch(vp.textContent,/出现异常/);
});
test('OPT048 folds only consecutive provider starts of at least three and expands keyword matches',async()=>{
  const line=(name,i)=>`00:30:05.00${i}  INFO   Start initial compatible provider ${name}`;
  let text=[line('alpha',1),line('beta',2),line('gamma',3),'00:30:06.000  WARN   boundary',line('delta',4),line('epsilon',5)].join('\n')+'\n';
  const h=logFixture025(route=>route===coreLogURL?coreLogResponse(text):undefined),vp=h.get('logViewport'),search=h.get('logSearch');
  await openLogView(h);
  let folds=vp.querySelectorAll('.log-fold');assert.equal(folds.length,1);assert.match(folds[0].firstChild.textContent,/3 个/);assert.equal(folds[0].open,false);
  folds[0].open=true;folds[0].listeners.get('toggle')();text+='00:30:07.000  INFO   one more\n';await h.context.pollVisibleLogs();
  assert.equal(vp.querySelector('.log-fold').open,true);
  search.value='  GAMMA  ';search.oninput();assert.equal(vp.querySelector('.log-fold'),null);assert.match(vp.textContent,/provider gamma/);assert.doesNotMatch(vp.textContent,/provider alpha/);
  search.value='';search.oninput();assert.equal(vp.querySelector('.log-fold').open,true);
  h.get('logLevelInfo').click();folds=vp.querySelectorAll('.log-fold');assert.equal(folds.length,1);assert.match(folds[0].firstChild.textContent,/3 个/);
});
test('OPT027 malformed successful state response cannot clear uncertainty',async()=>{const h=logFixture025(route=>route==='/api/state'?response({}):undefined);h.emit({running:true,proxyEnabled:true,canDisconnect:true});h.eventSource.onerror();await h.context.refreshState();assert.equal(h.get('serviceStatus').hidden,false);assert.equal(h.run('state.running'),true);assert.match(h.get('statusText').textContent,/待确认/)});
