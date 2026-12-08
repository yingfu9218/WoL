'use strict';

const $ = (id) => document.getElementById(id);
let csrf = '';
let authenticated = false;
let me = null;
let allowedNetworks = [];
let selectedOwner = null;
let activePanel = 'devices';
let authMode = 'login';
let setupRequired = false;
let registrationEnabled = true;
let epoch = 0;
let refreshSequence = 0;
let refreshController;
let currentDevices = [];
let pollTimer;
let toastTimer;
const pending = new Map();
const sending = new Set();

async function api(path, options = {}) {
  const headers = { ...options.headers };
  if (options.body) headers['Content-Type'] = 'application/json';
  if (csrf && options.method && options.method !== 'GET') headers['X-CSRF-Token'] = csrf;
  const requestEpoch = epoch;
  const signal = options.signal ? AbortSignal.any([options.signal, AbortSignal.timeout(10000)]) : AbortSignal.timeout(10000);
  const response = await fetch(path, { ...options, headers, credentials: 'same-origin', signal });
  const data = await response.json();
  if (!response.ok) {
    if (response.status === 401 && !['/api/login', '/api/register', '/api/setup'].includes(path) && requestEpoch === epoch) showLogin();
    throw new Error(data.error || '请求失败，请稍后重试');
  }
  return data;
}

function toast(message) {
  clearTimeout(toastTimer);
  $('notice').textContent = message;
  $('notice').hidden = false;
  toastTimer = setTimeout(() => { $('notice').hidden = true; }, 6000);
}

function setAuthMode(mode) {
  authMode = mode;
  const titles = { login: '欢迎回来', register: '创建你的账号', setup: '创建平台管理员' };
  const descriptions = { login: '登录你的唤醒工作台。', register: '注册后即可管理自己的设备。', setup: '首次使用，请先设置管理员账号。' };
  $('auth-title').textContent = titles[mode];
  $('auth-description').textContent = descriptions[mode];
  $('auth-submit-label').textContent = mode === 'login' ? '进入工作台' : mode === 'setup' ? '初始化工作台' : '注册并进入';
  $('confirm-password-row').hidden = mode === 'login';
  $('confirm-password').required = mode !== 'login';
  $('password').autocomplete = mode === 'login' ? 'current-password' : 'new-password';
  $('auth-switch').hidden = mode === 'setup' || !registrationEnabled;
  $('auth-switch-hint').hidden = mode === 'setup' || !registrationEnabled;
  $('auth-switch-hint').textContent = mode === 'login' ? '还没有账号？' : '已有账号？';
  $('auth-switch').textContent = mode === 'login' ? '注册账号 ↗' : '返回登录 ↗';
  $('login-error').textContent = '';
  $('password').value = '';
  $('confirm-password').value = '';
}

function showLogin() {
  epoch++;
  authenticated = false;
  me = null;
  csrf = '';
  selectedOwner = null;
  activePanel = 'devices';
  refreshController?.abort();
  clearTimeout(pollTimer);
  clearTimeout(toastTimer);
  $('notice').hidden = true;
  pending.clear();
  currentDevices = [];
  $('devices').replaceChildren();
  $('events').replaceChildren();
  $('users').replaceChildren();
  $('online-count').textContent = '—';
  $('device-count').textContent = '正在检测';
  $('device-total').textContent = '0';
  for (const id of ['boot', 'dashboard', 'admin-view', 'logout', 'account-button', 'workspace-nav']) $(id).hidden = true;
  for (const dialog of document.querySelectorAll('dialog[open]')) dialog.close();
  for (const input of document.querySelectorAll('input[type="password"]')) input.value = '';
  $('login-view').hidden = false;
  setAuthMode(setupRequired ? 'setup' : 'login');
}

async function showDashboard() {
  authenticated = true;
  $('boot').hidden = true;
  $('login-view').hidden = true;
  $('logout').hidden = false;
  $('account-button').hidden = false;
  $('account-button').textContent = me.username + ' · 修改密码';
  $('workspace-nav').hidden = false;
  $('users-tab').hidden = me.role !== 'admin';
  $('account-role').textContent = me.role === 'admin' ? '管理员' : '普通用户';
  await activatePanel('devices');
}

function scopeSuffix() { return selectedOwner ? '?owner=' + encodeURIComponent(selectedOwner.id) : ''; }

async function activatePanel(panel) {
  if (!authenticated || (panel === 'users' && me.role !== 'admin')) return;
  activePanel = panel;
  refreshController?.abort();
  clearTimeout(pollTimer);
  refreshSequence++;
  $('dashboard').hidden = panel !== 'devices';
  $('admin-view').hidden = panel !== 'users';
  $('devices-tab').classList.toggle('is-active', panel === 'devices');
  $('users-tab').classList.toggle('is-active', panel === 'users');
  $('owner-banner').hidden = !selectedOwner;
  $('owner-banner-label').textContent = selectedOwner ? '正在管理 ' + selectedOwner.username + ' 的设备' : '';
  $('devices-heading').textContent = selectedOwner ? selectedOwner.username + ' 的设备' : '我的设备';
  if (panel === 'users') await fetchUsers(); else await refresh();
}

async function acceptSession(data) {
  epoch++;
  csrf = data.csrf;
  me = data.user;
  allowedNetworks = data.allowed_networks || [];
  setupRequired = false;
  const session = await api('/api/session');
  registrationEnabled = session.registration_enabled;
  await showDashboard();
}

function node(tag, className, text) {
  const element = document.createElement(tag);
  if (className) element.className = className;
  if (text !== undefined) element.textContent = text;
  return element;
}

function timeLabel(value) {
  return new Date(value).toLocaleString('zh-CN', { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hour12: false });
}

function renderDevices(devices) {
  const focusedDevice = document.activeElement?.dataset.deviceId;
  currentDevices = devices;
  let online = 0;
  const cards = devices.map((device) => {
    if (device.status === 'online') online++;
    const waitingSince = pending.get(device.id);
    let state = device.status;
    let note = device.last_wake ? `上次发送 ${timeLabel(device.last_wake)}` : '尚未发送唤醒请求';
    if (!device.ip && device.last_wake) note = '唤醒包已发送 · 未配置上线检测';
    if (waitingSince && device.status === 'online') {
      pending.delete(device.id);
      toast(`${device.name} 的服务已可达`);
    } else if (waitingSince) {
      const elapsed = Math.floor((Date.now() - waitingSince) / 1000);
      if (elapsed < 120) {
        state = 'waiting';
        note = `已发送，等待上线 · ${elapsed} 秒`;
      } else {
        pending.delete(device.id);
        note = '暂未检测到上线，请检查电脑或探测端口';
        toast(`${device.name}：两分钟内未检测到服务，请检查电脑或探测端口`);
      }
    }
    const labels = { online: '服务可达', unreachable: '未检测到服务', unknown: '未配置检测', waiting: '等待上线' };
    const card = node('article', `device-card is-${state}`);
    const top = node('div', 'device-top');
    const icon = node('div', 'device-icon');
    icon.setAttribute('aria-hidden', 'true');
    icon.append(node('span', 'monitor-icon'));
    top.append(icon, node('span', 'status-pill', labels[state] || '未知状态'));
    card.append(top, node('h3', '', device.name), node('p', 'device-address', device.mac));
    const meta = node('div', 'device-meta');
    for (const [label, value] of [['电脑地址', device.ip || '未配置'], ['探测端口', device.ip ? `TCP / ${device.probe_port}` : '—']]) {
      const item = node('div');
      item.append(node('small', '', label), node('span', '', value));
      meta.append(item);
    }
    const bottom = node('div', 'device-bottom');
    const button = node('button', 'primary-button wake-button');
    button.append(node('span', '', sending.has(device.id) ? '正在发送…' : state === 'waiting' ? '再次发送' : state === 'online' ? '再次唤醒' : '唤醒电脑'), node('span', '', '↗'));
    button.disabled = sending.has(device.id);
    button.dataset.deviceId = device.id;
    button.setAttribute('aria-label', `唤醒 ${device.name}`);
    button.addEventListener('click', () => wake(device));
    bottom.append(node('p', 'wake-note', note), button);
    const actions = node('div', 'device-actions');
    const edit = node('button', 'text-button', '编辑设备');
    edit.setAttribute('aria-label', `编辑 ${device.name}`);
    edit.addEventListener('click', () => openDevice(device));
    const remove = node('button', 'text-button danger-text', '删除');
    remove.setAttribute('aria-label', `删除 ${device.name}`);
    remove.addEventListener('click', () => deleteDevice(device));
    actions.append(edit, remove);
    card.append(meta, bottom, actions);
    return card;
  });
  if (!cards.length) {
    const empty = node('div', 'empty-devices');
    empty.append(node('span', 'section-index', 'YOUR DEVICES / START HERE'), node('h3', '', '还没有设备'), node('p', '', '添加电脑的 MAC 地址与广播地址，建立你的设备空间。'));
    const add = node('button', 'outline-button', '添加第一台设备 ↗');
    add.addEventListener('click', () => openDevice());
    empty.append(add);
    cards.push(empty);
  }
  $('devices').replaceChildren(...cards);
  if (focusedDevice) {
    $('devices').querySelector(`[data-device-id="${CSS.escape(focusedDevice)}"]`)?.focus({ preventScroll: true });
  }
  $('online-count').textContent = online;
  $('device-count').textContent = `共 ${devices.length} 台设备`;
  $('device-total').textContent = devices.length;
  $('last-check').textContent = `更新于 ${new Date().toLocaleTimeString('zh-CN', { hour12: false })}`;
}

function renderEvents(events) {
  if (!events.length) {
    $('events').replaceChildren(node('li', 'empty-event', '还没有唤醒记录。下一次开始，由你决定。'));
    return;
  }
  $('events').replaceChildren(...events.slice(0, 5).map((event) => {
    const item = node('li');
    const info = node('div', 'event-info');
    const copy = node('div', '', event.name);
    copy.append(node('small', '', event.result === 'sent' ? '已发送 3 个唤醒包' : '发送失败，请查看服务日志'));
    info.append(node('span', `event-symbol ${event.result === 'failed' ? 'failed' : ''}`, event.result === 'sent' ? '↗' : '!'), copy);
    const time = node('time', '', timeLabel(event.time));
    time.dateTime = event.time;
    item.append(info, time);
    return item;
  }));
}

async function refresh() {
  if (!authenticated || activePanel !== 'devices') return;
  const ticket = ++refreshSequence;
  const requestEpoch = epoch;
  refreshController?.abort();
  refreshController = new AbortController();
  const signal = refreshController.signal;
  $('refresh').disabled = true;
  clearTimeout(pollTimer);
  try {
    const suffix = scopeSuffix();
    const [devices, history] = await Promise.all([api('/api/devices' + suffix, { signal }), api('/api/events' + suffix, { signal })]);
    if (!authenticated || ticket !== refreshSequence || requestEpoch !== epoch) return;
    renderDevices(devices.devices);
    renderEvents(history.events);
    $('dashboard-error').hidden = true;
  } catch (error) {
    if (ticket !== refreshSequence || signal.aborted || !authenticated) return;
    $('dashboard-error').textContent = `检测暂不可用：${error.message}`;
    $('dashboard-error').hidden = false;
  } finally {
    if (ticket === refreshSequence) {
      $('refresh').disabled = false;
      if (authenticated && activePanel === 'devices' && !document.hidden) pollTimer = setTimeout(refresh, 5000);
    }
  }
}

async function wake(device) {
  if (sending.has(device.id)) return;
  sending.add(device.id);
  renderDevices(currentDevices);
  try {
    const result = await api(`/api/devices/${encodeURIComponent(device.id)}/wake`, { method: 'POST' });
    if (device.ip) pending.set(device.id, Date.parse(result.sent_at));
    toast(result.recorded === false ? '唤醒包已发送，但记录保存失败，请联系管理员' : `${device.name}：唤醒包已发送`);
  } catch (error) {
    toast(error.message);
  } finally {
    sending.delete(device.id);
    if (authenticated) {
      renderDevices(currentDevices);
      await refresh();
    }
  }
}

let editingDevice = null;
let editingUser = null;

function defaultBroadcast() {
  const cidr = allowedNetworks[0];
  if (!cidr) return '';
  const [address, prefix] = cidr.split('/');
  const parts = address.split('.').map(Number);
  if (parts.length !== 4) return '';
  const ip = parts.reduce((n, value) => ((n << 8) | value) >>> 0, 0);
  const mask = Number(prefix) === 0 ? 0 : (0xffffffff << (32 - Number(prefix))) >>> 0;
  const broadcast = (ip | ~mask) >>> 0;
  return [24, 16, 8, 0].map(shift => (broadcast >>> shift) & 255).join('.');
}

function openDevice(device = null) {
  editingDevice = device;
  $('device-form').reset();
  $('device-dialog-title').textContent = device ? '编辑设备' : '添加设备';
  for (const [id, value] of Object.entries({ name: device?.name || '', mac: device?.mac || '', broadcast: device?.broadcast || defaultBroadcast(), port: device?.port || 9, ip: device?.ip || '', 'probe-port': device?.probe_port || 22, 'source-ip': device?.source_ip || '' })) $('device-' + id).value = value;
  $('network-note').textContent = '平台允许网段：' + allowedNetworks.join('、');
  $('device-error').textContent = '';
  $('device-dialog').showModal();
}

async function deleteDevice(device) {
  if (!confirm(`删除设备“${device.name}”？已有唤醒记录会保留。`)) return;
  try {
    await api('/api/devices/' + encodeURIComponent(device.id), { method: 'DELETE' });
    pending.delete(device.id);
    toast('设备已删除');
    await refresh();
  } catch (error) { toast(error.message); }
}

$('device-form').addEventListener('submit', async event => {
  event.preventDefault();
  $('device-save').disabled = true;
  $('device-error').textContent = '';
  const body = { name: $('device-name').value, mac: $('device-mac').value.trim(), broadcast: $('device-broadcast').value.trim(), port: Number($('device-port').value), ip: $('device-ip').value.trim(), probe_port: Number($('device-probe-port').value), source_ip: $('device-source-ip').value.trim() };
  try {
    const path = editingDevice ? '/api/devices/' + encodeURIComponent(editingDevice.id) : '/api/devices' + scopeSuffix();
    await api(path, { method: editingDevice ? 'PUT' : 'POST', body: JSON.stringify(body) });
    $('device-dialog').close();
    toast('设备已保存');
    await refresh();
  } catch (error) { $('device-error').textContent = error.message; }
  finally { $('device-save').disabled = false; }
});

async function fetchUsers() {
  const requestEpoch = epoch;
  $('refresh-users').disabled = true;
  try {
    const data = await api('/api/admin/users');
    if (!authenticated || requestEpoch !== epoch || activePanel !== 'users') return;
    $('users-error').hidden = true;
    $('users-count').textContent = data.users.length;
    $('users').replaceChildren(...data.users.map(user => {
      const row = node('article', 'user-row');
      const identity = node('div', 'user-identity', user.username);
      identity.append(node('small', '', '注册于 ' + timeLabel(user.created_at)));
      const details = node('div', 'user-details');
      details.append(node('span', 'role-badge', user.role === 'admin' ? '管理员' : '普通用户'), node('span', user.disabled ? 'danger-text' : 'user-enabled', user.disabled ? '已停用' : '已启用'), node('span', '', user.device_count + ' 台设备'));
      const actions = node('div', 'user-actions');
      const devices = node('button', 'text-button', '设备');
      devices.setAttribute('aria-label', '查看 ' + user.username + ' 的设备');
      devices.addEventListener('click', async () => { selectedOwner = user.id === me.id ? null : user; await activatePanel('devices'); });
      const edit = node('button', 'text-button', '编辑');
      edit.setAttribute('aria-label', '编辑账号 ' + user.username);
      edit.addEventListener('click', () => openUser(user));
      const remove = node('button', 'text-button danger-text', '删除');
      remove.setAttribute('aria-label', '删除账号 ' + user.username);
      remove.disabled = user.id === me.id;
      remove.addEventListener('click', async () => {
        if (!confirm(`删除账号“${user.username}”及其全部设备和唤醒记录？此操作无法撤销。`)) return;
        try {
          await api('/api/admin/users/' + encodeURIComponent(user.id), { method: 'DELETE' });
          if (selectedOwner?.id === user.id) selectedOwner = null;
          toast('账号已删除');
          await fetchUsers();
        } catch (error) { toast(error.message); }
      });
      actions.append(devices, edit, remove);
      row.append(identity, details, actions);
      return row;
    }));
  } catch (error) {
    if (requestEpoch !== epoch || !authenticated) return;
    $('users-error').textContent = error.message;
    $('users-error').hidden = false;
  } finally { $('refresh-users').disabled = false; }
}

function openUser(user = null) {
  editingUser = user;
  $('user-form').reset();
  $('user-dialog-title').textContent = user ? '编辑账号' : '创建账号';
  $('user-username').value = user?.username || '';
  $('user-role').value = user?.role || 'user';
  $('user-disabled').checked = user?.disabled || false;
  $('user-disabled').disabled = !user || user.id === me.id;
  $('user-password').required = !user;
  $('user-password-label').textContent = user ? '重置密码（留空保持不变）' : '密码';
  $('user-error').textContent = '';
  $('user-dialog').showModal();
}

$('user-form').addEventListener('submit', async event => {
  event.preventDefault();
  $('user-error').textContent = '';
  $('user-save').disabled = true;
  const body = { username: $('user-username').value, role: $('user-role').value };
  if (!editingUser || $('user-password').value) body.password = $('user-password').value;
  if (editingUser) body.disabled = $('user-disabled').checked;
  try {
    await api('/api/admin/users' + (editingUser ? '/' + encodeURIComponent(editingUser.id) : ''), { method: editingUser ? 'PATCH' : 'POST', body: JSON.stringify(body) });
    const changedSelf = editingUser?.id === me.id;
    $('user-dialog').close();
    $('user-password').value = '';
    if (changedSelf) { showLogin(); toast('账号已更新，请重新登录'); }
    else { toast('账号已保存'); await fetchUsers(); }
  } catch (error) { $('user-error').textContent = error.message; }
  finally { $('user-save').disabled = false; }
});

$('password-form').addEventListener('submit', async event => {
  event.preventDefault();
  $('password-error').textContent = '';
  if ($('new-password').value !== $('new-password-confirm').value) { $('password-error').textContent = '两次输入的新密码不一致'; return; }
  $('password-save').disabled = true;
  try {
    await api('/api/account/password', { method: 'POST', body: JSON.stringify({ current_password: $('current-password').value, password: $('new-password').value }) });
    showLogin();
    toast('密码已更新，请重新登录');
  } catch (error) { $('password-error').textContent = error.message; }
  finally { $('password-save').disabled = false; }
});

$('login-form').addEventListener('submit', async event => {
  event.preventDefault();
  $('login-error').textContent = '';
  if (authMode !== 'login' && $('password').value !== $('confirm-password').value) { $('login-error').textContent = '两次输入的密码不一致'; return; }
  $('login-submit').disabled = true;
  $('auth-switch').disabled = true;
  try {
    const endpoint = { login: '/api/login', register: '/api/register', setup: '/api/setup' }[authMode];
    const data = await api(endpoint, { method: 'POST', body: JSON.stringify({ username: $('username').value, password: $('password').value }) });
    $('password').value = '';
    $('confirm-password').value = '';
    await acceptSession(data);
  } catch (error) { $('login-error').textContent = error.message; }
  finally { $('login-submit').disabled = false; $('auth-switch').disabled = false; }
});

$('auth-switch').addEventListener('click', () => setAuthMode(authMode === 'login' ? 'register' : 'login'));
$('logout').addEventListener('click', async () => { try { await api('/api/logout', { method: 'POST' }); showLogin(); } catch (error) { toast(error.message); } });
$('account-button').addEventListener('click', () => { $('password-form').reset(); $('password-error').textContent = ''; $('password-dialog').showModal(); });
$('add-device').addEventListener('click', () => openDevice());
$('add-user').addEventListener('click', () => openUser());
$('refresh-users').addEventListener('click', fetchUsers);
$('devices-tab').addEventListener('click', async () => { selectedOwner = null; await activatePanel('devices'); });
$('users-tab').addEventListener('click', () => activatePanel('users'));
$('owner-back').addEventListener('click', async () => { selectedOwner = null; await activatePanel('devices'); });
$('refresh').addEventListener('click', refresh);
for (const close of document.querySelectorAll('[data-close]')) close.addEventListener('click', () => $(close.dataset.close).close());
for (const dialog of document.querySelectorAll('dialog')) dialog.addEventListener('close', () => { for (const input of dialog.querySelectorAll('input[type="password"]')) input.value = ''; });
document.addEventListener('visibilitychange', () => { clearTimeout(pollTimer); if (!document.hidden && authenticated && activePanel === 'devices') refresh(); });

(async () => {
  try {
    const session = await api('/api/session');
    $('site-title').textContent = session.title;
    document.title = `WoL · ${session.title}`;
    setupRequired = session.setup_required;
    registrationEnabled = session.registration_enabled;
    if (session.authenticated) { csrf = session.csrf; me = session.user; allowedNetworks = session.allowed_networks || []; epoch++; await showDashboard(); }
    else showLogin();
  } catch (error) { $('boot').textContent = `无法连接工作台：${error.message}。请刷新重试。`; }
})();
