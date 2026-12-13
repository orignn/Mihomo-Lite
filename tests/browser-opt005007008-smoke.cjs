'use strict';
const assert=require('node:assert/strict');
const fs=require('node:fs');
const crypto=require('node:crypto');
const referenceSHA256='5db2a7e1f559b96b5e8ff2cbe4179541b05818d56f7fafda513af9baad49c5dd';
const path=require('node:path');
const {spawn}=require('node:child_process');
const {setTimeout:delay}=require('node:timers/promises');
const gate='MIHOMOLITE_TEST_OPT005007008_BROWSER';
const fixtureHeader='X-Mihomo-Draft-Browser-Fixture';
const result={checks:[],failures:[],images:[],dialogs:[],requests:[],scope:'Real isolated Edge OPT044 native segmented controls and SIMULATED homepage DOM states, plus existing OPT021/019/020/005/007/008 regressions with synthetic local APIs; shape-only validator; SIMULATED component network responses; policy-only saves, no subscription download, real update/install/proxy'};
const beforeUnloadChoices=[];
const record=name=>result.checks.push(name);
async function eventually(check,description,timeout=10000){const deadline=Date.now()+timeout;while(Date.now()<deadline){const value=await check();if(value)return value;await delay(40)}throw new Error('Timed out: '+description)}
class CDP{
 constructor(socket){this.socket=socket;this.next=0;this.pending=new Map();this.handlers=new Map();socket.addEventListener('message',event=>{const message=JSON.parse(String(event.data));if(message.id){const item=this.pending.get(message.id);if(!item)return;this.pending.delete(message.id);clearTimeout(item.timer);message.error?item.reject(Object.assign(new Error(item.method+' rejected: '+message.error.message),{cdpCode:message.error.code})):item.resolve(message.result);return}const handler=this.handlers.get(message.method);if(handler)Promise.resolve(handler(message)).catch(error=>{if(!this.closing)result.failures.push(error.message)})});socket.addEventListener('close',()=>{for(const item of this.pending.values()){clearTimeout(item.timer);item.reject(new Error('Owned browser disconnected'))}this.pending.clear()})}
 send(method,params={},sessionId){const id=++this.next;return new Promise((resolve,reject)=>{const timer=setTimeout(()=>{this.pending.delete(id);reject(new Error('CDP timed out: '+method))},8000);this.pending.set(id,{resolve,reject,timer,method});this.socket.send(JSON.stringify({id,method,params,sessionId}))})}
}
class Page{
 constructor(cdp,session,targetId){this.cdp=cdp;this.session=session;this.targetId=targetId;cdp.activeTargetId=null}
 send(method,params){return this.cdp.send(method,params,this.session)}
 async eval(fn,...args){if(this.targetId&&this.cdp.activeTargetId!==this.targetId){await this.cdp.send('Target.activateTarget',{targetId:this.targetId});await this.send('Page.bringToFront');this.cdp.activeTargetId=this.targetId}const response=await this.send('Runtime.evaluate',{expression:'('+fn.toString()+')(...'+JSON.stringify(args)+')',returnByValue:true,awaitPromise:true});if(response.exceptionDetails)throw new Error(response.result.description||response.exceptionDetails.text);return response.result.value}
 text(selector){return this.eval(selector=>document.querySelector(selector)?.textContent||'',selector)}
 value(selector){return this.eval(selector=>document.querySelector(selector)?.value??null,selector)}
 async click(selector,text=null){
  const pageTab=selector.includes('[data-view=');
  const hitTest=(selector,text,diagnose=false)=>{
   const element=[...document.querySelectorAll(selector)].find(el=>(text===null||el.textContent.trim()===text)&&!el.disabled&&el.getClientRects().length);
   if(!element)return null;
   const rect=element.getBoundingClientRect(),x=(Math.max(0,rect.left)+Math.min(innerWidth,rect.right))/2,y=(Math.max(0,rect.top)+Math.min(innerHeight,rect.bottom))/2;
   const target=document.elementFromPoint(x,y);
   if(diagnose)return {top:rect.top,bottom:rect.bottom,left:rect.left,right:rect.right,hit:target?.tagName,id:target?.id,scrollY};
   if(element.contains(target))return {x,y};
   if(element.closest('.topbar'))scrollTo({top:0,behavior:'instant'});else element.scrollIntoView({block:'center',inline:'nearest',behavior:'instant'});
   return null;
  };
  const point=await eventually(async()=>{
   // A clipped screenshot can briefly resize the viewport and close a narrow menu.
   if(pageTab&&await this.eval(()=>matchMedia('(max-width:820px)').matches&&!document.querySelector('#mainTabs').getClientRects().length))await this.click('#pagePickerToggle');
   return this.eval(hitTest,selector,text);
  },'clickable '+selector).catch(async error=>{throw new Error(error.message+' '+JSON.stringify(await this.eval(hitTest,selector,text,true)))});
  await this.send('Input.dispatchMouseEvent',{type:'mousePressed',...point,button:'left',clickCount:1});await this.send('Input.dispatchMouseEvent',{type:'mouseReleased',...point,button:'left',clickCount:1});
 }
 async fill(selector,value){await this.click(selector);const key={key:'a',code:'KeyA',windowsVirtualKeyCode:65,modifiers:2};await this.send('Input.dispatchKeyEvent',{type:'rawKeyDown',...key});await this.send('Input.dispatchKeyEvent',{type:'keyUp',...key});await this.send('Input.insertText',{text:value});assert.equal(await this.value(selector),value)}
 async screenshot(selector,name,viewport=false){const clip=await this.eval(async(selector,viewport)=>{const el=document.querySelector(selector);el.scrollIntoView({block:viewport?'start':'center',behavior:'instant'});if(viewport)scrollTo(0,0);await new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve)));const r=el.getBoundingClientRect();return{x:r.left+scrollX,y:r.top+scrollY,width:r.width,height:r.height,scale:1}},selector,viewport);const image=await this.send('Page.captureScreenshot',{format:'png',...(viewport?{captureBeyondViewport:false}:{clip,captureBeyondViewport:true})});const file=path.join(process.cwd(),name);fs.writeFileSync(file,Buffer.from(image.data,'base64'),{flag:'wx'});result.images.push(file)}
}
async function readFixture(){assert.ok(process.env[gate]==='1'||process.env.MIHOMOLITE_TEST_FOCUSED_ACCEPTANCE==='1'||process.env.MIHOMOLITE_TEST_SESSION_LOG_BROWSER==='1','explicit isolated browser gate is required');let input='';for await(const chunk of process.stdin){input+=chunk;if(input.length>1<<20)throw new Error('Oversized fixture manifest')}const fixture=JSON.parse(input);const origin=new URL(fixture.url);assert.equal(origin.hostname,'127.0.0.1');assert.equal(origin.protocol,'http:');assert.ok(origin.port&&origin.port!=='17653');assert.match(fixture.token,/^[a-f0-9]{64}$/);assert.ok(path.isAbsolute(fixture.edge));assert.match(path.basename(fixture.edge),/^msedge[.]exe$/i);return fixture}
async function openCDP(profile){const address=await eventually(()=>{try{const [port,socket]=fs.readFileSync(path.join(profile,'DevToolsActivePort'),'utf8').trim().split(/\r?\n/);return /^\d{1,5}$/.test(port)&&Number(port)>0&&Number(port)<65536&&/^\/devtools\/browser\/[a-f0-9-]+$/i.test(socket)?'ws://127.0.0.1:'+port+socket:null}catch(error){if(!['ENOENT','EBUSY'].includes(error.code))throw error;return null}},'owned Edge debugging endpoint');const socket=new WebSocket(address);await new Promise((resolve,reject)=>{const timer=setTimeout(()=>reject(new Error('Owned browser socket timeout')),8000);socket.addEventListener('open',()=>{clearTimeout(timer);resolve()},{once:true});socket.addEventListener('error',()=>{clearTimeout(timer);reject(new Error('Owned browser socket failed'))},{once:true})});return new CDP(socket)}

// Every request is scoped to the nonce-authenticated ephemeral fixture. Never
// navigate to a real subscription, component service, daily launcher or panel.
async function attach(cdp,fixture){
 const {targetId}=await cdp.send('Target.createTarget',{url:'about:blank'});
 const {sessionId}=await cdp.send('Target.attachToTarget',{targetId,flatten:true});
 const page=new Page(cdp,sessionId,targetId);
 const abortedNetworkIds=new Set();result.cancelledInterceptions=[];
 cdp.handlers.set('Network.loadingFailed',({params})=>{if(params.canceled||params.errorText==='net::ERR_ABORTED')abortedNetworkIds.add(params.requestId)});
 cdp.handlers.set('Fetch.requestPaused',async({params,sessionId})=>{
  const url=new URL(params.request.url);
  if(url.origin===fixture.url&&url.protocol==='http:'){
   const entry={method:params.request.method,path:url.pathname};if(url.pathname==='/api/profiles'&&params.request.method==='POST'){try{entry.action=JSON.parse(params.request.postData||'{}').action}catch{entry.action='invalid'}}result.requests.push(entry);
   try{await cdp.send('Fetch.continueRequest',{requestId:params.requestId},sessionId)}catch(error){if(error.cdpCode===-32602&&/Invalid (?:InterceptionId|interceptionId|requestId)/i.test(error.message)&&(page.reloading||abortedNetworkIds.has(params.networkId))){result.cancelledInterceptions.push({path:url.pathname,reason:'owned navigation cancelled interception'})}else throw error}
  }else{await cdp.send('Fetch.failRequest',{requestId:params.requestId,errorReason:'BlockedByClient'},sessionId);result.failures.push('Browser attempted a non-fixture origin')}
 });
 cdp.handlers.set('Runtime.exceptionThrown',()=>result.failures.push('Unexpected page script exception'));
 cdp.handlers.set('Page.javascriptDialogOpening',async({params,sessionId})=>{
  const beforeUnload=params.type==='beforeunload';
  if(!beforeUnload)result.failures.push('Unexpected native page dialog: '+params.type);
  const accept=beforeUnload&&(beforeUnloadChoices.shift()??true);
  result.dialogs.push({type:params.type,accepted:accept,message:params.message});
  try{await cdp.send('Page.handleJavaScriptDialog',{accept},sessionId)}catch(error){if(error.cdpCode!==-32000)throw error}
 });
 for(const method of ['Runtime.enable','Page.enable','Network.enable','Fetch.enable'])await page.send(method);
 await page.send('Network.setExtraHTTPHeaders',{headers:{[fixtureHeader]:fixture.token}});
 await page.send('Emulation.setDeviceMetricsOverride',{width:1200,height:1050,deviceScaleFactor:1,mobile:false});
 await page.send('Page.navigate',{url:fixture.url+'/'});
 await eventually(async()=>await page.text('#version')==='v'+fixture.version,'embedded version');
 await eventually(async()=>(await page.text('#profileList')).includes(fixture.profiles[0].name),'loaded synthetic profiles');
 return page;
}
async function request(fixture,route,body,method){
 const url=new URL(route,fixture.url);assert.equal(url.origin,fixture.url);
 const response=await fetch(url,{method:method||(body===undefined?'GET':'POST'),headers:{[fixtureHeader]:fixture.token,'X-Mihomo-Lite':'1','Content-Type':'application/json'},...(body===undefined?{}:{body:JSON.stringify(body)}),redirect:'error',signal:AbortSignal.timeout(6000)});
 return {status:response.status,body:await response.json()};
}
async function api(fixture,route,body,method){const response=await request(fixture,route,body,method);assert.equal(response.status,200,'fixture API rejected '+route+': '+(response.body.error||response.status));return response.body}
async function choose(page,selector,value){await eventually(()=>enabled(page,selector),'selection ready '+selector);assert.equal(await visible(page,selector),true,'select must be visible '+selector);await page.eval((selector,value)=>{const e=document.querySelector(selector);e.value=value;e.dispatchEvent(new Event('change',{bubbles:true}))},selector,value)}
const visible=(page,selector)=>page.eval(selector=>{const element=document.querySelector(selector);if(!element||!element.checkVisibility({checkVisibilityCSS:true}))return false;for(let parent=element.parentElement;parent;parent=parent.parentElement)if(parent.tagName==='DETAILS'&&!parent.open&&!parent.querySelector(':scope > summary')?.contains(element))return false;return !!element.getClientRects().length},selector);
const detailsOpen=(page,selector)=>page.eval(selector=>document.querySelector(selector).open,selector);
async function setDetails(page,selector,open){if(await detailsOpen(page,selector)!==open)await page.click(selector+' > summary');try{await eventually(async()=>await detailsOpen(page,selector)===open,'real summary toggle '+selector)}catch(error){const context=await page.eval(selector=>{const details=document.querySelector(selector),summary=details.querySelector(':scope > summary'),rect=summary.getBoundingClientRect();return{open:details.open,scrollY,summary:{top:rect.top,bottom:rect.bottom,left:rect.left,right:rect.right},active:document.activeElement?.id,hit:document.elementFromPoint((rect.left+rect.right)/2,(rect.top+rect.bottom)/2)?.id}},selector);throw new Error(error.message+' '+JSON.stringify(context))}}
async function assertNoOverflow(page){assert.equal(await page.eval(()=>document.documentElement.scrollWidth<=innerWidth),true,'horizontal overflow at 412px')}
const checked=(page,selector)=>page.eval(selector=>document.querySelector(selector).checked,selector);
const enabled=(page,selector)=>page.eval(selector=>!document.querySelector(selector).disabled,selector);
const componentButton=(component,action)=>'#componentList button[data-component="'+component+'"][data-action="'+action+'"]';
const componentCard=component=>'#componentList .profile-card:has(button[data-component="'+component+'"])';
async function waitSettings(page){
 await eventually(()=>page.eval(()=>document.querySelector('#settingsView').classList.contains('active')&&!!confirmedSettings.connectionPolicy&&!document.querySelector('#saveConnectionPolicy').disabled),'confirmed settings on the visible settings view');
}
async function openSettings(page){
 await page.click('.tab[data-view="settingsView"]');
 await waitSettings(page);
}
async function chooseUIConfirm(page,title,button,subject){
 await eventually(()=>visible(page,'#uiDialog[open]'),'confirmation: '+title);
 assert.equal(await page.text('#uiDialogTitle'),title);
 if(subject)assert.ok((await page.text('#uiDialogMessage')).includes(subject),'confirmation identifies '+subject);
 await page.click('#uiDialog[open] #uiDialogActions button',button);
 await eventually(async()=>!await visible(page,'#uiDialog[open]'),'dismissed confirmation: '+title);
}
async function reload(page){
 const {timeOrigin,view}=await page.eval(()=>({timeOrigin:performance.timeOrigin,view:document.querySelector('.view.active').id}));
 page.reloading=true;
 try{
  await page.send('Page.reload',{ignoreCache:true});
  await eventually(()=>page.eval(timeOrigin=>performance.timeOrigin!==timeOrigin&&document.readyState==='complete',timeOrigin),'new document after reload');
  assert.equal(await page.eval(()=>document.querySelector('.view.active')?.id),view,'reload preserves the active management view');
  assert.equal(await page.eval(()=>location.hash),'#'+view,'reload preserves the management view hash');
  if(view==='settingsView')await waitSettings(page);
 }finally{page.reloading=false}
}
async function cleanToast(page){await eventually(async()=>await page.eval(()=>!document.querySelector('#toast').classList.contains('show')),'toast cleared')}
async function assertIdle(fixture){const state=await api(fixture,'/api/state');assert.equal(state.running,false);assert.equal(state.proxyEnabled,false);assert.equal(state.connectionRetry?.active,false)}
async function overridesSmoke(page,fixture){
 const [alpha,beta]=fixture.profiles;
 const savedGlobal='log-level: warning\ndns:\n  nameserver: [192.0.2.53]\n'.replaceAll('\\n','\n');
 const savedAlpha='log-level: error\ndns:\n  nameserver: [192.0.2.54]\n'.replaceAll('\\n','\n');
 const savedBeta='log-level: info\n'.replaceAll('\\n','\n');
 await page.click('.tab[data-view="overridesView"]');
 await eventually(()=>enabled(page,'#saveOverride'),'global override GET; error='+await page.text('#overrideError'));
 assert.equal(await page.value('#overrideYAML'),'');
 assert.equal(await page.value('#overrideScope'),'global');
 assert.equal(await detailsOpen(page,'#overrideAdvanced'),false);assert.equal(await detailsOpen(page,'#overridePreview'),false);
 record('OPT005 global layer is independently read as empty, with a selected preview target');
 await setDetails(page,'#overrideAdvanced',true);
 await page.fill('#overrideYAML',savedGlobal);await page.click('#saveOverride');
 await eventually(async()=>(await api(fixture,'/api/overrides?scope=global')).yaml===savedGlobal,'global layer persistence');
 // The fixture's durable store can become readable before the UI receives the save response.
 await eventually(async()=>/^设置已保存；(?:重新连接后|下次连接)生效。$/.test(await page.text('#overrideStatus')),'global save response shows when settings take effect');
 await assertIdle(fixture);record('OPT005 global save persists locally and requires reconnect, without starting a core');
 await choose(page,'#overrideScope','profile');await eventually(()=>enabled(page,'#saveOverride'),'profile layer read');
 assert.equal(await page.value('#overrideYAML'),'');
 await page.fill('#overrideYAML',savedAlpha);await page.click('#saveOverride');
 await eventually(async()=>(await api(fixture,'/api/overrides?scope=profile&profileId='+alpha.id)).yaml===savedAlpha,'Alpha layer saved');
 await choose(page,'#overrideProfile',beta.id);await eventually(()=>enabled(page,'#saveOverride'),'Beta layer read');
 assert.equal(await page.value('#overrideYAML'),'');
 await page.fill('#overrideYAML',savedBeta);await page.click('#saveOverride');
 await eventually(async()=>(await api(fixture,'/api/overrides?scope=profile&profileId='+beta.id)).yaml===savedBeta,'Beta layer saved');
 await choose(page,'#overrideProfile',alpha.id);await eventually(()=>enabled(page,'#saveOverride'),'Alpha read after switch');
 assert.equal(await page.value('#overrideYAML'),savedAlpha);
 assert.equal((await api(fixture,'/api/overrides?scope=global')).yaml,savedGlobal);
 record('OPT005 global, Alpha and Beta layers remain isolated by stable profile ID');
 const bad='dns: [unterminated';
 await page.fill('#overrideYAML',bad);await page.click('#saveOverride');
 await eventually(async()=>(await page.text('#overrideError')).length>0,'invalid override rejection');
 assert.equal(await page.value('#overrideYAML'),bad);
 assert.equal((await api(fixture,'/api/overrides?scope=profile&profileId='+alpha.id)).yaml,savedAlpha);
 assert.match(await page.text('#overrideStatus'),/失败.*保留/);
 record('OPT005 rejected save preserves failed YAML and the previously valid layer');
 await choose(page,'#overrideProfile',beta.id);
 await chooseUIConfirm(page,'切换应用范围','取消');
 await eventually(async()=>await page.value('#overrideProfile')===alpha.id,'cancel restores the previous profile selection');assert.equal(await page.value('#overrideYAML'),bad);
 record('OPT005 cancelling a dirty profile switch retains the current ID and exact input');
 await choose(page,'#overrideProfile',beta.id);await chooseUIConfirm(page,'切换应用范围','放弃并切换');await eventually(async()=>await enabled(page,'#saveOverride')&&await page.value('#overrideYAML')===savedBeta,'scope discard accepted');
 assert.equal(await page.value('#overrideYAML'),savedBeta);
 await choose(page,'#overrideProfile',alpha.id);await eventually(()=>enabled(page,'#saveOverride'),'restored Alpha');
 await setDetails(page,'#overridePreview',true);await page.click('#previewOverride');await eventually(async()=>!!await page.value('#finalConfigPreview'),'Alpha preview');
 const preview=await page.value('#finalConfigPreview');
 assert.match(preview,/log-level: error/);assert.match(preview,/192[.]0[.]2[.]54/);
 assert.match(preview,/<redacted-api-secret>/);assert.ok(!preview.includes(fixture.token),'API secret escaped redaction');
 assert.ok(!preview.includes('source-secret'),'original API secret escaped redaction');
 assert.match(await page.text('#previewStatus'),/密码|秘密|敏感/);
 assert.match(await page.text('#previewStatus'),/校验/);
 assert.ok(await page.eval(()=>document.querySelector('#finalConfigPreview').readOnly));
 assert.equal((await api(fixture,'/__opt_fixture_metrics')).runtimeFileAbsent,true);
 record('OPT005 read-only preview applies precedence, redacts both API secrets and warns about sensitive YAML');
 await cleanToast(page);await page.screenshot('#overridesView','override-preview-desktop.png');
 const missingResource='proxy-providers:\n  MissingFixture:\n    type: http\n    url: https://provider.browser-fixture.invalid/nodes\n    path: providers/never-present.yaml\n    interval: 3600\n'.replaceAll('\\n','\n');
 await page.fill('#overrideYAML',missingResource);
 assert.equal(await page.value('#finalConfigPreview'),'');
 await page.click('#previewOverride');await eventually(async()=>!!await page.value('#finalConfigPreview'),'missing-resource preview');
 assert.match(await page.text('#previewStatus'),/尚未通过|未进行/);
 assert.match(await page.text('#previewStatus'),/缓存|资源/);
 const failed=await api(fixture,'/api/config/preview',{scope:'profile',profileId:alpha.id,yaml:missingResource});
 assert.equal(failed.validated,false);assert.match(failed.validation,/缓存|资源/);
 assert.equal((await api(fixture,'/api/overrides?scope=profile&profileId='+alpha.id)).yaml,savedAlpha);
 record('OPT005 missing local provider cache yields validated:false, not a fabricated offline success or download');
 // Remove the candidate without saving it, then verify all saved layers survive.
 await page.fill('#overrideYAML',savedAlpha);await reload(page);
 await page.click('.tab[data-view="overridesView"]');await eventually(()=>enabled(page,'#saveOverride'),'global layer after reload');
 assert.equal(await page.value('#overrideYAML'),savedGlobal);
 await choose(page,'#overrideScope','profile');await eventually(()=>enabled(page,'#saveOverride'),'profile after reload');
 assert.equal(await page.value('#overrideYAML'),savedAlpha);
 await choose(page,'#overrideProfile',beta.id);await eventually(()=>enabled(page,'#saveOverride'),'Beta after reload');
 assert.equal(await page.value('#overrideYAML'),savedBeta);
 record('OPT005 refresh reloads independently persisted global and per-profile layers');
}
// OPT020 exercises the visible novice controls; advanced YAML is only touched
// after a real summary click. Fixture APIs below never download subscriptions.
async function chooseFormOption(page,selector,value){
 const index=await page.eval((selector,value)=>[...document.querySelector(selector).options].findIndex(o=>o.value===value),selector,value);assert.ok(index>=0);
 await page.click(selector);
 for(const [key,code] of [['Escape',27],['Home',36],...Array.from({length:index},()=>['ArrowDown',40]),['Enter',13]]){const event={key,code:key,windowsVirtualKeyCode:code};await page.send('Input.dispatchKeyEvent',{type:'rawKeyDown',...event});await page.send('Input.dispatchKeyEvent',{type:'keyUp',...event})}
 assert.equal(await page.value(selector),value,'visible keyboard dropdown '+selector);
}
function assertAdvancedPreserved(yaml){
 assert.match(yaml,/enable: false/);assert.match(yaml,/fallback:\s*\[192[.]0[.]2[.]55\]|fallback:\s*\n\s*- 192[.]0[.]2[.]55/);
 assert.match(yaml,/fallback-filter:\s*\n\s+geoip: false/);assert.match(yaml,/proxy-groups:/);assert.match(yaml,/name: SyntheticRetainedPolicy/);assert.match(yaml,/type: select/);assert.match(yaml,/# Synthetic advanced fields must survive/);
}
async function simpleOverridesSmoke(page,fixture){
 const [alpha,beta]=fixture.profiles;
 await reload(page);await page.click('.tab[data-view="overridesView"]');
 const initial=await api(fixture,'/api/overrides?scope=global');await eventually(async()=>await page.value('#overrideYAML')===initial.yaml&&await enabled(page,'#overrideLogLevel'),'confirmed simple form GET');
 assert.equal(await detailsOpen(page,'#overrideAdvanced'),false);assert.equal(await detailsOpen(page,'#overridePreview'),false);
 assert.equal(await visible(page,'#overrideYAML'),false);assert.equal(await visible(page,'#previewOverride'),false);
 assert.equal(await visible(page,'#overrideLogLevel'),true);assert.equal(await visible(page,'#overrideDNSMode'),true);
 assert.equal(await page.value('#overrideLogLevel'),initial.simple.logLevel);assert.equal(await page.value('#overrideDNSMode'),initial.simple.dnsServers.length?'custom':'');assert.equal(await page.value('#overrideDNSServers'),initial.simple.dnsServers.join('\n'));
 assert.equal(initial.simple.logEditable,true);assert.equal(initial.simple.dnsEditable,true);
 record('OPT020 default simple form is visible, YAML/preview are folded, GET simple populates log and DNS');
 const seed='log-level: warning\ndns:\n  enable: false\n  nameserver: [192.0.2.53]\n  fallback: [192.0.2.55]\n  fallback-filter:\n    geoip: false\n# Synthetic advanced fields must survive\nproxy-groups:\n  - name: SyntheticRetainedPolicy\n    type: select\n    proxies: [DIRECT]\n';
 // A direct local seed represents a pre-existing advanced layer. Conversion is
 // independently checked to remain pure before any explicit UI save.
 await api(fixture,'/api/overrides',{scope:'global',yaml:seed});await page.click('#loadOverride');await eventually(async()=>await page.value('#overrideYAML')===seed&&await enabled(page,'#overrideLogLevel'),'existing advanced layer GET');
 const stored=await api(fixture,'/api/overrides?scope=global');assert.equal(stored.simple.hasAdvanced,true);assert.match(await page.text('#overrideAdvanced > summary'),/已有高级设置/);
 const snapshot=async()=>({global:await api(fixture,'/api/overrides?scope=global'),alpha:await api(fixture,'/api/overrides?scope=profile&profileId='+alpha.id),beta:await api(fixture,'/api/overrides?scope=profile&profileId='+beta.id),profiles:await api(fixture,'/api/profiles'),settings:await api(fixture,'/api/settings')});
 const before=await snapshot(),dnsServers=['192.0.2.80','https://dns.example.invalid/dns-query'];
 const converted=await api(fixture,'/api/overrides/form',{yaml:seed,logLevel:'error',dnsServers});
 assert.deepEqual(Object.keys(converted).sort(),['simple','yaml']);assert.deepEqual(converted.simple,{logLevel:'error',dnsServers,logEditable:true,dnsEditable:true,hasAdvanced:true});assertAdvancedPreserved(converted.yaml);
 const readOnly=await api(fixture,'/api/overrides/form',{yaml:converted.yaml});assert.equal(readOnly.yaml,converted.yaml);assert.deepEqual(readOnly.simple,converted.simple);
 assert.deepEqual(await snapshot(),before);const pureMetrics=await api(fixture,'/__opt_fixture_metrics');assert.equal(pureMetrics.runtimeFileAbsent,true);assert.equal(pureMetrics.sourceUnchanged,true);assert.equal(pureMetrics.networkRequests,0);
 record('OPT020 POST form returns yaml/simple with optional patches and is pure: persisted layers, settings and source data unchanged');
 await chooseFormOption(page,'#overrideLogLevel','error');await chooseFormOption(page,'#overrideDNSMode','custom');await page.fill('#overrideDNSServers',dnsServers.join('\n'));await page.click('#saveOverride');
 await eventually(async()=>(await api(fixture,'/api/overrides?scope=global')).yaml===converted.yaml&&await enabled(page,'#saveOverride'),'novice dropdown/DNS persistence');
 assertAdvancedPreserved((await api(fixture,'/api/overrides?scope=global')).yaml);assert.equal(await detailsOpen(page,'#overrideAdvanced'),false);assert.equal(await detailsOpen(page,'#overridePreview'),false);await assertIdle(fixture);
 await cleanToast(page);await page.screenshot('#overridesView','simple-overrides-desktop.png');
 record('OPT020 visible log dropdown, DNS mode and multiline input save without YAML, preserving enable=false, fallback, groups and comments');
 await chooseFormOption(page,'#overrideLogLevel','');await chooseFormOption(page,'#overrideDNSMode','');assert.equal(await visible(page,'#overrideDNSServers'),false);
 const inherited=await api(fixture,'/api/overrides/form',{yaml:converted.yaml,logLevel:'',dnsServers:[]});await page.click('#saveOverride');
 await eventually(async()=>(await api(fixture,'/api/overrides?scope=global')).yaml===inherited.yaml&&await enabled(page,'#saveOverride'),'inherit managed fields only');
 assert.doesNotMatch(inherited.yaml,/^log-level:|^\s+nameserver:/m);assertAdvancedPreserved(inherited.yaml);assert.deepEqual(inherited.simple,{logLevel:'',dnsServers:[],logEditable:true,dnsEditable:true,hasAdvanced:true});
 assert.equal((await api(fixture,'/__opt_fixture_metrics')).sourceUnchanged,true);
 record('OPT020 inherit removes only managed log-level/nameserver, retaining other DNS/policy fields and original subscription bytes');
 // Invalid simple conversion leaves both exact failed input and committed layer.
 await chooseFormOption(page,'#overrideDNSMode','custom');await page.fill('#overrideDNSServers','not a DNS address');await page.click('#saveOverride');
 await eventually(async()=>!!await page.text('#overrideError')&&await enabled(page,'#saveOverride'),'bad simple DNS rejected');assert.equal(await page.value('#overrideDNSServers'),'not a DNS address');assert.equal((await api(fixture,'/api/overrides?scope=global')).yaml,inherited.yaml);
 await choose(page,'#overrideScope','profile');await chooseUIConfirm(page,'切换应用范围','取消');
 await eventually(async()=>await page.value('#overrideScope')==='global','cancel restores the application scope');assert.equal(await page.value('#overrideDNSServers'),'not a DNS address');assert.equal(await page.value('#overrideDNSMode'),'custom');
 record('OPT020 failed simple DNS input is retained; cancelling an application-scope switch keeps values and saved baseline');
 await page.fill('#overrideDNSServers','192.0.2.81');await page.click('#saveOverride');const retry=await api(fixture,'/api/overrides/form',{yaml:inherited.yaml,dnsServers:['192.0.2.81']});
 await eventually(async()=>(await api(fixture,'/api/overrides?scope=global')).yaml===retry.yaml&&await enabled(page,'#saveOverride'),'simple corrected DNS retry');assertAdvancedPreserved(retry.yaml);
 await setDetails(page,'#overrideAdvanced',true);assert.equal(await visible(page,'#overrideYAML'),true);
 const advanced=retry.yaml+'log-level: debug\n';await page.fill('#overrideYAML',advanced);assert.equal(await enabled(page,'#overrideLogLevel'),false);assert.equal(await enabled(page,'#overrideDNSMode'),false);
 await page.click('#syncOverrideForm');await eventually(async()=>await enabled(page,'#overrideLogLevel')&&await page.value('#overrideLogLevel')==='debug','advanced sync to simple');
 assert.equal(await page.value('#overrideDNSServers'),'192.0.2.81');assert.equal((await api(fixture,'/api/overrides?scope=global')).yaml,retry.yaml);
 await setDetails(page,'#overrideAdvanced',false);assert.equal(await visible(page,'#overrideYAML'),false);await page.click('#saveOverride');await eventually(async()=>(await api(fixture,'/api/overrides?scope=global')).yaml===advanced&&await enabled(page,'#saveOverride'),'advanced candidate save');
 record('OPT020 real advanced summary reveals YAML; edited YAML disables stale simple fields; sync updates simple controls without saving');
 await setDetails(page,'#overrideAdvanced',true);const bad='dns: [unterminated';await page.fill('#overrideYAML',bad);await page.click('#syncOverrideForm');
 await eventually(async()=>(await page.text('#overrideStatus')).includes('同步失败')&&await enabled(page,'#syncOverrideForm'),'failed advanced synchronization');assert.equal(await page.value('#overrideYAML'),bad);assert.equal(await enabled(page,'#overrideLogLevel'),false);assert.equal((await api(fixture,'/api/overrides?scope=global')).yaml,advanced);
 await page.fill('#overrideYAML',advanced);await page.click('#syncOverrideForm');await eventually(()=>enabled(page,'#overrideLogLevel'),'corrected advanced sync');await setDetails(page,'#overrideAdvanced',false);
 record('OPT020 failed advanced synchronization preserves exact YAML and committed layer, with corrected input retry');
 await page.send('Emulation.setDeviceMetricsOverride',{width:412,height:915,deviceScaleFactor:1,mobile:false});await assertNoOverflow(page);
 assert.equal(await detailsOpen(page,'#overrideAdvanced'),false);assert.equal(await detailsOpen(page,'#overridePreview'),false);assert.equal(await visible(page,'#overrideDNSServers'),true);
 await setDetails(page,'#overrideAdvanced',true);await assertNoOverflow(page);await setDetails(page,'#overrideAdvanced',false);await setDetails(page,'#overridePreview',true);await page.click('#previewOverride');await eventually(async()=>!!await page.value('#finalConfigPreview'),'simple mobile read-only preview');await assertNoOverflow(page);await setDetails(page,'#overridePreview',false);
 record('OPT020 412px simple custom DNS, expanded advanced and read-only preview fit without horizontal overflow');
 await page.send('Emulation.setDeviceMetricsOverride',{width:1200,height:1050,deviceScaleFactor:1,mobile:false});await assertIdle(fixture);
}
async function clickProfileMenu(page,card,label){
 const more=card+' details.profile-more',ready=more+'[aria-disabled="false"]';
 // The editor can close before the profile refresh releases its busy guard.
 await eventually(()=>page.eval(selector=>!!document.querySelector(selector),ready),'subscription More menu enabled after profile refresh');
 assert.equal(await detailsOpen(page,more),false,'More starts closed before real click');await page.click(ready+' > summary');
 await eventually(()=>visible(page,more+' .profile-more-menu'),'real More summary expands menu');
 await page.click(more+' .profile-more-menu button',label);
 await eventually(()=>page.eval(selector=>!document.querySelector(selector)?.open,more),'More closes after selecting '+label);
}
async function downloadSettingsSmoke(page,fixture){
 const alpha=fixture.profiles[0],profile=async()=>(await api(fixture,'/api/profiles')).profiles.find(p=>p.id===alpha.id);
 await api(fixture,'/__opt_fixture_subscription_seed',{});await reload(page);await page.click('.tab[data-view="connectionView"]');const initial=await profile();assert.equal(initial.source,'subscription');assert.equal(new URL(initial.url).hostname,'example.invalid');assert.deepEqual(initial.updatePolicy,{mode:'direct',userAgent:'Synthetic-OPT020/1.0',conditional:false,failureBackoff:false});
 await setDetails(page,'#profileTools',true);await page.click('#addSubscription');assert.equal(await detailsOpen(page,'#subscriptionAdvanced'),false);assert.equal(await visible(page,'#subscriptionUA'),false);await setDetails(page,'#subscriptionAdvanced',true);assert.equal(await visible(page,'#subscriptionUA'),true);await setDetails(page,'#subscriptionAdvanced',false);await page.click('#cancelSubscription');
 // Open URL editing only to inspect an existing subscription; never submit it.
 await clickProfileMenu(page,'#profileList .profile-card.subscription-card', '修改订阅地址');assert.equal(await detailsOpen(page,'#subscriptionAdvanced'),false);assert.equal(await page.value('#subscriptionUA'),initial.updatePolicy.userAgent);assert.equal(await checked(page,'#subscriptionConditional'),false);assert.equal(await checked(page,'#subscriptionBackoff'),false);assert.match(await page.text('#subscriptionAdvanced > summary'),/已设置高级选项/);assert.ok(!(await page.text('#subscriptionAdvanced > summary')).includes(initial.updatePolicy.userAgent));
 await setDetails(page,'#subscriptionAdvanced',true);assert.equal(await visible(page,'#subscriptionUA'),true);await setDetails(page,'#subscriptionAdvanced',false);await page.click('#cancelSubscription');
 record('OPT020 subscription add/edit advanced defaults folded; existing non-default UA and false flags prefill, summary shows presence without UA value; no download');
 await clickProfileMenu(page,'#profileList .profile-card.subscription-card', '订阅下载设置');assert.match(await page.text('#subscriptionPolicyTitle'),/订阅下载设置/);assert.equal((await page.text('#confirmSubscriptionPolicy')).trim(),'保存设置');
 assert.equal(await detailsOpen(page,'#subscriptionPolicyAdvanced'),false);assert.equal(await visible(page,'#subscriptionPolicyUA'),false);assert.equal(await page.value('#subscriptionPolicyUA'),initial.updatePolicy.userAgent);assert.equal(await checked(page,'#subscriptionPolicyConditional'),false);assert.equal(await checked(page,'#subscriptionPolicyBackoff'),false);assert.match(await page.text('#subscriptionPolicyAdvanced > summary'),/已设置高级选项/);
 await setDetails(page,'#subscriptionPolicyAdvanced',true);assert.equal(await visible(page,'#subscriptionPolicyUA'),true);await setDetails(page,'#subscriptionPolicyAdvanced',false);
 await chooseFormOption(page,'#subscriptionPolicyMode','proxy');const savesBefore=(await api(fixture,'/__opt_fixture_metrics')).policySaves;await page.click('#confirmSubscriptionPolicy');
 await eventually(async()=>(await profile()).updatePolicy.mode==='proxy'&&!await visible(page,'#subscriptionPolicyForm'),'collapsed download settings saved');const firstPolicy={...initial.updatePolicy,mode:'proxy'};assert.deepEqual((await profile()).updatePolicy,firstPolicy);assert.equal((await profile()).url,initial.url);assert.equal((await api(fixture,'/__opt_fixture_metrics')).policySaves,savesBefore+1);
 record('OPT020 collapsed download settings POST update-policy persists mode and retains prefilled UA/false flags without subscription network');
 await reload(page);await page.send('Emulation.setDeviceMetricsOverride',{width:412,height:915,deviceScaleFactor:1,mobile:false});await clickProfileMenu(page,'#profileList .profile-card.subscription-card', '订阅下载设置');
 assert.equal(await detailsOpen(page,'#subscriptionPolicyAdvanced'),false);assert.equal(await page.value('#subscriptionPolicyMode'),'proxy');assert.equal(await page.value('#subscriptionPolicyUA'),firstPolicy.userAgent);assert.equal(await checked(page,'#subscriptionPolicyConditional'),false);assert.equal(await checked(page,'#subscriptionPolicyBackoff'),false);await assertNoOverflow(page);
 await setDetails(page,'#subscriptionPolicyAdvanced',true);await assertNoOverflow(page);await page.fill('#subscriptionPolicyUA','Synthetic-OPT020/2.0');await page.click('#subscriptionPolicyConditional');await page.click('#subscriptionPolicyBackoff');await setDetails(page,'#subscriptionPolicyAdvanced',false);await assertNoOverflow(page);await page.click('#confirmSubscriptionPolicy');
 const changed={mode:'proxy',userAgent:'Synthetic-OPT020/2.0',conditional:true,failureBackoff:true};await eventually(async()=>JSON.stringify((await profile()).updatePolicy)===JSON.stringify(changed)&&!await visible(page,'#subscriptionPolicyForm'),'expanded advanced changes survive folded save');
 await clickProfileMenu(page,'#profileList .profile-card.subscription-card', '订阅下载设置');assert.equal(await detailsOpen(page,'#subscriptionPolicyAdvanced'),false);assert.equal(await page.value('#subscriptionPolicyUA'),changed.userAgent);assert.equal(await checked(page,'#subscriptionPolicyConditional'),true);assert.equal(await checked(page,'#subscriptionPolicyBackoff'),true);
 const metrics=await api(fixture,'/__opt_fixture_metrics');assert.equal(metrics.policySaves,savesBefore+2);assert.equal(metrics.sourceUnchanged,true);assert.equal(metrics.runtimeFileAbsent,true);assert.equal(metrics.networkRequests,0);assert.equal(metrics.forbiddenRequests,0);await assertIdle(fixture);
 record('OPT020 412px download settings fold/expand fit, reload retains advanced fields, edited advanced values survive folded policy-only save');
 await cleanToast(page);await page.screenshot('#subscriptionPolicyForm','simple-download-settings-mobile.png',true);
 await page.send('Emulation.setDeviceMetricsOverride',{width:1200,height:1050,deviceScaleFactor:1,mobile:false});
}
async function policySmoke(page,fixture){
 await reload(page);await openSettings(page);await page.click('#connectionPolicyDetails > summary');
 const initial=(await api(fixture,'/api/settings')).connectionPolicy;
 assert.equal(initial.startupConnect,false);assert.equal(initial.crashReconnect,false);
 assert.equal(await checked(page,'#startupConnect'),false);assert.equal(await checked(page,'#crashReconnect'),false);
 assert.equal(await page.value('#connectionMaxRetries'),'3');
 assert.equal(await page.eval(()=>document.querySelector('#cancelConnectionRetry').getClientRects().length),0,'inactive cancel action must be hidden');
 record('OPT007 both automation options default OFF; auto-start is separate from connection policy');
 await page.click('#startupConnect');await page.click('#crashReconnect');
 await page.fill('#connectionMaxRetries','4');await page.fill('#connectionInitialDelay','3');await page.fill('#connectionMaxDelay','40');
 await page.click('#saveConnectionPolicy');
 await eventually(async()=>(await api(fixture,'/api/settings')).connectionPolicy.maxRetries===4,'saved connection policy');
 const saved={startupConnect:true,crashReconnect:true,maxRetries:4,initialDelaySeconds:3,maxDelaySeconds:40};
 assert.deepEqual((await api(fixture,'/api/settings')).connectionPolicy,saved);
 await assertIdle(fixture);record('OPT007 opt-in save persists policy only, without immediately connecting or registering auto-start');
 await reload(page);await openSettings(page);await page.click('#connectionPolicyDetails > summary');await eventually(async()=>await checked(page,'#startupConnect'),'startup policy reload');
 assert.equal(await checked(page,'#crashReconnect'),true);assert.equal(await page.value('#connectionMaxRetries'),'4');
 await cleanToast(page);
 await assertIdle(fixture);record('OPT007 refresh preserves policy and remains disconnected');
 // Exercise the actual focus -> Ctrl+A -> late HTTP refresh -> first input
 // boundary, which formerly lost the selection when polling assigned .value.
 await page.click('#connectionMaxRetries');
 const selectAll={key:'a',code:'KeyA',windowsVirtualKeyCode:65,modifiers:2};
 await page.send('Input.dispatchKeyEvent',{type:'rawKeyDown',...selectAll});
 await page.send('Input.dispatchKeyEvent',{type:'keyUp',...selectAll});
 const reads=result.requests.filter(r=>r.path==='/api/settings'&&r.method==='GET').length;
 await page.eval(async()=>{await loadSettings()});
 assert.ok(result.requests.filter(r=>r.path==='/api/settings'&&r.method==='GET').length>reads,'focus barrier must perform a real fixture settings GET');
 await page.send('Input.insertText',{text:'6'});
 assert.equal(await page.value('#connectionMaxRetries'),'6','settings poll before first input must preserve the real Ctrl+A selection');
 record('OPT007 focus and Ctrl+A selection survive a real HTTP settings refresh before first input');
 await page.click('#saveConnectionPolicy');
 await eventually(async()=>(await page.text('#connectionPolicyError')).length>0,'retry range error');
 assert.equal(await page.value('#connectionMaxRetries'),'6');assert.deepEqual((await api(fixture,'/api/settings')).connectionPolicy,saved);
 record('OPT007 out-of-range retries are rejected with input preserved');
 await page.fill('#connectionMaxRetries','4');await page.fill('#connectionInitialDelay','41');await page.click('#saveConnectionPolicy');
 await eventually(async()=>(await page.text('#connectionPolicyError')).includes('最长等待'),'inverted delay bounds');
 assert.deepEqual((await api(fixture,'/api/settings')).connectionPolicy,saved);
 record('OPT007 inverted backoff bounds fail validation without changing persisted policy');
 await page.fill('#connectionInitialDelay','3');await page.fill('#connectionMaxRetries','2');
 await api(fixture,'/__opt_fixture_settings_failure_once',{});await page.click('#saveConnectionPolicy');
 await eventually(async()=>(await page.text('#connectionPolicyError')).includes('Synthetic settings save failure'),'simulated settings HTTP save error');
 assert.equal(await page.value('#connectionMaxRetries'),'2');assert.deepEqual((await api(fixture,'/api/settings')).connectionPolicy,saved);
 record('OPT007 SIMULATED server save failure retains draft settings for retry');
 await page.click('#saveConnectionPolicy');await eventually(async()=>(await api(fixture,'/api/settings')).connectionPolicy.maxRetries===2,'retry after failed settings save');
 await assertIdle(fixture);record('OPT007 retry succeeds after server failure and still does not auto-connect');
 await cleanToast(page);await page.screenshot('section:has(#saveConnectionPolicy)','connection-policy-desktop.png');
 // Restore opt-out before the fixture ends; this does not call disconnect/start.
 await page.click('#startupConnect');await page.click('#crashReconnect');await page.click('#saveConnectionPolicy');
 await eventually(async()=>(await api(fixture,'/api/settings')).connectionPolicy.startupConnect===false,'opt-out restored');
}
async function settingsUnloadSmoke(page,fixture){
 await reload(page);await openSettings(page);await setDetails(page,'#connectionPolicyDetails',true);
 const initial=(await api(fixture,'/api/settings')).connectionPolicy;
 assert.equal(await page.eval(()=>runtimeSettingsDirty()),false);
 let dialogs=result.dialogs.length;await reload(page);
 assert.equal(result.dialogs.length,dialogs,'clean refresh must not prompt');
 await setDetails(page,'#connectionPolicyDetails',true);
 await page.fill('#connectionMaxRetries',String(initial.maxRetries===5?4:initial.maxRetries+1));
 const draft=await page.value('#connectionMaxRetries');assert.equal(await page.eval(()=>runtimeSettingsDirty()),true);
 dialogs=result.dialogs.length;beforeUnloadChoices.push(false);await page.send('Page.reload',{ignoreCache:true});
 await eventually(()=>result.dialogs.length===dialogs+1,'dirty refresh beforeunload cancelled');
 assert.equal(result.dialogs.at(-1).type,'beforeunload');assert.equal(result.dialogs.at(-1).accepted,false);
 assert.equal(await page.value('#connectionMaxRetries'),draft);assert.equal((await api(fixture,'/api/settings')).connectionPolicy.maxRetries,initial.maxRetries);
 record('OPT026 real Edge dirty settings refresh prompts; cancel retains the exact draft and saved policy');
 // Close/create through the real browser target path, not a synthetic event.
 beforeUnloadChoices.push(false);const beforeClose=result.dialogs.length;
 const closing=page.send('Page.close').catch(()=>{});await eventually(()=>result.dialogs.length===beforeClose+1,'dirty close beforeunload cancelled');await closing;
 assert.equal(result.dialogs.at(-1).type,'beforeunload');assert.equal(result.dialogs.at(-1).accepted,false);assert.equal(await page.value('#connectionMaxRetries'),draft);
 beforeUnloadChoices.push(true);await page.send('Page.close');await eventually(async()=>{const {targetInfos}=await page.cdp.send('Target.getTargets');return !targetInfos.some(t=>t.targetId===page.targetId)},'dirty close accepted and target closed');
 assert.equal(result.dialogs.at(-1).type,'beforeunload');assert.equal(result.dialogs.at(-1).accepted,true);
 assert.equal((await api(fixture,'/api/settings')).connectionPolicy.maxRetries,initial.maxRetries);
 page=await attach(page.cdp,fixture);await openSettings(page);await setDetails(page,'#connectionPolicyDetails',true);
 assert.equal(await page.value('#connectionMaxRetries'),String(initial.maxRetries),'discarded close must not persist a draft');
 record('OPT026 real Edge close prompts; cancel retains the tab, accept closes it and never saves the policy');
 // SPA navigation is intentionally different: tabs are views, not draft-discarding page exits.
 await page.fill('#connectionMaxRetries',draft);await page.click('.tab[data-view="maintenanceView"]');await page.click('.tab[data-view="settingsView"]');
 assert.equal(await page.value('#connectionMaxRetries'),draft);assert.equal(await page.eval(()=>runtimeSettingsDirty()),true);
 record('OPT026 switching between settings and other application views retains unsaved values');
 await page.click('#saveConnectionPolicy');await eventually(async()=>(await api(fixture,'/api/settings')).connectionPolicy.maxRetries===Number(draft),'valid settings saved');
 await eventually(async()=>await page.eval(()=>runtimeSettingsDirty())===false,'saved settings clean');await reload(page);
 assert.equal((await api(fixture,'/api/settings')).connectionPolicy.maxRetries,Number(draft));
 await setDetails(page,'#connectionPolicyDetails',true);await page.fill('#connectionMaxRetries',String(initial.maxRetries));
 await api(fixture,'/__opt_fixture_settings_failure_once',{});await page.click('#saveConnectionPolicy');
 await eventually(async()=>(await page.text('#connectionPolicyError')).includes('Synthetic settings save failure'),'OPT026 save failure visible');
 await eventually(async()=>await page.eval(()=>runtimeSettingsDirty())===true,'failed save remains dirty');
 dialogs=result.dialogs.length;beforeUnloadChoices.push(false);await page.send('Page.reload',{ignoreCache:true});await eventually(()=>result.dialogs.length===dialogs+1,'failed-save refresh still prompts');
 assert.equal(result.dialogs.at(-1).type,'beforeunload');assert.equal(result.dialogs.at(-1).accepted,false);assert.equal(await page.value('#connectionMaxRetries'),String(initial.maxRetries));
 assert.equal((await api(fixture,'/api/settings')).connectionPolicy.maxRetries,Number(draft));
 record('OPT026 valid save clears the leave guard; simulated failure retains the draft and leave guard');
 await page.click('#saveConnectionPolicy');await eventually(async()=>(await api(fixture,'/api/settings')).connectionPolicy.maxRetries===initial.maxRetries,'restore original synthetic policy');
 await eventually(async()=>await page.eval(()=>runtimeSettingsDirty())===false,'restored policy clean');
 await page.screenshot('section:has(#saveConnectionPolicy)','opt026-settings-unload-desktop.png');await assertIdle(fixture);return page;
}
async function logsAndDisconnectSmoke(page,fixture){
 await reload(page);await page.click('.tab[data-view="maintenanceView"]');
 assert.equal(await detailsOpen(page,'#logsDetails'),false);
 const vp='#logViewport';
 await api(fixture,'/__opt_fixture_log',{kind:'launcher',message:'Synthetic OPT027 launcher one'});
 await setDetails(page,'#logsDetails',true);await page.click('#logSourceLauncher + span');
 await eventually(async()=>(await page.text(vp)).includes('Synthetic OPT027 launcher one'),'initial launcher log read');
 await api(fixture,'/__opt_fixture_log',{kind:'launcher',message:'Synthetic OPT027 launcher two'});
 await eventually(async()=>(await page.text(vp)).includes('Synthetic OPT027 launcher two'),'launcher log polling update');
 await setDetails(page,'#logsDetails',false);await api(fixture,'/__opt_fixture_log',{kind:'launcher',message:'Synthetic OPT027 launcher three'});await delay(2200);
 assert.ok(!(await page.text(vp)).includes('Synthetic OPT027 launcher three'),'collapsed log workbench must not refresh');
 await setDetails(page,'#logsDetails',true);await eventually(async()=>(await page.text(vp)).includes('Synthetic OPT027 launcher three'),'reopen catches launcher log up');
 record('OPT027 real Edge expands, polls, collapses and reopens launcher logs with the latest synthetic entry');
 for(let i=0;i<8;i++)await api(fixture,'/__opt_fixture_log',{kind:'core',message:('Synthetic scroll line '+i+'\n').repeat(8)});
 await page.click('#logSourceCore + span');await api(fixture,'/__opt_fixture_log',{kind:'core',message:'Synthetic OPT027 core one'});
 await eventually(async()=>(await page.text(vp)).includes('Synthetic OPT027 core one'),'core log refresh');
 await page.eval(()=>{document.querySelector('#logViewport').scrollTop=37});
 assert.equal(await page.eval(()=>document.querySelector('#logViewport').scrollTop),37);
 await api(fixture,'/__opt_fixture_log',{kind:'core',message:'Synthetic OPT027 core two'});
 await eventually(async()=>(await page.text(vp)).includes('Synthetic OPT027 core two'),'core second entry');
 assert.equal(await page.eval(()=>document.querySelector('#logViewport').scrollTop),37,'user reading away from bottom keeps scrollTop');
 await page.eval(()=>{const el=document.querySelector('#logViewport');el.scrollTop=el.scrollHeight});await api(fixture,'/__opt_fixture_log',{kind:'core',message:'Synthetic OPT027 core three'});
 await eventually(async()=>(await page.text(vp)).includes('Synthetic OPT027 core three'),'core third entry');
 assert.ok(await page.eval(()=>{const el=document.querySelector('#logViewport');return el.scrollHeight-el.scrollTop-el.clientHeight<=1}),'near-bottom logs follow newest entry');
 record('OPT027 core log refresh preserves a reader position away from the bottom and follows when already at the bottom');
 for(const kind of ['launcher','core']){
  await api(fixture,'/__opt_fixture_log',{kind,fail:true});const status='#activeLogStatus';
  await page.click((kind==='launcher'?'#logSourceLauncher':'#logSourceCore')+' + span');
  await eventually(async()=>(await page.text(status)).includes('日志暂时无法读取'),kind+' simulated read failure');
  await api(fixture,'/__opt_fixture_log',{kind,fail:false});await eventually(async()=>await page.text(status)==='',kind+' polling recovery without manual reload');
 }
 record('OPT027 simulated launcher/core HTTP log failures show the retry hint and recover automatically');
 await page.screenshot('#maintenanceView','opt027-logs-refreshed-desktop.png');
 // No real launcher is stopped: inject the same transport/SSE failures inside this owned page.
 await page.eval(()=>{globalThis.__opt027OriginalFetch=globalThis.fetch;globalThis.__opt027BlockState=false;globalThis.fetch=(input,options)=>{const url=typeof input==='string'?input:input.url;if(globalThis.__opt027BlockState&&new URL(url,location.href).pathname==='/api/state')return Promise.reject(new TypeError('Synthetic management transport failure'));return globalThis.__opt027OriginalFetch(input,options)};events.close();globalThis.__opt027BlockState=true;events.onerror()});
 await eventually(async()=>await page.eval(()=>!document.querySelector('#serviceStatus').hidden),'service unavailable visible');
 assert.match(await page.text('#serviceStatus'),/管理服务暂时不可达/);assert.match(await page.text('#serviceStatus'),/不要据此判断系统代理已恢复/);
 assert.equal(await enabled(page,'#toggle'),false);assert.equal(await page.text('#statusText'),'状态待确认');
 await page.screenshot('#maintenanceView','opt027-management-disconnected-desktop.png');
 await page.eval(async()=>{globalThis.__opt027BlockState=false;await refreshState()});await eventually(async()=>await page.eval(()=>!serviceUnavailable),'management recovery');
 assert.equal(await page.text('#serviceStatus'),'');assert.equal(await page.eval(()=>document.querySelector('#serviceStatus').hidden),true);
 await page.eval(()=>{globalThis.fetch=globalThis.__opt027OriginalFetch;delete globalThis.__opt027OriginalFetch;delete globalThis.__opt027BlockState});
 record('OPT027 injected management transport/SSE outage disables connection actions and warns proxy state is unknown; successful real /api/state restores the page');
 await assertIdle(fixture);
}
async function profileTransactionsSmoke(page,fixture){
 await reload(page);await page.click('.tab[data-view="connectionView"]');
 const openTool=async id=>{await setDetails(page,'#profileTools',true);await page.click('#'+id)};
 const deleteProfile=async(id,choice)=>{
  const more='.profile-card[data-profile-id="'+id+'"] .profile-more';
  await page.click(more+' > summary');await page.click(more+' .profile-more-item.delete');
  await chooseUIConfirm(page,'删除配置',choice,await page.text(more.replace(' .profile-more',' .profile-name')));
 };
 const count=async()=>page.eval(()=>document.querySelectorAll('#profileList .profile-card').length);
 const profiles=async()=>api(fixture,'/api/profiles');
 const idFor=async name=>(await profiles()).profiles.find(p=>p.name===name)?.id;
 const knownIDs=new Set((await profiles()).profiles.map(p=>p.id));
 const newID=async()=>{const current=await profiles();const added=current.profiles.filter(p=>!knownIDs.has(p.id));assert.equal(added.length,1,'exactly one synthetic local profile added');knownIDs.add(added[0].id);return added[0].id};
 const yaml=(tag,text)=>`# OPT025 synthetic ${tag}\nmixed-port: 17890\nmode: rule\nlog-level: info\nallow-lan: false\nproxies:\n  - name: OPT025-${tag}\n    type: socks5\n    server: 127.0.0.1\n    port: 9\n    username: "${text}"\n    password: synthetic-only\nproxy-groups:\n  - name: PROXY\n    type: select\n    proxies: [OPT025-${tag}]\nrules:\n  - MATCH,PROXY\n`;
 const toast=async()=>page.text('#toast');
 async function save(){await page.click('#save');await eventually(async()=>await page.eval(()=>!profileBusy),'profile operation settled')}
 const initial=await profiles();assert.equal(initial.profiles.length,3);assert.equal(initial.profiles[0].source,'subscription');const untouched=new Map(initial.profiles.map(p=>[p.id,p.name]));
 await openTool('paste');await page.fill('#config',yaml('import-fail','draft-before-failure'));
 await api(fixture,'/__opt_fixture_profile_failure_once',{action:'import'});await save();
 assert.match(await page.text('#profileList'),/Synthetic profile import failure/);assert.ok((await page.value('#config')).includes('draft-before-failure'));assert.equal((await profiles()).profiles.length,3);
 record('OPT025 real Edge local import failure retains the exact YAML draft, reports failure and does not create a profile');
 await page.click('#save');await newID();
 assert.equal(await page.eval(()=>document.querySelector('#config').classList.contains('visible')),false);
 for(let index=1;index<=2;index++){
  await openTool('paste');await page.fill('#config',yaml('batch-'+index,'private-'+index));await save();
  await newID();assert.equal(await count(),3+index+1);
 }
 const imported=(await profiles()).profiles.filter(p=>!untouched.has(p.id));
 const first=imported[1].id,second=imported[2].id;assert.ok(first&&second);
 await page.click('.profile-card[data-profile-id="'+first+'"] .profile-buttons > button');
 await eventually(async()=>(await profiles()).activeId===first,'switch to first imported profile');
 await openTool('edit');await eventually(async()=>await page.eval(()=>document.querySelector('#config').classList.contains('visible')),'real edit editor opens');
 await page.fill('#config',yaml('batch-1-edited','edited-before-failure'));
 await api(fixture,'/__opt_fixture_profile_failure_once',{action:'edit'});await save();
 assert.match(await page.text('#profileList'),/Synthetic profile edit failure/);assert.ok((await page.value('#config')).includes('edited-before-failure'));
 assert.equal((await page.text('#config')),await page.value('#config')); // DOM value, not a disk claim.
 await page.click('#save');await eventually(async()=>!await page.eval(()=>document.querySelector('#config').classList.contains('visible')),'edit success closes editor');
 const saved=await api(fixture,'/api/config');assert.ok(saved.content.includes('batch-1-edited'));assert.ok(saved.content.includes('edited-before-failure'));
 record('OPT025 three consecutive local imports, switch, real active-YAML edit failure/retry/success through the actual buttons and handlers');
 await openTool('paste');await page.fill('#config',yaml('cancel-delete','cancel-preserved'));await save();
 const cancel=await newID();
 const requestsBeforeCancel=result.requests.length;
 await deleteProfile(cancel,'取消');
 assert.ok(!result.requests.slice(requestsBeforeCancel).some(r=>r.path==='/api/profiles'&&r.action==='delete'),'cancel does not request deletion');
 assert.ok((await profiles()).profiles.some(p=>p.id===cancel),'cancelled deletion retains list entry');assert.equal(await count(),6);
 record('OPT025 cancelling the in-page delete confirmation retains the synthetic profile');
 // Switch failure must not alter activeId.
 await api(fixture,'/__opt_fixture_profile_failure_once',{action:'switch'});await page.click('.profile-card[data-profile-id="'+second+'"] .profile-buttons > button');
 await eventually(async()=>await page.eval(()=>!profileBusy),'injected switch failure settled');assert.match(await page.text('#profileList'),/Synthetic profile switch failure/);assert.equal((await profiles()).activeId,first);
 await page.click('.profile-card[data-profile-id="'+second+'"] .profile-buttons > button');await eventually(async()=>(await profiles()).activeId===second,'switch retry succeeds');
 const ids=[first,cancel,imported[0].id];assert.equal(ids.length,3);assert.ok(ids.every(Boolean));
 for(const id of ids){
  await api(fixture,'/__opt_fixture_profile_failure_once',{action:'delete'});
  await deleteProfile(id,'删除');
  await eventually(async()=>await page.eval(()=>!profileBusy),'injected delete failure settled');assert.match(await page.text('#profileList'),/Synthetic profile delete failure/);assert.ok((await profiles()).profiles.some(p=>p.id===id),'failed delete keeps metadata');
  await deleteProfile(id,'删除');
  await eventually(async()=>!(await profiles()).profiles.some(p=>p.id===id),'delete retry removes metadata');
 }
 assert.equal((await profiles()).activeId,second);assert.equal(await count(),3);
 const final=await profiles();for(const [id,name] of untouched)assert.equal(final.profiles.find(p=>p.id===id)?.name,name,'initial synthetic profile remains');
 await page.screenshot('#connectionView','opt025-profile-transactions-desktop.png');
 record('OPT025 injected switch/delete failures preserve active selection/list; retries and three consecutive confirmed deletions succeed without touching the real data directory');
 await assertIdle(fixture);
}
/* OPT-008 组件更新界面已停用（OPT-024，2026-11-25）：旧隔离脚本保留为历史，当前界面不再执行。
async function componentSmoke(page,fixture){
 await reload(page);await page.click('.tab[data-view="maintenanceView"]');await eventually(async()=>(await page.text('#componentList')).includes('启动器'),'component local state');
 const initial=await api(fixture,'/api/components');
 assert.equal(initial.components.length,3);
 const launcher=initial.components.find(c=>c.component==='launcher');
 assert.equal(launcher.trustStatus,'unconfigured');assert.equal(launcher.current.identityStatus,'local-hash');
 assert.equal(launcher.current.version,'');assert.equal(launcher.current.manifestStatus,'unmanaged-local');assert.match(launcher.current.sha256,/^[a-f0-9]{64}$/);
 for(const c of initial.components.filter(c=>c.component!=='launcher'))assert.equal(c.current.identityStatus,'local-hash');
 assert.match(await page.text('#componentList'),/尚未配置可信启动器发布源/);
 for(const action of ['check','download','install','rollback'])assert.equal(await enabled(page,componentButton('launcher',action)),false);
 assert.equal((await api(fixture,'/__opt_fixture_metrics')).mockComponentRequests,0);
 assert.ok(await page.eval(()=>document.querySelectorAll('#componentUpdates input[type=url]').length===0));
 record('OPT008 GET reads real hashes of unmanaged fixture components without inventing versions; launcher has no trusted source or update controls');
 await page.click('#refreshComponents');await eventually(()=>enabled(page,'#refreshComponents'),'local refresh');
 assert.equal((await api(fixture,'/__opt_fixture_metrics')).mockComponentRequests,0);
 assert.equal((await api(fixture,'/__opt_fixture_metrics')).networkRequests,0);
 record('OPT008 page load and local refresh do not automatically check or download network releases');
 const invalid=await request(fixture,'/api/components',{component:'core',action:'check',url:'https://untrusted.browser-fixture.invalid/update'});
 assert.equal(invalid.status,400);assert.match(invalid.body.error,/URL|固定组件|请求无效/);
 assert.equal((await api(fixture,'/__opt_fixture_metrics')).networkRequests,0);
 record('OPT008 real API rejects an arbitrary source URL before any component network activity');
 await page.click(componentButton('core','check'));
 await eventually(async()=>(await page.text(componentCard('core'))).includes('检查中'),'SIMULATED checking progress');
 await eventually(()=>enabled(page,componentButton('core','download')),'SIMULATED checked release');
 assert.match(await page.text(componentCard('core')),/v99[.]0[.]0-fixture/);
 record('OPT008 explicit check displays checking and available version from SIMULATED network response');
 await page.click(componentButton('core','download'));
 await eventually(async()=>(await page.text(componentCard('core'))).includes('25%'),'SIMULATED download percentage');
 await page.screenshot('#componentUpdates','component-progress-desktop.png');
 await eventually(()=>enabled(page,componentButton('core','install')),'SIMULATED verified download ready');
 assert.match(await page.text(componentCard('core')),/已校验|可安装/);
 assert.equal((await api(fixture,'/__opt_fixture_metrics')).installRequests,0);
 record('OPT008 SIMULATED download progress reaches verified-ready text, without installing anything');
 const dialogs=result.dialogs.length;dialogChoices.push(false);await page.click(componentButton('core','install'));
 await eventually(()=>result.dialogs.length===dialogs+1,'install confirmation cancelled');
 assert.equal(result.dialogs.at(-1).accepted,false);
 assert.equal((await api(fixture,'/__opt_fixture_metrics')).installRequests,0);
 await assertIdle(fixture);record('OPT008 cancelling explicit installation confirmation sends no install request and stops no process');
 assert.equal((await api(fixture,'/__opt_fixture_metrics')).mockComponentRequests,2);
 await cleanToast(page);await page.screenshot('#componentUpdates','components-local-desktop.png');
}
*/
async function maintenanceSmoke(page,fixture){
 await reload(page);await page.click('.tab[data-view="maintenanceView"]');
 await eventually(async()=>(await page.text('#backupSection')).includes('备份与还原'),'maintenance backup section');
 assert.equal(await page.eval(()=>!!document.querySelector('#componentUpdates')),false);
 assert.equal(await page.eval(()=>!!document.querySelector('#componentList')),false);
 assert.ok((await page.text('#backupSection')).includes('导出完整备份'));
 await assertIdle(fixture);
 record('OPT024 maintenance keeps backup/restore and launcher/core logs; the component update UI is gone');
}
async function layoutSmoke(page,fixture){
 await page.send('Emulation.setDeviceMetricsOverride',{width:412,height:915,deviceScaleFactor:1,mobile:false});
 const overflow=async()=>assert.equal(await page.eval(()=>document.documentElement.scrollWidth<=innerWidth),true,'horizontal overflow at 412px');
 await page.click('.tab[data-view="overridesView"]');await eventually(()=>enabled(page,'#saveOverride'),'mobile override controls');await overflow();
 await setDetails(page,'#overridePreview',true);await page.click('#previewOverride');await eventually(async()=>!!await page.value('#finalConfigPreview'),'mobile preview');
 await page.screenshot('#overridesView','override-preview-mobile.png',true);
 await page.click('.tab[data-view="settingsView"]');await setDetails(page,'#connectionPolicyDetails',true);await overflow();
 const box=await page.eval(()=>{const e=document.querySelector('#saveConnectionPolicy').closest('section');e.scrollIntoView();const r=e.getBoundingClientRect();return{left:r.left,right:r.right,width:innerWidth}});
 assert.ok(box.left>=0&&box.right<=box.width);
 await cleanToast(page);await page.screenshot('section:has(#saveConnectionPolicy)','connection-policy-mobile.png');await overflow();
 await page.click('.tab[data-view="maintenanceView"]');await page.screenshot('#backupSection','maintenance-backup-mobile.png');await overflow();
 record('OPT005/007/008 forms and the maintenance backup section fit 412px without horizontal document overflow');
 await assertIdle(fixture);
 const metrics=await api(fixture,'/__opt_fixture_metrics');result.safety=metrics;
 assert.equal(metrics.runtimeFileAbsent,true);assert.equal(metrics.sourceUnchanged,true);assert.equal(metrics.networkRequests,0);assert.equal(metrics.installRequests,0);assert.equal(metrics.forbiddenRequests,0);assert.ok(metrics.formRequests>0);assert.ok(metrics.policySaves>=2);
 const dangerous=result.requests.filter(r=>r.path==='/api/connect'||r.path==='/api/disconnect'||r.path==='/api/import'&&!process.env.MIHOMOLITE_TEST_FOCUSED_ACCEPTANCE||r.path==='/api/profiles'&&r.method!=='GET'&&(r.method!=='POST'||r.action!=='update-policy')&&!process.env.MIHOMOLITE_TEST_FOCUSED_ACCEPTANCE);
 assert.deepEqual(dangerous,[]);assert.deepEqual(beforeUnloadChoices,[]);
 record('Final safety: no runtime YAML, connect/start/autostart/proxy requests, real component network, install or rollback');
}
// Tests use real Edge input and browser layout; all connection data are synthetic.
async function keypress(page,key,windowsVirtualKeyCode){
 const event={key,code:key,windowsVirtualKeyCode};
 await page.send('Input.dispatchKeyEvent',key==='Enter'?{type:'keyDown',text:'\r',unmodifiedText:'\r',...event}:{type:'rawKeyDown',...event});
 await page.send('Input.dispatchKeyEvent',{type:'keyUp',...event});
}
const radioValue=(page,selector)=>page.value(selector+' input[type="radio"]:checked');
const pickerOpen=page=>page.eval(()=>document.querySelector('#pagePickerToggle').getAttribute('aria-expanded')==='true');
async function chooseSegmentWithKeyboard(page,selector,value){
 const distance=await page.eval((selector,value)=>{
  const radios=[...document.querySelectorAll(selector+' input[type="radio"]')],current=radios.findIndex(radio=>radio.checked),target=radios.findIndex(radio=>radio.value===value);
  if(current<0||target<0||radios[current].disabled)throw Error('Radio group is not operable: '+selector);
  radios[current].focus({preventScroll:true});return (target-current+radios.length)%radios.length;
 },selector,value);
 for(let step=0;step<distance;step++)await keypress(page,'ArrowRight',39);
 await eventually(async()=>await radioValue(page,selector)===value,'native radio selected: '+value);
}
async function connectionModeKeyboardSmoke(page,fixture){
 await page.click('.tab[data-view="connectionView"]');
 await eventually(()=>page.eval(()=>canSelectConnectionMode(state)&&state.connectionMode==='system'),'idle system mode in isolated fixture');
 await page.eval(()=>{
  const original=api;
  globalThis.__micaMode={original,requests:[]};
  api=async(route,options)=>{
   if(route!=='/api/connection-mode')return original(route,options);
   const {mode}=JSON.parse(options.body);
   if(options.method!=='PUT'||!['system','tun'].includes(mode))throw Error('Unexpected synthetic mode change');
   globalThis.__micaMode.requests.push(mode);
   return {...state,connectionMode:mode};
  };
 });
 try{
  for(const mode of ['tun','system']){
   await chooseSegmentWithKeyboard(page,'#connectionMode',mode);
   await eventually(()=>page.eval(mode=>state.connectionMode===mode&&!connectionModeBusy,mode),'synthetic mode confirmed: '+mode);
   assert.equal(await radioValue(page,'#connectionMode'),mode);
   assert.match(await page.text('#footerSummary'),mode==='tun'?/TUN.*UAC/:/系统代理.*无需管理员权限/);
  }
  assert.deepEqual(await page.eval(()=>globalThis.__micaMode.requests),['tun','system']);
 }finally{await page.eval(()=>{api=globalThis.__micaMode.original;delete globalThis.__micaMode});await reload(page)}
 await assertIdle(fixture);record('OPT044 real arrow keys switch the native mode radios using synthetic PUT responses only');
}
async function assertFormControlFrames(page){
 const selectors=['#ruleType','#rulePolicy','#ruleValue','#ruleNote','#ruleTestKind','#ruleTestInput','#overrideScope','#overrideProfile','#connectionMaxRetries','#connectionInitialDelay','#proxyPortMode','#proxyPort','#backendPortMode','#panelPortMode','#webPortMode','#config','#overrideDNSServers'];
 const state=await page.eval(selectors=>{const resolve=variable=>{const probe=document.createElement('span');probe.style.color='var('+variable+')';document.body.append(probe);const value=getComputedStyle(probe).color;probe.remove();return value};if(document.activeElement instanceof HTMLElement)document.activeElement.blur();const line=resolve('--line');return{line,controls:selectors.map(selector=>{const element=document.querySelector(selector);if(!element)return{selector,missing:true};const style=getComputedStyle(element);return{selector,missing:false,width:style.borderTopWidth,style:style.borderTopStyle,color:style.borderTopColor}})}},selectors);
 for(const control of state.controls){assert.equal(control.missing,false,'control exists: '+control.selector);assert.equal(control.width,'1px','blurred field has a one-pixel frame: '+control.selector);assert.equal(control.style,'solid','blurred field frame is solid: '+control.selector);assert.equal(control.color,state.line,'blurred field frame uses the theme line color: '+control.selector)}
 const focused=await page.eval(()=>{const element=document.querySelector('#ruleValue');element.focus();const style=getComputedStyle(element),probe=document.createElement('span');probe.style.color='var(--accent)';document.body.append(probe);const accent=getComputedStyle(probe).color;probe.remove();return{active:document.activeElement===element,color:style.borderTopColor,accent}});assert.equal(focused.active,true);assert.equal(focused.color,focused.accent,'focused Add Rule input keeps its accent border');const switchBorder=await page.eval(()=>getComputedStyle(document.querySelector('#autoStart')).borderTopWidth);assert.equal(switchBorder,'0px','native-style settings switch keeps its intentional borderless track');await page.eval(()=>document.activeElement instanceof HTMLElement&&document.activeElement.blur());record('OPT-042 light/dark: Add Rule, tester, settings, override, port, YAML and DNS fields keep blurred theme borders while focus remains accented; settings switches stay borderless');
}
async function themeVisualSmoke(page,fixture){
 const theme=()=>page.eval(()=>document.documentElement.dataset.theme);
 const appearance=()=>page.eval(()=>document.documentElement.dataset.appearance);
 const assertPreference=async(value,resolved)=>{assert.equal(await appearance(),value);assert.equal(await radioValue(page,'#themeToggle'),value);assert.equal(await theme(),resolved);assert.equal(await page.eval(()=>getComputedStyle(document.documentElement).colorScheme),resolved);assert.equal(await page.eval(()=>document.querySelector('#themeToggle').getAttribute('aria-label')),'外观主题')};
 const media=async value=>{await page.send('Emulation.setEmulatedMedia',{features:[{name:'prefers-color-scheme',value}]});await eventually(()=>page.eval(value=>matchMedia('(prefers-color-scheme: dark)').matches===(value==='dark'),value),'emulated OS '+value)};
 const controlFits=async()=>{
  const layout=await page.eval(()=>{
   const group=document.querySelector('#themeToggle'),bounds=group.getBoundingClientRect();
   return {role:group.getAttribute('role'),left:bounds.left,right:bounds.right,viewport:document.documentElement.clientWidth,options:[...group.querySelectorAll('input[type="radio"]')].map(input=>{
    const label=input.nextElementSibling,r=label.getBoundingClientRect(),style=getComputedStyle(label);
    return {value:input.value,text:label.textContent,enabled:!input.disabled,name:input.name,checked:input.checked,width:r.width,height:r.height,fontSize:parseFloat(style.fontSize),fits:r.left>=bounds.left&&r.right<=bounds.right&&label.scrollWidth<=label.clientWidth+1};
   })};
  });
  assert.equal(layout.role,'radiogroup');assert.ok(layout.left>=0&&layout.right<=layout.viewport+1,JSON.stringify(layout));
  assert.deepEqual(layout.options.map(o=>[o.value,o.text]),[['system','自动'],['light','浅色'],['dark','深色']]);
  assert.equal(layout.options.filter(o=>o.checked).length,1);
  for(const option of layout.options)assert.ok(option.enabled&&option.name==='themePreference'&&option.width>=32&&option.height>=26&&option.fontSize>=12&&option.fits,JSON.stringify(option));
 };
 const views=['connectionView','rulesView','overridesView','settingsView','maintenanceView'];
 const navigate=async view=>{await page.click('.tab[data-view="'+view+'"]');await eventually(()=>page.eval(view=>document.querySelector('#'+view).classList.contains('active'),view),'theme navigation '+view);assert.equal(await page.eval(()=>document.querySelector('#draftDecision').open),false,'clean theme navigation must not open draft guard');if(view==='rulesView')await eventually(()=>enabled(page,'#addRule'),'theme rules loaded');if(view==='overridesView')await eventually(()=>enabled(page,'#saveOverride'),'theme overrides loaded')};
 const toggleTo=async value=>{
  await chooseSegmentWithKeyboard(page,'#themeToggle',value);
  const resolved=value==='system'?await page.eval(()=>matchMedia('(prefers-color-scheme: dark)').matches?'dark':'light'):value;
  await assertPreference(value,resolved);await controlFits();
  const current=await page.eval(()=>[...document.querySelectorAll('#mainTabs [aria-current="page"]')].map(tab=>tab.classList.contains('active')));
  assert.deepEqual(current,[true],'exactly one current and visually selected page');
 };
 const fit=async(width,view,form=false)=>{const geometry=await page.eval(()=>({width:innerWidth,scrollWidth:document.documentElement.scrollWidth,offenders:[...document.querySelectorAll('main *')].filter(e=>e.getClientRects().length&&getComputedStyle(e).position!=='fixed').map(e=>({id:e.id,tag:e.tagName,left:e.getBoundingClientRect().left,right:e.getBoundingClientRect().right})).filter(e=>e.left<-.5||e.right>innerWidth+.5).slice(0,12)}));assert.ok(geometry.scrollWidth<=geometry.width,'OPT021 horizontal overflow '+width+' '+view+(form?' add-rule form':'')+': '+JSON.stringify(geometry))};
 try{
  assert.equal(await page.eval(()=>localStorage.getItem('mihomolite.appearance.v1')),null,'fresh isolated Edge profile must have no theme preference');
   assert.equal(await appearance(),'system','fresh appearance must follow OS');await media('light');await eventually(async()=>await theme()==='light','default system follows OS light');await assertPreference('system','light');
   const logo=await page.eval(()=>{const icon=document.querySelector('header .mark');return {svg:icon instanceof SVGSVGElement,hasMark:!!icon.querySelector('path'),size:new TextEncoder().encode(icon.outerHTML).length}});
   assert.ok(logo.svg&&logo.hasMark&&logo.size<1024,'inline SVG uses no image request');record('OPT044 fresh Edge follows OS light and displays a sub-1KB inline SVG');
  const controlGeometry=await page.eval(()=>{const button=document.querySelector('#themeToggle'),s=getComputedStyle(button),r=button.getBoundingClientRect();const probe=document.createElement('div');probe.className='connection running busy';probe.innerHTML='<div class="status"><span class="dot"></span><span>SIMULATED busy</span></div>';document.body.append(probe);const dot=getComputedStyle(probe.querySelector('.dot'));const normalizer=document.createElement('span');normalizer.style.color='var(--amber)';probe.append(normalizer);const colors={busy:dot.backgroundColor,expected:getComputedStyle(normalizer).color};probe.className='connection busy';colors.busyStopped=getComputedStyle(probe.querySelector('.dot')).backgroundColor;probe.className='connection running attention';colors.attentionRunning=getComputedStyle(probe.querySelector('.dot')).backgroundColor;colors.attentionLabel=getComputedStyle(probe.querySelector('.status')).color;probe.remove();return{width:r.width,height:r.height,padding:[s.paddingTop,s.paddingRight,s.paddingBottom,s.paddingLeft],...colors}});
  await controlFits();assert.equal(controlGeometry.busy,controlGeometry.expected,'busy amber must override running green');assert.equal(controlGeometry.busyStopped,controlGeometry.expected,'busy amber also applies while stopped');assert.equal(controlGeometry.attentionRunning,controlGeometry.expected,'running attention dot must stay amber');assert.equal(controlGeometry.attentionLabel,controlGeometry.expected,'running attention label must stay amber');
  // A temporary synthetic rule action exercises real Edge hover without mutating fixture rules.
  await page.eval(()=>{const button=document.createElement('button');button.id='themeHoverProbe';button.className='icon-button';button.textContent='合成悬停检查';button.style.cssText='position:fixed;left:20px;top:20px;z-index:9999';document.body.append(button)});
  try{await page.send('Input.dispatchMouseEvent',{type:'mouseMoved',x:50,y:35});await page.eval(()=>new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve))));await eventually(()=>page.eval(()=>{const p=document.querySelector('#themeHoverProbe');return p.matches(':hover')&&getComputedStyle(p).color===getComputedStyle(document.body).color}),'light rule action hover must use readable theme text color')}finally{await page.eval(()=>document.querySelector('#themeHoverProbe')?.remove())}
  record('OPT044 native theme radios stay readable; busy/attention dot stays amber and hover retains readable text');
  await toggleTo('dark');assert.equal(await page.eval(()=>localStorage.getItem('mihomolite.appearance.v1')),'dark');await reload(page);assert.equal(await theme(),'dark','reload must preserve dark preference');
  await toggleTo('light');assert.equal(await page.eval(()=>localStorage.getItem('mihomolite.appearance.v1')),'light');await reload(page);assert.equal(await theme(),'light','reload must preserve light preference');record('OPT039 keyboard selection and actual reload preserve legacy light/dark preferences');
  await toggleTo('system');assert.equal(await page.eval(()=>localStorage.getItem('mihomolite.appearance.v1')),'system');await reload(page);await assertPreference('system','light');
  await media('dark');await eventually(async()=>await theme()==='dark','system dynamically follows OS dark');await assertPreference('system','dark');await media('light');await eventually(async()=>await theme()==='light','system dynamically follows OS light');
  await toggleTo('light');await media('dark');await assertPreference('light','light');await toggleTo('dark');await media('light');await assertPreference('dark','dark');
  await page.eval(()=>{localStorage.removeItem('mihomolite.appearance.v1');dispatchEvent(new StorageEvent('storage',{key:null,newValue:null,storageArea:localStorage,url:location.href}))});await assertPreference('system','light');await media('dark');await eventually(async()=>await theme()==='dark','storage clear resumes OS following');await assertPreference('system','dark');await media('light');
  record('OPT039 system preference persists, only system responds to OS media changes, and storage clear restores OS following');
  await page.eval(()=>{globalThis.__themeSetItemDescriptor=Object.getOwnPropertyDescriptor(Storage.prototype,'setItem');Object.defineProperty(Storage.prototype,'setItem',{configurable:true,writable:true,value(){throw new DOMException('Synthetic storage denial','SecurityError')}})});
  try{for(const value of ['dark','light','system']){await toggleTo(value);assert.match(await page.text('#toast'),/无法保存偏好/)}}finally{await page.eval(()=>{Object.defineProperty(Storage.prototype,'setItem',globalThis.__themeSetItemDescriptor);delete globalThis.__themeSetItemDescriptor})}
  assert.equal(await page.eval(()=>{localStorage.setItem('__themeStorageProbe','ok');const value=localStorage.getItem('__themeStorageProbe');localStorage.removeItem('__themeStorageProbe');return value}),'ok');record('OPT039 denied Storage.setItem still permits all three selections and original storage descriptor is restored');
  // A theme storage event must not disturb an actual unsaved YAML draft or invoke its guard.
  await navigate('connectionView');await setDetails(page,'#profileTools',true);await page.click('#paste');await page.fill('#config','# OPT021 synthetic unsaved appearance draft');
  const draftBefore=await page.eval(()=>({content:document.querySelector('#config').value,status:document.querySelector('#yamlDraftStatus').textContent,storage:Object.fromEntries(Object.keys(localStorage).filter(key=>key!=='mihomolite.appearance.v1').map(key=>[key,localStorage.getItem(key)]))}));
  const dialogsBefore=result.dialogs.length;
  for(const value of ['dark','light','system',null]){await page.eval(value=>dispatchEvent(new StorageEvent('storage',{key:value===null?null:'mihomolite.appearance.v1',newValue:value,storageArea:localStorage,url:location.href})),value);await assertPreference(value||'system',value==='dark'?'dark':'light');assert.equal(await page.eval(()=>document.querySelector('#draftDecision').open),false,'theme storage event must not invoke draft guard');assert.deepEqual(await page.eval(()=>({content:document.querySelector('#config').value,status:document.querySelector('#yamlDraftStatus').textContent,storage:Object.fromEntries(Object.keys(localStorage).filter(key=>key!=='mihomolite.appearance.v1').map(key=>[key,localStorage.getItem(key)]))})),draftBefore)}
  assert.equal(result.dialogs.length,dialogsBefore);record('OPT021 theme storage events update appearance without opening guards or changing unsaved YAML/browser draft storage');
  // Open the real draft decision via guarded navigation, rather than bypassing its business logic.
  await page.send('Emulation.setDeviceMetricsOverride',{width:412,height:915,deviceScaleFactor:1,mobile:false});
  await page.click('.tab[data-view="settingsView"]');await eventually(()=>page.eval(()=>document.querySelector('#draftDecision').open),'real draft decision for canceled navigation');
  await page.click('#draftCancel');await eventually(()=>page.eval(()=>!document.querySelector('#draftDecision').open),'cancel real navigation');
  assert.equal(await pickerOpen(page),true,'cancel keeps the narrow picker open');assert.equal(await page.eval(()=>document.querySelector('#connectionView').classList.contains('active')),true,'cancel retains the current page');
  assert.equal(await page.value('#config'),draftBefore.content);record('OPT039 canceled page navigation keeps the unsaved draft and current view');
  await page.click('.tab[data-view="settingsView"]');await eventually(()=>page.eval(()=>document.querySelector('#draftDecision').open),'real draft decision for backdrop');
  const backdropState=selector=>page.eval(selector=>{const dialog=document.querySelector(selector),backdrop=getComputedStyle(dialog,'::backdrop');return{open:dialog.open,backdrop:backdrop.backdropFilter||backdrop.webkitBackdropFilter,dialogFilter:getComputedStyle(dialog).filter,dialogBackdrop:getComputedStyle(dialog).backdropFilter,ancestors:[document.documentElement,document.body,document.querySelector('main'),...dialog.querySelectorAll('*')].map(e=>({id:e.id,filter:getComputedStyle(e).filter,backdrop:getComputedStyle(e).backdropFilter})).filter(e=>e.filter!=='none'||e.backdrop!=='none')}},selector);
  const assertBackdrop=async(selector,reduced)=>{const state=await backdropState(selector);assert.equal(state.open,true);assert.equal(state.dialogFilter,'none','dialog text must not be blurred');assert.equal(state.dialogBackdrop,'none','dialog itself must not backdrop-blur');assert.deepEqual(state.ancestors,[],'blur must stay on the backdrop pseudo element');if(reduced)assert.equal(state.backdrop,'none','reduced-motion must remove backdrop blur');else assert.match(state.backdrop,/blur\(6px\)/,'ordinary dialog backdrop should blur only the mask')};
  await page.send('Emulation.setEmulatedMedia',{features:[{name:'prefers-reduced-motion',value:'no-preference'}]});
  for(const selector of ['#draftDecision','#subscriptionDiff']){
   if(selector==='#subscriptionDiff')await page.eval(()=>{document.querySelector('#subscriptionDiff').showModal()});
   await assertBackdrop(selector,false);
   await page.send('Emulation.setEmulatedMedia',{features:[{name:'prefers-reduced-motion',value:'reduce'}]});assert.equal(await page.eval(()=>matchMedia('(prefers-reduced-motion: reduce)').matches),true);await assertBackdrop(selector,true);
   await page.send('Emulation.setEmulatedMedia',{features:[{name:'prefers-reduced-motion',value:'no-preference'}]});await assertBackdrop(selector,false);
   if(selector==='#subscriptionDiff')await page.eval(()=>document.querySelector('#subscriptionDiff').close());else{await page.click('#draftDiscard');await eventually(()=>page.eval(()=>!document.querySelector('#draftDecision').open),'discard synthetic appearance draft');await navigate('connectionView')}
  }
  await page.send('Emulation.setEmulatedMedia',{features:[]});record('OPT021 both dialogs blur only their backdrop; reduced-motion removes blur and no-preference restores it without blurring content');
  for(const value of ['light','dark']){
   await toggleTo(value);
   for(const [width,height] of [[320,800],[412,915],[820,900],[821,900],[1280,900]]){
    await page.send('Emulation.setDeviceMetricsOverride',{width,height,deviceScaleFactor:1,mobile:false});
    for(const view of views){await navigate(view);await toggleTo(value==='light'?'dark':'light');await toggleTo(value);await fit(width,view);if(view==='rulesView'){await page.click('#addRule');await eventually(()=>visible(page,'#ruleForm'),'visible clean add-rule form');await assertFormControlFrames(page);await fit(width,view,true);await page.click('#cancelRule');await eventually(async()=>!await visible(page,'#ruleForm'),'clean add-rule form closed');assert.equal(await page.eval(()=>document.querySelector('#draftDecision').open),false)}}
    record('OPT021 '+value+' '+width+'px: five pages navigate across theme switches and fit document width, including open add-rule form');
   }
   await page.send('Emulation.setDeviceMetricsOverride',{width:1280,height:900,deviceScaleFactor:1,mobile:false});
   for(const [view,name] of [['connectionView','home'],['settingsView','settings']]){await navigate(view);await cleanToast(page);await page.eval(()=>scrollTo(0,0));await page.screenshot('main','mica-'+name+'-'+value+'.png',true)}
  }
  await assertIdle(fixture);record('OPT021 home/settings light/dark screenshots use synthetic fixture data only; no core/proxy connection');
 }finally{
  // Restore test-only overrides even if a visual assertion fails.
  await page.eval(()=>{if(globalThis.__themeSetItemDescriptor){Object.defineProperty(Storage.prototype,'setItem',globalThis.__themeSetItemDescriptor);delete globalThis.__themeSetItemDescriptor}document.querySelector('#subscriptionDiff').close()});
  await page.send('Emulation.setEmulatedMedia',{features:[]});
  await page.send('Emulation.setDeviceMetricsOverride',{width:1200,height:1050,deviceScaleFactor:1,mobile:false});
  if(await page.eval(()=>document.querySelector('#draftDecision').open))await page.click('#draftDiscard');
  if(await page.eval(()=>document.querySelector('#config').classList.contains('visible'))){await page.click('#cancel');if(await page.eval(()=>document.querySelector('#draftDecision').open))await page.click('#draftDiscard')}
  await toggleTo('light');await reload(page);
 }
}
async function homeStateVisualSmoke(page,fixture){
 // Keep the approved OPT039 reference read-only as historical evidence.
 const response=await fetch(fixture.url+'/__opt_fixture_home_reference',{headers:{[fixtureHeader]:fixture.token},redirect:'error',signal:AbortSignal.timeout(6000)});
 assert.equal(response.status,200);assert.equal(crypto.createHash('sha256').update(Buffer.from(await response.arrayBuffer())).digest('hex'),referenceSHA256);
 result.micaHome={historicalReferenceSHA256:referenceSHA256,states:[]};
 const states={empty:['未连接','添加第一份配置'],ready:['未连接','准备连接'],online:['已连接','系统代理已开启'],issue:['需要处理','系统代理未开启'],pending:['已连接','系统代理已开启'],tunReady:['未连接','准备连接 TUN'],tunOnline:['已连接','TUN 已连接'],tunWaiting:['正在处理','正在处理连接…']};
 await page.click('.tab[data-view="connectionView"]');
 await page.eval(()=>{globalThis.__homeVisual={state,latest:state,api,applyState};applyState=s=>{globalThis.__homeVisual.latest=s};const note=document.createElement('div');note.id='simulatedHomeStatus';note.textContent='合成测试数据 · 未连接真实代理';note.style.cssText='position:fixed;right:10px;bottom:8px;z-index:100;padding:4px 8px;background:#fff6df;color:#513600;border-radius:5px;font:12px/1.4 system-ui;pointer-events:none';document.body.append(note)});
 try{
  for(const theme of ['light','dark']){
   await page.eval(theme=>applyTheme(theme),theme);
   for(const width of [1280,821,820,412,320]){
    const mobile=width<=820;
    await page.send('Emulation.setDeviceMetricsOverride',{width,height:900,deviceScaleFactor:1,mobile:false});
    for(const [name,[status,title]] of Object.entries(states)){
     const shown=await page.eval(async(name,fixture)=>{
      const prior=globalThis.__homeVisual,hasConfig=name!=='empty',running=['online','pending','issue','tunOnline'].includes(name),pending=name==='pending',busy=name==='tunWaiting',tun=name.startsWith('tun');
      const profiles=hasConfig?fixture.profiles.map((p,i)=>({id:p.id,name:'SIMULATED '+(i?'Beta':'Alpha'),source:'local',active:pending?i===1:i===0,size:128,pending:pending&&i===1})):[];
      api=(route,options)=>route==='/api/profiles'?Promise.resolve({profiles,activeId:profiles.find(p=>p.active)?.id||''}):route==='/api/diagnostics'?Promise.resolve({core:{status:'ok',detail:'SIMULATED core'},port:{status:'ok',detail:'SIMULATED port'},proxy:{status:'warning',detail:'SIMULATED proxy'},reason:'SIMULATED diagnosis only',actions:[]}):prior.api(route,options);
      const s={...prior.state,busy,version:fixture.version,running,proxyEnabled:running&&!tun&&name!=='issue',connectionMode:tun?'tun':'system',tunEnabled:name==='tunOnline',hasConfig,profileCount:profiles.length,configName:hasConfig?(pending?'SIMULATED Beta':'SIMULATED Alpha'):'',runningProfileId:running?fixture.profiles[0].id:'',runningProfileName:running?'SIMULATED Alpha':'',profilePending:pending,canConnect:hasConfig&&!running&&!busy,canDisconnect:running||busy,coreReady:true,panelReady:true,hasPanelURL:running&&name!=='issue',panelURL:'/synthetic-panel',lastError:'',connectionError:'',proxyError:'',connectionRetry:{}};
      const q=id=>document.getElementById(id),box=e=>{const r=e.getBoundingClientRect();return {top:r.top,bottom:r.bottom,left:r.left,right:r.right,width:r.width}};
      q('connectionDetails').open=false;q('profileTools').open=false;render(s);await loadProfiles();scrollTo(0,0);
      const header=document.querySelector('.topbar'),card=document.querySelector('.connection-card'),nav=q('mainTabs'),active=document.querySelector('#profileList .profile-card.active');
      const headBounds=box(header),brand=document.querySelector('.brand'),controls=[brand,q('themeToggle'),q('pagePickerToggle'),...nav.querySelectorAll('button')].filter(e=>e.getClientRects().length).map(box),range=document.createRange();range.selectNodeContents(brand.querySelector('h1'));
      return {status:q('connectionStateLabel').textContent,title:q('statusText').textContent,label:q('connectionProfileLabel').textContent,profile:q('connectionProfileName').textContent,next:q('selectedProfileName').textContent,nextHidden:q('nextProfileFact').hidden,emptyHidden:q('emptyStart').hidden,factsHidden:q('connectionFacts').hidden,detailsHidden:q('connectionDetails').hidden,detailsOpen:q('connectionDetails').open,toolsOpen:q('profileTools').open,profilesHidden:q('profileSection').hidden,diagnose:!q('diagnosePrimary').hidden,toggleHidden:q('toggle').hidden,togglePrimary:q('toggle').classList.contains('primary'),toggleLabel:q('toggle').textContent,toggleDisabled:q('toggle').disabled,restart:!!q('restart').getClientRects().length&&q('restart').classList.contains('primary'),panel:!q('panel').hidden&&!!q('panel').getClientRects().length&&!!q('panel').closest('.connection-controls')&&!q('panel').closest('details'),footer:q('footerSummary').textContent,mode:q('connectionMode').querySelector(':checked').value,disabled:[...q('connectionMode').querySelectorAll('input')].map(radio=>radio.disabled),modeAria:q('connectionMode').getAttribute('aria-disabled'),stripe:active?getComputedStyle(active,'::before').backgroundImage:null,theme:document.documentElement.dataset.theme,mainMax:getComputedStyle(document.querySelector('main')).maxWidth,cardTop:box(card).top,cardRadius:getComputedStyle(card).borderRadius,sticky:getComputedStyle(header).position,blur:getComputedStyle(header).backdropFilter,header:headBounds,controls,brandLines:new Set([...range.getClientRects()].map(r=>r.top)).size,tabsVisible:!!nav.getClientRects().length,toggleVisible:!!q('pagePickerToggle').getClientRects().length,expanded:q('pagePickerToggle').getAttribute('aria-expanded'),scroll:document.documentElement.scrollWidth,client:document.documentElement.clientWidth};
     },name,fixture);
     const scope=theme+' '+width+'px '+name,empty=name==='empty',pending=name==='pending',running=['online','issue','pending','tunOnline'].includes(name),tun=name.startsWith('tun'),busy=name==='tunWaiting';
     assert.equal(shown.status,status,scope);assert.equal(shown.title,title,scope);assert.equal(shown.theme,theme,scope);
     assert.equal(shown.emptyHidden,!empty,scope);assert.equal(shown.factsHidden,empty,scope);assert.equal(shown.profilesHidden,empty,scope);assert.equal(shown.detailsHidden,empty,scope);assert.equal(shown.detailsOpen,false,scope);assert.equal(shown.toolsOpen,false,scope);
     assert.equal(shown.label,running?'生效配置':'已选配置',scope);assert.equal(shown.profile,empty?'尚未添加配置':'SIMULATED Alpha',scope);assert.equal(shown.nextHidden,!pending,scope);if(pending)assert.equal(shown.next,'SIMULATED Beta',scope);
     assert.equal(shown.toggleHidden,empty,scope);assert.equal(shown.togglePrimary,!running&&!busy,scope);assert.equal(shown.toggleDisabled,empty,scope);assert.equal(shown.restart,pending,scope);assert.equal(shown.diagnose,name==='issue',scope);assert.equal(shown.panel,['online','pending','tunOnline'].includes(name),scope);
     assert.match(shown.footer,tun?/TUN 模式.*UAC/:/系统代理模式.*无需管理员权限/,scope);
     assert.equal(shown.mode,tun?'tun':'system',scope);assert.deepEqual(shown.disabled,[running||busy,running||busy],scope);assert.equal(shown.modeAria,String(running||busy),scope);
     if(busy)assert.equal(shown.toggleLabel,'取消 TUN 连接',scope);
     if(!empty)assert.match(shown.stripe,/linear-gradient/,scope);
     assert.equal(shown.mainMax,'980px',scope);assert.equal(shown.cardRadius,'20px',scope);assert.equal(shown.sticky,'sticky',scope);assert.match(shown.blur,/blur\(16px\)/,scope);
     assert.ok(shown.cardTop>shown.header.bottom&&shown.scroll<=shown.client+1&&shown.brandLines===1,scope+' width and vertical layout');
     assert.equal(shown.expanded,'false',scope);assert.equal(shown.tabsVisible,!mobile,scope);assert.equal(shown.toggleVisible,mobile,scope);
     for(const box of shown.controls)assert.ok(box.left>=shown.header.left-.5&&box.right<=shown.header.right+.5,scope+' misplaced header item: '+JSON.stringify(shown));
     if(!mobile)assert.ok(Math.max(...shown.controls.map(r=>r.top))<Math.min(...shown.controls.map(r=>r.bottom)),scope+' desktop header items share one row');
     result.micaHome.states.push({theme,width,name,cardTop:shown.cardTop});
     if(name==='ready'){
      if(mobile){
       await page.eval(()=>document.querySelector('#pagePickerToggle').focus());await keypress(page,'Enter',13);await eventually(()=>pickerOpen(page),'keyboard opens narrow navigation');
       const popup=await page.eval(()=>{const nav=document.querySelector('#mainTabs'),r=nav.getBoundingClientRect();return {pos:getComputedStyle(nav).position,left:r.left,right:r.right,cardTop:document.querySelector('.connection-card').getBoundingClientRect().top,count:nav.querySelectorAll('button').length,current:nav.querySelector('[aria-current="page"]').dataset.view}});
       assert.equal(popup.pos,'absolute');assert.ok(popup.left>=0&&popup.right<=shown.client+.5,scope+' popup fit '+JSON.stringify(popup));assert.equal(popup.cardTop,shown.cardTop);assert.equal(popup.count,5);assert.equal(popup.current,'connectionView');
       await keypress(page,'Tab',9);assert.equal(await page.eval(()=>document.activeElement.dataset.view),'connectionView');await keypress(page,'Escape',27);await eventually(async()=>!await pickerOpen(page),'Escape closes narrow navigation');assert.equal(await page.eval(()=>document.activeElement.id),'pagePickerToggle');
       await page.click('#pagePickerToggle');assert.equal(await pickerOpen(page),true);await page.click('header .brand h1');assert.equal(await pickerOpen(page),false);
      }
      if(width===1280||width===320)await page.screenshot('main','mica-home-ready-'+theme+'-'+width+'.png',true);
     }
     if(name==='online'&&(width===1280||width===412))await page.screenshot('main','mica-home-online-'+theme+'-'+width+'.png',true);
     if(name==='issue'&&width===412){await page.click('#diagnosePrimary');assert.equal(await detailsOpen(page,'#connectionDetails'),true);await eventually(async()=>/SIMULATED/.test(await page.text('#diagnosticReason')),'synthetic primary diagnosis');await setDetails(page,'#connectionDetails',false)}
    }
    record('OPT044 '+theme+' '+width+'px: eight synthetic home states, panel availability, mode guards, header fit and responsive navigation');
   }
  }
 }finally{
  await page.eval(async()=>{const prior=globalThis.__homeVisual;api=prior.api;applyState=prior.applyState;document.querySelector('#simulatedHomeStatus').remove();render(prior.latest);await loadProfiles();delete globalThis.__homeVisual});
  await page.send('Emulation.setDeviceMetricsOverride',{width:1200,height:1050,deviceScaleFactor:1,mobile:false});
  await page.eval(()=>applyTheme('light'));await reload(page);
 }
 await assertIdle(fixture);record('OPT044 simulated window restored to idle fixture; historical OPT039 preview hash unchanged');
}

async function subscriptionDOMSmoke(page,fixture){
 // Synthetic quota cases invoke the real renderer without API, filesystem or backend mutations.
 const cases=await page.eval(()=>{
  const checkedAt='2030-01-01T00:00:00Z',base={upload:1024,download:2048,total:8192,checkedAt};
  return [
   ['trusted',base,true],['zero-used',{...base,upload:0,download:0},true],['at-limit',{...base,upload:4096,download:4096},true],
   ['unknown',null,false],['nodes',{...base,source:'nodes'},false],['mixed',{...base,source:'mixed'},false],
   ['remaining-only',{remaining:12*1024**3,source:'nodes',checkedAt},false],['partial',{upload:1024,total:10240,checkedAt},false],
   ['zero-total',{...base,total:0},false],['over-limit',{...base,upload:8192,download:4096},false],
   ['negative',{used:-1,total:10240,checkedAt},false],['sum-overflow',{upload:Number.MAX_SAFE_INTEGER,download:1,total:10240,checkedAt},false]
  ].map(([name,traffic,expected])=>{const host=document.createElement('div');renderSubscriptionStatus(host,{traffic,lastUpdate:{status:'success',at:checkedAt}});const card=host.querySelector('section[data-kind="traffic"]'),progress=card?.querySelector('progress'),details=card?.querySelector('.subscription-details');return{name,expected,progress:progress?{value:progress.value,max:progress.max,ariaLabel:progress.getAttribute('aria-label')}:null,labels:[...host.querySelectorAll('.quota-label')].map(e=>e.textContent),values:[...host.querySelectorAll('.quota-value')].map(e=>e.textContent),percent:host.querySelector('.subscription-used-percent')?.textContent||'',detailsClosed:details?!details.open:null,estimate:host.querySelector('.subscription-estimate')?.textContent||'',empty:host.querySelector('.subscription-quota-empty')?.textContent||''}})
 });
 for(const c of cases){assert.equal(!!c.progress,c.expected,'honest progress case '+c.name);assert.equal(c.detailsClosed,true,'subscription details start collapsed: '+c.name);if(c.name==='unknown')assert.match(c.empty,/暂不可识别/);if(['nodes','mixed','remaining-only'].includes(c.name))assert.match(c.estimate,/估算/)}
 assert.deepEqual(cases.find(c=>c.name==='trusted').labels,['剩余','已用','总额']);assert.deepEqual(cases.find(c=>c.name==='trusted').values,['5.00 KiB','3.00 KiB','8.00 KiB']);assert.equal(cases.find(c=>c.name==='trusted').percent,'38%');assert.deepEqual(cases.find(c=>c.name==='trusted').progress,{value:3072,max:8192,ariaLabel:'已使用套餐流量'});
 const estimate=cases.find(c=>c.name==='remaining-only');assert.deepEqual(estimate.labels,['剩余']);assert.deepEqual(estimate.values,['12.0 GiB']);assert.equal(estimate.progress,null);assert.match(estimate.estimate,/节点提示.*估算/);
 record('OPT023 renderer: trusted quota shows remaining / used / total and accessible 38% progress; estimates omit unknown used/total and never fabricate progress');
 const backendBefore=await api(fixture,'/api/profiles'),metricsBefore=await api(fixture,'/__opt_fixture_metrics');const mutationsBefore=result.requests.filter(r=>r.method!=='GET').length;
 try{
  await page.eval(async()=>{
   const list=document.querySelector('#profileList');globalThis.__quotaDOMRestore={children:[...list.childNodes],names:profileNames,active:activeProfileID};
   globalThis.__quotaProfileFixture=[
    {id:'c'.repeat(64),name:'合成订阅：这是一个较长的配置名称用于验证窄屏换行与完整展示'.repeat(2),source:'subscription',active:true,hasUpdateDiff:true,updatedAt:'2030-01-01T00:00:00Z',size:200,nodes:26,traffic:{upload:1024,download:2048,total:8192,expire:1893456000,checkedAt:'2030-01-01T00:00:00Z'},lastUpdate:{status:'failed',at:'2030-01-01T00:00:00Z',message:'合成下载失败，请重试'},autoUpdateHours:24,nextUpdateAt:'2030-01-01T00:15:00Z',updateRetry:{consecutiveFailures:2,retryAt:'2030-01-01T00:15:00Z'},updatePolicy:{mode:'auto',conditional:true,failureBackoff:true}},
    {id:'d'.repeat(64),name:'合成节点估算订阅',source:'subscription',active:false,size:200,nodes:14,traffic:{remaining:12*1024**3,source:'nodes',checkedAt:'2030-01-01T00:00:00Z'},lastUpdate:{status:'success',at:'2030-01-01T00:00:00Z',auto:true},autoUpdateHours:12,nextUpdateAt:'2030-01-01T12:00:00Z',updatePolicy:{mode:'proxy',userAgent:'synthetic/1',conditional:false,failureBackoff:true}},
    {id:'f'.repeat(64),name:'合成信息未知订阅',source:'subscription',active:false,size:200,nodes:1,autoUpdateHours:0,updatePolicy:{mode:'direct'}},
    {id:'e'.repeat(64),name:'合成本地 YAML',source:'local',active:false,size:200,nodes:4}
   ];const originalAPI=api;api=async(route,options)=>route==='/api/profiles'?{activeId:'c'.repeat(64),pending:false,profiles:globalThis.__quotaProfileFixture}:originalAPI(route,options);try{await loadProfiles()}finally{api=originalAPI}
  });
  const cards=['#profileList .profile-card:nth-child(1)','#profileList .profile-card:nth-child(2)','#profileList .profile-card:nth-child(3)','#profileList .profile-card:nth-child(4)'];
  const summary=await page.eval(()=>{const rows=[...document.querySelectorAll('#profileList .profile-card')];return{count:rows.length,subscriptionCount:rows.filter(row=>row.classList.contains('subscription-card')).length,names:rows.map(row=>row.querySelector('.profile-name')?.textContent||''),localHasDetails:!!rows[3]?.querySelector('.subscription-details'),localHasQuota:!!rows[3]?.querySelector('[data-kind="traffic"]')}});
  assert.equal(summary.count,4);assert.equal(summary.subscriptionCount,3);assert.match(summary.names[1],/节点估算/);assert.equal(summary.localHasDetails,false);assert.equal(summary.localHasQuota,false);
  const initial=await page.eval(cards=>cards.map(card=>{const row=document.querySelector(card),buttons=row.querySelector('.profile-buttons'),menu=row.querySelector('.profile-more');return{detailsOpen:!!row.querySelector('.subscription-details')?.open,direct:[...buttons.querySelectorAll(':scope > button')].map(button=>button.textContent),summaryTag:menu.querySelector(':scope > summary').tagName,summaryLabel:menu.querySelector(':scope > summary').getAttribute('aria-label'),menuItems:[...menu.querySelectorAll('.profile-more-menu button')].map(button=>button.textContent),trafficText:row.querySelector('.subscription-traffic')?.textContent||'',quotaLabels:[...row.querySelectorAll('.quota-label')].map(el=>el.textContent),quotaValues:[...row.querySelectorAll('.quota-value')].map(el=>el.textContent),progress:row.querySelector('progress')?.getAttribute('aria-label')||'',percent:row.querySelector('.subscription-used-percent')?.textContent||'',estimate:row.querySelector('.subscription-estimate')?.textContent||'',failure:row.querySelector('.subscription-update-failure')?.textContent||'',empty:row.querySelector('.subscription-quota-empty')?.textContent||''}}),cards);
  assert.deepEqual(initial.map(row=>row.detailsOpen),[false,false,false,false],'subscription details start collapsed');
  assert.deepEqual(initial[0].quotaLabels,['剩余','已用','总额']);assert.equal(initial[0].percent,'38%');assert.equal(initial[0].progress,'已使用套餐流量');assert.match(initial[0].failure,/合成下载失败/);assert.ok(initial[0].direct.includes('重试更新'),'failed update remains directly retryable');
  assert.equal(await visible(page,cards[0]+' .subscription-update-failure'),true,'failure stays outside collapsed details');assert.equal(await visible(page,cards[0]+' .profile-retry-button'),true,'retry stays directly visible');
  assert.deepEqual(initial[1].quotaLabels,['剩余']);assert.deepEqual(initial[1].quotaValues,['12.0 GiB']);assert.match(initial[1].estimate,/节点提示.*估算/);assert.equal(initial[1].progress,'','estimate has no progress');
  assert.match(initial[2].empty,/暂不可识别/);assert.match(initial[2].trafficText,/自动更新/,'quota-free subscription retains its schedule in details');
  assert.deepEqual(initial.map(row=>row.summaryTag),['SUMMARY','SUMMARY','SUMMARY','SUMMARY']);assert.deepEqual(initial.map(row=>row.summaryLabel),summary.names.map(name=>'更多配置操作：'+name),'More summaries have accessible names');
  assert.deepEqual(initial.map(row=>row.menuItems),[['修改订阅地址','订阅下载设置','查看更新对比','重命名'],['修改订阅地址','订阅下载设置','重命名','删除'],['修改订阅地址','订阅下载设置','重命名','删除'],['重命名','删除']]);assert.deepEqual(initial[3].direct,['切换']);
  const diffMenu=cards[0]+' .profile-more';
   await page.eval(()=>{
    globalThis.__savedDiffAPI=api;globalThis.__diffRequests=[];
    api=(route,options)=>{
     if(route!=='/api/profiles/'+'c'.repeat(64)+'/update-diff')return globalThis.__savedDiffAPI(route,options);
     globalThis.__diffRequests.push(options?.method||'GET');return Promise.resolve({before:'mode: rule',after:'mode: direct',at:'2030-01-01T00:00:00Z'});
    };
   });
   try{
    await setDetails(page,diffMenu,true);await page.click(diffMenu+' button','查看更新对比');
    await eventually(()=>visible(page,'#subscriptionDiffContent'),'read-only comparison content');
    assert.match(await page.text('#subscriptionBefore'),/mode: rule/);assert.match(await page.text('#subscriptionAfter'),/mode: direct/);
    assert.deepEqual(await page.eval(()=>globalThis.__diffRequests),['GET']);await keypress(page,'Escape',27);
    await eventually(async()=>!await detailsOpen(page,'#subscriptionDiff'),'Escape closes comparison');
    record('OPT044 only a stored comparison exposes the read-only dialog; no rollback or mutation');
   }finally{await page.eval(()=>{api=globalThis.__savedDiffAPI;delete globalThis.__savedDiffAPI;delete globalThis.__diffRequests;document.querySelector('#subscriptionDiff').close()})}
   const details=cards[0]+' .subscription-details';await setDetails(page,details,true);assert.equal(await visible(page,details+' .subscription-details-content'),true);
  const detailsContent=await page.eval(selector=>{const row=document.querySelector(selector),dl=row.querySelector('.subscription-quota-breakdown'),schedule=row.querySelector('.subscription-schedule');return{status:row.querySelector('.subscription-update-status')?.textContent||'',breakdown:[...dl.querySelectorAll('dt')].map((term,index)=>term.textContent+' '+dl.querySelectorAll('dd')[index].textContent).join(' · '),checkedAt:formatTime('2030-01-01T00:00:00Z'),expiry:formatTime(1893456000000),schedule:schedule?.textContent||'',selectLabel:schedule?.querySelector('select')?.getAttribute('aria-label')||''}},cards[0]);
  assert.match(detailsContent.status,/手动更新.*最近更新失败.*合成下载失败/);for(const label of ['上传 1.00 KiB','下载 2.00 KiB','信息读取 '+detailsContent.checkedAt,'到期时刻 '+detailsContent.expiry,'数据来源 订阅响应头'])assert.ok(detailsContent.breakdown.includes(label),'details retain '+label);assert.match(detailsContent.schedule,/自动更新.*每天.*退避重试.*下载 自动（推荐）.*连续自动更新失败 2 次/);assert.equal(detailsContent.selectLabel,summary.names[0]+'的自动更新频率');
  await setDetails(page,cards[1]+' .subscription-details',true);const estimateDetails=await page.eval(selector=>{const row=document.querySelector(selector);return{status:row.querySelector('.subscription-update-status').textContent,source:[...row.querySelectorAll('.subscription-quota-breakdown dt')].map((term,index)=>[term.textContent,term.nextElementSibling.textContent]).find(([label])=>label==='数据来源')?.[1],schedule:row.querySelector('.subscription-schedule').textContent}},cards[1]);assert.match(estimateDetails.status,/自动更新.*最近更新成功/);assert.match(estimateDetails.source,/节点提示.*估算/);assert.match(estimateDetails.schedule,/每 12 小时.*下载 当前代理.*已设置高级选项/);
  await setDetails(page,cards[1]+' .subscription-details',true);await page.eval(async()=>{const originalAPI=api;api=async(route,options)=>route==='/api/profiles'?{activeId:'c'.repeat(64),pending:false,profiles:globalThis.__quotaProfileFixture}:originalAPI(route,options);try{await loadProfiles()}finally{api=originalAPI}});assert.deepEqual(await page.eval(cards=>cards.map(card=>!!document.querySelector(card+' .subscription-details')?.open),cards),[true,true,false,false],'expanded subscription details restore by stable profile ID after rendering');
  await setDetails(page,details,false);await setDetails(page,cards[1]+' .subscription-details',false);
  for(const theme of ['light','dark']){await page.eval(theme=>applyTheme(theme),theme);for(const width of [1280,800,412,320]){
   await page.send('Emulation.setDeviceMetricsOverride',{width,height:1050,deviceScaleFactor:1,mobile:false});assert.equal(await page.eval(()=>document.documentElement.scrollWidth<=innerWidth),true,'subscription rows fit '+theme+' '+width);
   const expanded=cards[0]+' .subscription-details';await setDetails(page,expanded,true);assert.equal(await page.eval(()=>document.documentElement.scrollWidth<=innerWidth),true,'expanded subscription details fit '+theme+' '+width);await setDetails(page,expanded,false);
   for(const card of cards){const more=card+' .profile-more';assert.equal(await detailsOpen(page,more),false);assert.equal(await visible(page,more+' .profile-more-menu'),false);await setDetails(page,more,true);assert.equal(await visible(page,more+' .profile-more-menu'),true);await setDetails(page,more,false)}
   const localActions=await page.eval(card=>{const row=document.querySelector(card);return{direct:[...row.querySelectorAll('.profile-buttons > button')].map(button=>button.textContent),menu:row.querySelector('.profile-more-menu').textContent.trim()}},cards[3]);assert.deepEqual(localActions.direct,['切换']);assert.match(localActions.menu,/重命名.*删除/);
   const more=cards[0]+' .profile-more';await setDetails(page,more,true);const geometry=await page.eval(card=>{const menu=document.querySelector(card+' .profile-more'),anchor=menu.getBoundingClientRect(),popup=menu.querySelector('.profile-more-menu').getBoundingClientRect();return{actionsLeft:menu.closest('.profile-buttons').getBoundingClientRect().left,anchor:[anchor.left,anchor.right],popup:[popup.left,popup.right]}},cards[0]);
   if(width<=640)assert.ok(Math.abs(geometry.popup[0]-(width<=360?geometry.actionsLeft:geometry.anchor[0]))<=1,'mobile More menu aligns left '+theme+' '+width+': '+JSON.stringify(geometry));else assert.ok(Math.abs(geometry.popup[1]-geometry.anchor[1])<=1,'desktop More menu aligns right '+theme+' '+width+': '+JSON.stringify(geometry));
   assert.ok(geometry.popup[0]>=0&&geometry.popup[1]<=width+1,'More menu remains in viewport '+theme+' '+width+': '+JSON.stringify(geometry));await setDetails(page,more,false);
   await page.screenshot('#profileList','opt023-dom-cards-'+theme+'-'+width+'.png');
  }}
  assert.deepEqual(await api(fixture,'/api/profiles'),backendBefore,'temporary loadProfiles renderer fixture leaves backend profiles unchanged');assert.deepEqual(await api(fixture,'/__opt_fixture_metrics'),metricsBefore,'DOM rendering and details cause no backend effects');assert.equal(result.requests.filter(r=>r.method!=='GET').length,mutationsBefore,'no new mutation request from DOM/card/menu visual checks');record('OPT023 isolated DOM fixture: three subscription cards, trusted/estimated/unknown quotas, folded and restored details, visible failed retry, accessible More, local actions and desktop/mobile menu geometry fit both themes without backend mutations');
 }finally{
  await page.eval(()=>{const saved=globalThis.__quotaDOMRestore;if(saved){document.querySelector('#profileList').replaceChildren(...saved.children);profileNames=saved.names;activeProfileID=saved.active;delete globalThis.__quotaDOMRestore;delete globalThis.__quotaProfileFixture;renderDrafts();syncProfileControls()}applyTheme('light')});await page.send('Emulation.setDeviceMetricsOverride',{width:1200,height:1050,deviceScaleFactor:1,mobile:false})
 }
}
async function compactSmoke(page,fixture){
 await page.send('Emulation.setDeviceMetricsOverride',{width:1280,height:720,deviceScaleFactor:1,mobile:false});
 await page.eval(()=>scrollTo(0,0));
 const initial=await page.eval(()=>({height:document.scrollingElement.scrollHeight,viewport:innerHeight,settings:document.querySelector('#saveConnectionPolicy').getClientRects().length,maintenance:document.querySelector('#exportBackup').getClientRects().length,toolbar:document.querySelector('#profileTools > summary').getBoundingClientRect().bottom,profilesBottom:document.querySelector('#profileList').getBoundingClientRect().bottom}));
 await page.screenshot('main','compact-home-initial.png');assert.ok(initial.profilesBottom<=initial.viewport,'two-profile desktop home controls fit one viewport: '+JSON.stringify(initial));assert.equal(initial.settings,0);assert.equal(initial.maintenance,0);assert.ok(initial.toolbar<initial.viewport);
 result.homeGeometry=initial;record('OPT019 1280x720 two-profile home controls fit one screen; settings/maintenance no longer extend home');
 assert.equal(await detailsOpen(page,'#profileTools'),false);await setDetails(page,'#profileTools',true);for(const id of ['choose','paste','edit','addSubscription'])assert.equal(await visible(page,'#'+id),true,id+' is reachable in native management details');await assertNoOverflow(page);
 const ids=await page.eval(()=>[...document.querySelectorAll('[id]')].map(e=>e.id));assert.equal(new Set(ids).size,ids.length);record('OPT019 functional controls retain unique IDs after relocation');
 assert.deepEqual(await page.eval(()=>[...document.querySelectorAll('input,textarea,select')].filter(e=>e.getAttribute('autocomplete')!=='off').map(e=>e.id)),[]);record('OPT019 initial input/textarea/select elements suppress native autocomplete');
 await page.click('#addSubscription');assert.equal(await detailsOpen(page,'#profileTools'),false,'Add collapses management tools');assert.equal(await page.value('#subscriptionName'),'');await page.fill('#subscriptionName','Synthetic temporary name');await page.click('#confirmSubscription');
 assert.equal(await page.value('#subscriptionName'),'Synthetic temporary name');assert.match(await page.text('#subscriptionError'),/填写/);record('OPT019 validation failure keeps current input for retry, rather than clearing a draft');
 await page.click('#cancelSubscription');for(const id of ['subscriptionName','subscriptionURL','subscriptionUA'])assert.equal(await page.value('#'+id),'');
 await setDetails(page,'#profileTools',true);await page.click('#addSubscription');assert.equal(await page.value('#subscriptionName'),'');await page.click('#cancelSubscription');record('OPT019 cancel clears name/URL/UA and reopening Add never pre-fills old input');
 await reload(page);await setDetails(page,'#profileTools',true);await page.click('#addSubscription');assert.equal(await page.value('#subscriptionName'),'');await page.click('#cancelSubscription');record('OPT019 real browser reload and new Add remain empty');
 await page.click('.tab[data-view="settingsView"]');assert.equal(await page.eval(()=>document.querySelector('#connectionPolicyDetails').open),false);assert.equal(await page.eval(()=>document.querySelector('#portSettingsDetails').open),false);record('OPT019 advanced policy and ports are collapsed by default on settings tab');
 await page.click('.tab[data-view="connectionView"]');await cleanToast(page);await page.screenshot('main','compact-home-desktop.png');
 for(const [width,height] of [[800,500],[412,915],[320,640]]){
  await page.send('Emulation.setDeviceMetricsOverride',{width,height,deviceScaleFactor:1,mobile:false});await page.click('.tab[data-view="settingsView"]');
  await setDetails(page,'#connectionPolicyDetails',true);await setDetails(page,'#portSettingsDetails',true);await page.eval(()=>scrollTo(0,0));
  assert.equal(await page.eval(()=>document.documentElement.scrollWidth<=innerWidth),true,'settings horizontal fit '+width);
  const max=await page.eval(()=>document.scrollingElement.scrollHeight-innerHeight);assert.ok(max>120,'expanded settings exercise document scrolling');
  await page.send('Input.dispatchMouseEvent',{type:'mouseWheel',x:width-2,y:height/2,deltaX:0,deltaY:260});await eventually(()=>page.eval(()=>scrollY>80),'real wheel down '+width);
  const down=await page.eval(()=>scrollY);await page.eval(async()=>{await refreshState();await loadSettings()});assert.ok(Math.abs(await page.eval(()=>scrollY)-down)<=8,'HTTP refresh must not reset scroll (allow subpixel wheel/anchor settling)');
  await page.send('Input.dispatchMouseEvent',{type:'mouseWheel',x:width-2,y:height/2,deltaX:0,deltaY:-260});await eventually(()=>page.eval(down=>scrollY<down-40,down),'real wheel up '+width);
  await page.click('.tab[data-view="maintenanceView"]');assert.equal(await page.eval(()=>scrollY),0,'navigation resets only after successful switch');assert.equal(await page.eval(()=>document.documentElement.scrollWidth<=innerWidth),true,'maintenance horizontal fit '+width);
  await page.click('.tab[data-view="connectionView"]');assert.equal(await page.eval(()=>document.documentElement.scrollWidth<=innerWidth),true,'home horizontal fit '+width);
  record('OPT019 '+width+'px: real wheel moves both ways, polling preserves position, successful navigation returns to top, all tested tabs fit width');
 }
 await page.send('Emulation.setDeviceMetricsOverride',{width:412,height:915,deviceScaleFactor:1,mobile:false});await page.screenshot('main','compact-home-mobile.png');
 await page.send('Emulation.setDeviceMetricsOverride',{width:1200,height:1050,deviceScaleFactor:1,mobile:false});await reload(page);
}
async function sessionLogSmoke(page,fixture){
 result.scope='OPT043/048 isolated Edge, actual session writers and log APIs; simulated core lifecycle; no daily EXE/core/proxy/registry';
 await page.click('.tab[data-view="maintenanceView"]');await setDetails(page,'#logsDetails',true);
 const vp='#logViewport',file='#activeLogFile',status='#activeLogStatus';
 const pattern=/^(launcher|mihomo)-\d{4}-\d{2}-\d{2}_\d{2}-\d{2}-\d{2}(?:-\d{3})?\.log$/;
 const first=await api(fixture,'/api/core-logs');assert.match(first.file,pattern);assert.match(first.text,/synthetic core fixture/);
 await eventually(async()=>(await page.text(file)).includes(first.file),'current core filename shown');
 await api(fixture,'/__opt_fixture_log',{kind:'launcher',message:'OPT043 synthetic launcher marker'});
 const launcherResponse=await fetch(fixture.url+'/api/logs',{headers:{[fixtureHeader]:fixture.token}});assert.equal(launcherResponse.status,200);const launcherFile=launcherResponse.headers.get('X-Mihomo-Log-Session');assert.match(launcherFile,pattern);
 assert.ok((await launcherResponse.json()).some(entry=>entry.message.includes('OPT043 synthetic launcher marker')&&entry.level==='INFO'));
 const launcher=await api(fixture,'/api/logs?format=text');assert.equal(launcher.file,launcherFile);
 assert.match(launcher.text,/\d{2}:\d{2}:\d{2}\.\d{3}  INFO   OPT043 synthetic launcher marker\r\n/);
 await page.click('#logSourceLauncher + span');await eventually(async()=>(await page.text(vp)).includes('OPT043 synthetic launcher marker'),'formatted disk launcher entry shown');
 assert.ok((await page.text(file)).includes(launcherFile));assert.doesNotMatch(await page.text(vp),/synthetic core fixture/);
 record('OPT043/048 Edge switches actual current-session basenames and displays pretty launcher disk log while retaining the legacy launcher memory API');
 await page.click('#logSourceCore + span');
 await api(fixture,'/__opt_fixture_log',{kind:'core',message:'OPT043 old connection marker'});
 await api(fixture,'/__opt_fixture_log_session',{action:'stop'});
 await eventually(async()=>{await page.eval(()=>pollVisibleLogs());return (await page.text(vp)).includes('OPT043 old connection marker')},'stopped connection still readable');
 assert.ok((await page.text(file)).includes(first.file));record('OPT043 stopped synthetic core preserves last connection diagnostics in real Edge');
 const second=await api(fixture,'/__opt_fixture_log_session',{action:'start'});assert.match(second.file,pattern);assert.notEqual(second.file,first.file);
 await api(fixture,'/__opt_fixture_log',{kind:'core',message:'OPT043 new connection marker'});
 await eventually(async()=>{await page.eval(()=>pollVisibleLogs());return (await page.text(vp)).includes('OPT043 new connection marker')&&(await page.text(file)).includes(second.file)},'reconnected filename and text update');
 assert.ok(!(await page.text(vp)).includes('OPT043 old connection marker'));record('OPT043 reconnect switches to a distinct timestamp file and never mixes previous connection output');
 await api(fixture,'/__opt_fixture_log',{kind:'core',fail:true});await eventually(async()=>{await page.eval(()=>pollVisibleLogs());return /无法读取/.test(await page.text(status))},'failed core read warning');
 assert.ok((await page.text(vp)).includes('OPT043 new connection marker'));assert.ok((await page.text(file)).includes(second.file));
 await api(fixture,'/__opt_fixture_log',{kind:'core',fail:false});await eventually(async()=>{await page.eval(()=>pollVisibleLogs());return (await page.text(status))===''},'retry clears warning');record('OPT043 read failure preserves session content and filename; retry clears error');
 const metrics=result.safety=await api(fixture,'/__opt_fixture_metrics');assert.equal(metrics.runtimeFileAbsent,true);assert.equal(metrics.sourceUnchanged,true);assert.equal(metrics.networkRequests,0);assert.equal(metrics.installRequests,0);assert.equal(metrics.forbiddenRequests,0);await assertIdle(fixture);record('OPT043 safety: synthetic files only, no real core, proxy, registry, download or install');
 await page.screenshot('#logsDetails','opt043-session-logs.png');
}
async function main(){
 const sessionOnly=process.env.MIHOMOLITE_TEST_SESSION_LOG_BROWSER==='1';
 const focused=process.env.MIHOMOLITE_TEST_FOCUSED_ACCEPTANCE==='1'||sessionOnly;
 if(process.env[gate]!=='1'&&!focused)throw Error('explicit isolated browser gate is required');
 const fixture=await readFixture();
 assert.ok(process.cwd().replaceAll('\\','/').toLowerCase().includes(sessionOnly?'/.cache/tests/opt-043/edge-acceptance/':focused?'/.cache/tests/opt025-027/edge-acceptance/':'/.cache/tests/ui-mica/browser/'),'artifacts must remain in the isolated task run');
 const profile=path.join(process.cwd(),'edge-profile');fs.mkdirSync(profile);
 const browser=spawn(fixture.edge,['--headless=new','--no-first-run','--no-default-browser-check','--disable-background-networking','--disable-background-timer-throttling','--disable-renderer-backgrounding','--disable-backgrounding-occluded-windows','--disable-component-update','--disable-sync','--disable-extensions','--disable-breakpad','--disable-features=msEdgeSidebarV2,msEdgeShoppingAssistant,msEdgeWallet','--no-proxy-server','--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1, EXCLUDE localhost','--remote-debugging-address=127.0.0.1','--remote-debugging-port=0','--user-data-dir='+profile,'about:blank'],{stdio:'ignore',windowsHide:true});
 let cdp;
 try{
  cdp=await openCDP(profile);let page=await attach(cdp,fixture);
  if(sessionOnly){await sessionLogSmoke(page,fixture);assert.ok(result.checks.length>0,'session log acceptance must execute checks')}
   for(const [name,run] of (sessionOnly?[]:[['OPT044 SIMULATED home states',homeStateVisualSmoke],['OPT044 theme/visual',themeVisualSmoke],['OPT044 mode keyboard',connectionModeKeyboardSmoke],['OPT023 DOM subscriptions',subscriptionDOMSmoke],['OPT019 layout/history',compactSmoke],['OPT005',overridesSmoke],['OPT020 simple overrides',simpleOverridesSmoke],['OPT020 download settings',downloadSettingsSmoke],['OPT007',policySmoke],['OPT026 settings unload',settingsUnloadSmoke],['OPT027 logs/disconnect',logsAndDisconnectSmoke],['OPT025 profiles',profileTransactionsSmoke],['OPT024 maintenance',maintenanceSmoke],['layout/safety',layoutSmoke]])){
   try{if(!focused&&name==='OPT025 profiles')continue;/* The full lane forbids profile mutations; OPT025 has its own fixture gate. */if(focused&&!['OPT026 settings unload','OPT027 logs/disconnect','OPT025 profiles','layout/safety'].includes(name))continue;if(focused&&name==='layout/safety'){const metrics=await api(fixture,'/__opt_fixture_metrics');result.safety=metrics;assert.equal(metrics.runtimeFileAbsent,true);assert.equal(metrics.sourceUnchanged,true);assert.equal(metrics.networkRequests,0);assert.equal(metrics.installRequests,0);assert.equal(metrics.forbiddenRequests,0);record('OPT025/026/027 focused safety: all profile data synthetic, no connection, registry, system proxy, component download or install')}else{const replacement=await run(page,fixture);if(replacement instanceof Page)page=replacement}}catch(error){result.failures.push(name+': '+error.message);console.error(name+': '+(error.stack||error.message));beforeUnloadChoices.length=0}
  }
  assert.deepEqual(result.failures,[],'isolated Edge acceptance failures');
  console.log('OPT044 and adjacent isolated Edge: '+result.checks.length+' checks PASS; component network responses SIMULATED; no install');
 }catch(error){if(!result.failures.length)result.failures.push(error.message);process.exitCode=1}
 finally{
  fs.writeFileSync(path.join(process.cwd(),'results.json'),JSON.stringify(result,null,2),{flag:'wx'});
  if(cdp){cdp.closing=true;try{await cdp.send('Browser.close')}catch{}}
  await Promise.race([new Promise(resolve=>browser.once('exit',resolve)),new Promise(resolve=>setTimeout(resolve,5000))]);
  if(browser.exitCode===null)browser.kill();
 }
}
main().catch(error=>{console.error(error.message);process.exitCode=1});
