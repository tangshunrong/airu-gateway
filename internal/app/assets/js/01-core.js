(function () {
'use strict';

/* ===== web/js/core.js ===== */
/* 核心：状态、工具函数、API、主题、鉴权、轮询、实时日志、弹窗、提示、迷你趋势图 */

const TABS = [
  { id: 'dashboard', label: '运行看板', icon: 'i-gauge' },
  { id: 'logs', label: '实时日志', icon: 'i-terminal' },
  { id: 'reports', label: '高峰报表', icon: 'i-activity' },
  { id: 'playground', label: '在线调试', icon: 'i-zap' },
  { id: 'models', label: '模型路由', icon: 'i-route' },
  { id: 'upstreams', label: '服务实例', icon: 'i-server' },
  { id: 'datasources', label: '数据源', icon: 'i-database' },
  { id: 'keys', label: 'API Keys', icon: 'i-key' },
  { id: 'users', label: '用户管理', icon: 'i-shield' },
  { id: 'tenant', label: '租户配置', icon: 'i-shield' },
  { id: 'organizations', label: '组织与团队', icon: 'i-server' },
  { id: 'billing', label: '用量与账单', icon: 'i-activity' },
  { id: 'audit', label: '审计日志', icon: 'i-shield' },
  { id: 'settings', label: '调度设置', icon: 'i-sliders' },
];

const NAV_GROUPS = [
  { id: 'observe', label: '观测', items: ['dashboard', 'logs', 'reports'] },
  { id: 'traffic', label: '工具', items: ['playground'] },
  { id: 'routing', label: '路由', items: ['models', 'upstreams', 'datasources'] },
  { id: 'access', label: '访问与计费', items: ['keys', 'users', 'tenant', 'organizations', 'billing'] },
  { id: 'security', label: '安全', items: ['audit'] },
  { id: 'system', label: '系统', items: ['settings'] },
];

function tabVisible(id) {
  if (id === 'users') return hasPerm('users:manage');
  if (id === 'tenant') return !!(state.meta && state.meta.org);
  if (id === 'billing') return hasPerm('billing:read');
  if (id === 'organizations') return hasPerm('config:write');
  return TABS.some((t) => t.id === id);
}

const STATUS_META = {
  ok: { tone: 'good', icon: 'i-check', label: '正常' },
  overloaded: { tone: 'critical', icon: 'i-alert', label: '过载' },
  cooling: { tone: 'critical', icon: 'i-x', label: '故障冷却' },
  degraded: { tone: 'warn', icon: 'i-alert', label: '监控失联' },
  local: { tone: 'neutral', icon: 'i-info', label: '本地估算' },
  disabled: { tone: 'neutral', icon: 'i-minus', label: '已停用' },
};

const TYPE_LABELS = {
  route: '路由', done: '完成', retry: '重试', config: '配置', collector: '采集',
  watchdog: '看门狗', system: '系统', proxy: '熔断', admin: '管理',
};

const initialLang = (() => {
  try {
    const q = new URLSearchParams(location.search).get('lang');
    const v = q || localGet('gw-lang') || 'en';
    return v === 'zh' ? 'zh' : 'en';
  } catch { return 'en'; }
})();

const state = {
  tab: 'dashboard',
  lang: initialLang,
  token: storageGet('gw-auth-token'),
  needsAuth: false,
  authError: '',
  config: null,
  presets: null,
  meta: null,
  revision: 0,
  lastHotReload: null,
  overview: null,
  overviewError: false,
  overviewAt: 0,
  pollTimer: null,
  pollBusy: false,
  sse: null,
  sseStatus: 'connecting',
  logs: [],
  lastLogId: 0,
  logPaused: false,
  pausedAtId: null,
  logFilters: { level: '', type: '', model: '', q: '' },
  history: new Map(),
  concHistory: [],
  sparkSeries: {},
  logRenderTimer: null,
  miniLogTimer: null,
  lastRenderedTab: '',
  settingsDraft: null,
  modal: { open: false, submitting: false },
  reportStatus: null,
  reportStatusAt: 0,
  reportTimer: null,
  reportView: null,
  users: [],
  invites: [],
  reportRange: '1h',
  reportLoading: false,
  settingsCat: 'routing',
  playground: {
    mode: 'chat', model: '', apiKey: '', input: '', messages: [], streaming: true, temperature: 0.7, maxTokens: 0,
    systemPrompt: '', tools: '', imageUrls: '', convName: '', busy: false, abort: null, error: '',
    embedInput: '', embedDimensions: 0, embedResult: null, embedError: '', embedBusy: false,
    respInput: '', respResult: null, respError: '', respBusy: false,
    conversations: (() => { try { const raw = JSON.parse(localStorage.getItem('gw-pg-convs') || '[]'); return Array.isArray(raw) ? raw : []; } catch { return []; } })(),
  },
  billing: {
    tab: 'usage', gran: 'day', from: '', to: '', org: '', team: '', model: '', keyId: '',
    usage: null, usageError: '', loadingUsage: false,
    invoices: null, invoiceMonth: '', invoice: null, invoiceError: '', loadingInvoice: false,
    reports: null, reportsError: '', selectedReport: null, submitting: false,
  },
  tenant: { data: null, loading: false, saving: false, error: '', modelsJson: '', upstreamsJson: '', orgName: '', dailyBudgetUsd: 0, monthlyBudgetUsd: 0, rateLimit: {} },
};

// ---------------------------------------------------------------------------
// 基础工具
// ---------------------------------------------------------------------------

function byId(id) { return document.getElementById(id); }

function storageGet(key) {
  try { return sessionStorage.getItem(key) || ''; } catch { return ''; }
}
function storageSet(key, value) {
  try { if (value) sessionStorage.setItem(key, value); else sessionStorage.removeItem(key); } catch { /* ignore */ }
}
function localGet(key) {
  try { return localStorage.getItem(key) || ''; } catch { return ''; }
}
function localSet(key, value) {
  try { if (value) localStorage.setItem(key, value); else localStorage.removeItem(key); } catch { /* ignore */ }
}

function clone(value) { return JSON.parse(JSON.stringify(value)); }

function clamp(v, lo, hi) {
  const n = Number(v);
  if (!Number.isFinite(n)) return lo;
  return Math.min(hi, Math.max(lo, n));
}

function esc(value) {
  return String(value == null ? '' : value)
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}

function icon(name, cls = '') {
  return `<svg class="icon ${cls}" aria-hidden="true"><use href="#${name}"></use></svg>`;
}

function genId(prefix) {
  return `${prefix}-${Date.now().toString(36)}${Math.random().toString(36).slice(2, 5)}`;
}

function pad2(n) { return n < 10 ? `0${n}` : String(n); }
function pad3(n) { return n < 10 ? `00${n}` : (n < 100 ? `0${n}` : String(n)); }

function fmtInt(n) {
  const v = Number(n);
  if (!Number.isFinite(v)) return '—';
  return Math.round(v).toString().replace(/\B(?=(\d{3})+(?!\d))/g, ',');
}
function fmtNum(n, digits = 1) {
  const v = Number(n);
  if (!Number.isFinite(v)) return '—';
  return v.toFixed(digits);
}
function fmtCompact(n) {
  const v = Number(n);
  if (!Number.isFinite(v)) return '—';
  const a = Math.abs(v);
  const zh = !state || state.lang === 'zh';
  if (zh) {
    if (a >= 1e8) return `${(v / 1e8).toFixed(1).replace(/\.0$/, '')}亿`;
    if (a >= 1e4) return `${(v / 1e4).toFixed(1).replace(/\.0$/, '')}万`;
    return fmtInt(v);
  }
  if (a >= 1e9) return `${(v / 1e9).toFixed(1).replace(/\.0$/, '')}B`;
  if (a >= 1e6) return `${(v / 1e6).toFixed(1).replace(/\.0$/, '')}M`;
  if (a >= 1e4) return `${(v / 1e3).toFixed(1).replace(/\.0$/, '')}K`;
  return fmtInt(v);
}
function uiT(zh) {
  if (!zh || (state && state.lang === 'zh')) return zh;
  try {
    const out = translateTextValue(zh);
    return out || zh;
  } catch (e) { return zh; }
}
function fmtScore(v) {
  return v == null || !Number.isFinite(Number(v)) ? '—' : Number(v).toFixed(3);
}
function fmtPct(v, digits = 1) {
  return v == null || !Number.isFinite(Number(v)) ? '—' : `${Number(v).toFixed(digits)}%`;
}
function fmtMs(ms) {
  if (ms == null || !Number.isFinite(Number(ms))) return '—';
  const v = Math.max(0, Number(ms));
  if (v < 1000) return `${Math.round(v)} ms`;
  if (v < 60000) return `${(v / 1000).toFixed(v < 10000 ? 2 : 1)} s`;
  return `${(v / 60000).toFixed(1)} min`;
}
function fmtAge(ms) {
  if (ms == null || !Number.isFinite(Number(ms))) return '—';
  const s = Math.max(0, Number(ms) / 1000);
  if (s < 10) return `${s.toFixed(1)} 秒`;
  if (s < 60) return `${Math.round(s)} 秒`;
  if (s < 3600) return `${Math.floor(s / 60)} 分 ${Math.round(s % 60)} 秒`;
  return `${Math.floor(s / 3600)} 小时 ${Math.floor((s % 3600) / 60)} 分`;
}
function fmtUptime(sec) {
  if (sec == null || !Number.isFinite(Number(sec))) return '—';
  const s = Math.max(0, Math.floor(Number(sec)));
  const d = Math.floor(s / 86400), h = Math.floor((s % 86400) / 3600), m = Math.floor((s % 3600) / 60);
  if (d > 0) return `${d} 天 ${h} 小时`;
  if (h > 0) return `${h} 小时 ${m} 分`;
  if (m > 0) return `${m} 分 ${s % 60} 秒`;
  return `${s} 秒`;
}
function fmtClock(ts) {
  const d = new Date(ts);
  return `${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}.${pad3(d.getMilliseconds())}`;
}
function fmtDateTime(ts) {
  if (!ts) return '—';
  const d = new Date(ts);
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}`;
}
function fmtLogTime(ts) {
  if (!ts) return '—';
  const d = new Date(ts);
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}.${pad3(d.getMilliseconds())}`;
}
function shortId(id) {
  return String(id || '').length > 10 ? `${String(id).slice(0, 8)}…` : String(id || '');
}

function statusTone(status) {
  return (STATUS_META[status] && STATUS_META[status].tone) || 'neutral';
}
function statusIcon(status) {
  return (STATUS_META[status] && STATUS_META[status].icon) || 'i-info';
}

// ---------------------------------------------------------------------------
// API 封装
// ---------------------------------------------------------------------------

class ApiError extends Error {
  constructor(message, code, status, errors) {
    super(message);
    this.code = code || '';
    this.status = status || 0;
    this.errors = errors || null;
  }
}

async function api(path, { method = 'GET', body = null, auth = true, timeoutMs = 10000 } = {}) {
  const headers = { Accept: 'application/json' };
  if (body !== null) headers['Content-Type'] = 'application/json';
  if (auth && state.token) headers.Authorization = `Bearer ${state.token}`;
  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(), timeoutMs);
  try {
    let res;
    try {
      res = await fetch(path, {
        method,
        headers,
        body: body !== null ? JSON.stringify(body) : undefined,
        signal: ctrl.signal,
        cache: 'no-store',
      });
    } catch (e) {
      if (e && e.name === 'AbortError') throw new ApiError('请求超时，请检查网关是否可达', 'TIMEOUT');
      throw new ApiError('无法连接网关，请检查网络或服务状态', 'NETWORK');
    }
    const text = await res.text();
    let json = null;
    try { json = text ? JSON.parse(text) : null; } catch { /* ignore */ }
    if (res.status === 401 && auth) {
      throw new ApiError((json && json.error) || '需要登录', 'UNAUTHORIZED', 401);
    }
    if (res.status === 403 && auth) {
      throw new ApiError((json && json.error) || '权限不足', 'FORBIDDEN', 403);
    }
    if (!res.ok) {
      const err = new ApiError((json && (json.error || json.message)) || `HTTP ${res.status}`, (json && json.code) || '', res.status, json && json.errors);
      if (json && json.mfaRequired) err.mfaRequired = true;
      throw err;
    }
    return json;
  } finally {
    clearTimeout(timer);
  }
}

function currentRole() {
  return (state.meta && state.meta.role) || 'viewer';
}
function hasPerm(perm) {
  const m = state.meta || {};
  const perms = Array.isArray(m.permissions) ? m.permissions : [];
  if (perms.includes('*') || perms.includes(perm)) return true;
  if (currentRole() === 'superuser') return true;
  if (m.canEdit && perm === 'config:write') return true;
  if (m.canEditSuper && perm === 'super:manage') return true;
  return false;
}
function canEdit() {
  if (state.meta && state.meta.canEdit != null) return !!state.meta.canEdit || hasPerm('config:write');
  const r = currentRole();
  return r === 'admin' || r === 'superuser';
}
function isSuperuser() {
  if (state.meta && state.meta.canEditSuper != null) return !!state.meta.canEditSuper || hasPerm('super:manage');
  return currentRole() === 'superuser';
}
function roleLabel(role) {
  if (role === 'superuser') return '超级用户';
  if (role === 'admin') return '管理员';
  if (role === 'org_admin') return '租户管理员';
  return '访客';
}
function handleActionError(e) {
  if (e && e.code === 'UNAUTHORIZED') { handleUnauthorized(); return; }
  if (e && e.code === 'FORBIDDEN') { toast((e && e.message) || '权限不足（需要超级用户）', 'error'); return; }
  toast((e && e.message) || String(e), 'error');
}

// ---------------------------------------------------------------------------
// 主题
// ---------------------------------------------------------------------------

function effectiveTheme() {
  const forced = document.documentElement.getAttribute('data-theme');
  if (forced === 'light' || forced === 'dark') return forced;
  return (window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches) ? 'dark' : 'light';
}
function updateThemeButton() {
  const btn = byId('theme-btn');
  if (!btn) return;
  const dark = effectiveTheme() === 'dark';
  btn.innerHTML = `${icon(dark ? 'i-sun' : 'i-moon', 'lg')}<span class="sr-only">${dark ? '切换到浅色主题' : '切换到深色主题'}</span>`;
  btn.title = dark ? '切换到浅色主题' : '切换到深色主题';
}
function toggleLang() {
  const next = state.lang === 'en' ? 'zh' : 'en';
  localSet('gw-lang', next);
  try {
    const url = new URL(location.href);
    url.searchParams.delete('lang');
    history.replaceState(null, '', url.pathname + url.search + url.hash);
  } catch { /* ignore */ }
  location.reload();
}

function toggleTheme() {
  const next = effectiveTheme() === 'dark' ? 'light' : 'dark';
  document.documentElement.setAttribute('data-theme', next);
  localSet('gw-theme', next);
  updateThemeButton();
  hideSparkTip();
}

// ---------------------------------------------------------------------------
// 用户登录 / 权限（访客只读 · 管理员基础配置 · 超级用户高级策略）
// ---------------------------------------------------------------------------

function openLoginModal({ message = '' } = {}) {
  const body = `
    ${message ? `<div class="form-error" style="margin-bottom:12px" role="alert">${esc(message)}</div>` : ''}
    <div class="field" style="margin-bottom:12px">
      <label for="login-username">用户名</label>
      <input class="input" id="login-username" autocomplete="username" placeholder="管理员或超级用户账号">
    </div>
    <div class="field" style="margin-bottom:12px">
      <label for="login-password">密码</label>
      <input class="input" id="login-password" type="password" autocomplete="current-password" placeholder="请输入密码">
    </div>
    <div class="field">
      <label for="login-mfa">动态验证码（可选）</label>
      <input class="input mono" id="login-mfa" inputmode="numeric" autocomplete="one-time-code" placeholder="已开启 MFA 时填写 6 位验证码或恢复码">
    </div>
    ${(state.meta && state.meta.oidcEnabled) ? `<div class="field"><a class="btn" href="/api/auth/oidc/login?redirect=${encodeURIComponent(location.pathname + location.search)}">${icon('i-key', 'sm')}使用 OIDC 登录</a></div>` : ''}
    <p class="hint">未登录时所有人都可以查看看板、日志、报表与只读配置（<strong>访客</strong>）。管理员登录后可管理模型实例、数据源、路由、监听端口与网关基础配置；<strong>超级用户</strong>额外可管理 VIP 优先放行、限流与限额、IP 段屏蔽、低优先级 IP 段等高级策略。</p>`;
  openModal({
    title: '登录',
    subtitle: '使用管理员或超级用户账号登录',
    body,
    submitText: '登录',
    onMount: ({ form }) => {
      setTimeout(() => { const i = form.querySelector('#login-username'); if (i) { try { i.focus(); } catch { /* ignore */ } } }, 30);
    },
    onSubmit: async ({ form }) => {
      const username = form.querySelector('#login-username').value.trim();
      const password = form.querySelector('#login-password').value;
      const mfaCode = (form.querySelector('#login-mfa') && form.querySelector('#login-mfa').value || '').trim();
      if (!username || !password) throw new Error('请输入用户名和密码');
      const res = await api('/api/auth/login', {
        method: 'POST', body: { username, password, mfaCode }, auth: false, timeoutMs: 10000,
      });
      state.token = res.token;
      storageSet('gw-auth-token', res.token);
      state.authError = '';
      closeModal(true);
      await boot();
      toast(`已登录：${res.username}（${res.roleLabel || roleLabel(res.role)}）`, 'success');
    },
  });
}

function handleUnauthorized(message) {
  const msg = message || '登录状态已失效，请重新登录';
  state.token = '';
  storageSet('gw-auth-token', '');
  state.authError = msg;
  boot().then(() => { openLoginModal({ message: state.authError }); }).catch(() => { openLoginModal({ message: state.authError }); });
}

async function logoutAuth() {
  if (state.token) {
    try { await api('/api/auth/logout', { method: 'POST', body: {} }); } catch { /* ignore */ }
  }
  state.token = '';
  storageSet('gw-auth-token', '');
  storageSet('gw-admin-token', '');
  state.authError = '';
  await boot();
  toast('已退出登录，当前为访客只读模式', 'info');
}

function authControlsHtml() {
  if (!state.meta || !state.meta.authenticated) {
    return `<button type="button" class="btn btn-sm" data-action="auth-login">${icon('i-key', 'sm')}登录</button>`;
  }
  const superU = state.meta.role === 'superuser';
  const uname = String(state.meta.username || '');
  const rlabel = String(roleLabel(state.meta.role) || '');
  const rawRole = String(state.meta.role || '');
  const sameName = !rlabel || rlabel.toLowerCase() === uname.toLowerCase() || rawRole.toLowerCase() === uname.toLowerCase();
  const who = sameName ? uname : `${uname} · ${rlabel}`;
  return `<span class="pill ${superU ? 'critical' : 'outline'}" title="当前登录账号">${icon('i-key', 'sm')}${esc(who)}${state.meta.org ? ' · ' + esc(state.meta.org) : ''}</span>` +
    `<button type="button" class="btn btn-sm" data-action="auth-change-password" title="修改当前账号密码">${icon('i-key', 'sm')}修改密码</button>` +
    (state.meta.via === 'session' ? `<button type="button" class="btn btn-sm" data-action="auth-mfa" title="MFA 双因素认证">${icon('i-shield', 'sm')}MFA</button>` : '') +
    `<button type="button" class="btn btn-sm" data-action="auth-sessions" title="会话管理">${icon('i-shield', 'sm')}会话</button>` +
    `<button type="button" class="btn btn-sm" data-action="auth-logout">${icon('i-key', 'sm')}退出</button>`;
}

async function openMFAModal() {
  let status = { enabled: false, pending: false };
  try { status = await api('/api/auth/mfa/status'); } catch { /* ignore */ }
  if (status.enabled) {
    openModal({
      title: 'MFA 双因素认证',
      subtitle: '当前账号已启用 TOTP，可关闭或重置',
      body: `<div class="banner">${icon('i-shield', 'sm')}<div>已启用 MFA。关闭需要当前密码 + 动态验证码或恢复码。</div></div>
        <div class="field"><label for="mfa-password">当前密码</label><input class="input" id="mfa-password" type="password" autocomplete="current-password"></div>
        <div class="field"><label for="mfa-code">动态验证码 / 恢复码</label><input class="input mono" id="mfa-code" placeholder="6 位验证码或 XXXX-XXXX 恢复码"></div>`,
      submitText: '关闭 MFA',
      onSubmit: async ({ form }) => {
        const password = form.querySelector('#mfa-password').value;
        const code = form.querySelector('#mfa-code').value.trim();
        const res = await api('/api/auth/mfa/disable', { method: 'POST', body: { password, code } });
        closeModal(true); toast(res.message || 'MFA 已关闭', 'success'); await boot();
      },
    });
    return;
  }
  let setup = null;
  let setupErr = '';
  try { setup = await api('/api/auth/mfa/setup', { method: 'POST', body: {} }); } catch (e) { setupErr = e.message || String(e); }
  openModal({
    title: '启用 MFA 双因素认证',
    subtitle: '使用任意 TOTP 应用（如 Google Authenticator / Microsoft Authenticator）扫描或手动添加密钥',
    body: setupErr ? `<div class="banner error">${icon('i-alert', 'sm')}<div>${esc(setupErr)}</div></div>` : `
      <div class="field"><label>密钥（手动添加）</label><div class="mono" style="word-break:break-all;padding:8px 10px;border:1px solid var(--line);border-radius:8px">${esc(setup.secret)}</div>
      <p class="hint">otpauth URI：<span class="mono" style="word-break:break-all">${esc(setup.otpauthUrl)}</span></p></div>
      <div class="field"><label for="mfa-enable-code">输入应用当前显示的 6 位验证码</label><input class="input mono" id="mfa-enable-code" inputmode="numeric" autocomplete="one-time-code" placeholder="000000"></div>
      <p class="hint">启用后会一次性显示 8 个恢复码，请妥善保存；恢复码可用于登录或关闭 MFA。</p>`,
    submitText: '启用 MFA',
    hideSubmit: !!setupErr,
    onSubmit: async ({ form }) => {
      const code = form.querySelector('#mfa-enable-code').value.trim();
      const res = await api('/api/auth/mfa/enable', { method: 'POST', body: { code } });
      const codes = (res.recoveryCodes || []).map((c) => `<span class="mono">${esc(c)}</span>`).join(' · ');
      openModal({
        title: 'MFA 已启用',
        subtitle: '恢复码仅显示一次，请立即保存',
        body: `<div class="banner">${icon('i-shield', 'sm')}<div>${codes || '—'}</div></div><p class="hint">下次登录时需填写 6 位动态验证码或任一恢复码。</p>`,
        submitText: '我已保存',
        onSubmit: async () => { closeModal(true); await boot(); },
      });
    },
  });
}

async function openSessionsModal() {
  let data = { sessions: [] };
  try { data = await api('/api/auth/sessions'); } catch (e) { handleActionError(e); return; }
  const rows = (data.sessions || []).map((s) => {
    const created = fmtDateTime(s.createdAt);
    const expires = fmtDateTime(s.expiresAt);
    return `<tr>
      <td>${s.current ? '<span class="pill good">当前会话</span>' : '<span class="faint">其他会话</span>'}</td>
      <td>${esc(s.via || '—')}</td>
      <td class="mono">${esc(s.ip || '—')}</td>
      <td style="max-width:220px;word-break:break-all">${esc(s.userAgent || '—')}</td>
      <td>${esc(created)}</td>
      <td>${esc(expires)}</td>
      <td><button type="button" class="btn btn-sm btn-danger" data-action="session-revoke" data-id="${esc(s.id)}">${s.current ? '退出' : '注销'}</button></td>
    </tr>`;
  }).join('') || '<tr><td colspan="7" class="faint">暂无活动会话</td></tr>';
  openModal({
    title: '会话管理',
    subtitle: '查看当前账号的活动会话并注销指定会话或其他设备',
    body: `<div class="table-wrap"><table class="table"><thead><tr><th>状态</th><th>方式</th><th>IP</th><th>User-Agent</th><th>创建时间</th><th>过期时间</th><th>操作</th></tr></thead><tbody>${rows}</tbody></table></div>
      <div style="margin-top:12px"><button type="button" class="btn btn-danger" data-action="session-revoke-others">${icon('i-trash', 'sm')}注销其他所有会话</button></div>`,
    hideSubmit: true,
  });
}

async function revokeSessionById(id) {
  try {
    const res = await api('/api/auth/sessions/' + encodeURIComponent(id), { method: 'DELETE' });
    toast(res.message || '会话已注销', 'success');
    if (res.current) { state.token = ''; storageSet('gw-auth-token', ''); closeModal(true); await boot(); return; }
    await openSessionsModal();
  } catch (e) { handleActionError(e); }
}

async function revokeOtherSessions() {
  try {
    const res = await api('/api/auth/sessions/revoke-others', { method: 'POST', body: {} });
    toast(res.message || `已注销 ${res.revoked || 0} 个其他会话`, 'success');
    await openSessionsModal();
  } catch (e) { handleActionError(e); }
}

function passwordStrengthInfo(password) {
  const s = String(password == null ? '' : password);
  const len = Array.from(s).length;
  const badWhitespace = /[\s\u0000-\u001f\u007f]/.test(s);
  const checks = [
    { key: 'len', ok: len >= 8 && len <= 128, label: '长度 8-128 位' },
    { key: 'upper', ok: /[A-Z]/.test(s), label: '大写字母' },
    { key: 'lower', ok: /[a-z]/.test(s), label: '小写字母' },
    { key: 'digit', ok: /[0-9]/.test(s), label: '数字' },
    { key: 'special', ok: /[\u0021-\u002f\u003a-\u0040\u005b-\u0060\u007b-\u007e]/.test(s), label: '特殊字符' },
  ];
  const errors = [];
  if (len < 8) errors.push('长度至少 8 位');
  if (len > 128) errors.push('长度不能超过 128 位');
  if (badWhitespace) errors.push('不能包含空白或控制字符');
  if (!checks[1].ok) errors.push('缺少大写字母（A-Z）');
  if (!checks[2].ok) errors.push('缺少小写字母（a-z）');
  if (!checks[3].ok) errors.push('缺少数字（0-9）');
  if (!checks[4].ok) errors.push('缺少特殊字符（如 !@#$%^&* 等符号）');
  return { ok: errors.length === 0, checks, errors, badWhitespace };
}

function openChangePasswordModal() {
  if (!state.meta || !state.meta.authenticated) {
    openLoginModal({ message: '请先登录后再修改密码' });
    return;
  }
  const body = `
    <div class="field" style="margin-bottom:12px">
      <label for="cp-old">当前密码</label>
      <input class="input" id="cp-old" type="password" autocomplete="current-password" placeholder="请输入当前密码">
    </div>
    <div class="field" style="margin-bottom:12px">
      <label for="cp-new">新密码</label>
      <input class="input" id="cp-new" type="password" autocomplete="new-password" placeholder="至少 8 位，包含大写/小写/数字/特殊字符">
      <div id="cp-strength" style="display:flex;gap:6px;flex-wrap:wrap;margin-top:6px"></div>
    </div>
    <div class="field" style="margin-bottom:12px">
      <label for="cp-confirm">确认新密码</label>
      <input class="input" id="cp-confirm" type="password" autocomplete="new-password" placeholder="请再次输入新密码">
    </div>
    <p class="hint">密码强度要求：长度 8-128 位，且<strong>必须同时包含大写字母、小写字母、数字、特殊字符</strong>四个要素；不能包含空白或控制字符。修改成功后该账号的其他登录会话会失效，当前页面自动保持登录。</p>`;
  openModal({
    title: '修改密码',
    subtitle: `当前账号：${state.meta.username || ''}（${roleLabel(state.meta.role)}）`,
    body,
    submitText: '确认修改',
    onMount: ({ form }) => {
      const input = form.querySelector('#cp-new');
      const box = form.querySelector('#cp-strength');
      const render = () => {
        const info = passwordStrengthInfo(input.value);
        box.innerHTML = info.checks.map((c) => `<span class="pill ${c.ok ? 'good' : 'neutral'}" style="font-size:11px">${c.ok ? '✓' : '·'} ${esc(c.label)}</span>`).join('') +
          (info.badWhitespace ? '<span class="pill critical" style="font-size:11px">不能含空白/控制字符</span>' : '');
      };
      input.addEventListener('input', render);
      render();
    },
    onSubmit: async ({ form }) => {
      const oldPassword = form.querySelector('#cp-old').value;
      const newPassword = form.querySelector('#cp-new').value;
      const confirm = form.querySelector('#cp-confirm').value;
      if (!oldPassword) throw new Error('请输入当前密码');
      if (!newPassword) throw new Error('请输入新密码');
      if (newPassword !== confirm) throw new Error('两次输入的新密码不一致');
      const info = passwordStrengthInfo(newPassword);
      if (!info.ok) throw new Error(`新密码强度不足：${info.errors.join('、')}`);
      const res = await api('/api/auth/change-password', {
        method: 'POST', body: { oldPassword, newPassword }, timeoutMs: 15000,
      });
      state.token = res.token;
      storageSet('gw-auth-token', res.token);
      closeModal(true);
      toast('密码修改成功，当前页面已保持登录', 'success');
      await boot();
    },
  });
}

function settingsLockedHtml() {
  return `
    <div class="page-head">
      <div>
        <h1 class="page-title">调度设置</h1>
        <p class="page-desc">调度权重、连接池、限流限额、IP 策略与网关基础配置。</p>
      </div>
    </div>
    <div class="card card-pad">
      <div class="empty">
        <div class="empty-title">需要登录后管理配置</div>
        <div class="empty-desc">当前为访客只读模式，可查看看板、日志、报表与脱敏配置；修改配置需要管理员或超级用户登录。</div>
        <div class="empty-actions">
          <button type="button" class="btn btn-primary" data-action="auth-login">${icon('i-key')}登录</button>
        </div>
      </div>
    </div>`;
}

// ---------------------------------------------------------------------------
// 启动 / 轮询 / 外壳
// ---------------------------------------------------------------------------

async function boot() {
  try {
    const cfgRes = await api('/api/config');
    state.config = cfgRes.config;
    state.presets = cfgRes.presets;
    state.meta = cfgRes.meta || { role: 'viewer', authenticated: false };
    state.revision = cfgRes.revision || 0;
    // 会话过期/令牌无效时后端按访客返回公开配置：清掉本地旧令牌，保持公开看板可用
    if (state.token && !state.meta.authenticated) {
      state.token = '';
      storageSet('gw-auth-token', '');
    }
    state.needsAuth = false;
    state.authError = '';
    if (state.tab && !tabVisible(state.tab)) {
      state.tab = 'dashboard';
      try { history.replaceState(null, '', '#/dashboard'); } catch { /* ignore */ }
    }
    if (state.sse) { try { state.sse.close(); } catch { /* ignore */ } state.sse = null; }
    renderShell();
    connectLogs();
    await refreshOverview();
    startPolling();
    renderPage();
    if (state.meta && state.meta.mfaEnrollmentRequired && !state.mfaPrompted) {
      state.mfaPrompted = true;
      setTimeout(() => { try { openMFAModal(); } catch { /* ignore */ } }, 150);
    }
    if (typeof maybeOpenInviteFromURL === 'function') maybeOpenInviteFromURL();
    try {
      if (new URLSearchParams(location.search).get('a11y')) {
        setTimeout(() => { try { if (typeof runAccessibilityAudit === 'function') runAccessibilityAudit(); } catch { /* ignore */ } }, 400);
      }
    } catch { /* ignore */ }
  } catch (e) {
    // 网关暂时不可达：仍渲染外壳，等待轮询恢复
    renderShell();
    state.overviewError = true;
    renderPage();
    startPolling();
  }
}

function startPolling() {
  if (state.pollTimer) { clearTimeout(state.pollTimer); state.pollTimer = null; }
  const loop = async () => {
    if (!state.needsAuth) await refreshOverview();
    const delay = document.hidden ? 3000 : 1000;
    state.pollTimer = setTimeout(loop, delay);
  };
  state.pollTimer = setTimeout(loop, 1000);
}

async function refreshOverview() {
  if (state.pollBusy || state.needsAuth) return;
  state.pollBusy = true;
  try {
    const ov = await api('/api/overview', { timeoutMs: 5000 });
    state.overview = ov;
    state.overviewError = false;
    state.overviewAt = Date.now();
    if (state.meta) state.revision = Math.max(state.revision, 0);
    pushHistory(ov);
    updateTopStatus();
    if (state.tab === 'dashboard') renderDashboardLive();
  } catch (e) {
    if (e && e.code === 'UNAUTHORIZED') { handleUnauthorized(); return; }
    state.overviewError = true;
    updateTopStatus();
    if (state.tab === 'dashboard' && state.overview) renderDashboardLive();
  } finally {
    state.pollBusy = false;
  }
}

function pushHistory(ov) {
  if (!ov || !ov.now) return;
  const t = ov.now;
  const seen = new Set();
  for (const u of ov.upstreams || []) {
    if (u.score == null) continue;
    seen.add(u.id);
    const arr = state.history.get(u.id) || [];
    arr.push({
      t,
      score: Number(u.score),
      tokens: Number(u.inflightTokens) || 0,
      requests: Number(u.inflightRequests) || 0,
      kv: u.metrics && u.metrics.kvCache && u.metrics.kvCache.fresh ? Number(u.metrics.kvCache.value) : null,
    });
    if (arr.length > 60) arr.splice(0, arr.length - 60);
    state.history.set(u.id, arr);
  }
  for (const key of Array.from(state.history.keys())) {
    if (!seen.has(key) && !(ov.upstreams || []).some((u) => u.id === key)) state.history.delete(key);
  }
  state.concHistory.push({ t, v: Number(ov.totals.activeRequests) || 0 });
  if (state.concHistory.length > 60) state.concHistory.splice(0, state.concHistory.length - 60);
}

function topStatusHtml() {
  const ov = state.overview;
  const online = !!ov && !state.overviewError;
  let html = `<span class="pill ${online ? 'good' : (ov ? 'warn' : 'neutral')}"><span class="dot ${online ? 'pulse' : ''}"></span>${online ? '网关在线' : (ov ? '连接重试中' : '连接中…')}</span>`;
  if (ov) {
    const wd = ov.watchdog || {};
    const wdOk = !!wd.ok && !(ov.health && ov.health.issues && ov.health.issues.length);
    html += `<span class="pill ${wdOk ? 'good' : 'critical'}">${icon(wdOk ? 'i-shield' : 'i-alert', 'sm')}${wdOk ? '看门狗正常' : '看门狗告警'}</span>`;
    if (ov.report && ov.report.recording) {
      const sec = Math.max(0, Math.round((Number(ov.report.active && ov.report.active.elapsedMs) || 0) / 1000));
      html += `<button type="button" class="pill critical" data-action="goto-tab" data-tab="reports" title="正在记录高峰运行数据，点击查看报表">${icon('i-activity', 'sm')}高峰记录中 ${Math.floor(sec / 60)}:${pad2(sec % 60)}</button>`;
    }
    if (state.lastHotReload && state.lastHotReload.revision != null) {
      html += `<span class="pill good" title="配置已保存并热生效，无需重启"><span class="dot"></span>已热生效 r${esc(String(state.lastHotReload.revision))}</span>`;
    }
    html += `<span class="pill outline mono">v${esc(ov.version || '')}</span>`;
  }
  return html;
}

function updateTopStatus() {
  const el = byId('top-status');
  if (el) el.innerHTML = topStatusHtml();
  const sv = byId('side-version');
  if (sv) sv.textContent = 'v' + ((state.overview && state.overview.version) || '0.1.1');
  const authControls = byId('auth-controls');
  if (authControls) authControls.innerHTML = authControlsHtml();
}

function renderShell() {
  const app = byId('app');
  const nav = NAV_GROUPS.map((group) => {
    const items = group.items.map((id) => TABS.find((t) => t.id === id)).filter((t) => t && tabVisible(t.id));
    if (!items.length) return '';
    return `<div class="nav-group">
      <div class="nav-group-title">${esc(group.label)}</div>
      ${items.map((t) => `<button type="button" class="tab-btn" data-action="nav" data-tab="${t.id}" data-nav="${t.id}">${icon(t.icon, 'sm')}<span>${esc(t.label)}</span></button>`).join('')}
    </div>`;
  }).join('');
  app.innerHTML = `
    <a href="#page-root" class="skip-link" data-action="skip-main">跳到主要内容</a>
    <div class="app-shell">
      <aside class="sidebar" id="sidebar">
        <div class="sidebar-brand">
          <div class="brand">
            <div class="brand-logo" aria-hidden="true">
              <svg viewBox="0 0 24 24"><path d="M4 7h8M4 17h8M12 7l4.5 5-4.5 5"/><circle cx="19.3" cy="12" r="1.7" fill="currentColor" stroke="none"/></svg>
            </div>
            <div>
              <div class="brand-title">Airu</div>
              <div class="brand-sub">AI Routing Unit · 队列与 KV 感知路由</div>
            </div>
          </div>
        </div>
        <nav class="side-nav" id="nav-row" aria-label="主导航">${nav}</nav>
        <div class="sidebar-foot">
          <span class="pill outline mono" id="side-version">v${esc((state.overview && state.overview.version) || '0.1.1')}</span>
          <span class="faint">Apache-2.0</span>
        </div>
      </aside>
      <div class="app-main">
        <header class="topbar">
          <div class="topbar-inner">
            <div class="brand-row">
              <div class="top-status" id="top-status">${topStatusHtml()}</div>
              <div class="top-actions">
                <span id="auth-controls" style="display:flex;align-items:center;gap:6px">${authControlsHtml()}</span>
                <button type="button" class="btn btn-ghost btn-sm" id="lang-btn" data-action="lang-toggle" aria-label="切换语言 / Switch language" title="切换语言 / Switch language">${state.lang === 'en' ? '中' : 'EN'}</button>
                <button type="button" class="btn btn-ghost btn-icon" id="theme-btn" data-action="theme-toggle" aria-label="切换主题">${icon('i-moon', 'lg')}</button>
              </div>
            </div>
          </div>
        </header>
        <main class="page" id="page-root" tabindex="-1"></main>
      </div>
    </div>`;
  updateThemeButton();
  updateTopStatus();
}

function updateNav() {
  document.querySelectorAll('[data-nav]').forEach((el) => {
    if (el.dataset.nav === state.tab) el.setAttribute('aria-current', 'page');
    else el.removeAttribute('aria-current');
  });
}

function tabFromHash() {
  const h = String(location.hash || '').replace(/^#\/?/, '');
  if (!TABS.some((t) => t.id === h)) return 'dashboard';
  if (!state.meta) return h;
  return tabVisible(h) ? h : 'dashboard';
}

function setTab(tab) {
  const next = (TABS.some((t) => t.id === tab) && tabVisible(tab)) ? tab : 'dashboard';
  state.tab = next;
  if (location.hash !== `#/${next}`) {
    try { history.replaceState(null, '', `#/${next}`); } catch { location.hash = `#/${next}`; }
  }
  renderPage();
}

function renderPage() {
  const root = byId('page-root');
  if (!root) return;
  closeModal(true);
  hideSparkTip();
  const tab = state.tab;
  if (tab !== 'settings') state.settingsDraft = null;
  if (!state.config && tab !== 'dashboard') {
    root.innerHTML = `<div class="banner error">${icon('i-alert')}<div>尚未获取到配置${state.overviewError ? '：网关连接中断，正在重试…' : ''}</div></div>`;
    updateNav();
    return;
  }
  if (state.reportTimer && tab !== 'reports') {
    clearInterval(state.reportTimer);
    state.reportTimer = null;
  }
  if (tab === 'dashboard') {
    root.innerHTML = dashboardHtml();
    scrollMiniConsole();
  } else if (tab === 'reports') {
    root.innerHTML = reportsPageHtml();
    bindReportsPage();
  } else if (tab === 'playground') {
    root.innerHTML = playgroundPageHtml();
    bindPlaygroundPage();
  } else if (tab === 'billing') {
    if (!hasPerm('billing:read')) {
      root.innerHTML = accessLockedHtml('用量与账单', '需要计费读取权限（billing:read）后才能查看用量明细、发票与对账。', 'billing:read');
    } else {
      root.innerHTML = billingPageHtml();
      void bindBillingPage();
    }
  } else if (tab === 'tenant') {
    if (!hasPerm('tenant:manage') && !hasPerm('config:read')) {
      root.innerHTML = accessLockedHtml('租户配置', '需要租户管理权限（tenant:manage）或配置读取权限。', 'tenant:manage');
    } else {
      root.innerHTML = tenantPageHtml();
      void loadTenantPage();
    }
  } else if (tab === 'organizations') {
    if (!hasPerm('config:write')) {
      root.innerHTML = accessLockedHtml('组织与团队', '需要配置写权限（config:write）后才能管理组织与团队。', 'config:write');
    } else {
      root.innerHTML = organizationsPageHtml();
    }
  } else if (tab === 'logs') {
    root.innerHTML = logsPageHtml();
    bindLogsPage();
    renderLogsListOnly(true);
  } else if (tab === 'models') {
    root.innerHTML = modelsPageHtml();
  } else if (tab === 'upstreams') {
    root.innerHTML = upstreamsPageHtml();
  } else if (tab === 'datasources') {
    root.innerHTML = datasourcesPageHtml();
  } else if (tab === 'keys') {
    root.innerHTML = keysPageHtml();
    void loadKeysPage();
  } else if (tab === 'audit') {
    root.innerHTML = auditPageHtml();
    void loadAuditPage();
  } else if (tab === 'users') {
    root.innerHTML = usersPageHtml();
    void loadUsersPage();
  } else if (tab === 'settings') {
    if (!canEdit()) {
      root.innerHTML = settingsLockedHtml();
    } else {
      if (!state.settingsDraft) state.settingsDraft = cloneSettings(state.config);
      root.innerHTML = settingsPageHtml();
      if (!isSuperuser()) {
        ['#rate-limit-card', '#ip-block-card', '#low-priority-card', '#vip-card'].forEach((sel) => {
          const el = root.querySelector(sel);
          if (el) el.remove();
        });
      }
      applySettingsCategory();
      if (typeof validateSettingsLive === 'function') validateSettingsLive();
    }
  }
  updateNav();
  if (state.lastRenderedTab !== tab) {
    state.lastRenderedTab = tab;
    try { window.scrollTo(0, 0); } catch { /* ignore */ }
  }
}

// ---------------------------------------------------------------------------
// 实时日志（SSE）
// ---------------------------------------------------------------------------

function sseStatusMeta(status) {
  if (status === 'open') return { cls: 'open', text: '实时连接' };
  if (status === 'reconnecting') return { cls: 'reconnecting', text: '重连中' };
  if (status === 'closed') return { cls: '', text: '未连接' };
  return { cls: 'reconnecting', text: '连接中' };
}

function sseIndicatorHtml() {
  const m = sseStatusMeta(state.sseStatus);
  return `<span class="console-status ${m.cls}" data-sse-indicator><span class="dot"></span>${esc(m.text)}</span>`;
}

function updateSseIndicators() {
  document.querySelectorAll('[data-sse-indicator]').forEach((el) => {
    const m = sseStatusMeta(state.sseStatus);
    el.className = `console-status ${m.cls}`;
    el.innerHTML = `<span class="dot"></span>${esc(m.text)}`;
  });
}

function connectLogs() {
  if (state.sse) { try { state.sse.close(); } catch { /* ignore */ } state.sse = null; }
  const url = `/api/logs/stream${state.token ? `?token=${encodeURIComponent(state.token)}` : ''}`;
  let es;
  try { es = new EventSource(url); } catch { setSseStatus('closed'); return; }
  state.sse = es;
  setSseStatus('connecting');
  es.addEventListener('logs', (ev) => {
    try {
      const arr = JSON.parse(ev.data);
      ingestLogs(arr);
    } catch { /* ignore */ }
  });
  es.onopen = () => {
    setSseStatus('open');
    // SSE 重连后补拉断线期间可能遗漏的日志（服务端只重发最近 100 条）
    if (state.lastLogId > 0) {
      api(`/api/logs?sinceId=${state.lastLogId}&limit=1000`, { timeoutMs: 5000 })
        .then((res) => { if (res && Array.isArray(res.logs)) ingestLogs(res.logs); })
        .catch(() => { /* 忽略补拉失败，实时流继续 */ });
    }
  };
  es.onerror = () => {
    if (state.sse !== es) return;
    setSseStatus(es.readyState === EventSource.CLOSED ? 'closed' : 'reconnecting');
  };
}

function setSseStatus(status) {
  if (state.sseStatus === status) return;
  state.sseStatus = status;
  updateSseIndicators();
}

function ingestLogs(arr) {
  if (!Array.isArray(arr) || arr.length === 0) return;
  let changed = false;
  for (const rec of arr) {
    if (!rec || typeof rec.id !== 'number' || rec.id <= state.lastLogId) continue;
    state.lastLogId = rec.id;
    state.logs.push(rec);
    changed = true;
  }
  if (!changed) return;
  if (state.logs.length > 1500) state.logs.splice(0, state.logs.length - 1500);
  onNewLogs();
}

function onNewLogs() {
  if (state.tab === 'logs') scheduleLogsRender();
  else if (state.tab === 'dashboard') scheduleMiniLogsRender();
}

function scheduleLogsRender() {
  if (state.logRenderTimer) return;
  state.logRenderTimer = setTimeout(() => {
    state.logRenderTimer = null;
    if (state.tab !== 'logs') return;
    // 暂停滚动时只更新计数，不重绘日志正文，避免打断用户阅读与选中文本
    if (state.logPaused) updateLogSummaryOnly();
    else renderLogsListOnly();
  }, 40);
}

function updateLogSummaryOnly() {
  const matched = visibleLogs();
  const pending = countPendingLogs();
  const summary = byId('log-summary');
  if (summary) {
    let text = `匹配 ${fmtInt(matched.length)} 条`;
    if (matched.length > 600) text += ' · 显示最近 600 条';
    if (state.logPaused) text += ` · 已暂停${pending > 0 ? `，待显示 ${fmtInt(pending)} 条` : ''}`;
    summary.textContent = text;
  }
  updateLogControls(pending);
}

function scheduleMiniLogsRender() {
  if (state.miniLogTimer) return;
  state.miniLogTimer = setTimeout(() => {
    state.miniLogTimer = null;
    if (state.tab === 'dashboard') updateMiniConsole();
  }, 80);
}

function logBadge(rec) {
  let text = TYPE_LABELS[rec.type] || rec.type || '日志';
  let cls = rec.type || 'system';
  if (rec.type === 'done') {
    if (rec.clientAborted) { text = '中断'; cls = 'warn'; }
    else if (rec.level === 'error' || rec.upstreamError || Number(rec.status) >= 500) { text = '失败'; cls = 'error'; }
    else if (rec.level === 'warn' || Number(rec.status) >= 400) { text = '异常'; cls = 'warn'; }
  } else if (rec.level === 'error') {
    cls = 'error';
  } else if (rec.level === 'warn' && rec.type !== 'retry') {
    cls = 'warn';
  }
  return { text, cls };
}

function logLineHtml(rec) {
  const b = logBadge(rec);
  const cls = rec.level === 'error' ? ' is-error' : (rec.level === 'warn' ? ' is-warn' : '');
  const ip = rec.ip || '-';
  return `<div class="log-line${cls}"><div class="log-meta"><span class="log-time" title="日期时间">${esc(fmtLogTime(rec.ts || Date.now()))}</span><span class="log-ip mono" title="客户端 IP">${esc(ip)}</span></div><span class="log-badge ${esc(b.cls)}">${esc(b.text)}</span><span class="log-text">${esc(translateLogText(rec.text || rec.message || ''))}</span></div>`;
}

function logsPageHtml() {
  const f = state.logFilters;
  const models = (state.config && state.config.models) || [];
  // 模型列表变化后，清掉已不存在的模型过滤条件，避免出现“空日志”困惑
  if (f.model && !models.some((m) => m.name === f.model)) f.model = '';
  const typeOpts = [
    ['', '全部类型'], ['route', '路由决策'], ['done', '请求完成'], ['retry', '失败重试'],
    ['proxy', '熔断/代理'], ['collector', '指标采集'], ['watchdog', '看门狗'], ['config', '配置变更'],
    ['system', '系统'], ['admin', '管理'],
  ];
  return `
    <div class="page-head">
      <div>
        <h1 class="page-title">实时日志</h1>
        <p class="page-desc">网关实时日志流（SSE 推送）。每条请求会先打印路由决策，再在结束时打印状态码、首字延迟与总耗时；采集异常、看门狗、配置热更新等系统事件也会出现在这里。</p>
      </div>
      <div class="page-actions">
        <button type="button" class="btn" id="log-pause-btn" data-action="toggle-pause">${icon('i-pause')}暂停滚动</button>
        <button type="button" class="btn" data-action="logs-clear">${icon('i-trash')}清空视图</button>
        <button type="button" class="btn btn-primary" data-action="logs-bottom">${icon('i-download')}回到底部</button>
      </div>
    </div>
    <div class="log-filters" role="group" aria-label="日志过滤">
      <select class="select" id="log-level" aria-label="按级别过滤">
        <option value="" ${f.level === '' ? 'selected' : ''}>全部级别</option>
        <option value="info" ${f.level === 'info' ? 'selected' : ''}>信息 info</option>
        <option value="warn" ${f.level === 'warn' ? 'selected' : ''}>警告 warn</option>
        <option value="error" ${f.level === 'error' ? 'selected' : ''}>错误 error</option>
      </select>
      <select class="select" id="log-type" aria-label="按类型过滤">
        ${typeOpts.map(([v, label]) => `<option value="${v}" ${f.type === v ? 'selected' : ''}>${esc(label)}</option>`).join('')}
      </select>
      <select class="select" id="log-model" aria-label="按模型过滤">
        <option value="" ${f.model === '' ? 'selected' : ''}>全部模型</option>
        ${models.map((m) => `<option value="${esc(m.name)}" ${f.model === m.name ? 'selected' : ''}>${esc(m.name)}</option>`).join('')}
      </select>
      <input class="input search" id="log-q" type="search" placeholder="搜索日志内容，如 traceId、错误信息…" value="${esc(f.q)}" aria-label="搜索日志">
      <span class="log-summary" id="log-summary"></span>
    </div>
    <div class="console">
      <div class="console-head">
        <div class="console-title">${icon('i-terminal')}网关日志流</div>
        <div class="console-tools">${sseIndicatorHtml()}</div>
      </div>
      <div class="console-body tall" id="logs-body" role="log" aria-live="off"></div>
      <div class="console-footnote">
        <span>${icon('i-info', 'sm')} 日志保存在网关内存环形缓冲区与当前页面（最多 1500 条，显示最近 600 条匹配记录）。</span>
        <span>暂停滚动后新日志仍会进入页面缓冲区，恢复后继续显示并回到底部。</span>
      </div>
    </div>`;
}

function bindLogsPage() {
  const level = byId('log-level');
  const type = byId('log-type');
  const model = byId('log-model');
  const q = byId('log-q');
  if (level) level.addEventListener('change', () => { state.logFilters.level = level.value; renderLogsListOnly(); });
  if (type) type.addEventListener('change', () => { state.logFilters.type = type.value; renderLogsListOnly(); });
  if (model) model.addEventListener('change', () => { state.logFilters.model = model.value; renderLogsListOnly(); });
  if (q) q.addEventListener('input', () => { state.logFilters.q = q.value; renderLogsListOnly(); });
}

function pausedCutoff() {
  return state.logPaused && state.pausedAtId != null ? state.pausedAtId : Infinity;
}

function countPendingLogs() {
  if (!state.logPaused || state.pausedAtId == null) return 0;
  const cut = state.pausedAtId;
  let n = 0;
  for (let i = state.logs.length - 1; i >= 0; i--) {
    if (state.logs[i].id > cut) n++;
    else break;
  }
  return n;
}

function visibleLogs() {
  const f = state.logFilters;
  const cut = pausedCutoff();
  const needle = f.q ? f.q.toLowerCase() : '';
  const out = [];
  for (const l of state.logs) {
    if (l.id > cut) continue;
    if (f.level && l.level !== f.level) continue;
    if (f.type && l.type !== f.type) continue;
    if (f.model && l.model !== f.model) continue;
    if (needle && !String(l.text || '').toLowerCase().includes(needle)) continue;
    out.push(l);
  }
  return out;
}

function updateLogControls(pending) {
  const btn = byId('log-pause-btn');
  if (btn) {
    const n = pending != null ? pending : countPendingLogs();
    btn.innerHTML = state.logPaused
      ? `${icon('i-play')}继续滚动${n > 0 ? `（${n} 条待显示）` : ''}`
      : `${icon('i-pause')}暂停滚动`;
    btn.setAttribute('aria-pressed', state.logPaused ? 'true' : 'false');
  }
}

function renderLogsListOnly(forceBottom = false) {
  const body = byId('logs-body');
  if (!body) return;
  const nearBottom = forceBottom || (body.scrollHeight - body.scrollTop - body.clientHeight < 90);
  const matched = visibleLogs();
  const maxRender = 600;
  const shown = matched.length > maxRender ? matched.slice(matched.length - maxRender) : matched;
  if (shown.length === 0) {
    const emptyText = state.logPaused
      ? (matched.length > 0 ? '已暂停滚动，等待恢复后显示新日志…' : '已暂停滚动；当前过滤条件下没有日志，新日志将在继续滚动后显示。')
      : (state.logs.length === 0 ? '暂无日志。发起一次模型请求或等待采集器运行后，日志会实时出现在这里。' : '没有符合当前过滤条件的日志。');
    body.innerHTML = `<div class="console-empty">${esc(emptyText)}</div>`;
  } else {
    body.innerHTML = (matched.length > maxRender ? `<div class="console-more">仅显示最近 ${maxRender} 条，共匹配 ${fmtInt(matched.length)} 条</div>` : '') +
      shown.map(logLineHtml).join('');
  }
  if (!state.logPaused && nearBottom) body.scrollTop = body.scrollHeight;
  const pending = countPendingLogs();
  const summary = byId('log-summary');
  if (summary) {
    let text = `匹配 ${fmtInt(matched.length)} 条`;
    if (shown.length !== matched.length) text += ` · 显示最近 ${shown.length} 条`;
    if (state.logPaused) text += ` · 已暂停${pending > 0 ? `，待显示 ${fmtInt(pending)} 条` : ''}`;
    summary.textContent = text;
  }
  updateLogControls(pending);
}

function toggleLogPause() {
  if (!state.logPaused) {
    state.logPaused = true;
    state.pausedAtId = state.lastLogId;
  } else {
    state.logPaused = false;
    state.pausedAtId = null;
  }
  renderLogsListOnly(!state.logPaused);
}

function clearLogs() {
  state.logs = [];
  state.pausedAtId = state.logPaused ? state.lastLogId : null;
  renderLogsListOnly();
  if (state.tab === 'dashboard') updateMiniConsole();
}

function scrollLogsBottom() {
  if (state.logPaused) { toast('已暂停滚动，请先点击「继续滚动」再回到底部', 'info'); return; }
  const body = byId('logs-body');
  if (body) body.scrollTop = body.scrollHeight;
}

// ---------------------------------------------------------------------------
// 弹窗 / 提示
// ---------------------------------------------------------------------------

function openModal({ title, subtitle = '', body = '', size = '', submitText = '保存', cancelText = '取消', onSubmit = null, onMount = null, hideSubmit = false }) {
  const root = byId('modal-root');
  root.innerHTML = `
    <div class="modal-backdrop" data-action="modal-backdrop">
      <div class="modal ${size}" role="dialog" aria-modal="true" aria-labelledby="modal-title">
        <form class="modal-form" id="modal-form" novalidate>
          <div class="modal-head">
            <div>
              <h2 class="modal-title" id="modal-title">${esc(title)}</h2>
              ${subtitle ? `<p class="modal-sub">${esc(subtitle)}</p>` : ''}
            </div>
            <button type="button" class="modal-close" data-action="modal-close" aria-label="关闭弹窗">${icon('i-close', 'lg')}</button>
          </div>
          <div class="modal-body">
            ${body}
            <div class="form-error hidden" id="modal-error" role="alert"></div>
          </div>
          <div class="modal-foot">
            <button type="button" class="btn" data-action="modal-close">${esc(cancelText)}</button>
            ${hideSubmit ? '' : `<button type="submit" class="btn btn-primary" id="modal-submit">${esc(submitText)}</button>`}
          </div>
        </form>
      </div>
    </div>`;
  state.modal.open = true;
  state.modal.submitting = false;
  state.modal.lastFocus = document.activeElement;
  hideSparkTip();
  const form = byId('modal-form');
  form.addEventListener('submit', async (ev) => {
    ev.preventDefault();
    if (!onSubmit || state.modal.submitting) return;
    setModalError('');
    state.modal.submitting = true;
    const btn = byId('modal-submit');
    if (btn) { btn.disabled = true; btn.dataset.label = btn.textContent; btn.textContent = '处理中…'; }
    try {
      await onSubmit({ form, body: form.querySelector('.modal-body') });
    } catch (e) {
      if (e && e.code === 'UNAUTHORIZED') { handleUnauthorized(); return; }
      setModalError((e && e.message) || String(e));
    } finally {
      state.modal.submitting = false;
      if (btn) { btn.disabled = false; if (btn.dataset.label) btn.textContent = btn.dataset.label; }
    }
  });
  try { document.body.style.overflow = 'hidden'; } catch { /* ignore */ }
  if (onMount) onMount({ form, body: form.querySelector('.modal-body') });
  const first = form.querySelector('.modal-body input:not([type="hidden"]):not([type="checkbox"]):not([disabled]), .modal-body select, .modal-body textarea');
  if (first) setTimeout(() => { try { first.focus(); } catch { /* ignore */ } }, 40);
}

function closeModal(force = false) {
  if (state.modal.submitting && !force) return;
  const root = byId('modal-root');
  if (root) root.innerHTML = '';
  state.modal.open = false;
  state.modal.submitting = false;
  try { document.body.style.overflow = ''; } catch { /* ignore */ }
  hideSparkTip();
  const lf = state.modal.lastFocus;
  state.modal.lastFocus = null;
  if (lf && lf.isConnected && typeof lf.focus === 'function') { try { setTimeout(() => lf.focus(), 0); } catch { /* ignore */ } }
}

function setModalError(message) {
  const el = byId('modal-error');
  if (!el) return;
  if (!message) { el.classList.add('hidden'); el.textContent = ''; return; }
  el.textContent = message;
  el.classList.remove('hidden');
  el.scrollIntoView({ block: 'nearest', behavior: 'smooth' });
}

function confirmDialog(title, messageHtml, { confirmText = '确认删除', cancelText = '取消', danger = true } = {}) {
  return new Promise((resolve) => {
    closeModal(true);
    state.modal.open = false;
    hideSparkTip();
    const root = byId('modal-root');
    root.innerHTML = `
      <div class="modal-backdrop">
        <div class="modal modal-sm" role="alertdialog" aria-modal="true" aria-labelledby="confirm-title">
          <div class="modal-head">
            <h2 class="modal-title" id="confirm-title">${esc(title)}</h2>
          </div>
          <div class="modal-body"><p style="margin:0;color:var(--ink-2);line-height:1.7">${messageHtml}</p></div>
          <div class="modal-foot">
            <button type="button" class="btn" id="confirm-no">${esc(cancelText)}</button>
            <button type="button" class="btn ${danger ? 'btn-danger' : 'btn-primary'}" id="confirm-yes">${esc(confirmText)}</button>
          </div>
        </div>
      </div>`;
    let done = false;
    const finish = (value) => {
      if (done) return;
      done = true;
      document.removeEventListener('keydown', onKey);
      root.innerHTML = '';
      try { document.body.style.overflow = ''; } catch { /* ignore */ }
      resolve(value);
    };
    const onKey = (ev) => {
      if (ev.key === 'Escape') { finish(false); return; }
      if (ev.key === 'Tab') {
        const yes = byId('confirm-yes');
        const no = byId('confirm-no');
        if (!yes || !no) return;
        if (ev.shiftKey && document.activeElement === no) { ev.preventDefault(); yes.focus(); }
        else if (!ev.shiftKey && document.activeElement === yes) { ev.preventDefault(); no.focus(); }
      }
    };
    document.addEventListener('keydown', onKey);
    byId('confirm-yes').addEventListener('click', () => finish(true));
    byId('confirm-no').addEventListener('click', () => finish(false));
    const back = root.querySelector('.modal-backdrop');
    back.addEventListener('click', (ev) => { if (ev.target === back) finish(false); });
    setTimeout(() => { const no = byId('confirm-no'); if (no) no.focus(); }, 30);
  });
}

function toast(message, type = 'info') {
  const root = byId('toast-root');
  if (!root) return;
  const el = document.createElement('div');
  el.className = `toast ${type}`;
  el.setAttribute('role', type === 'error' ? 'alert' : 'status');
  const ic = type === 'success' ? 'i-check' : (type === 'error' ? 'i-x' : 'i-info');
  el.innerHTML = `${icon(ic, 'sm')}<div>${esc(message)}</div>`;
  root.appendChild(el);
  const ttl = type === 'error' ? 5200 : 3200;
  setTimeout(() => {
    el.style.opacity = '0';
    el.style.transform = 'translateX(8px)';
    el.style.transition = 'opacity .2s, transform .2s';
    setTimeout(() => el.remove(), 230);
  }, ttl);
}

// ---------------------------------------------------------------------------
// 迷你趋势图（SVG，单序列，悬停 tooltip）
// ---------------------------------------------------------------------------

function sparkSvg(key, points, opts = {}) {
  const w = opts.w || 126;
  const h = opts.h || 44;
  const fluid = !!opts.fluid;
  const pts = (points || []).filter((p) => p && Number.isFinite(Number(p.v)));
  const meta = {
    points: pts,
    unit: opts.unit || '',
    digits: opts.digits == null ? 3 : opts.digits,
    format: opts.format || null,
    label: opts.label || key,
  };
  state.sparkSeries[key] = meta;
  const style = fluid ? 'width:100%;height:100%' : `width:${w}px;height:${h}px`;
  const aria = `${meta.label} 趋势`;
  if (pts.length === 0) {
    return `<div class="spark" data-spark-key="${esc(key)}" style="${style}"><svg viewBox="0 0 ${w} ${h}" preserveAspectRatio="none" role="img" aria-label="${esc(aria)}：暂无数据"><line class="spark-base" x1="0" y1="${h - 1}" x2="${w}" y2="${h - 1}" vector-effect="non-scaling-stroke"/><text class="spark-empty" x="${w / 2}" y="${h / 2 - 1}" text-anchor="middle" style="font-size:11px">等待采样</text></svg></div>`;
  }
  const vals = pts.map((p) => Number(p.v));
  let lo = opts.min != null ? opts.min : Math.min(...vals);
  let hi = opts.max != null ? opts.max : Math.max(...vals);
  if (opts.max == null) hi = Math.max(hi, lo + 1e-9);
  if (hi - lo < 1e-9) {
    const bump = Math.abs(hi) > 1e-9 ? Math.abs(hi) * 0.25 : 1;
    if (opts.min != null) hi = lo + bump;
    else { lo = Math.max(0, lo - bump / 2); hi = lo + bump; }
  }
  const padX = 4, padTop = 5, padBottom = 4;
  const x = (i) => pts.length === 1 ? w / 2 : padX + i * (w - padX * 2) / (pts.length - 1);
  const y = (v) => {
    const t = clamp((v - lo) / (hi - lo), 0, 1);
    return padTop + (1 - t) * (h - padTop - padBottom);
  };
  const coords = pts.map((p, i) => [x(i), y(Number(p.v))]);
  const line = coords.map(([px, py], i) => `${i === 0 ? 'M' : 'L'}${px.toFixed(1)},${py.toFixed(1)}`).join(' ');
  const area = pts.length > 1
    ? `${line} L${coords[coords.length - 1][0].toFixed(1)},${h - 1} L${coords[0][0].toFixed(1)},${h - 1} Z`
    : '';
  const last = coords[coords.length - 1];
  return `<div class="spark" data-spark-key="${esc(key)}" style="${style}"><svg viewBox="0 0 ${w} ${h}" preserveAspectRatio="none" role="img" aria-label="${esc(aria)}">` +
    `<line class="spark-base" x1="0" y1="${h - 1}" x2="${w}" y2="${h - 1}" vector-effect="non-scaling-stroke"/>` +
    `${area ? `<path class="spark-area" d="${area}"/>` : ''}` +
    `${pts.length > 1 ? `<path class="spark-line" d="${line}" vector-effect="non-scaling-stroke"/>` : ''}` +
    `<circle class="spark-dot" cx="${last[0].toFixed(1)}" cy="${last[1].toFixed(1)}" r="3.5" vector-effect="non-scaling-stroke"/>` +
    `</svg></div>`;
}

function hideSparkTip() {
  const tip = byId('spark-tip');
  if (tip) tip.hidden = true;
}

function onSparkMove(ev) {
  const tip = byId('spark-tip');
  if (!tip) return;
  const host = ev.target && ev.target.closest ? ev.target.closest('.spark') : null;
  if (!host) { tip.hidden = true; return; }
  const meta = state.sparkSeries[host.dataset.sparkKey];
  if (!meta || !meta.points || meta.points.length === 0) { tip.hidden = true; return; }
  const rect = host.getBoundingClientRect();
  const rel = clamp((ev.clientX - rect.left) / Math.max(1, rect.width), 0, 1);
  const idx = meta.points.length === 1 ? 0 : Math.round(rel * (meta.points.length - 1));
  const p = meta.points[idx];
  let html = `<div class="tip-time">${esc(fmtDateTime(p.t))}</div>`;
  if (meta.format) html += meta.format(p);
  else html += `<div>${esc(meta.label)}：<b>${esc(Number(p.v).toFixed(meta.digits))}${esc(meta.unit)}</b></div>`;
  tip.innerHTML = html;
  tip.hidden = false;
  const tw = tip.offsetWidth, th = tip.offsetHeight;
  let left = ev.clientX + 14;
  let top = ev.clientY - th - 10;
  if (left + tw > window.innerWidth - 8) left = ev.clientX - tw - 12;
  if (top < 8) top = ev.clientY + 16;
  tip.style.left = `${Math.max(8, left)}px`;
  tip.style.top = `${top}px`;
}

// ---------------------------------------------------------------------------
// 事件委托 & 初始化
// ---------------------------------------------------------------------------

const ADMIN_ONLY_ACTIONS = new Set([
  'model-new', 'model-edit', 'model-delete',
  'upstream-new', 'upstream-edit', 'upstream-delete', 'upstream-test',
  'datasource-new', 'datasource-edit', 'datasource-delete', 'datasource-test', 'datasource-test-form', 'datasource-preset',
  'settings-save', 'settings-revert', 'listener-add', 'listener-remove', 'org-add', 'org-remove', 'scheduler-defaults',
  'settings-export', 'settings-import', 'tenant-save', 'tenant-model-add', 'tenant-model-edit', 'tenant-model-delete',
  'tenant-upstream-add', 'tenant-upstream-edit', 'tenant-upstream-delete', 'tenant-team-add', 'tenant-team-edit', 'tenant-team-delete',
  'orgpage-save', 'orgpage-add-org', 'orgpage-remove-org', 'orgpage-add-team', 'orgpage-remove-team', 'settings-diff', 'kv-add', 'kv-remove', 'provider-add', 'provider-remove',
  'cache-invalidate-open', 'models-discover', 'user-invite', 'invite-revoke',
  'report-start', 'report-stop', 'report-history', 'report-delete',
  'key-new', 'key-revoke', 'key-rotate', 'key-toggle-req', 'key-toggle-fwd', 'billing-export', 'audit-refresh', 'audit-verify',
  'user-new', 'user-edit', 'user-delete', 'user-reset-mfa',
]);

const CLICK_ACTIONS = {
  nav: (el) => setTab(el.dataset.tab),
  'key-new': () => openKeyCreateModal(),
  'key-edit': (el) => { void openKeyEditModal(el.dataset.id || ''); },
  'key-revoke': (el) => { void revokeKey(el.dataset.id); },
  'key-rotate': (el) => { void rotateKey(el.dataset.id); },
  'key-toggle-req': (el) => { void updateKeySettings({ requireForInference: el.dataset.value === '1' }); },
  'key-toggle-fwd': (el) => { void updateKeySettings({ forwardClientKey: el.dataset.value === '1' }); },
  'billing-export': (el) => { void exportBilling(el.dataset.format || 'csv'); },
  'audit-refresh': () => { void loadAuditPage(); },
  'audit-verify': () => { void verifyAuditChain(); },
  'goto-tab': (el) => { closeModal(true); setTab(el.dataset.tab); },
  'skip-main': () => { const el = byId('page-root'); if (el) { try { el.focus({ preventScroll: true }); el.scrollIntoView({ block: 'start' }); } catch { /* ignore */ } } },
  'theme-toggle': () => toggleTheme(),
  'lang-toggle': () => toggleLang(),
  'auth-login': () => openLoginModal(),
  'auth-change-password': () => openChangePasswordModal(),
  'auth-mfa': () => openMFAModal(),
  'auth-sessions': () => { void openSessionsModal(); },
  'session-revoke': (el) => { void revokeSessionById(el.dataset.id); },
  'session-revoke-others': () => { void revokeOtherSessions(); },
  'auth-logout': () => { void logoutAuth(); },
  'user-new': () => openUserModal(null),
  'user-edit': (el) => openUserModal(el.dataset.username),
  'user-delete': (el) => { void deleteUser(el.dataset.username); },
  'user-reset-mfa': (el) => { void resetUserMFA(el.dataset.username); },
  'users-refresh': () => { void loadUsersPage(); },
  'modal-close': () => closeModal(),
  'modal-backdrop': (el, ev) => { if (ev.target === el) closeModal(); },
  'toggle-pause': () => toggleLogPause(),
  'logs-clear': () => clearLogs(),
  'logs-bottom': () => scrollLogsBottom(),
  'model-new': () => openModelModal(null),
  'model-edit': (el) => openModelModal(el.dataset.id),
  'model-delete': (el) => deleteModel(el.dataset.id),
  'upstream-new': () => openUpstreamModal(null),
  'upstream-edit': (el) => openUpstreamModal(el.dataset.id),
  'upstream-delete': (el) => deleteUpstream(el.dataset.id),
  'upstream-test': () => runUpstreamTest(),
  'datasource-new': () => openDatasourceModal(null),
  'datasource-edit': (el) => openDatasourceModal(el.dataset.id),
  'datasource-delete': (el) => deleteDatasource(el.dataset.id),
  'datasource-test': (el) => testDatasourceById(el.dataset.id),
  'datasource-test-form': () => runDatasourceTest(),
  'datasource-preset': (el) => applyDatasourcePreset(el.dataset.preset),
  'settings-cat': (el) => { state.settingsCat = el.dataset.cat || 'routing'; applySettingsCategory(); },
  'tenant-save': () => saveTenantConfig(),
  'tenant-refresh': () => { void loadTenantPage(); },
  'tenant-model-add': () => openTenantModelModal(-1),
  'tenant-model-edit': (el) => openTenantModelModal(Number(el.dataset.index)),
  'tenant-model-delete': (el) => { void deleteTenantModel(Number(el.dataset.index)); },
  'tenant-upstream-add': () => openTenantUpstreamModal(-1),
  'tenant-upstream-edit': (el) => openTenantUpstreamModal(Number(el.dataset.index)),
  'tenant-upstream-delete': (el) => { void deleteTenantUpstream(Number(el.dataset.index)); },
  'tenant-team-add': () => openTenantTeamModal(-1),
  'tenant-team-edit': (el) => openTenantTeamModal(Number(el.dataset.index)),
  'tenant-team-delete': (el) => { void deleteTenantTeam(Number(el.dataset.index)); },
  'orgpage-save': () => { void saveOrganizationsPage(); },
  'orgpage-add-org': () => addOrgPageOrg(),
  'orgpage-remove-org': (el) => removeOrgPageRow('org', Number(el.dataset.index)),
  'orgpage-add-team': () => addOrgPageTeam(),
  'orgpage-remove-team': (el) => removeOrgPageRow('team', Number(el.dataset.index)),
  'settings-diff': () => previewConfigDiff(),
  'settings-save': () => saveSettings(),
  'settings-revert': () => revertSettingsDraft(),
  'kv-add': (el) => addKvRow(el.dataset.target || ''),
  'kv-remove': (el) => removeKvRow(el),
  'provider-add': () => addEmbeddingProviderRow(),
  'provider-remove': (el) => removeEmbeddingProviderRow(el),
  'pg-mode': (el) => setPlaygroundMode(el.dataset.mode || 'chat'),
  'pg-history-load': (el) => loadPlaygroundConversation(el.dataset.id || ''),
  'pg-history-delete': (el) => deletePlaygroundConversation(el.dataset.id || ''),
  'pg-save-conv': () => savePlaygroundConversation(),
  'pg-embed-run': () => { void runPlaygroundEmbeddings(); },
  'pg-resp-run': () => { void runPlaygroundResponses(); },
  'copy-text': (el) => copyTextFromElement(el.dataset.target || ''),
  'user-invite': () => openInviteModal(),
  'invite-revoke': (el) => { void revokeInvite(el.dataset.id || ''); },
  'models-discover': () => { void discoverModelsNow(); },
  'cache-invalidate-open': () => openCacheInvalidateModal(),
  'playground-send': () => { void sendPlaygroundMessage(); },
  'playground-clear': () => clearPlayground(),
  'playground-stop': () => stopPlayground(),
  'billing-tab': (el) => setBillingTab(el.dataset.tab || 'usage'),
  'billing-usage-load': () => { void loadBillingUsage(); },
  'billing-usage-export': () => exportBillingUsage(),
  'billing-invoice-load': (el) => { void loadInvoice(el.dataset.month || ''); },
  'billing-invoice-close': () => { void closeInvoice(); },
  'billing-invoice-sync': () => { void syncBillingWebhook(); },
  'billing-reconcile-refresh': () => { void loadBillingReports(); },
  'billing-reconcile-submit': () => { void submitReconcile(); },
  'listener-add': () => addListenerRow(),
  'schedule-add': () => addScheduleRow(),
  'schedule-remove': (el) => removeScheduleRow(Number(el.dataset.index)),
  'time-schedule-open': () => openTimeScheduleSettings(),
  'listener-remove': (el) => removeListenerRow(Number(el.dataset.index)),
  'org-add': () => addOrgRow(),
  'org-remove': (el) => removeOrgRow(Number(el.dataset.index)),
  'scheduler-defaults': () => resetSchedulerDefaults(),
  'settings-export': () => exportConfig(),
  'settings-import': () => openImportModal(),
  'report-start': () => startReportRecording(),
  'report-stop': () => stopReportRecording(),
  'report-history': () => generateHistoryReport(),
  'report-refresh': () => refreshReports(true),
  'report-view': (el) => viewReportSession(el.dataset.id),
  'report-delete': (el) => deleteReportSession(el.dataset.id),
  'report-range-set': (el) => setReportRangePreset(el.dataset.range),
  'report-export-html': () => exportCurrentReport('html'),
  'report-export-csv': () => exportCurrentReport('csv'),
  'report-export-json': () => exportCurrentReport('json'),
  'report-print': () => printCurrentReport(),
};

const ACTION_PERMS = {
  'key-new': 'keys:manage', 'key-edit': 'keys:manage', 'key-revoke': 'keys:manage', 'key-rotate': 'keys:manage',
  'time-schedule-open': 'config:write',
  'key-toggle-req': 'config:write', 'key-toggle-fwd': 'config:write',
  'billing-export': 'billing:read', 'audit-refresh': 'audit:read', 'audit-verify': 'audit:read',
  'report-start': 'reports:manage', 'report-stop': 'reports:manage', 'report-history': 'reports:manage', 'report-delete': 'reports:manage',
  'user-new': 'users:manage', 'user-edit': 'users:manage', 'user-delete': 'users:manage', 'user-reset-mfa': 'users:manage', 'users-refresh': 'users:manage',
  'tenant-save': 'tenant:manage', 'tenant-refresh': 'tenant:manage',
  'tenant-model-add': 'tenant:manage', 'tenant-model-edit': 'tenant:manage', 'tenant-model-delete': 'tenant:manage',
  'tenant-upstream-add': 'tenant:manage', 'tenant-upstream-edit': 'tenant:manage', 'tenant-upstream-delete': 'tenant:manage',
  'tenant-team-add': 'tenant:manage', 'tenant-team-edit': 'tenant:manage', 'tenant-team-delete': 'tenant:manage',
  'orgpage-save': 'config:write', 'user-invite': 'users:manage', 'invite-revoke': 'users:manage',
  'cache-invalidate-open': 'cache:manage', 'models-discover': 'config:write',
  'billing-tab': 'billing:read', 'billing-usage-load': 'billing:read', 'billing-usage-export': 'billing:read',
  'billing-invoice-load': 'billing:read', 'billing-invoice-close': 'billing:read', 'billing-invoice-sync': 'billing:read',
  'billing-reconcile-refresh': 'billing:read', 'billing-reconcile-submit': 'billing:read', 'billing-reconcile-view': 'billing:read', 'billing-invoice-export': 'billing:read',
};

function handleDelegatedClick(ev) {
  const el = ev.target && ev.target.closest ? ev.target.closest('[data-action]') : null;
  if (!el) return;
  const fn = CLICK_ACTIONS[el.dataset.action];
  if (!fn) return;
  if (el.tagName === 'A') ev.preventDefault();
  if (el.disabled) return;
  const action = el.dataset.action;
  const perm = ACTION_PERMS[action] || (ADMIN_ONLY_ACTIONS.has(action) ? 'config:write' : '');
  if (perm && !hasPerm(perm)) {
    openLoginModal({ message: `该操作需要权限：${perm}（请使用具备该权限的账号登录）` });
    return;
  }
  fn(el, ev);
}

function init() {
  document.addEventListener('click', handleDelegatedClick);
  document.addEventListener('keydown', (ev) => {
    if (!state.modal.open) return;
    if (ev.key === 'Escape') { ev.preventDefault(); closeModal(); return; }
    if (ev.key === 'Tab') {
      const modal = document.querySelector('#modal-root .modal');
      if (!modal) return;
      const focusable = Array.from(modal.querySelectorAll('button:not([disabled]), [href], input:not([disabled]):not([type="hidden"]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])')).filter((el) => el.offsetParent !== null);
      if (!focusable.length) return;
      const first = focusable[0], last = focusable[focusable.length - 1];
      if (ev.shiftKey && document.activeElement === first) { ev.preventDefault(); last.focus(); }
      else if (!ev.shiftKey && document.activeElement === last) { ev.preventDefault(); first.focus(); }
    }
  });
  document.addEventListener('mousemove', onSparkMove);
  window.addEventListener('scroll', hideSparkTip, { passive: true, capture: true });
  window.addEventListener('resize', hideSparkTip, { passive: true });
  window.addEventListener('hashchange', () => {
    const t = tabFromHash();
    if (t !== state.tab) { state.tab = t; renderPage(); }
  });
  document.addEventListener('submit', (ev) => {
    if (ev.target && ev.target.id === 'settings-form') {
      ev.preventDefault();
      if (!canEdit()) { openLoginModal({ message: '保存配置需要管理员或超级用户登录' }); return; }
      void saveSettings();
    }
  });
  document.addEventListener('input', (ev) => {
    if (ev.target && ev.target.closest && ev.target.closest('#settings-form')) onSettingsInput(ev);
  });
  document.addEventListener('change', (ev) => {
    if (ev.target && ev.target.closest && ev.target.closest('#settings-form')) onSettingsInput(ev);
  });
  if (state.lang === 'en') {
    document.documentElement.lang = 'en';
    if (typeof initI18n === 'function') initI18n();
  } else {
    document.documentElement.lang = 'zh-CN';
  }
  state.tab = tabFromHash();
  try { if (typeof runAccessibilityAudit === 'function') window.AiruA11yAudit = runAccessibilityAudit; } catch { /* ignore */ }
  boot();
}


