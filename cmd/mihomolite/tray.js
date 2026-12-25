(() => {
  'use strict';

  const webview = window.chrome?.webview;
  const capability = (() => {
    if (!webview) return '';
    const url = window.location;
    const key = url.hash.slice(1);
    if (key.length !== 64 || !/^[a-f0-9]{64}$/.test(key)) return '';
    try {
      window.history.replaceState(window.history.state, '', url.pathname + url.search);
      return key;
    } catch {
      return '';
    }
  })();

  const root = document.documentElement;
  const settingKeys = ['autoStart', 'silentStart'];
  const ui = Object.fromEntries([
    'trayCard', 'pill', 'pillText', 'ver', 'profileLabel', 'profileName', 'portInfo', 'stateHint',
    'openPanel', 'toggleBtn', 'modeSystem', 'modeTun', 'tunSetupBtn', 'tunSetupText', 'settingsGroup', ...settingKeys, 'reconnectBtn',
    'openLauncher', 'quitApp', 'quitConfirm', 'confirmQuit', 'cancelQuit',
    'actionStatus', 'previewNotice', 'footText',
  ].map(id => [id, document.getElementById(id)]));
  root.dataset.trayMode = capability ? 'desktop' : 'preview';
  ui.previewNotice.hidden = !!capability;

  const scheme = window.matchMedia('(prefers-color-scheme: dark)');
  const forcedColors = window.matchMedia('(forced-colors: active)');
  const reducedTransparency = window.matchMedia('(prefers-reduced-transparency: reduce)');
  const appearanceKey = 'mihomolite.appearance.v1';
  const isAppearance = value => value === 'system' || value === 'light' || value === 'dark';
  let sharedAppearance = '';
  let pageLoaded = document.readyState === 'complete';
  let lastLayout = '';

  function reportLayout() {
    if (!capability || !pageLoaded) return;
    const height = Math.ceil(ui.trayCard.getBoundingClientRect().height);
    if (!Number.isFinite(height) || height <= 0) return;
    const dark = root.dataset.theme === 'dark';
    const clearBackdrop = forcedColors.matches || reducedTransparency.matches;
    const layout = `${height}:${dark}:${clearBackdrop}`;
    if (layout === lastLayout) return;
    try {
      webview.postMessage({ type: 'layout', height, dark, clearBackdrop });
      lastLayout = layout;
    } catch { /* An unavailable host can still use the opaque page. */ }
  }

  function applyAppearance() {
    let preference = sharedAppearance;
    if (!preference) {
      try { preference = window.localStorage.getItem(appearanceKey); } catch { /* Optional cache. */ }
    }
    if (!isAppearance(preference)) preference = 'system';
    root.dataset.appearance = preference;
    root.dataset.theme = preference === 'dark' || (preference === 'system' && scheme.matches) ? 'dark' : 'light';
  }

  const stateURL = '/api/state';
  const desktopURL = '/api/tray/action';
  const inspectMessage = '请打开管理页查看连接诊断。';
  const operationFailed = '未能确认操作结果。' + inspectMessage;
  let state = null;
  let available = false;
  let revision = 0;
  let outage = 0;
  let streamInterrupted = false;
  let pending = null;
  let desktopPending = '';
  let hiding = false;
  let quitOpen = false;
  let quitting = false;
  let actionMessage = '';

  const boolean = value => typeof value === 'boolean' ? value : null;
  const text = value => typeof value === 'string' ? value : '';
  const setText = (element, value) => { if (element.textContent !== value) element.textContent = value; };

  function snapshot(raw) {
    const retry = raw?.connectionRetry;
    if (!raw || boolean(raw.running) === null || boolean(raw.busy) === null ||
        (raw.connectionMode !== 'system' && raw.connectionMode !== 'tun') ||
        boolean(retry?.active) === null || boolean(retry?.waiting) === null) {
      throw new Error('Invalid tray state');
    }
    const tun = raw.connectionMode === 'tun';
    // Keep only data used by the card. In particular, neither panelURL nor
    // any raw diagnostic (which can contain paths or secrets) is retained.
    return {
      mode: raw.connectionMode, tun, running: raw.running, busy: raw.busy,
      pid: Number.isSafeInteger(raw.pid) && raw.pid > 0 ? raw.pid : null,
      canConnect: raw.canConnect === true, canDisconnect: raw.canDisconnect === true,
      canRepairTun: raw.canRepairTun === true, tunSetupRunning: raw.tunSetupRunning === true,
      proxyEnabled: raw.proxyEnabled === true, tunEnabled: raw.tunEnabled === true,
      hasPanelURL: raw.hasPanelURL === true, hasConfig: raw.hasConfig === true,
      profilePending: raw.profilePending === true,
      profileRevision: Number.isSafeInteger(raw.profileRevision) ? raw.profileRevision : null,
      profileName: text(raw.runningProfileName), configName: text(raw.configName), version: text(raw.version),
      mixedPort: Number.isInteger(raw.mixedPort) && raw.mixedPort > 0 && raw.mixedPort <= 65535 ? raw.mixedPort : null,
      retryActive: !tun && (retry.waiting || retry.active), retryWaiting: !tun && retry.waiting,
      retryExhausted: !tun && retry.exhausted === true,
      proxyIssue: !tun && !!text(raw.proxyError), connectionIssue: !!text(raw.connectionError),
      tunCleanupPending: tun && raw.tunCleanupPending === true,
      tunCleanupBlocked: tun && raw.tunCleanupBlocked === true,
      tunInstallRequired: tun && raw.tunInstallRequired === true,
      diagnosticIssue: !!text(raw.lastError) || (!tun && !!text(retry.error)),
      componentIssue: raw.coreReady === false || (!tun && raw.panelReady === false),
      settings: Object.fromEntries(settingKeys.map(key => [key, boolean(raw[key])])),
      appearance: isAppearance(raw.trayAppearance) ? raw.trayAppearance : '',
    };
  }

  function publish(next) {
    revision++;
    state = next;
    available = true;
    if (capability && next.appearance && sharedAppearance !== next.appearance) {
      sharedAppearance = next.appearance;
      try { window.localStorage.setItem(appearanceKey, sharedAppearance); } catch { /* Optional cache. */ }
      applyAppearance();
    }
    render();
  }

  function loseState(interrupted = false) {
    if (interrupted) streamInterrupted = true;
    revision++;
    outage++;
    available = false;
    render();
  }

  function primary(s) {
    if (s.retryActive) return { kind: 'cancel-retry', label: '取消自动重连', tone: 'warning', allowed: s.canDisconnect };
    if (s.busy) {
      if (s.tun && !s.running && s.canDisconnect) return { kind: 'cancel-tun', label: '取消 TUN 启动', tone: 'warning', allowed: true };
      return { kind: 'busy', label: '请稍候…', tone: '', allowed: false };
    }
    if (s.running) return { kind: 'disconnect', label: s.tun ? '断开 TUN' : '断开连接', tone: 'danger', allowed: s.canDisconnect };
    return { kind: 'connect', label: s.tun ? '连接 TUN' : '连接', tone: 'brand', allowed: s.canConnect };
  }

  function status(s, choice) {
    if (quitting || desktopPending === 'quit') return ['quitting', '正在退出…', 'warn'];
    if (!s) return outage ? ['unavailable', '状态待确认', 'warn'] : ['loading', '读取中…', ''];
    if (s.retryWaiting) return ['retry-waiting', '等待自动重连', 'warn'];
    if (s.retryActive) return ['retrying', '正在自动重连', 'warn'];
    if (choice.kind === 'cancel-tun') return ['tun-starting', '正在启动 TUN', 'warn'];
    if (s.tunSetupRunning) return ['busy', '准备 TUN 组件…', 'warn'];
    if (s.busy) return ['busy', '处理中…', 'warn'];
    if (s.tunCleanupPending) return ['busy', 'TUN 回收中…', 'warn'];
    if (s.tunCleanupBlocked) return ['attention', 'TUN 清理待确认', 'warn'];
    if (s.tunInstallRequired) return ['attention', '需安装 TUN 组件', 'warn'];
    if (s.proxyIssue) return ['attention', '系统代理待检查', 'warn'];
    if (s.connectionIssue) return ['attention', s.tun ? 'TUN 待检查' : '连接待检查', 'warn'];
    if (s.retryExhausted) return ['attention', '自动重连已停止', 'warn'];
    if (s.running) {
      if (s.tun && s.tunEnabled) return ['connected', 'TUN 已连接', 'ok'];
      if (!s.tun && s.proxyEnabled) return ['connected', '系统代理已开启', 'ok'];
      return ['attention', s.tun ? 'TUN 未就绪' : '系统代理未开启', 'warn'];
    }
    if (s.diagnosticIssue || s.componentIssue) return ['attention', '待检查', 'warn'];
    return ['disconnected', '未连接', ''];
  }

  const canUseDesktop = () => !!capability && !desktopPending && !quitting && (!pending || pending.kind === 'tun-setup');
  const canWrite = kind => !!capability && available && !desktopPending && !quitting &&
    (!pending || (kind === 'cancel-tun' && pending.kind === 'connect' && pending.sent));
  const canSwitchMode = s => !s.running && !s.busy && !s.retryActive;
  const canRepairTun = s => s.tun && s.canRepairTun && !s.running && !s.busy && !s.tunSetupRunning && !s.retryActive;
  const canOpenPanel = s => s.running && !s.busy && s.hasPanelURL && (!s.tun || s.tunEnabled);
  const canReconnect = s => !s.tun && s.running && !s.busy && !s.retryActive;

  function render() {
    const s = available ? state : null;
    const choice = s && primary(s);
    const [kind, label, tone] = status(s, choice);
    ui.pill.dataset.state = kind;
    ui.pill.dataset.tone = tone;
    setText(ui.pillText, label);
    setText(ui.ver, state?.version ? `v${state.version}` : '版本待确认');
    setText(ui.profileLabel, s?.running ? '生效配置：' : '已选配置：');
    setText(ui.profileName, !s ? (outage ? '名称待确认' : '正在读取…') :
      (s.running ? s.profileName || '名称待确认' : s.hasConfig ? s.configName || '未命名配置' : '尚未添加配置'));
    setText(ui.portInfo, !s ? '仅监听本机' : s.tun ? 'TUN 虚拟网卡模式' :
      s.running && s.mixedPort ? `混合端口：127.0.0.1:${s.mixedPort}` : '连接就绪后显示本机混合端口');
    setText(ui.stateHint, !s && outage ? '管理服务状态待确认。请检查启动器，勿据此判断代理已恢复。' :
      s?.tunSetupRunning ? '正在安装／修复 TUN 组件，请处理 Windows 权限提示。' :
      s?.tunCleanupPending ? 'TUN 内核已退出，正在后台确认虚拟网卡回收；确认后自动解除锁止。' :
      s?.tunInstallRequired ? '未找到匹配的受保护 TUN 组件，请先点击下方「安装／修复 TUN 组件」。' :
      kind === 'attention' || s?.diagnosticIssue ? inspectMessage : '');
    setText(ui.footText, !s ? '仅监听本机' : s.tun ? '仅监听本机 · TUN 连接需按 Windows 提示确认' : '仅监听本机 · 系统代理模式');

    ui.openPanel.disabled = !s || !canWrite('open-panel') || !canOpenPanel(s);
    ui.toggleBtn.disabled = !choice?.allowed || !canWrite(choice.kind);
    ui.toggleBtn.dataset.action = choice?.allowed ? choice.kind : '';
    ui.toggleBtn.dataset.tone = choice?.tone || '';
    setText(ui.toggleBtn, choice?.label || (outage ? '状态待确认' : '连接'));

    ui.modeSystem.checked = s?.mode === 'system';
    ui.modeTun.checked = s?.mode === 'tun';
    ui.modeSystem.disabled = ui.modeTun.disabled = !s || !canWrite('mode') || !canSwitchMode(s);
    const tunSetupBusy = s?.tunSetupRunning || pending?.kind === 'tun-setup';
    ui.tunSetupBtn.hidden = !s || !s.tun || (s.running && !tunSetupBusy);
    ui.tunSetupBtn.disabled = !s || !canWrite('tun-setup') || !canRepairTun(s);
    ui.tunSetupBtn.dataset.tone = s?.tunInstallRequired && !tunSetupBusy ? 'warning' : '';
    setText(ui.tunSetupText, tunSetupBusy ? '正在安装／修复 TUN 组件…' : '安装／修复 TUN 组件');
    for (const key of settingKeys) {
      ui[key].checked = state?.settings[key] === true;
      ui[key].disabled = !s || !canWrite('setting') || s.busy || s.settings[key] === null;
    }
    ui.reconnectBtn.hidden = !s || s.tun;
    ui.reconnectBtn.disabled = !s || !canWrite('reconnect') || !canReconnect(s);
    setText(ui.reconnectBtn, s?.profilePending ? '应用配置并重新连接' : '重新连接系统代理');

    ui.openLauncher.disabled = ui.quitApp.disabled = !canUseDesktop();
    ui.quitApp.setAttribute('aria-expanded', String(quitOpen));
    ui.quitConfirm.hidden = !quitOpen;
    ui.confirmQuit.disabled = !quitOpen || !canUseDesktop();
    // Even if another operation begins while confirmation is open, Cancel remains usable.
    ui.cancelQuit.disabled = !quitOpen || desktopPending === 'quit' || quitting;
    setText(ui.actionStatus, actionMessage);
    reportLayout();
  }

  class RejectedRequest extends Error {}

  async function request(path, method = 'GET', body, timeoutMs = 5000) {
    const controller = new AbortController();
    const timer = timeoutMs > 0 ? setTimeout(() => controller.abort(), timeoutMs) : null;
    try {
      const headers = {};
      if (method !== 'GET') {
        if (body !== undefined) headers['Content-Type'] = 'application/json';
        headers['X-Mihomo-Lite'] = '1';
      }
      if (path === desktopURL) {
        if (!capability) throw new Error('Tray authorization missing');
        headers['X-Mihomo-Tray'] = capability;
      }
      const response = await fetch(path, {
        method, headers, body: body === undefined ? undefined : JSON.stringify(body),
        cache: 'no-store', redirect: 'error', signal: controller.signal,
      });
      if (!response.ok) throw new RejectedRequest();
      return path === desktopURL ? null : await response.json();
    } finally {
      if (timer !== null) clearTimeout(timer);
    }
  }

  async function refreshState() {
    if (streamInterrupted) return null;
    const before = revision;
    try {
      const next = snapshot(await request(stateURL));
      if (before === revision) publish(next);
      return next;
    } catch {
      if (before === revision) loseState();
      return null;
    }
  }

  async function perform(intent) {
    if (!canWrite(intent.kind) || !intent.stillValid(state)) return render();
    const operation = { kind: intent.kind, sent: false };
    const beforeOutage = outage;
    pending = operation;
    actionMessage = '';
    render();
    let atSend;
    try {
      // Check for a silent loss of the service or a change since the click.
      // Never reinterpret a stale click as a different action (e.g. Connect).
      const fresh = await refreshState();
      if (pending !== operation) return;
      if (!fresh || !available || beforeOutage !== outage) {
        actionMessage = '状态无法确认，未发送操作。';
        return;
      }
      if (!intent.stillValid(fresh) || !intent.stillValid(state)) {
        actionMessage = '状态已变化，请核对后重试。';
        return;
      }
      atSend = revision;
      operation.sent = true;
      const result = await request(intent.path, intent.method, intent.body, intent.timeoutMs);
      if (pending !== operation || beforeOutage !== outage || intent.path === desktopURL) return;
      if (intent.onSuccess) intent.onSuccess(result);
      if (intent.readback === null) {
        await refreshState();
      } else if (atSend === revision) {
        const next = intent.readback ? intent.readback(result) : snapshot(result);
        publish(next);
      } else {
        // A live event may be newer than the response. Read back without
        // letting either this write or an older GET replace later events.
        await refreshState();
      }
    } catch (error) {
      if (pending !== operation || beforeOutage !== outage) return;
      actionMessage = operationFailed;
      if (!(error instanceof RejectedRequest) && atSend === revision) loseState();
      await refreshState();
    } finally {
      if (pending === operation) {
        pending = null;
        render();
      }
    }
  }

  function toggleConnection() {
    if (!available) return;
    const before = state;
    const { kind, allowed } = primary(before);
    if (!allowed) return;
    return perform({
      kind, path: kind === 'connect' ? '/api/connect' : '/api/disconnect', method: 'POST', body: {},
      stillValid(s) {
        const choice = primary(s);
        return choice.allowed && choice.kind === kind && s.mode === before.mode &&
          (kind !== 'disconnect' || s.pid === before.pid) &&
          (kind !== 'connect' || (s.configName === before.configName && s.profileRevision === before.profileRevision));
      },
    });
  }

  function selectMode(mode) {
    const original = state?.mode;
    if (!original || mode === original) return render();
    return perform({
      kind: 'mode', path: '/api/connection-mode', method: 'PUT', body: { mode },
      stillValid: s => s.mode === original && canSwitchMode(s),
      readback(result) {
        const actual = snapshot(result);
        if (actual.mode !== mode) actionMessage = operationFailed;
        return actual;
      },
    });
  }

  function changeSetting(key) {
    const checked = ui[key].checked;
    const original = state?.settings[key];
    if (!ui.settingsGroup.open || typeof original !== 'boolean' || original === checked) return render();
    return perform({
      kind: 'setting', path: '/api/settings', method: 'PUT', body: { [key]: checked },
      stillValid: s => !s.busy && s.settings[key] === original,
      readback(result) {
        if (typeof result?.[key] !== 'boolean') throw new Error('Invalid settings response');
        const settings = { ...state.settings };
        for (const name of settingKeys) {
          if (typeof result[name] === 'boolean') settings[name] = result[name];
        }
        if (settings[key] !== checked) actionMessage = operationFailed;
        return { ...state, settings };
      },
    });
  }

  function closeQuit(restoreFocus = false) {
    if (!quitOpen) return;
    quitOpen = false;
    render();
    if (restoreFocus) ui.quitApp.focus({ preventScroll: true });
  }

  async function desktopAction(action) {
    const escape = action === 'hide';
    if (!capability || (escape ? hiding : !canUseDesktop()) || (action === 'quit' && !quitOpen)) return;
    if (escape) hiding = true;
    else desktopPending = action;
    actionMessage = '';
    render();
    try {
      await request(desktopURL, 'POST', { action });
      if (action === 'quit') {
        quitting = true;
        closeQuit();
      }
    } catch {
      if (!escape) actionMessage = operationFailed;
    } finally {
      if (escape) hiding = false;
      else desktopPending = '';
      render();
      if (action === 'quit' && quitOpen) ui.cancelQuit.focus({ preventScroll: true });
    }
  }

  ui.modeSystem.addEventListener('change', () => { if (ui.modeSystem.checked) return selectMode('system'); });
  ui.modeTun.addEventListener('change', () => { if (ui.modeTun.checked) return selectMode('tun'); });
  ui.tunSetupBtn.addEventListener('click', () => {
    if (!available) return;
    return perform({
      kind: 'tun-setup',
      path: '/api/tun/setup',
      method: 'POST',
      timeoutMs: 0,
      stillValid: s => canRepairTun(s),
      readback: null,
      onSuccess(result) {
        if (typeof result?.message !== 'string' || !result.message) throw new Error('Invalid tun setup response');
        actionMessage = 'TUN 组件已就绪，未启动 TUN。';
      },
    });
  });
  for (const key of settingKeys) ui[key].addEventListener('change', () => changeSetting(key));
  ui.toggleBtn.addEventListener('click', toggleConnection);
  ui.reconnectBtn.addEventListener('click', () => {
    if (!available || !ui.settingsGroup.open) return;
    const pid = state.pid;
    return perform({ kind: 'reconnect', path: '/api/reconnect', method: 'POST', body: {}, stillValid: s => s.pid === pid && canReconnect(s) });
  });
  ui.openPanel.addEventListener('click', () => {
    if (!available) return;
    const { pid, mode } = state;
    return perform({ kind: 'open-panel', path: desktopURL, method: 'POST', body: { action: 'open-panel' }, stillValid: s => s.pid === pid && s.mode === mode && canOpenPanel(s) });
  });
  ui.openLauncher.addEventListener('click', () => desktopAction('open-launcher'));
  ui.quitApp.addEventListener('click', () => {
    if (!canUseDesktop()) return;
    if (quitOpen) return closeQuit(true);
    quitOpen = true;
    render();
    ui.cancelQuit.focus();
  });
  ui.cancelQuit.addEventListener('click', () => { if (!ui.cancelQuit.disabled) closeQuit(true); });
  ui.confirmQuit.addEventListener('click', () => desktopAction('quit'));
  document.addEventListener('keydown', event => {
    if (!capability || event.key !== 'Escape' || event.repeat || event.isComposing || event.defaultPrevented) return;
    event.preventDefault();
    closeQuit();
    return desktopAction('hide');
  });
  window.addEventListener('blur', () => closeQuit());
  window.addEventListener('tray-hidden', () => closeQuit());
  ui.settingsGroup.addEventListener('toggle', reportLayout);

  function appearanceChanged() {
    applyAppearance();
    reportLayout();
  }
  scheme.addEventListener('change', appearanceChanged);
  forcedColors.addEventListener('change', reportLayout);
  reducedTransparency.addEventListener('change', reportLayout);
  window.addEventListener('storage', event => { if (event.key === appearanceKey || event.key === null) appearanceChanged(); });
  if (!pageLoaded) window.addEventListener('load', () => { pageLoaded = true; reportLayout(); }, { once: true });
  applyAppearance();
  render();
  if (capability && window.ResizeObserver) new window.ResizeObserver(reportLayout).observe(ui.trayCard);

  let events = null;
  let eventReconnectTimer = null;
  function connectEvents() {
    if (events) {
      try { events.close(); } catch { /* Ignore close errors. */ }
    }
    const source = new EventSource('/api/events');
    events = source;
    source.addEventListener('state', event => {
      if (events !== source) return;
      try {
        const next = snapshot(JSON.parse(event.data));
        streamInterrupted = false;
        publish(next);
      } catch {
        loseState(true);
      }
    });
    source.addEventListener('error', () => {
      if (events !== source) return;
      loseState(true);
      if (source.readyState === 2 && eventReconnectTimer === null) {
        eventReconnectTimer = setTimeout(() => {
          eventReconnectTimer = null;
          connectEvents();
        }, 1500);
      }
    });
  }
  connectEvents();
  void refreshState();
})();
