'use strict';
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const page = fs.readFileSync(path.join(__dirname, '../cmd/mihomolite/single-file.html'), 'utf8');
const script = page.split('<script>')[1].split('</script>')[0];
const startup = script.indexOf('\nstartManagementPage();');
if (startup < 0) throw new Error('Cannot locate management page startup');
new vm.Script(script);
class Element {
  constructor(tag = 'div', doc) { this.tag = tag; this.doc = doc; this.children = []; this.style = {}; this.dataset = {}; this.value = ''; this.checked = false; this.disabled = false; this.hidden = false; this.open = false; this.listeners = new Map(); this.classes = new Set(); this.classList = { add: c => this.classes.add(c), remove: c => this.classes.delete(c), contains: c => this.classes.has(c), toggle: (c, on) => { if (on) this.classes.add(c); else this.classes.delete(c); } }; }
  set className(value) { this.classes = new Set(String(value).split(/\s+/).filter(Boolean)); }
  get className() { return [...this.classes].join(' '); }
  set textContent(value) { this.text = String(value); for(const child of this.children)if(child&&typeof child==='object')child.parentElement=null;this.children = []; }
  get textContent() { return (this.text || '') + this.children.map(child => typeof child === 'string' ? child : child.textContent).join(''); }
  append(...items) { for(const item of items){if(item&&typeof item==='object'){item.remove();item.parentElement=this;}this.children.push(item)} }
  appendChild(item) { this.append(item); return item; }
  remove() { if(this.parentElement)this.parentElement.children=this.parentElement.children.filter(child=>child!==this);this.parentElement=null; }
  get firstChild() { return this.children[0]; }
  get firstElementChild() { return this.children.find(child=>child&&typeof child==='object'); }
  get isConnected() { return !!(this.id||this.parentElement?.isConnected); }
  get selectedIndex() { return this.children.findIndex(option => option.value === this.value); }
  setAttribute(name, value) { this[name] = value; }
  removeAttribute(name) { delete this[name]; }
  focus() { if(this.disabled)return;this.focused=true;if(this.doc)this.doc.activeElement=this; }
  select() { this.selected=true; }
  click() { if(!this.disabled){const result=this.onclick?.();this.listeners.get('click')?.({target:this});return result} }
  contains(target) { return target === this || this.children.some(child => child && typeof child === 'object' && child.contains(target)); }
  showModal() { this.open = true; }
  close() { this.open = false; this.listeners.get('close')?.({}); }
  addEventListener(name, fn) { this.listeners.set(name, fn); }
  closest(selector) { for(let item=this;item;item=item.parentElement)if(item.matches(selector))return item;return null; }
  matches(selector) {
    if (selector === '*') return true;
    if (selector.startsWith('.')) return this.classList.contains(selector.slice(1));
    const tag = /^[a-z]+/i.exec(selector)?.[0];
    if (tag && this.tag !== tag) return false;
    for (const [, name, value] of selector.matchAll(/\[([\w-]+)=["']?([^"'\]]+)["']?\]/g)) if (String(this[name]) !== value) return false;
    return !selector.endsWith(':checked') || this.checked;
  }
  querySelector(selector) { return this.querySelectorAll(selector)[0]||null; }
  querySelectorAll(selector='button,select') { const all=this.children.flatMap(child=>child&&typeof child==='object'?[child,...child.querySelectorAll('*')]:[]);return selector==='*'?all:all.filter(item=>selector.split(',').some(part=>{const tokens=part.trim().split(/\s+/);if(!item.matches(tokens.pop()))return false;let parent=item.parentElement;while(tokens.length){const token=tokens.pop();while(parent&&!parent.matches(token))parent=parent.parentElement;if(!parent)return false;parent=parent.parentElement}return true})); }
}
function fixture(options = {}) {
  const elements = new Map(), listeners = new Map(), eventListeners = new Map(), storage = options.storage || new Map(), requests = [], downloads = [], timers = new Map(), intervals = new Map(), documentListeners = new Map();let timerID=0,eventSource;
  const doc = { hidden: false, activeElement: null };
  const get = id => { if (!elements.has(id)) { const element = new Element('div', doc); element.id = id; elements.set(id, element); } return elements.get(id); };
  const tabs = ['connectionView', 'rulesView', 'overridesView', 'settingsView', 'maintenanceView'].map(view => { const e = new Element('button',doc); e.dataset.view = view; return e; });
  const views = tabs.map(tab => { const view = get(tab.dataset.view); view.id = tab.dataset.view; return view; });
  get('ruleForm').style.display = 'none';
  // Use the shipped radio options so VM state tests exercise the migrated controls.
  for (const id of ['themeToggle', 'connectionMode', 'nodesSubToggle']) {
    const group = page.match(new RegExp('<div[^>]+id="' + id + '"[^>]*>([\\s\\S]*?)</div>'))?.[1];
    if (!group) throw new Error('Missing segmented group: ' + id);
    for (const [, attributes] of group.matchAll(/<input\b([^>]+)>/g)) {
      const radioId = attributes.match(/\bid="([^"]+)"/)?.[1] || '';
      const radio = new Element('input', doc);
      if (radioId) { radio.id = radioId; elements.set(radioId, radio); }
      for (const name of ['type', 'name', 'value']) radio[name] = attributes.match(new RegExp('\\b' + name + '="([^"]+)"'))?.[1] || '';
      radio.checked = /\bchecked\b/.test(attributes); radio.disabled = /\bdisabled\b/.test(attributes);
      get(id).appendChild(radio);
    }
  }
  const profiles = options.profiles || [{ id: 'a'.repeat(64), name: 'Synthetic A', source: 'local', active: true, size: 100, content: 'mode: rule\nproxies: []\nrules: [MATCH,DIRECT]\n' }, { id: 'b'.repeat(64), name: 'Synthetic B', source: 'local', active: false, size: 100, content: 'synthetic B' }];
  let activeId = profiles.find(p => p.active)?.id || '', serverRules = JSON.parse(JSON.stringify(options.rules || []));
  const server = { failYAML: false, failRules: false, failStorage: !!options.storageDisabled, failBackup: false, state: { busy: false, running: false, coreReady: true, panelReady: true, profileCount: profiles.length }, rules: () => serverRules, setRules: rules => { serverRules = rules; } };
  const root = get('html'), mediaListeners = new Set(), location = { hash: options.hash || '' };
  const media = { matches: !!options.mediaDark, media: '(prefers-color-scheme: dark)', addEventListener: (name, callback) => { if (name === 'change') mediaListeners.add(callback); }, addListener: callback => mediaListeners.add(callback) };
  if (options.legacyMedia) delete media.addEventListener;
  const setMediaDark = dark => { const changed = media.matches !== !!dark; media.matches = !!dark; if (changed) for (const callback of mediaListeners) callback({ matches: media.matches, media: media.media }); };
  Object.assign(doc, { documentElement: root, body: get('body'), addEventListener: (name, callback) => documentListeners.set(name, callback), getElementById: get, querySelectorAll: selector => selector === '.tab' ? tabs : selector === '.view' ? views : [], querySelector: () => null, createElement: tag => { const element = new Element(tag, doc); if (tag === 'a') element.click = () => downloads.push(element); return element; }, createElementNS: (namespace, tag) => new Element(tag, doc), createDocumentFragment: () => new Element('fragment', doc) });
  const context = vm.createContext({
    matchMedia: query => query === '(prefers-color-scheme: dark)' ? media : { matches: query.includes('pointer: coarse') ? !!options.coarseNarrow : true, addEventListener() {}, addListener() {} },
    document: doc, location, TextEncoder, URLSearchParams, history: { replaceState: (_state, _title, hash) => { location.hash = hash; } },
    localStorage: { get length() { return storage.size; }, key: index => [...storage.keys()][index] ?? null, getItem: key => { if (options.storageDisabled) throw new Error('storage disabled'); return storage.get(key) ?? null; }, setItem: (key, value) => { if (server.failStorage) throw new Error('quota'); storage.set(key, value); }, removeItem: key => { if (server.failStorage) throw new Error('storage disabled'); storage.delete(key); } },
    addEventListener: (name, callback) => eventListeners.set(name, callback),
    EventSource: class { constructor(){eventSource=this} addEventListener(name, callback) { listeners.set(name, callback); } },
    setTimeout(callback,delay) {const id=++timerID;timers.set(id,{callback,delay});return id}, clearTimeout(id){timers.delete(id)}, setInterval(callback,delay) { intervals.set(delay,callback); }, crypto: { randomUUID: () => 'synthetic-' + Math.random() }, confirm: () => { throw new Error('Unexpected native confirm'); }, prompt: () => { throw new Error('Unexpected native prompt'); },
    URL: { createObjectURL: () => 'blob:synthetic', revokeObjectURL() {} }, Blob: class { constructor(parts) { this.parts = parts; } },
    fetch: async (route, request = {}) => {
      requests.push({ route, ...request });
      let value;
      if (options.request) value = await options.request(route, request);
      if (value !== undefined) return value;
      const method = request.method || 'GET', body = request.body ? JSON.parse(request.body) : {};
      const fail = error => ({ ok: false, json: async () => ({ error }) });
      if (route === '/api/config') value = { profileId: activeId, content: profiles.find(profile => profile.id === activeId)?.content || '' };
      else if (route === '/api/state') value = server.state;
      else if (route === '/api/profiles') {
        if (method === 'POST') {
          if (body.action === 'edit') { if (server.failYAML) return fail('synthetic invalid YAML'); if (body.id !== activeId) return fail('wrong profile'); profiles.find(p => p.id === activeId).content = body.content; }
          if (body.action === 'switch') { activeId = body.id; profiles.forEach(p => { p.active = p.id === activeId; }); }
        }
        value = { profiles, activeId };
      } else if (route === '/api/rules') {
        if (method === 'PUT') { if (server.failRules) return fail('synthetic rejected rules'); serverRules = body.rules; value = { applied: false }; }
        else value = { rules: JSON.parse(JSON.stringify(serverRules)), policies: ['统一代理','DIRECT','REJECT'], unifiedPolicy: '统一代理', running: false };
      } else if (route === '/api/import') { if (server.failYAML) return fail('synthetic invalid YAML'); value = {}; }
      else if (route === '/api/backup') { if (server.failBackup) return fail('synthetic invalid backup'); value = { profiles }; }
      else throw new Error('Unexpected request: ' + route);
      return { ok: true, json: async () => JSON.parse(JSON.stringify(value)) };
    },
  });
  vm.runInContext(script.slice(0, startup), context);
  context.initializeDrafts();
  vm.runInContext('state=' + JSON.stringify(server.state), context);
  function answerDialog(label) {
    const choice = get('uiDialogActions').children.find(button => button.textContent === label);
    if (!get('uiDialog').open || !choice) throw new Error('Dialog is not showing action: ' + label);
    return choice.click();
  }
  return { context, get, root, media, setMediaDark, tabs, profiles, server, requests, storage, eventListeners, downloads, timers, intervals, documentListeners, eventSource, answerDialog, run: code => vm.runInContext(code, context), emit: patch => { Object.assign(server.state, patch); listeners.get('state')({ data: JSON.stringify(server.state) }); } };
}
module.exports = { fixture, Element };
