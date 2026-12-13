'use strict';
const assert=require('node:assert/strict');
const fs=require('node:fs');
const path=require('node:path');
const {spawn}=require('node:child_process');
const {setTimeout:delay}=require('node:timers/promises');
const gate='MIHOMOLITE_TEST_OPT004006_BROWSER';
const fixtureHeader='X-Mihomo-Draft-Browser-Fixture';
const result={checks:[],failures:[],images:[]};
const record=name=>result.checks.push(name);
async function cleanToast(page){await eventually(async()=>!(await page.eval(()=>document.querySelector('#toast').classList.contains('show'))),'subscription visual toast clears')}
async function eventually(check,description,timeout=10000){const deadline=Date.now()+timeout;while(Date.now()<deadline){const value=await check();if(value)return value;await delay(40)}throw new Error('Timed out: '+description)}
class CDP{
 constructor(socket){this.socket=socket;this.next=0;this.pending=new Map();this.handlers=new Map();socket.addEventListener('message',event=>{const message=JSON.parse(String(event.data));if(message.id){const item=this.pending.get(message.id);if(!item)return;this.pending.delete(message.id);clearTimeout(item.timer);message.error?item.reject(new Error(item.method+' rejected')):item.resolve(message.result);return}const handler=this.handlers.get(message.method);if(handler)Promise.resolve(handler(message)).catch(error=>{if(!this.closing)result.failures.push(error.message)})});socket.addEventListener('close',()=>{for(const item of this.pending.values()){clearTimeout(item.timer);item.reject(new Error('Owned browser disconnected'))}this.pending.clear()})}
 send(method,params={},sessionId){const id=++this.next;return new Promise((resolve,reject)=>{const timer=setTimeout(()=>{this.pending.delete(id);reject(new Error('CDP timed out: '+method))},8000);this.pending.set(id,{resolve,reject,timer,method});this.socket.send(JSON.stringify({id,method,params,sessionId}))})}
}
class Page{
 constructor(cdp,session){this.cdp=cdp;this.session=session}
 send(method,params){return this.cdp.send(method,params,this.session)}
 async eval(fn,...args){const response=await this.send('Runtime.evaluate',{expression:'('+fn.toString()+')(...'+JSON.stringify(args)+')',returnByValue:true,awaitPromise:true});if(response.exceptionDetails)throw new Error(response.result.description||response.exceptionDetails.text);return response.result.value}
 text(selector){return this.eval(selector=>document.querySelector(selector)?.textContent||'',selector)}
 value(selector){return this.eval(selector=>document.querySelector(selector)?.value??null,selector)}
 async click(selector,text=null){if(selector.includes('[data-view=')&&await this.eval(()=>!document.querySelector('#mainTabs').getClientRects().length))await this.click('#pagePickerToggle');const point=await eventually(()=>this.eval((selector,text)=>{const element=[...document.querySelectorAll(selector)].find(el=>(text===null||el.textContent.trim()===text)&&!el.disabled&&el.getClientRects().length);if(!element)return null;element.scrollIntoView({block:'center',inline:'nearest',behavior:'instant'});const rect=element.getBoundingClientRect(),x=(Math.max(0,rect.left)+Math.min(innerWidth,rect.right))/2,y=(Math.max(0,rect.top)+Math.min(innerHeight,rect.bottom))/2;return element.contains(document.elementFromPoint(x,y))?{x,y}:null},selector,text),'clickable '+selector);await this.send('Input.dispatchMouseEvent',{type:'mousePressed',...point,button:'left',clickCount:1});await this.send('Input.dispatchMouseEvent',{type:'mouseReleased',...point,button:'left',clickCount:1})}
 async fill(selector,value){await this.click(selector);const key={key:'a',code:'KeyA',windowsVirtualKeyCode:65,modifiers:2};await this.send('Input.dispatchKeyEvent',{type:'rawKeyDown',...key});await this.send('Input.dispatchKeyEvent',{type:'keyUp',...key});await this.send('Input.insertText',{text:value});assert.equal(await this.value(selector),value)}
 async screenshot(selector,name){const clip=await this.eval(selector=>{const el=document.querySelector(selector);el.scrollIntoView({block:'center',behavior:'instant'});const r=el.getBoundingClientRect();return{x:r.left+scrollX,y:r.top+scrollY,width:r.width,height:r.height,scale:1}},selector);const image=await this.send('Page.captureScreenshot',{format:'png',clip,captureBeyondViewport:true});const file=path.join(process.cwd(),name);fs.writeFileSync(file,Buffer.from(image.data,'base64'),{flag:'wx'});result.images.push(file)}
}
async function readFixture(){assert.equal(process.env[gate],'1','explicit isolated browser gate is required');let input='';for await(const chunk of process.stdin){input+=chunk;if(input.length>1<<20)throw new Error('Oversized fixture manifest')}const fixture=JSON.parse(input);const origin=new URL(fixture.url);assert.equal(origin.hostname,'127.0.0.1');assert.equal(origin.protocol,'http:');assert.ok(origin.port&&origin.port!=='17653');assert.match(fixture.token,/^[a-f0-9]{64}$/);assert.ok(path.isAbsolute(fixture.edge));assert.match(path.basename(fixture.edge),/^msedge[.]exe$/i);return fixture}
async function openCDP(profile){const address=await eventually(()=>{try{const [port,socket]=fs.readFileSync(path.join(profile,'DevToolsActivePort'),'utf8').trim().split(/\r?\n/);return /^\d{1,5}$/.test(port)&&Number(port)>0&&Number(port)<65536&&/^\/devtools\/browser\/[a-f0-9-]+$/i.test(socket)?'ws://127.0.0.1:'+port+socket:null}catch(error){if(error.code!=='ENOENT')throw error;return null}},'owned Edge debugging endpoint');const socket=new WebSocket(address);await new Promise((resolve,reject)=>{const timer=setTimeout(()=>reject(new Error('Owned browser socket timeout')),8000);socket.addEventListener('open',()=>{clearTimeout(timer);resolve()},{once:true});socket.addEventListener('error',()=>{clearTimeout(timer);reject(new Error('Owned browser socket failed'))},{once:true})});return new CDP(socket)}
async function attach(cdp,fixture){const {targetId}=await cdp.send('Target.createTarget',{url:'about:blank'});const {sessionId}=await cdp.send('Target.attachToTarget',{targetId,flatten:true});const page=new Page(cdp,sessionId);cdp.handlers.set('Fetch.requestPaused',async({params})=>{const url=new URL(params.request.url);if(url.origin===fixture.url&&['http:','blob:'].includes(url.protocol))await page.send('Fetch.continueRequest',{requestId:params.requestId});else{await page.send('Fetch.failRequest',{requestId:params.requestId,errorReason:'BlockedByClient'});result.failures.push('Browser attempted a non-fixture origin')}});cdp.handlers.set('Runtime.exceptionThrown',()=>result.failures.push('Unexpected page script exception'));cdp.handlers.set('Page.javascriptDialogOpening',async({params})=>{const accept=params.type==='beforeunload';if(!accept)result.failures.push('Unexpected page dialog');await page.send('Page.handleJavaScriptDialog',{accept})});for(const method of ['Runtime.enable','Page.enable','Network.enable','Fetch.enable'])await page.send(method);await page.send('Network.setExtraHTTPHeaders',{headers:{[fixtureHeader]:fixture.token}});await page.send('Emulation.setDeviceMetricsOverride',{width:1200,height:1050,deviceScaleFactor:1,mobile:false});await page.send('Page.navigate',{url:fixture.url+'/'});await eventually(async()=>await page.text('#version')==='v'+fixture.version,'embedded version');await eventually(async()=>(await page.text('#profileList')).includes(fixture.profiles[0].name),'loaded synthetic profiles');return page}
async function api(fixture,route){const response=await fetch(new URL(route,fixture.url),{headers:{[fixtureHeader]:fixture.token},redirect:'error',signal:AbortSignal.timeout(5000)});assert.ok(response.ok,'fixture API rejected '+route);return response.json()}
async function testRule(page,query,kind='destination'){await page.eval(kind=>{const el=document.querySelector('#ruleTestKind');if(el.value!==kind){el.value=kind;el.dispatchEvent(new Event('change',{bubbles:true}))}},kind);await page.fill('#ruleTestInput',query);await page.click('#ruleTestButton');await eventually(async()=>{const text=await page.text('#ruleTestResult');return text&&!text.startsWith('正在')},'rule simulation response');return page.text('#ruleTestResult')}
const detailsOpen=(page,selector)=>page.eval(selector=>document.querySelector(selector).open,selector);
const visible=(page,selector)=>page.eval(selector=>{const element=document.querySelector(selector);if(!element||!element.getClientRects().length)return false;for(let parent=element.parentElement;parent;parent=parent.parentElement)if(parent.tagName==='DETAILS'&&!parent.open&&!parent.querySelector(':scope > summary')?.contains(element))return false;return getComputedStyle(element).visibility!=='hidden'},selector);
async function setDetails(page,selector,open){if(await detailsOpen(page,selector)!==open)await page.click(selector+' > summary');await eventually(async()=>await detailsOpen(page,selector)===open,'real detail toggle '+selector)}
async function clickProfileMenu(page,card,label){
 const menu=card+' details.profile-more';await eventually(()=>page.eval(selector=>!!document.querySelector(selector),menu),'subscription More menu');await eventually(()=>page.eval(selector=>!profileBusy&&!state.busy&&document.querySelector(selector)?.getAttribute('aria-disabled')==='false',menu),'profile operation finished before opening More');assert.equal(await detailsOpen(page,menu),false,'More menu starts collapsed');await page.click(menu+' > summary');await eventually(()=>visible(page,menu+' .profile-more-menu'),'real More summary expands menu');assert.equal(await page.eval(selector=>[...document.querySelectorAll(selector+' .profile-more-menu button')].some(button=>button.textContent.trim()==='修改订阅地址'),menu),true);await page.click(menu+' .profile-more-menu button',label);await eventually(()=>page.eval(selector=>!document.querySelector(selector)?.open,menu),'More closes after selecting '+label)
}
async function quotaVisualSmoke(page,fixture){
 const subscription='.profile-card:first-child',quota=subscription+' section[data-kind="traffic"]',nodes='.profile-card:nth-child(3)',local='.profile-card:nth-child(2)',statsBefore=await api(fixture,'/fixture-stats');assert.equal(await page.eval(()=>document.querySelectorAll('#profileList .profile-card').length),3,'fixture starts with subscription, local YAML and node-estimate subscription');
 await eventually(()=>page.eval(selector=>!!document.querySelector(selector+' .subscription-numbers'),quota),'compact quota loaded');await page.eval(()=>scrollTo(0,0));await page.screenshot('main','subscriptions-first-screen.png');record('Three-profile first screen with loaded response-header quota is captured before any update or mutation');
 const initial=await page.eval((quota,nodes,local)=>{const card=document.querySelector(quota),numbers=card.querySelector('.subscription-numbers'),progress=card.querySelector('progress'),details=card.querySelector('.subscription-details'),node=document.querySelector(nodes+' section[data-kind="traffic"]'),nodeNumbers=node.querySelector('.subscription-numbers');return {cells:[...numbers.children].map(cell=>({label:cell.querySelector('.quota-label').textContent,value:cell.querySelector('.quota-value').textContent,text:cell.textContent})),progress:progress&&{value:progress.value,max:progress.max,label:progress.getAttribute('aria-label')},detailsOpen:details.open,detailsSummary:details.querySelector(':scope > summary')?.textContent,detailText:details.textContent,schedule:details.querySelector('.subscription-schedule select')?.value,policy:details.querySelector('.subscription-policy-note')?.textContent,nodeProgress:!!node.querySelector('progress'),nodeEstimate:node.querySelector('.subscription-estimate')?.textContent,nodeValues:[...nodeNumbers.querySelectorAll('.quota-label')].map(e=>e.textContent),localMore:document.querySelector(local+' .profile-more')?.open,localActions:[...document.querySelectorAll(local+' .profile-more-menu button')].map(b=>b.textContent),localDetails:!!document.querySelector(local+' .subscription-details'),localQuota:!!document.querySelector(local+' [data-kind="traffic"]')}},quota,nodes,local);
 assert.deepEqual(initial.cells.map(cell=>cell.label),['剩余','已用','总额']);assert.deepEqual(initial.cells.map(cell=>cell.value),['7.00 KiB','3.00 KiB','10.0 KiB']);assert.match(initial.cells[1].text,/30%/);assert.deepEqual(initial.progress,{value:3072,max:10240,label:'已使用套餐流量'});assert.equal(initial.detailsOpen,false);assert.equal(initial.detailsSummary,'订阅详情');assert.match(initial.detailText,/上传.*下载.*信息读取.*到期时刻.*数据来源.*自动更新/);assert.equal(initial.schedule,'24');assert.match(initial.policy,/自动（推荐）/);assert.equal(initial.nodeProgress,false);assert.match(initial.nodeEstimate,/节点提示.*估算/);assert.deepEqual(initial.nodeValues,['剩余']);assert.equal(initial.localMore,false);assert.deepEqual(initial.localActions,['重命名','删除']);assert.equal(initial.localDetails,false);assert.equal(initial.localQuota,false);assert.equal(await page.eval(selector=>document.querySelector(selector+' .profile-more-menu').textContent,subscription),'修改订阅地址订阅下载设置重命名','subscription More retains all three secondary actions');assert.equal(await page.eval(selector=>document.querySelector(selector+' .profile-more-menu').textContent,nodes),'修改订阅地址订阅下载设置重命名删除','inactive subscription More retains delete action');
 record('OPT023 remaining-first summary shows honest trusted progress and usage percent; estimates omit unknown usage/total, details preserve schedule and data provenance, and local YAML has independent controls');
 const failed=await page.eval(()=>{const card=document.createElement('div');renderSubscriptionStatus(card,{id:'SIMULATED-failed-update',traffic:null,lastUpdate:{status:'failed',at:'2030-01-01T00:00:00Z'},autoUpdateHours:24},false);return{summary:card.querySelector('.subscription-update-summary')?.textContent,message:card.querySelector('.subscription-update-failure')?.textContent,details:card.querySelector('.subscription-details')?.open,status:card.querySelector('.subscription-update-status')?.textContent,hasSchedule:!!card.querySelector('.subscription-schedule'),text:card.textContent}});assert.match(failed.summary,/最近更新失败/);assert.equal(failed.message,'更新失败，现有配置保持不变。');assert.equal(failed.details,false);assert.match(failed.status,/手动更新.*最近更新失败/);assert.equal(failed.hasSchedule,true);assert.doesNotMatch(failed.text,/undefined/);record('OPT023 synthetic failure remains visible outside collapsed details with a useful fallback message and reachable update schedule');
 try{
  for(const theme of ['light','dark']){
   await page.eval(theme=>applyTheme(theme),theme);
   for(const width of [1280,800,412,320]){
    await page.send('Emulation.setDeviceMetricsOverride',{width,height:1050,deviceScaleFactor:1,mobile:false});
    assert.equal(await page.eval(()=>document.documentElement.scrollWidth<=innerWidth),true,'OPT023 document fits '+theme+' '+width);
    for(const card of [subscription,nodes]){
     const details=card+' .subscription-details',more=card+' .profile-more';assert.equal(await detailsOpen(page,details),false);assert.equal(await visible(page,details+' .subscription-details-content'),false);assert.equal(await detailsOpen(page,more),false);assert.equal(await visible(page,more+' .profile-more-menu'),false);
     const direct=await page.eval(card=>[...document.querySelectorAll(card+' .profile-buttons > button')].map(e=>e.textContent),card);assert.ok(direct.includes('更新'),'primary subscription update remains directly visible');assert.ok(!direct.includes('修改订阅地址')&&!direct.includes('订阅下载设置')&&!direct.includes('重命名')&&!direct.includes('删除'));if(card===nodes)assert.ok(direct.includes('切换'));const expectedDirect=card===subscription?['更新']:['切换','更新'];assert.deepEqual(direct,expectedDirect,'only primary update/retry and config switch remain directly visible');assert.deepEqual(await page.eval(card=>[...document.querySelectorAll(card+' .profile-more-menu button')].map(e=>e.textContent),card),card===nodes?['修改订阅地址','订阅下载设置','重命名','删除']:['修改订阅地址','订阅下载设置','重命名'],'all secondary subscription actions remain in More');
     await setDetails(page,details,true);assert.equal(await visible(page,details+' .subscription-details-content'),true);assert.match(await page.text(details+' .subscription-quota-breakdown'),/上传.*下载.*信息读取.*数据来源/);assert.equal(await visible(page,details+' .subscription-schedule select'),true,'automatic update control becomes accessible when details expand');if(card===subscription){const scheduleBorder=await page.eval(selector=>{const element=document.querySelector(selector);element.blur();const style=getComputedStyle(element),probe=document.createElement('span');probe.style.color='var(--line)';document.body.append(probe);const line=getComputedStyle(probe).color;probe.remove();return{width:style.borderTopWidth,style:style.borderTopStyle,color:style.borderTopColor,line,radius:style.borderRadius}},details+' .subscription-schedule select');assert.deepEqual(scheduleBorder,{width:'1px',style:'solid',color:scheduleBorder.line,line:scheduleBorder.line,radius:'8px'},'blurred compact subscription schedule select stays framed in both themes')}assert.equal(await page.eval(()=>document.documentElement.scrollWidth<=innerWidth),true,'expanded details fit '+theme+' '+width);assert.equal(await page.eval(selector=>{const card=document.querySelector(selector),detail=card.querySelector('.subscription-details'),a=card.getBoundingClientRect(),b=detail.getBoundingClientRect();return card.scrollWidth<=card.clientWidth&&b.left>=a.left&&b.right<=a.right+1},card),true,'expanded details and progress remain inside card '+theme+' '+width);await setDetails(page,details,false);
     await setDetails(page,more,true);assert.equal(await visible(page,more+' .profile-more-menu'),true);const expectedMenu=card===nodes?['修改订阅地址','订阅下载设置','重命名','删除']:['修改订阅地址','订阅下载设置','重命名'];for(const label of expectedMenu){assert.equal(await page.eval((selector,label)=>[...document.querySelectorAll(selector+' button')].some(b=>b.textContent===label),more,label),true,'More contains '+label);assert.equal(await page.eval((selector,label)=>[...document.querySelectorAll(selector+' .profile-more-menu button')].some(button=>button.textContent.trim()===label),more,label),true,'More action is visible: '+label)}assert.equal(await page.eval(()=>document.documentElement.scrollWidth<=innerWidth),true,'expanded More fits '+theme+' '+width);const menuGeometry=await page.eval(async selector=>{await new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve)));const item=document.querySelector(selector),menu=item.querySelector('.profile-more-menu'),a=item.getBoundingClientRect(),b=menu.getBoundingClientRect(),c=item.querySelector('.profile-more > summary').getBoundingClientRect();return{card:[a.left,a.right],menu:[b.left,b.right],anchor:[c.left,c.right],actionsLeft:menu.closest('.profile-buttons').getBoundingClientRect().left,scrollWidth:item.scrollWidth,clientWidth:item.clientWidth,left:getComputedStyle(menu).left,right:getComputedStyle(menu).right}},card);assert.ok(menuGeometry.menu[0]>=menuGeometry.card[0]-1&&menuGeometry.menu[1]<=menuGeometry.card[1]+1&&menuGeometry.scrollWidth<=menuGeometry.clientWidth,'More menu stays inside card '+theme+' '+width+' '+JSON.stringify(menuGeometry));assert.ok(width<=360?Math.abs(menuGeometry.menu[0]-menuGeometry.actionsLeft)<=1:width<=640?Math.abs(menuGeometry.menu[0]-menuGeometry.anchor[0])<=1:Math.abs(menuGeometry.menu[1]-menuGeometry.anchor[1])<=1,'More aligns within its action group on very narrow screens, to its summary left on mobile and right on desktop '+theme+' '+width+' '+JSON.stringify(menuGeometry));await setDetails(page,more,false);
    }
    await page.eval(()=>scrollTo(0,0));await page.screenshot('#profileList','opt023-subscriptions-'+theme+'-'+width+'.png');record('OPT023 '+theme+' '+width+'px real subscription cards: collapsed details, remaining-first quota, trusted progress, estimated-source disclosure, menus and detail controls fit without overflow');
   }
  }
  assert.deepEqual(await api(fixture,'/fixture-stats'),statsBefore,'visual detail/menu operations must not download subscriptions');record('OPT023 quota detail and More visual checks create no subscription network requests');
 }finally{await page.eval(()=>applyTheme('light'));await page.send('Emulation.setDeviceMetricsOverride',{width:1200,height:1050,deviceScaleFactor:1,mobile:false})}
}
async function smoke(page,fixture){
 await cleanToast(page);
 await page.click('button[data-view="connectionView"]');
 const quota='.profile-card:first-child [data-kind="traffic"]', nodeCard='.profile-card:nth-child(3)', nodeQuota=nodeCard+' [data-kind="traffic"]';
 const readSubscription=async(index=0)=>(await api(fixture,'/api/profiles')).profiles.find(p=>p.id===fixture.profiles[index].id);
 assert.match(await page.text(quota+' .subscription-numbers'),/剩余\s*7\.00 KiB.*已用\s*3\.00 KiB\s*30%.*总额\s*10\.0 KiB/);
 assert.match(await page.text(quota),/已过期/);
 assert.doesNotMatch(await page.text('#profileList'),new RegExp(fixture.token));
 record('Quota shows used/remaining/expiry without exposing subscription token');
 assert.equal(await page.eval(()=>document.querySelectorAll('.profile-card:nth-child(2) button').length>0&&[...document.querySelectorAll('.profile-card:nth-child(2) button')].every(b=>b.textContent!=='修改订阅地址')),true,"Local YAML must retain ordinary controls without a subscription URL editor");
 record('Local YAML has no subscription URL edit control');
 assert.equal(await page.eval(()=>[...document.querySelectorAll('.profile-card:nth-child(2) button')].every(b=>b.textContent!=='订阅下载设置')),true,"Local YAML must not expose subscription download settings");
 assert.match(await page.text(nodeQuota+' .subscription-numbers'),/剩余\s*12\.5 GiB/);assert.doesNotMatch(await page.text(nodeQuota+' .subscription-numbers'),/已用|总额/);assert.equal(await page.eval(selector=>!!document.querySelector(selector+' progress'),nodeQuota),false);assert.match(await page.text(nodeQuota+' .subscription-estimate'),/节点提示.*估算/);
 record('Existing subscription without a quota header displays a read-only node estimate; local YAML has no policy control');
 await page.click('button[data-view="rulesView"]');
 await eventually(async()=>(await page.text('#rulesList')).includes('example.com'),'saved rule chain');
 assert.match(await testRule(page,'www.example.com'),/无法模拟确定结果.*GEOSITE/);
 assert.match(await page.text('#ruleTestResult'),/未发现.*数据库/);
 record('GeoSite unknown and missing database are explicit in real backend/UI');
 await page.click('#rulesList .rule-row:first-child .rule-actions button','停用');
 assert.match(await testRule(page,'www.example.com'),/无法模拟确定结果.*GEOSITE/);
 assert.equal((await api(fixture,'/api/rules')).rules[0].enabled,true,"An unsaved rule draft must not change the persisted enabled state");
 record('Unsaved disabled-rule draft does not change saved-rule simulation');
 await page.click('#saveRules');await eventually(async()=>!(await api(fixture,'/api/rules')).rules[0].enabled,'saved disabled rule');
 await eventually(async()=>await page.text('#ruleTestResult')==='','old simulation invalidation after save');
 assert.match(await testRule(page,'www.example.com'),/模拟命中（非内核结果）.*DOMAIN-SUFFIX.*DIRECT/);
 record('Saved rule changes invalidate results and preserve first-match order');
 assert.match(await testRule(page,'2001:db8::1'),/模拟命中（非内核结果）.*IP-CIDR6/);
 record('IPv6 rule simulation returns the stored CIDR hit');
 assert.match(await testRule(page,'app.exe','process'),/无法模拟确定结果.*连接元信息/);
 assert.match(await page.text('#ruleTestResult'),/PROCESS-NAME/);
 record('Process query with missing destination metadata stays unknown');
 await page.screenshot('.rule-tester','rules-simulation.png');
 await page.click('#rulesList .rule-row:last-child .rule-actions button','停用');await page.click('#saveRules');await eventually(async()=>!(await api(fixture,'/api/rules')).rules.at(-1).enabled,'saved process disable');
 assert.match(await testRule(page,'notexample.com'),/模拟未命中.*不代表.*内核/);
 record('Domain suffix boundary produces a scoped miss, not a core claim');
 await page.click('button[data-view="connectionView"]');
 await clickProfileMenu(page,'.profile-card:first-child','修改订阅地址');
 assert.equal(await page.value('#subscriptionURL'),fixture.profiles[0].subscription);
 assert.equal(await page.eval(()=>document.querySelector('#subscriptionName').readOnly),true,"Editing a subscription URL must keep its configuration name read-only");
 const bad=new URL('/fixture-sub/bad?token='+fixture.token,fixture.url).href;
 const replacement=new URL('/fixture-sub/new?token='+fixture.token,fixture.url).href;
 await page.fill('#subscriptionURL',bad);await page.click('#confirmSubscription');
 await eventually(async()=>!!await page.text('#subscriptionError'),'invalid subscription failure');
 assert.equal(await page.value('#subscriptionURL'),bad);
 assert.equal((await api(fixture,'/api/profiles')).profiles.find(p=>p.id===fixture.profiles[0].id).url,fixture.profiles[0].subscription);
 record('Invalid URL content retains old identity and editable failed input');
 await page.fill('#subscriptionURL',replacement);await page.click('input[name="downloadMode"][value="direct"]');await page.click('#confirmSubscription');
 await eventually(async()=>await page.eval(()=>document.querySelector('#subscriptionForm').style.display)==='none','successful URL edit');
 await eventually(async()=>/总额\s*20\.0 KiB/.test(await page.text(quota)),'new quota after URL commit');
 const profiles=await api(fixture,'/api/profiles'),stored=profiles.profiles.find(p=>p.id===fixture.profiles[0].id);
 assert.equal(stored.url,replacement);assert.equal(stored.id,fixture.profiles[0].id);assert.equal(stored.traffic.total,20480);assert.equal(stored.autoUpdateHours,24);
 assert.equal(await page.value('#subscriptionURL'),'');assert.doesNotMatch(await page.text('#profileList'),new RegExp(fixture.token));
 record('Validated URL edit atomically updates content/metadata without changing identity');
 await setDetails(page,'.profile-card:first-child .subscription-details',true);await page.eval(()=>{const select=document.querySelector('.profile-card:first-child .subscription-schedule select');select.value='6';select.dispatchEvent(new Event('change',{bubbles:true}))});
 await eventually(async()=>(await api(fixture,'/api/profiles')).profiles.find(p=>p.id===fixture.profiles[0].id).autoUpdateHours===6,'existing update schedule');
 record('Existing per-subscription scheduler remains editable after URL replacement');
 const requestsBefore=await api(fixture,'/fixture-stats');
 await clickProfileMenu(page,'.profile-card:first-child','订阅下载设置');
 assert.equal(await page.value('#subscriptionPolicyMode'),'direct');
 assert.equal(await page.value('#subscriptionURL'),'');
 assert.equal(await page.eval(()=>document.querySelector('#subscriptionPolicyConditional').checked),true,"Persisted conditional downloading must remain enabled when opening settings");
 await page.eval(()=>{document.querySelector('#subscriptionPolicyMode').value='auto'});
 assert.equal(await page.eval(()=>document.querySelector('#subscriptionPolicyAdvanced').open),false,"Download settings advanced options must start collapsed");
 assert.equal(await page.text('#subscriptionPolicyAdvancedSummary'),'高级选项');
 assert.equal(await page.eval(()=>{const details=document.querySelector('#subscriptionPolicyAdvanced'),ua=document.querySelector('#subscriptionPolicyUA');if(details.open)return false;if(typeof ua.checkVisibility==='function')return !ua.checkVisibility({contentVisibilityAuto:true,opacityProperty:true,visibilityProperty:true});const box=ua.getBoundingClientRect();return !ua.contains(document.elementFromPoint(box.left+box.width/2,box.top+box.height/2))}),true,"UA input inside closed advanced options must be invisible or excluded from hit testing");
 await page.click('#subscriptionPolicyAdvanced > summary');
 assert.equal(await page.eval(()=>document.querySelector('#subscriptionPolicyAdvanced').open),true,"A real summary click must expand advanced download settings");
 await page.fill('#subscriptionPolicyUA','MihomoLite-Policy-Fixture/1');
 await page.screenshot('#subscriptionPolicyForm','subscription-update-policy.png');
 await page.click('#subscriptionPolicyAdvanced > summary');
 assert.equal(await page.eval(()=>document.querySelector('#subscriptionPolicyAdvanced').open),false,"The second real summary click must collapse advanced download settings");
 assert.equal(await page.value('#subscriptionPolicyUA'),'MihomoLite-Policy-Fixture/1');
 assert.equal(await page.eval(()=>document.querySelector('#subscriptionPolicyConditional').checked&&document.querySelector('#subscriptionPolicyBackoff').checked),true,"Collapsing advanced download settings must preserve both enabled switches");
 assert.doesNotMatch(await page.text('#subscriptionPolicyAdvancedSummary'),/MihomoLite-Policy-Fixture/);
 record('Download settings advanced options open by a real summary click and preserve UA and switches after collapse');
 await page.click('#confirmSubscriptionPolicy');
 await eventually(async()=>await page.eval(()=>document.querySelector('#subscriptionPolicyForm').style.display)==='none','policy save');
 const savedPolicy=await readSubscription();
 assert.deepEqual(savedPolicy.updatePolicy,{mode:'auto',userAgent:'MihomoLite-Policy-Fixture/1',conditional:true,failureBackoff:true});
 assert.equal(savedPolicy.autoUpdateHours,6);assert.equal(await page.value('#subscriptionPolicyUA'),'');
 assert.deepEqual(await api(fixture,'/fixture-stats'),requestsBefore);
 assert.match(await page.text('.profile-card:first-child .subscription-policy-note'),/下载 自动（推荐）.*已设置高级选项/);
 assert.doesNotMatch(await page.text('.profile-card:first-child .subscription-policy-note'),/UA|条件下载|失败退避/);
 assert.doesNotMatch(await page.text('#profileList'),/MihomoLite-Policy-Fixture/);
 record('Policy-only save persists download method and UA without fetching, reconnecting or exposing UA in card text');
 const ready=()=>page.eval(()=>!document.querySelector('.profile-card:first-child .profile-buttons button').disabled);
 await page.click('.profile-card:first-child .profile-buttons button','更新');
 await eventually(async()=>{const p=await readSubscription();return p.lastUpdate?.at!==stored.lastUpdate?.at&&await ready()},'fresh body using changed UA');
 const first=await readSubscription(),stats=await api(fixture,'/fixture-stats');
 assert.equal(stats.requests,requestsBefore.requests+1);assert.equal(stats.bodies,requestsBefore.bodies+1);assert.equal(stats.customUA,requestsBefore.customUA+1);assert.equal(stats.notModified,requestsBefore.notModified);
 assert.equal(first.traffic.total,20480);assert.equal(first.downloadCache,undefined);
 record('Manual update uses the persisted UA and invalidates the old representation validators');
 await page.click('.profile-card:first-child .profile-buttons button','更新');
 await eventually(async()=>{const p=await readSubscription();return p.lastUpdate?.at!==first.lastUpdate?.at&&await ready()},'conditional update result');
 const unchanged=await readSubscription(),after304=await api(fixture,'/fixture-stats');
 assert.equal(after304.requests,stats.requests+1);assert.equal(after304.bodies,stats.bodies);assert.equal(after304.notModified,stats.notModified+1);assert.equal(after304.customUA,stats.customUA+1);
 assert.equal(unchanged.lastUpdate.status,'unchanged');assert.deepEqual(unchanged.traffic,first.traffic);assert.equal(unchanged.updatedAt,first.updatedAt);assert.equal(unchanged.downloadCache,undefined);
 record('HTTP 304 transfers no body and retains YAML update time and prior quota snapshot without exposing validators');
 await page.click(nodeCard+' .profile-buttons button','更新');
 await eventually(async()=>{const p=await readSubscription(2);return p.lastUpdate?.status==='unchanged'&&p.traffic?.source==='nodes'},'persisted node-only quota');
 const nodes=await readSubscription(2);assert.equal(nodes.traffic.remaining,13421772800);assert.equal(nodes.traffic.used,undefined);assert.equal(nodes.traffic.total,undefined);
 assert.match(await page.text(nodeQuota),/剩余\s*12\.5 GiB/);assert.match(await page.text(nodeQuota+' .subscription-estimate'),/节点提示.*估算/);
 record('A successful body with no userinfo header persists the estimated remaining node quota');
 await page.screenshot(nodeCard,'subscription-node-quota.png');
 await page.screenshot('.profile-card:first-child','subscription-information.png');
 await clickProfileMenu(page,'.profile-card:first-child','修改订阅地址');await page.click('#cancelSubscription');assert.equal(await page.value('#subscriptionURL'),'');
 record('Cancelling the editor clears the sensitive URL field');
 const logs=JSON.stringify(await api(fixture,'/api/logs'));assert.ok(!logs.includes(fixture.token));
 record('Validation failure and successful edit logs do not disclose subscription token');
 await page.send('Page.reload',{ignoreCache:true});await eventually(async()=>/总额\s*20\.0 KiB/.test(await page.text(quota)),'persisted information after reload');
 record('Reload preserves committed subscription metadata');
 await page.click('button[data-view="connectionView"]');
 await eventually(async()=>(await page.text(nodeQuota)).includes('12.5 GiB'),'persisted node hint after reload');
 assert.match(await page.text('.profile-card:first-child .subscription-policy-note'),/下载 自动（推荐）.*已设置高级选项/);
 assert.doesNotMatch(await page.text('.profile-card:first-child .subscription-policy-note'),/UA|条件下载|失败退避|MihomoLite-Policy-Fixture/);
 await page.send('Emulation.setDeviceMetricsOverride',{width:412,height:915,deviceScaleFactor:1,mobile:false});
 assert.equal(await page.eval(()=>document.documentElement.scrollWidth<=innerWidth),true,"The mobile page must not overflow horizontally at 412 pixels");
 await clickProfileMenu(page,'.profile-card:first-child','订阅下载设置');
 assert.equal(await page.eval(()=>{const form=document.querySelector('#subscriptionPolicyForm');const box=form.getBoundingClientRect();return box.left>=0&&box.right<=innerWidth&&form.scrollWidth<=form.clientWidth}),true,"Collapsed mobile download settings must fit the viewport without horizontal overflow");
 assert.equal(await page.eval(()=>document.querySelector('#subscriptionPolicyAdvanced').open),false,"Reopened saved mobile download settings must start collapsed");
 assert.equal(await page.text('#subscriptionPolicyAdvancedSummary'),'高级选项 · 已设置高级选项');
 assert.doesNotMatch(await page.text('#subscriptionPolicyAdvancedSummary'),/MihomoLite-Policy-Fixture/);
 assert.equal(await page.value('#subscriptionPolicyUA'),'MihomoLite-Policy-Fixture/1');
 assert.equal(await page.eval(()=>document.querySelector('#subscriptionPolicyConditional').checked&&document.querySelector('#subscriptionPolicyBackoff').checked),true,"Reopened saved mobile download settings must retain both enabled switches");
 await page.screenshot('#subscriptionPolicyForm','subscription-update-policy-mobile.png');
 await page.click('#subscriptionPolicyAdvanced > summary');
 assert.equal(await page.eval(()=>document.querySelector('#subscriptionPolicyAdvanced').open),true,"A real mobile summary click must expand advanced download settings");
 assert.equal(await page.value('#subscriptionPolicyUA'),'MihomoLite-Policy-Fixture/1');
 assert.equal(await page.eval(()=>{const form=document.querySelector('#subscriptionPolicyForm');const box=form.getBoundingClientRect();return box.left>=0&&box.right<=innerWidth&&form.scrollWidth<=form.clientWidth}),true,"Expanded mobile download settings must fit the viewport without horizontal overflow");
 await page.click('#cancelSubscriptionPolicy');
 assert.equal(await page.value('#subscriptionPolicyUA'),'');
 record('Persisted policy and node quota remain usable without horizontal overflow at 412 pixels, with advanced options closed or opened');
}
async function buttonVisualSmoke(page){
 await page.click('button[data-view="rulesView"]');
 await eventually(()=>page.eval(()=>document.querySelectorAll('#rulesList .rule-row').length===4),'semantic rule controls');
 const selectors=['#addRule','#importRules','#exportRules','#bulkDisable','#bulkDelete','#rulesList .rule-row:first-child .delete'];
 for(const theme of ['light','dark']){
  await page.eval(theme=>applyTheme(theme),theme);
  await page.send('Emulation.setEmulatedMedia',{features:[{name:'prefers-reduced-motion',value:'reduce'}]});
  for(const width of [1200,800,412,320]){
   await page.send('Emulation.setDeviceMetricsOverride',{width,height:1050,deviceScaleFactor:1,mobile:false});
   const styles=await page.eval(selectors=>{
    selectedRules=new Set(rules.map(rule=>rule.id));renderBulk();
    const rgba=s=>{const [r,g,b,a=1]=s.match(/[\d.]+/g).map(Number);return [r,g,b,a]};
     const over=(f,b)=>b.map((v,i)=>f[i]*f[3]+v*(1-f[3]));
     const surface=e=>{const color=rgba(getComputedStyle(e).backgroundColor);return color[3]===1?color.slice(0,3):over(color,e.parentElement?surface(e.parentElement):[255,255,255])};
    const lum=s=>s.map(v=>{v/=255;return v<=.04045?v/12.92:((v+.055)/1.055)**2.4}).reduce((a,v,i)=>a+v*[.2126,.7152,.0722][i],0);
     return selectors.map(selector=>{
      const e=document.querySelector(selector),s=getComputedStyle(e),solid=surface(e);
      // A gradient paints over background-color. Check its stops and intermediate samples.
      const stops=[...s.backgroundImage.matchAll(/rgba?\([^)]+\)/g)].map(([color])=>rgba(color));
      const samples=stops.length?stops.flatMap((stop,i)=>i?Array.from({length:8},(_,k)=>stop.map((v,c)=>stops[i-1][c]+(v-stops[i-1][c])*(k+1)/8)):[stop]).map(color=>over(color,solid)):[solid];
      const contrast=Math.min(...samples.map(bg=>{const a=lum(over(rgba(s.color),bg)),b=lum(bg);return (Math.max(a,b)+.05)/(Math.min(a,b)+.05)}));
      return {selector,bg:s.backgroundImage==='none'?s.backgroundColor:s.backgroundImage,disabled:e.disabled,contrast};
     });
   },selectors);
   assert.equal(new Set(styles.slice(0,5).map(s=>s.bg)).size,5,'five distinct semantic backgrounds '+theme);
   for(const s of styles){assert.equal(s.disabled,false,s.selector);assert.ok(s.contrast>=4.5,theme+' '+s.selector+' contrast '+s.contrast);}
   assert.equal(await page.eval(()=>document.documentElement.scrollWidth<=innerWidth),true,'semantic rules fit '+theme+' '+width);
   record('OPT040 '+theme+' '+width+'px: five distinct intents, readable enabled labels and no horizontal overflow');
   if(width===1200||width===412)await page.screenshot('#rulesView','opt040-buttons-'+theme+'-'+width+'.png');
  }
  const before=await page.eval(()=>{const e=document.querySelector('#bulkDelete');e.scrollIntoView({block:'center'});const r=e.getBoundingClientRect();return{bg:getComputedStyle(e).backgroundColor,x:r.x+r.width/2,y:r.y+r.height/2}});
  await page.send('Input.dispatchMouseEvent',{type:'mouseMoved',x:before.x,y:before.y});
  const hover=await page.eval(()=>{const e=document.querySelector('#bulkDelete'),s=getComputedStyle(e);return{bg:s.backgroundColor,color:s.color,expected:getComputedStyle(document.documentElement).getPropertyValue('--buttonDangerHover').trim()}});
  assert.notEqual(hover.bg,before.bg,'danger hover differs '+theme);
  await page.send('Input.dispatchKeyEvent',{type:'rawKeyDown',key:'Tab',code:'Tab',windowsVirtualKeyCode:9});
  const focus=await page.eval(()=>{const e=document.querySelector('#bulkDelete');e.focus();const s=getComputedStyle(e);return{focused:document.activeElement===e,width:s.outlineWidth,style:s.outlineStyle}});
  assert.equal(focus.focused,true);assert.equal(focus.width,'3px');assert.equal(focus.style,'solid');
  const inactive=await page.eval(()=>{const original=rules[0].enabled;rules[0].enabled=false;renderRules();const row=document.querySelector('#rulesList .rule-row'),b=[...row.querySelectorAll('button')].find(e=>e.textContent==='启用');const result={rowOpacity:getComputedStyle(row).opacity,buttonOpacity:getComputedStyle(b).opacity,disabled:b.disabled,accent:b.classList.contains('accent')};rules[0].enabled=original;renderRules();return result});
  assert.deepEqual(inactive,{rowOpacity:'1',buttonOpacity:'1',disabled:false,accent:true});
  record('OPT040 '+theme+': danger hover, keyboard-visible focus and usable inactive-rule controls');
 }
 await page.eval(()=>{selectedRules.clear();renderBulk()});
 assert.equal(await page.eval(()=>document.querySelector('#bulkDelete').disabled),true);
 assert.equal(await page.eval(()=>getComputedStyle(document.querySelector('#bulkDelete')).opacity),'0.45');
 await page.send('Emulation.setEmulatedMedia',{features:[{name:'forced-colors',value:'active'}]});
 assert.equal(await page.eval(()=>getComputedStyle(document.querySelector('#bulkDelete')).opacity),'1');
 await page.send('Emulation.setEmulatedMedia',{features:[]});
 await page.send('Emulation.setDeviceMetricsOverride',{width:1200,height:1050,deviceScaleFactor:1,mobile:false});
 await page.eval(()=>applyTheme('light'));
 await page.click('button[data-view="connectionView"]');
 record('OPT040 native disabled state and forced-colors remain distinguishable; synthetic selections restored');
}
async function profileEditorSmoke(page){
 await page.send('Emulation.setDeviceMetricsOverride',{width:1200,height:700,deviceScaleFactor:1,mobile:false});
 await page.eval(()=>{document.querySelector('#profileList').style.paddingTop='1800px'});
 for(const theme of ['light','dark'])for(const width of [1200,412,320]){
 await page.eval(theme=>applyTheme(theme),theme);await page.send('Emulation.setDeviceMetricsOverride',{width,height:700,deviceScaleFactor:1,mobile:false});
 for(const [label,field,cancel]of [['修改订阅地址','subscriptionURL','cancelSubscription'],['订阅下载设置','subscriptionPolicyMode','cancelSubscriptionPolicy']]){
 await clickProfileMenu(page,'.profile-card:nth-child(3)',label);
 await eventually(()=>page.eval(id=>document.activeElement.id===id,field),'editor field focus');
 const geometry=await page.eval(()=>{const d=document.querySelector('#profileEditorDialog'),r=d.getBoundingClientRect();return{open:d.open,top:r.top,bottom:r.bottom,left:r.left,right:r.right,overflow:d.scrollWidth>d.clientWidth+1,y:scrollY}});
 const fieldStyles=await page.eval(()=>Object.fromEntries(['subscriptionName','subscriptionURL','subscriptionUA','subscriptionPolicyMode','subscriptionPolicyUA'].map(id=>{const el=document.querySelector('#'+id),style=getComputedStyle(el);return[id,{radius:style.borderRadius,paddingLeft:style.paddingLeft,borderStyle:style.borderStyle,readOnly:el.readOnly}]})));
 assert.equal(geometry.open,true);assert.ok(geometry.top>=0&&geometry.bottom<=700&&geometry.left>=0&&geometry.right<=width);assert.equal(geometry.overflow,false);assert.ok(geometry.y>1000,'bottom-list editing retains document position');
 for(const id of Object.keys(fieldStyles)){assert.equal(fieldStyles[id].radius,'14px',id+' uses unified rounded field corners');assert.equal(fieldStyles[id].paddingLeft,'12px',id+' uses unified field inset')}
 if(field==='subscriptionURL'){assert.equal(fieldStyles.subscriptionName.borderStyle,'dashed','configuration name keeps its read-only distinction');assert.equal(fieldStyles.subscriptionName.readOnly,true)}else{assert.equal(fieldStyles.subscriptionName.borderStyle,'solid','configuration name is writable only for a new subscription');assert.equal(fieldStyles.subscriptionName.readOnly,false)}
 if(field==='subscriptionURL'){await page.fill('#subscriptionURL','https://synthetic.invalid/'+('long-address'.repeat(80)));assert.equal(await page.eval(()=>document.querySelector('#profileEditorDialog').scrollWidth<=document.querySelector('#profileEditorDialog').clientWidth+1),true);}
 if(width===412&&field==='subscriptionURL')await page.screenshot('#profileEditorDialog','opt041-editor-'+theme+'.png');
 await page.click('#'+cancel);assert.equal(await page.eval(()=>document.querySelector('#profileEditorDialog').open),false);const returned=await page.eval(()=>({y:scrollY,saved:profileEditorScroll}));assert.ok(Math.abs(returned.y-returned.saved)<2,'cancel retains original list scroll '+JSON.stringify({geometry,returned}));
 }
 record('OPT041 '+theme+' '+width+'px bottom-list editors fit viewport, focus correctly, contain long URLs and cancel in place');
 await setDetails(page,'#profileTools',true);await page.click('#addSubscription');await eventually(()=>page.eval(()=>document.activeElement.id==='subscriptionName'),'new subscription name focus');
 const newStyles=await page.eval(()=>Object.fromEntries(['subscriptionName','subscriptionURL','subscriptionUA'].map(id=>{const el=document.querySelector('#'+id),style=getComputedStyle(el);return[id,{radius:style.borderRadius,paddingLeft:style.paddingLeft,borderStyle:style.borderStyle,readOnly:el.readOnly}]})));
 for(const id of Object.keys(newStyles)){assert.equal(newStyles[id].radius,'14px',id+' uses unified rounded corners in new subscription');assert.equal(newStyles[id].paddingLeft,'12px',id+' uses unified inset in new subscription')}
 assert.equal(newStyles.subscriptionName.readOnly,false);assert.equal(newStyles.subscriptionName.borderStyle,'solid');await page.click('#subscriptionAdvanced > summary');await eventually(()=>detailsOpen(page,'#subscriptionAdvanced'));
 const uaStyle=await page.eval(()=>{const el=document.querySelector('#subscriptionUA'),style=getComputedStyle(el);return{radius:style.borderRadius,paddingLeft:style.paddingLeft,borderStyle:style.borderStyle}});assert.deepEqual(uaStyle,{radius:'14px',paddingLeft:'12px',borderStyle:'solid'});await page.click('#cancelSubscription');assert.equal(await page.eval(()=>document.querySelector('#profileEditorDialog').open),false);
 record('OPT041 '+theme+' '+width+'px new-subscription name, URL and advanced UA fields share rounded geometry while name remains writable');
 }
 await page.eval(()=>{document.querySelector('#profileList').style.paddingTop='';applyTheme('light');scrollTo(0,0)});await page.send('Emulation.setDeviceMetricsOverride',{width:1200,height:1050,deviceScaleFactor:1,mobile:false});
}
async function quietEditorSmoke(page){
 const card='.profile-card:nth-child(3)',dialog='#profileEditorDialog';
 const mouse=async(type,x,y)=>page.send('Input.dispatchMouseEvent',{type,x,y,button:'left',clickCount:1});
 const backdrop=async()=>{await mouse('mousePressed',2,2);await mouse('mouseReleased',2,2)};
 for(const theme of ['light','dark']){
 await page.eval(theme=>applyTheme(theme),theme);
 await page.click(card+' .profile-more > summary');
 assert.equal(await page.eval(selector=>!!document.querySelector(selector+' summary svg'),card+' .profile-more'),true);
 await page.click('#pageTitle');assert.equal(await detailsOpen(page,card+' .profile-more'),false);
 await clickProfileMenu(page,card,'修改订阅地址');
 await page.click('#subscriptionURL');assert.equal(await detailsOpen(page,dialog),true);
 assert.equal(await page.eval(()=>getComputedStyle(document.querySelector('#subscriptionURL')).backgroundColor===getComputedStyle(document.querySelector('#profileEditorDialog')).backgroundColor),true);
 await page.screenshot(dialog,'opt042-editor-'+theme+'.png');
 const point=await page.eval(()=>{const r=document.querySelector('#subscriptionURL').getBoundingClientRect();return{x:r.left+15,y:r.top+15}});
 await mouse('mousePressed',point.x,point.y);await mouse('mouseMoved',2,2);await mouse('mouseReleased',2,2);assert.equal(await detailsOpen(page,dialog),true,'drag from field to backdrop retains editor');
 await page.eval(()=>{profileBusy=true});await backdrop();assert.equal(await detailsOpen(page,dialog),true,'busy profile cannot dismiss');
 await page.eval(()=>{profileBusy=false;state.busy=true});await backdrop();assert.equal(await detailsOpen(page,dialog),true,'busy service cannot dismiss');
 await page.eval(()=>{state.busy=false});await backdrop();assert.equal(await detailsOpen(page,dialog),false);
 assert.equal(await page.value('#subscriptionURL'),'');
 await clickProfileMenu(page,card,'订阅下载设置');await backdrop();assert.equal(await detailsOpen(page,dialog),false);
 record('OPT042 '+theme+' clean fields, SVG More, outside-menu close, inside/drag/busy protection and both editor backdrop dismissals');
 }
 await page.eval(()=>{applyTheme('light');scrollTo(0,0)});
}
async function main(){const fixture=await readFixture();const profile=path.join(process.cwd(),'edge-profile');fs.mkdirSync(profile);const browser=spawn(fixture.edge,['--headless=new','--no-first-run','--no-default-browser-check','--disable-background-networking','--disable-component-update','--disable-sync','--disable-extensions','--disable-breakpad','--disable-features=msEdgeSidebarV2,msEdgeShoppingAssistant,msEdgeWallet','--no-proxy-server','--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1, EXCLUDE localhost','--remote-debugging-address=127.0.0.1','--remote-debugging-port=0','--user-data-dir='+profile,'about:blank'],{stdio:'ignore',windowsHide:true});let cdp;try{cdp=await openCDP(profile);const page=await attach(cdp,fixture);await quotaVisualSmoke(page,fixture);await buttonVisualSmoke(page);await profileEditorSmoke(page);await quietEditorSmoke(page);await smoke(page,fixture);assert.deepEqual(result.failures,[]);console.log('OPT-004/006 Edge: '+result.checks.length+' checks PASS')}catch(error){result.failures.push(error.message);throw error}finally{fs.writeFileSync(path.join(process.cwd(),'results.json'),JSON.stringify(result,null,2),{flag:'wx'});if(cdp){cdp.closing=true;try{await cdp.send('Browser.close')}catch{}cdp.socket.close()}if(browser.exitCode===null)browser.kill()}}
main().catch(error=>{console.error(error.stack||error.message);process.exitCode=1});
