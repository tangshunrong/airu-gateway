

// ---------------------------------------------------------------------------
// API Keys & Audit log pages (open-source edition)
// ---------------------------------------------------------------------------
function keysPageHtml() {
  return `
    <div class="page-head">
      <div>
        <h1 class="page-title">API Keys</h1>
        <p class="page-desc">统一签发与管理调用本网关推理接口（<code class="inline-code">/v1/*</code>）的 API Key。密钥仅在创建时明文显示一次，服务端只保存 SHA-256 哈希。</p>
      </div>
      <div class="page-actions">${hasPerm('billing:read') ? `<button type="button" class="btn" data-action="billing-export" data-format="csv">导出账单 CSV</button><button type="button" class="btn" data-action="billing-export" data-format="json">导出账单 JSON</button>` : ''}${hasPerm('keys:manage') ? `<button type="button" class="btn btn-primary" data-action="key-new">${icon('i-plus')}创建 API Key</button>` : ''}</div>
    </div>
    ${hasPerm('keys:manage') ? '' : '<div class="banner">' + icon('i-info', 'sm') + '<div>API Key 管理需要管理员或超级用户登录后操作。</div></div>'}
    <div id="keys-body" class="card"><div class="empty"><div class="empty-desc">加载中…</div></div></div>`;
}

async function loadKeysPage() {
  const box = byId('keys-body');
  if (!box) return;
  if (!hasPerm('keys:manage')) {
    box.innerHTML = '<div class="empty"><div class="empty-title">需要登录后管理 API Key</div><div class="empty-desc">当前为访客只读模式。</div></div>';
    return;
  }
  try {
    const res = await api('/api/keys');
    const keys = res.keys || [];
    state.keys = keys;
    const req = !!res.requireForInference;
    const fwd = !!res.forwardClientKey;
    const stats = res.stats || {};
    const ts = res.timeSchedule || { enabled: false, busy: false };
    const expiring = keys.filter((k) => k.expiringSoon);
    const fmtLimit = (k) => {
      const parts = [];
      if (k.models && k.models.length) parts.push('全时段模型：' + k.models.join('、'));
      if (k.offPeakModels && k.offPeakModels.length) parts.push('仅闲时模型：' + k.offPeakModels.join('、'));
      const rl = k.rateLimit || {};
      const labels = { rpm: 'RPM', tpm: 'TPM', concurrency: '并发', dailyRequests: '日请求', dailyTokens: '日 Token', monthlyRequests: '月请求', monthlyTokens: '月 Token', budgetUsd: '累计预算 USD', dailyBudgetUsd: '日预算 USD', monthlyBudgetUsd: '月预算 USD' };
      const lim = Object.keys(labels).filter((key) => rl[key] != null).map((key) => key.includes('BudgetUsd') ? `${labels[key]}=$${rl[key]}` : `${labels[key]}=${rl[key] === 0 ? '不限' : rl[key]}`);
      if (lim.length) parts.push('配额覆盖：' + lim.join(' / '));
      if (k.upstreamCredentialIds && k.upstreamCredentialIds.length) parts.push('上游凭据映射：' + k.upstreamCredentialIds.join('、'));
      return parts.length ? parts.map((x) => `<div class="cell-sub">${esc(x)}</div>`).join('') : '<span class="faint">无限制</span>';
    };
    const rows = keys.map((k) => {
      const status = k.active ? '<span class="pill good">有效</span>' : (k.revokedAt ? '<span class="pill critical">已撤销</span>' : '<span class="pill neutral">已过期</span>');
      const expiry = k.expiresAt
        ? `${esc(new Date(k.expiresAt).toLocaleString())}${k.expiringSoon ? ' <span class="pill warn">即将过期</span>' : ''}`
        : '永不过期';
      return `<tr>
        <td><div class="cell-main">${esc(k.name)}${k.team ? ` <span class="chip">团队：${esc(k.team)}</span>` : ''}</div>${k.note ? `<div class="cell-sub">${esc(k.note)}</div>` : ''}<div class="cell-sub mono">${esc(k.id)}</div></td>
        <td class="mono">${esc(k.prefix)}…${esc(k.last4)}</td>
        <td>${status}</td>
        <td class="cell-sub">${fmtLimit(k)}</td>
        <td class="cell-sub">${esc(k.requests || 0)} 次<div class="faint">${esc(k.tokens || 0)} tokens / ${esc(k.errors || 0)} 错误${Number(k.costUsd) > 0 ? ' / 累计 $' + Number(k.costUsd).toFixed(4) : ''}${Number(k.dailyCostUsd) > 0 ? ' / 今日 $' + Number(k.dailyCostUsd).toFixed(4) : ''}${Number(k.monthlyCostUsd) > 0 ? ' / 本月 $' + Number(k.monthlyCostUsd).toFixed(4) : ''}</div></td>
        <td class="cell-sub">${k.createdAt ? esc(new Date(k.createdAt).toLocaleString()) : '—'}${k.createdBy ? ' · ' + esc(k.createdBy) : ''}</td>
        <td class="cell-sub">${expiry}<div class="faint">最近使用：${k.lastUsedAt ? esc(new Date(k.lastUsedAt).toLocaleString()) : '—'}</div></td>
        <td>${k.active && hasPerm('keys:manage') ? `<button type="button" class="btn btn-sm" data-action="key-edit" data-id="${esc(k.id)}">${icon('i-edit', 'sm')}编辑</button> <button type="button" class="btn btn-sm" data-action="key-rotate" data-id="${esc(k.id)}">${icon('i-refresh', 'sm')}轮换</button> <button type="button" class="btn btn-sm btn-danger" data-action="key-revoke" data-id="${esc(k.id)}">${icon('i-trash', 'sm')}撤销</button>` : ''}</td>
      </tr>`;
    }).join('');
    const statsLine = `共 ${esc(stats.total || 0)} 个 Key：有效 ${esc(stats.active || 0)} / 已撤销 ${esc(stats.revoked || 0)} / 已过期 ${esc(stats.expired || 0)}`;
    const schedLine = !ts.enabled
      ? '忙闲时未启用（仅闲时模型当前不受限制）'
      : (ts.busy ? `当前为忙时（${ts.now}）：仅闲时可用模型返回 403 model_offpeak_only`
        : `当前为闲时（${ts.now}）：全时段与仅闲时模型均可用`);
    box.innerHTML = `
      <div class="banner" style="margin-bottom:10px">${icon('i-key', 'sm')}<div>推理接口 API Key 校验当前为 <strong>${req ? '已开启（/v1/* 必须携带网关签发的有效 Key）' : '未强制'}</strong>；网关 API Key 转发上游当前为 <strong>${fwd ? '已开启' : '已关闭（默认，避免密钥泄露到上游日志）'}</strong>。${esc(statsLine)}。<br><strong>${esc(schedLine)}</strong>。
        <div style="margin-top:8px;display:flex;gap:8px;flex-wrap:wrap">
          <button type="button" class="btn btn-sm" data-action="key-toggle-req" data-value="${req ? '0' : '1'}">${req ? '关闭强制 API Key 校验' : '开启强制 API Key 校验'}</button>
          <button type="button" class="btn btn-sm" data-action="key-toggle-fwd" data-value="${fwd ? '0' : '1'}">${fwd ? '关闭向 API Key 上游转发' : '开启向 API Key 上游转发（需上游要求透传）'}</button>
          ${hasPerm('config:write') ? `<button type="button" class="btn btn-sm" data-action="time-schedule-open">${icon('i-clock', 'sm')}配置忙闲时</button>` : ''}
        </div></div></div>
      ${expiring.length ? `<div class="banner" style="margin-bottom:10px">${icon('i-alert', 'sm')}<div>以下 API Key 将在 7 天内过期，请及时轮换或新建：<strong>${expiring.map((k) => esc(k.name) + '（' + esc(new Date(k.expiresAt).toLocaleString()) + '）').join('、')}</strong></div></div>` : ''}
      ${keys.length ? `<div class="table-wrap"><table class="table">
        <thead><tr><th>名称 / ID</th><th>Key 前缀</th><th>状态</th><th>范围 / 配额</th><th>使用统计</th><th>创建</th><th>过期 / 最近使用</th><th style="text-align:right">操作</th></tr></thead>
        <tbody>${rows}</tbody>
      </table></div>` : '<div class="empty"><div class="empty-title">还没有 API Key</div><div class="empty-desc">点击右上角「创建 API Key」生成调用密钥。</div></div>'}`;
  } catch (e) {
    box.innerHTML = `<div class="banner error">${icon('i-alert', 'sm')}<div>加载失败：${esc(e && e.message || e)}</div></div>`;
  }
}

function showNewKeyModal(res, title) {
  openModal({
    title: title || 'API Key 已创建',
    subtitle: '请立即复制保存，关闭后无法再次查看明文',
    submitText: '我已保存',
    body: `<div class="field"><label>API Key</label><textarea class="textarea mono" id="ak-secret" rows="3" readonly>${esc(res.key || '')}</textarea><p class="hint">使用方式：<code class="inline-code">Authorization: Bearer &lt;key&gt;</code> 或 <code class="inline-code">x-api-key: &lt;key&gt;</code>。</p></div>`,
    onSubmit: async () => { closeModal(true); state.tab = 'keys'; renderPage(); },
  });
}

function parseKeyRateLimitForm(form) {
  const fields = ['rpm', 'tpm', 'concurrency', 'dailyRequests', 'dailyTokens', 'monthlyRequests', 'monthlyTokens', 'budgetUsd', 'dailyBudgetUsd', 'monthlyBudgetUsd'];
  const out = {};
  let any = false;
  for (const key of fields) {
    const el = form.querySelector('#ak-rl-' + key);
    const raw = el ? el.value.trim() : '';
    if (raw === '') continue;
    const n = Number(raw);
    if (!Number.isFinite(n) || n < 0) throw new Error(`配额覆盖 ${key} 必须是非负数字（0 表示不限）`);
    out[key] = n;
    any = true;
  }
  return any ? out : undefined;
}

function openKeyCreateModal() {
  const body = `
    <div class="field" style="margin-bottom:12px">
      <label for="ak-name">名称 <span class="req">*</span></label>
      <input class="input" id="ak-name" placeholder="例如 业务系统 A / 开发测试" autocomplete="off">
    </div>
    <div class="field" style="margin-bottom:12px">
      <label for="ak-note">备注（可选）</label>
      <input class="input" id="ak-note" placeholder="用途说明" autocomplete="off">
    </div>
    <div class="form-grid" style="margin-bottom:12px">
      <div class="field">
        <label for="ak-team">团队 / 项目（可选）</label>
        <input class="input" id="ak-team" placeholder="例如 team-a / 项目名称" autocomplete="off">
        <p class="hint">用于账单导出分组与团队日/月预算（config.teams）。</p>
      </div>
      <div class="field">
        <label for="ak-expires">过期时间（可选）</label>
        <input class="input" id="ak-expires" type="datetime-local">
        <p class="hint">留空表示永不过期；建议为临时 Key 设置过期时间。</p>
      </div>
      <div class="field">
        <label for="ak-models">全时段可用模型（可选）</label>
        <input class="input" id="ak-models" placeholder="逗号分隔，如 model-a, model-b" autocomplete="off">
        <p class="hint">任何时段都可调用；留空规则见下方说明。</p>
      </div>
      <div class="field">
        <label for="ak-offpeak-models">仅闲时可用模型（可选）</label>
        <input class="input" id="ak-offpeak-models" placeholder="逗号分隔，如 model-c" autocomplete="off">
        <p class="hint">仅在闲时可用，忙时返回 403 model_offpeak_only。</p>
      </div>
      <p class="hint" style="grid-column:1/-1;margin:0">模型访问规则：两个列表都留空 = 全部模型全时段可用；填写了任一列表后，只允许「全时段模型」+「闲时模型」，其中闲时模型在忙时被拒绝。仅填写「仅闲时模型」时，表示该 Key 没有全时段模型。同一个模型不能同时出现在两个列表中。忙闲时在「调度设置 → 流量与限流 → 忙闲时设置」中定义。</p>
    </div>
    <details style="margin-bottom:12px">
      <summary style="cursor:pointer;font-weight:600">高级：每 Key 配额覆盖与上游凭据映射（可选）</summary>
      <div class="form-grid cols-3" style="margin-top:10px">
        <div class="field"><label for="ak-rl-rpm">RPM 覆盖</label><input class="input" id="ak-rl-rpm" type="number" min="0" placeholder="留空继承全局"></div>
        <div class="field"><label for="ak-rl-tpm">TPM 覆盖</label><input class="input" id="ak-rl-tpm" type="number" min="0" placeholder="留空继承全局"></div>
        <div class="field"><label for="ak-rl-concurrency">并发覆盖</label><input class="input" id="ak-rl-concurrency" type="number" min="0" placeholder="留空继承全局"></div>
        <div class="field"><label for="ak-rl-dailyRequests">日请求配额</label><input class="input" id="ak-rl-dailyRequests" type="number" min="0" placeholder="留空继承全局"></div>
        <div class="field"><label for="ak-rl-dailyTokens">日 Token 配额</label><input class="input" id="ak-rl-dailyTokens" type="number" min="0" placeholder="留空继承全局"></div>
        <div class="field"><label for="ak-rl-monthlyRequests">月请求配额</label><input class="input" id="ak-rl-monthlyRequests" type="number" min="0" placeholder="留空继承全局"></div>
        <div class="field"><label for="ak-rl-monthlyTokens">月 Token 配额</label><input class="input" id="ak-rl-monthlyTokens" type="number" min="0" placeholder="留空继承全局"></div>
        <div class="field"><label for="ak-rl-budgetUsd">累计预算（USD）</label><input class="input" id="ak-rl-budgetUsd" type="number" min="0" step="0.01" placeholder="留空 = 不限额"></div>
        <div class="field"><label for="ak-rl-dailyBudgetUsd">每日预算（USD）</label><input class="input" id="ak-rl-dailyBudgetUsd" type="number" min="0" step="0.01" placeholder="留空 = 不限额"></div>
        <div class="field"><label for="ak-rl-monthlyBudgetUsd">每月预算（USD）</label><input class="input" id="ak-rl-monthlyBudgetUsd" type="number" min="0" step="0.01" placeholder="留空 = 不限额"></div>
      </div>
      <p class="hint">覆盖值为 0 表示该 Key 不限此项；留空继承全局 rateLimit.*PerKey。配置覆盖后即使全局限流未开启也会对该 Key 生效。累计预算按模型 inputPricePer1M / outputPricePer1M 估算，用尽返回 429 budget_exceeded。</p>
      <div class="field" style="margin-top:10px">
        <label for="ak-upstream-creds">上游凭据映射（可选）</label>
        <textarea class="textarea mono" id="ak-upstream-creds" rows="3" placeholder="每行一个：上游ID=该租户的上游密钥&#10;例如：llm-01=sk-tenant-a-secret"></textarea>
        <p class="hint">按网关 Key 映射不同上游凭据（多租户场景），仅保存于服务端 api-keys.json，页面和 API 列表只显示上游 ID。</p>
      </div>
    </details>`;
  openModal({
    title: '创建 API Key',
    subtitle: '明文 Key 只会在创建成功后显示一次',
    body,
    submitText: '创建',
    onSubmit: async ({ form }) => {
      const name = form.querySelector('#ak-name').value.trim();
      if (!name) throw new Error('请填写名称');
      const payload = { name, note: form.querySelector('#ak-note').value.trim(), team: form.querySelector('#ak-team').value.trim() };
      const expRaw = form.querySelector('#ak-expires').value;
      if (expRaw) {
        const ms = new Date(expRaw).getTime();
        if (!Number.isFinite(ms) || ms <= Date.now()) throw new Error('过期时间必须晚于当前时间');
        payload.expiresAt = ms;
      }
      const models = form.querySelector('#ak-models').value.split(/[,，\n]/).map((x) => x.trim()).filter(Boolean);
      const offPeakModels = form.querySelector('#ak-offpeak-models').value.split(/[,，\n]/).map((x) => x.trim()).filter(Boolean);
      const overlap = models.find((m) => offPeakModels.includes(m));
      if (overlap) throw new Error(`模型「${overlap}」不能同时出现在全时段与闲时模型列表中`);
      if (models.length) payload.models = models;
      if (offPeakModels.length) payload.offPeakModels = offPeakModels;
      const rl = parseKeyRateLimitForm(form);
      if (rl) payload.rateLimit = rl;
      const credsRaw = form.querySelector('#ak-upstream-creds').value.trim();
      if (credsRaw) {
        const creds = {};
        for (const line of credsRaw.split(/\r?\n/)) {
          const t = line.trim();
          if (!t) continue;
          const idx = t.indexOf('=');
          if (idx <= 0) throw new Error('上游凭据映射格式应为 上游ID=密钥（每行一个）');
          creds[t.slice(0, idx).trim()] = t.slice(idx + 1).trim();
        }
        if (Object.keys(creds).length) payload.upstreamCredentials = creds;
      }
      const res = await api('/api/keys', { method: 'POST', body: payload, timeoutMs: 15000 });
      closeModal(true);
      showNewKeyModal(res, 'API Key 已创建');
    },
  });
}

function toLocalDatetimeInputValue(ms) {
  if (!ms) return '';
  const d = new Date(ms);
  if (Number.isNaN(d.getTime())) return '';
  const p2 = (n) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${p2(d.getMonth() + 1)}-${p2(d.getDate())}T${p2(d.getHours())}:${p2(d.getMinutes())}`;
}

async function openKeyEditModal(id) {
  if (!hasPerm('keys:manage')) { toast('需要 API Key 管理权限（keys:manage）', 'error'); return; }
  let k = (state.keys || []).find((x) => x.id === id);
  if (!k) {
    try {
      const res = await api('/api/keys');
      state.keys = res.keys || [];
      k = state.keys.find((x) => x.id === id);
    } catch (e) { handleActionError(e); return; }
  }
  if (!k) { toast('API Key 不存在，可能已被删除', 'error'); return; }
  const modelsText = (k.models || []).join(', ');
  const offPeakText = (k.offPeakModels || []).join(', ');
  const body = `
    <div class="form-grid" style="margin-bottom:12px">
      <div class="field">
        <label for="ke-name">名称 <span class="req">*</span></label>
        <input class="input" id="ke-name" value="${esc(k.name || '')}" autocomplete="off">
      </div>
      <div class="field">
        <label for="ke-team">团队 / 项目（可选）</label>
        <input class="input" id="ke-team" value="${esc(k.team || '')}" autocomplete="off">
      </div>
      <div class="field">
        <label for="ke-expires">过期时间（可选）</label>
        <input class="input" id="ke-expires" type="datetime-local" value="${esc(toLocalDatetimeInputValue(k.expiresAt))}">
      </div>
      <div class="field span-all">
        <label for="ke-note">备注（可选）</label>
        <input class="input" id="ke-note" value="${esc(k.note || '')}" autocomplete="off">
      </div>
      <div class="field">
        <label for="ke-models">全时段可用模型（可选）</label>
        <input class="input" id="ke-models" value="${esc(modelsText)}" placeholder="逗号分隔，如 model-a, model-b" autocomplete="off">
        <p class="hint">任何时段都可调用。</p>
      </div>
      <div class="field">
        <label for="ke-offpeak-models">仅闲时可用模型（可选）</label>
        <input class="input" id="ke-offpeak-models" value="${esc(offPeakText)}" placeholder="逗号分隔，如 model-c" autocomplete="off">
        <p class="hint">仅在闲时可用，忙时返回 403 model_offpeak_only。</p>
      </div>
      <p class="hint span-all" style="margin:0">两个列表都留空 = 全部模型全时段可用；填写了任一列表后只允许「全时段模型」+「闲时模型」；仅填写「仅闲时模型」表示没有全时段模型。同一个模型不能同时出现在两个列表中。配额覆盖、上游凭据映射与组织归属保持不变。</p>
    </div>`;
  openModal({
    title: '编辑 API Key',
    subtitle: `ID：${k.id}`,
    submitText: '保存',
    body,
    onSubmit: async ({ form }) => {
      const name = form.querySelector('#ke-name').value.trim();
      if (!name) throw new Error('请填写名称');
      const payload = {
        name,
        note: form.querySelector('#ke-note').value.trim(),
        team: form.querySelector('#ke-team').value.trim(),
        models: form.querySelector('#ke-models').value.split(/[,，\n]/).map((x) => x.trim()).filter(Boolean),
        offPeakModels: form.querySelector('#ke-offpeak-models').value.split(/[,，\n]/).map((x) => x.trim()).filter(Boolean),
      };
      const overlap = payload.models.find((m) => payload.offPeakModels.includes(m));
      if (overlap) throw new Error(`模型「${overlap}」不能同时出现在全时段与闲时模型列表中`);
      const expRaw = form.querySelector('#ke-expires').value;
      if (expRaw) {
        const ms = new Date(expRaw).getTime();
        if (!Number.isFinite(ms) || ms <= Date.now()) throw new Error('过期时间必须晚于当前时间');
        payload.expiresAt = ms;
      } else {
        payload.expiresAt = 0;
      }
      const res = await api('/api/keys/' + encodeURIComponent(k.id), { method: 'PUT', body: payload, timeoutMs: 15000 });
      closeModal(true);
      toast(res.message || 'API Key 已更新', 'success');
      await loadKeysPage();
    },
  });
}

async function revokeKey(id) {
  if (!id) return;
  const ok = await confirmDialog('撤销 API Key', `确定撤销 API Key <b>${esc(id)}</b> 吗？撤销后使用该 Key 的调用会立即被拒绝（返回 401）。`, { confirmText: '撤销', danger: true });
  if (!ok) return;
  try {
    await api(`/api/keys/${encodeURIComponent(id)}/revoke`, { method: 'POST', body: {} });
    toast('API Key 已撤销', 'success');
    void loadKeysPage();
  } catch (e) { handleActionError(e); }
}

async function updateKeySettings(payload) {
  try {
    await api('/api/keys/settings', { method: 'POST', body: payload });
    toast('API Key 设置已保存并热生效', 'success');
    void loadKeysPage();
  } catch (e) { handleActionError(e); }
}

async function rotateKey(id) {
  if (!id) return;
  const ok = await confirmDialog('轮换 API Key', `确定轮换 API Key <b>${esc(id)}</b> 吗？轮换后旧密钥立即失效，名称、模型范围、配额覆盖与使用统计会保留。`, { confirmText: '轮换', danger: true });
  if (!ok) return;
  try {
    const res = await api(`/api/keys/${encodeURIComponent(id)}/rotate`, { method: 'POST', body: {} });
    showNewKeyModal(res, 'API Key 已轮换');
  } catch (e) { handleActionError(e); }
}

async function exportBilling(format) {
  try {
    const f = format === 'json' ? 'json' : 'csv';
    const resp = await fetch(`/api/billing/export?format=${f}`, { headers: state.token ? { Authorization: 'Bearer ' + state.token } : {} });
    if (!resp.ok) throw new Error(`导出失败（HTTP ${resp.status}）`);
    const blob = await resp.blob();
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = `airu-billing.${f}`;
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  } catch (e) { handleActionError(e); }
}

async function verifyAuditChain() {
  try {
    const res = await api('/api/audit/verify');
    toast(res.ok ? `审计哈希链完整（已校验 ${res.verified || 0} 条）` : `审计哈希链异常：${res.message || ''}`, res.ok ? 'success' : 'error');
  } catch (e) { handleActionError(e); }
}

const AUDIT_ACTION_LABELS = {
  login: '登录', logout: '退出', change_password: '修改密码', config_update: '更新配置',
  api_key_create: '创建 API Key', api_key_update: '更新 API Key', api_key_revoke: '撤销 API Key', api_key_rotate: '轮换 API Key',
  datasource_test: '测试数据源', upstream_test: '测试上游', report_start: '开始记录报表',
  report_stop: '停止记录报表', report_history: '生成历史报表', report_delete: '删除报表',
  cluster_sync: '集群同步', mfa_setup: '配置 MFA', mfa_enable: '启用 MFA', mfa_disable: '关闭 MFA',
  session_revoke: '注销会话', session_revoke_others: '注销其他会话', tenant_config_update: '更新租户配置',
  user_invite: '创建用户邀请', user_invite_revoke: '撤销用户邀请', user_accept_invite: '接受用户邀请',
  model_discovery_refresh: '刷新模型自动发现', user_create: '创建用户', user_update: '更新用户', user_delete: '删除用户',
  cache_invalidate: '失效缓存', invoice_close: '结算发票', billing_reconcile: '账单对账', billing_sync: '同步账单',
};
const AUDIT_ACTION_LABELS_EN = {
  login: 'Login', logout: 'Logout', change_password: 'Password change', config_update: 'Config update',
  api_key_create: 'API key created', api_key_update: 'API key updated', api_key_revoke: 'API key revoked', api_key_rotate: 'API key rotated',
  datasource_test: 'Datasource test', upstream_test: 'Upstream test', report_start: 'Report start',
  report_stop: 'Report stop', report_history: 'History report', report_delete: 'Report deleted',
  cluster_sync: 'Cluster sync', mfa_setup: 'MFA setup', mfa_enable: 'MFA enabled', mfa_disable: 'MFA disabled',
  session_revoke: 'Session revoked', session_revoke_others: 'Other sessions revoked', tenant_config_update: 'Tenant config update',
  model_discovery_refresh: 'Model discovery refresh', user_create: 'User created', user_update: 'User updated', user_delete: 'User deleted',
  cache_invalidate: 'Cache invalidated', invoice_close: 'Invoice closed', billing_reconcile: 'Billing reconcile', billing_sync: 'Billing sync',
  user_invite: 'User invited', user_invite_revoke: 'Invite revoked', user_accept_invite: 'Invite accepted',
};
function auditActionLabel(action) {
  const map = state.lang === 'en' ? AUDIT_ACTION_LABELS_EN : AUDIT_ACTION_LABELS;
  return map[action] || action;
}

function auditPageHtml() {
  return `
    <div class="page-head">
      <div>
        <h1 class="page-title">审计日志</h1>
        <p class="page-desc">记录登录、改密、配置变更、API Key 签发/撤销等管理操作。日志持久化在数据目录的 <code class="inline-code">audit.jsonl</code>。</p>
      </div>
      ${hasPerm('audit:read') ? `<div class="page-actions"><input class="input mono" id="audit-org-filter" style="width:160px" placeholder="按组织过滤（如 acme）" autocomplete="off"><button type="button" class="btn" data-action="audit-verify">${icon('i-shield')}校验哈希链</button><button type="button" class="btn" data-action="audit-refresh">${icon('i-refresh')}刷新</button></div>` : ''}
    </div>
    ${hasPerm('audit:read') ? '' : '<div class="banner">' + icon('i-info', 'sm') + '<div>审计日志需要管理员或超级用户登录后查看。</div></div>'}
    <div id="audit-body" class="card"><div class="empty"><div class="empty-desc">加载中…</div></div></div>`;
}

async function loadAuditPage() {
  const box = byId('audit-body');
  if (!box) return;
  if (!hasPerm('audit:read')) {
    box.innerHTML = '<div class="empty"><div class="empty-title">需要登录后查看审计日志</div><div class="empty-desc">当前为访客只读模式。</div></div>';
    return;
  }
  try {
    const orgEl = byId('audit-org-filter');
    const org = orgEl ? orgEl.value.trim() : '';
    const res = await api('/api/audit?limit=200' + (org ? `&org=${encodeURIComponent(org)}` : ''));
    const entries = res.entries || [];
    const rows = entries.map((e) => `<tr>
      <td class="cell-sub mono">${esc(new Date(e.time).toLocaleString())}</td>
      <td>${esc(e.actor || '—')}${e.org ? `<div class="faint mono">${esc(e.org)}</div>` : ''}</td>
      <td>${esc(roleLabel(e.role || 'viewer'))}</td>
      <td class="mono cell-sub">${esc(e.ip || '—')}</td>
      <td>${esc(auditActionLabel(e.action))}</td>
      <td class="cell-sub">${esc(e.target || '—')}${e.detail ? `<div class="faint">${esc(e.detail)}</div>` : ''}</td>
      <td>${e.ok ? '<span class="pill good">成功</span>' : '<span class="pill critical">失败</span>'}</td>
    </tr>`).join('');
    box.innerHTML = entries.length
      ? `<div class="table-wrap"><table class="table"><thead><tr><th>时间</th><th>操作者</th><th>角色</th><th>IP</th><th>操作</th><th>对象 / 详情</th><th>结果</th></tr></thead><tbody>${rows}</tbody></table></div>`
      : '<div class="empty"><div class="empty-title">暂无审计记录</div><div class="empty-desc">管理员登录、修改配置或管理 API Key 后会出现在这里。</div></div>';
  } catch (e) {
    box.innerHTML = `<div class="banner error">${icon('i-alert', 'sm')}<div>加载失败：${esc(e && e.message || e)}</div></div>`;
  }
}



// ===========================================================================
// 用户管理（多本地用户 / 角色 / 细粒度权限 / 组织 / MFA）
// ===========================================================================

function usersPageHtml() {
  if (!hasPerm('users:manage')) {
    return `<div class="banner error">${icon('i-alert')}<div>用户管理需要超级用户权限（users:manage）。</div></div>`;
  }
  return `
    <div class="page-head">
      <div><h1 class="page-title">用户管理</h1><p class="page-desc">管理本地用户、角色、权限、组织归属与 MFA；本地账号可与 LDAP/OIDC 登录同时使用。</p></div>
      <div class="page-actions"><button type="button" class="btn" data-action="users-refresh">${icon('i-refresh', 'sm')}刷新</button><button type="button" class="btn" data-action="user-invite">${icon('i-upload', 'sm')}邀请用户</button><button type="button" class="btn btn-primary" data-action="user-new">${icon('i-plus')}新增用户</button></div>
    </div>
    <section class="card" style="margin-bottom:12px"><div class="table-wrap"><table class="table"><thead><tr><th>用户名</th><th>角色</th><th>组织</th><th>权限</th><th>MFA</th><th>状态</th><th>操作</th></tr></thead><tbody id="users-tbody"><tr><td colspan="7" class="faint">加载中…</td></tr></tbody></table></div></section>
    <section class="card">
      <div class="settings-card-head" style="padding:12px 14px 0"><h2 class="settings-card-title">${icon('i-key', 'sm')}待接受邀请</h2></div>
      <div class="table-wrap"><table class="table"><thead><tr><th>邀请 ID</th><th>角色</th><th>组织</th><th>权限</th><th>创建人</th><th>过期时间</th><th>操作</th></tr></thead><tbody id="invites-tbody"><tr><td colspan="7" class="faint">加载中…</td></tr></tbody></table></div>
    </section>`;
}

async function loadUsersPage() {
  if (!hasPerm('users:manage')) return;
  try {
    const res = await api('/api/users');
    state.users = res.users || [];
    renderUsersTable();
    void loadInvitesList();
  } catch (e) {
    handleActionError(e);
  }
}

async function loadInvitesList() {
  const tb = document.getElementById('invites-tbody');
  if (!tb) return;
  try {
    const res = await api('/api/users/invites');
    state.invites = res.invites || [];
    renderInvitesTable();
  } catch (e) {
    if (e && e.code === 'UNAUTHORIZED') { handleUnauthorized(); return; }
    tb.innerHTML = `<tr><td colspan="7" class="faint">加载失败：${esc((e && e.message) || e)}</td></tr>`;
  }
}

function renderInvitesTable() {
  const tb = document.getElementById('invites-tbody');
  if (!tb) return;
  const list = state.invites || [];
  if (!list.length) { tb.innerHTML = '<tr><td colspan="7" class="faint">暂无待接受邀请</td></tr>'; return; }
  tb.innerHTML = list.map((iv) => {
    const perms = (iv.permissions || []).length ? (iv.permissions || []).map((p) => `<code class="inline-code">${esc(p)}</code>`).join(' ') : '<span class="faint">角色默认</span>';
    return `<tr>
      <td class="mono">${esc(iv.id)}</td>
      <td>${esc(iv.roleLabel || roleLabel(iv.role))} <span class="faint mono">${esc(iv.role)}</span></td>
      <td>${iv.org ? esc(iv.org) : '<span class="faint">—</span>'}</td>
      <td>${perms}</td>
      <td>${esc(iv.createdBy || '—')}</td>
      <td class="cell-sub">${iv.expiresAt ? esc(fmtDateTime(iv.expiresAt)) : '—'}</td>
      <td><button type="button" class="btn btn-sm btn-danger" data-action="invite-revoke" data-id="${esc(iv.id)}">撤销</button></td>
    </tr>`;
  }).join('');
}

function openInviteModal() {
  if (!hasPerm('users:manage')) { toast('需要用户管理权限（users:manage）', 'error'); return; }
  const roles = ['viewer', 'admin', 'org_admin', 'superuser'];
  const allPerms = ['config:read', 'config:write', 'keys:manage', 'audit:read', 'billing:read', 'reports:manage', 'users:manage', 'super:manage', 'cache:manage', 'tenant:manage'];
  openModal({
    title: '邀请用户',
    subtitle: '生成一次性邀请链接；被邀请人打开链接后设置用户名与密码即可加入（链接仅显示一次）',
    submitText: '生成邀请链接',
    body: `<div class="form-grid">
      <div class="field"><label for="inv-role">角色</label><select class="input" id="inv-role">${roles.map((r) => `<option value="${r}">${esc(roleLabel(r))} (${r})</option>`).join('')}</select></div>
      <div class="field"><label for="inv-org">组织（org_admin 必填）</label><input class="input mono" id="inv-org" placeholder="例如 acme" autocomplete="off"></div>
      <div class="field"><label for="inv-ttl">有效期（小时，1-720）</label><input class="input mono" id="inv-ttl" type="number" min="1" max="720" value="72"></div>
      <div class="field span-all"><label for="inv-perms">额外权限（逗号分隔，可选）</label><input class="input mono" id="inv-perms" placeholder="${esc(allPerms.join(', '))}" autocomplete="off"></div>
    </div>`,
    onSubmit: async ({ form }) => {
      const role = form.querySelector('#inv-role').value;
      const org = form.querySelector('#inv-org').value.trim();
      const ttlHours = Number(form.querySelector('#inv-ttl').value || '72');
      if (!Number.isFinite(ttlHours) || ttlHours < 1 || ttlHours > 720) throw new Error('有效期必须是 1-720 小时');
      const permissions = form.querySelector('#inv-perms').value.split(/[,，\n]/).map((x) => x.trim()).filter(Boolean);
      const res = await api('/api/users/invites', { method: 'POST', body: { role, org, permissions, ttlHours } });
      closeModal(true);
      showInviteCreatedModal(res.invite, res.token);
      await loadUsersPage();
    },
  });
}

function showInviteCreatedModal(invite, token) {
  const link = `${location.origin}/?invite=${encodeURIComponent(token)}`;
  openModal({
    title: '邀请链接已生成',
    subtitle: '请复制并发送给被邀请人；关闭后无法再次查看该链接',
    hideSubmit: true,
    cancelText: '我已保存',
    body: `<div class="field">
      <label for="invite-link">邀请链接</label>
      <textarea class="textarea mono" id="invite-link" rows="3" readonly>${esc(link)}</textarea>
      <p class="hint">角色：<strong>${esc((invite && (invite.roleLabel || invite.role)) || '')}</strong>${invite && invite.org ? ` · 组织：<strong>${esc(invite.org)}</strong>` : ''} · 过期时间：${esc(invite && invite.expiresAt ? fmtDateTime(invite.expiresAt) : '—')}</p>
    </div>
    <div class="page-actions">
      <button type="button" class="btn btn-primary" data-action="copy-text" data-target="invite-link">${icon('i-key', 'sm')}复制链接</button>
    </div>`,
  });
}

async function revokeInvite(id) {
  const ok = await confirmDialog('撤销邀请', '确定撤销该邀请链接吗？撤销后链接立即失效。', { confirmText: '撤销邀请' });
  if (!ok) return;
  try {
    await api('/api/users/invites/' + encodeURIComponent(id), { method: 'DELETE' });
    toast('邀请已撤销', 'success');
    await loadInvitesList();
  } catch (e) { handleActionError(e); }
}

function maybeOpenInviteFromURL() {
  if (state.invitePrompted) return;
  let token = '';
  try { token = new URLSearchParams(location.search).get('invite') || ''; } catch { /* ignore */ }
  if (!token) return;
  state.invitePrompted = true;
  openAcceptInviteModal(token);
}

async function openAcceptInviteModal(token) {
  let info = null;
  try {
    const res = await api('/api/auth/invite?token=' + encodeURIComponent(token), { auth: false });
    info = res.invite || null;
  } catch (e) {
    openModal({
      title: '邀请链接无效',
      hideSubmit: true,
      cancelText: '关闭',
      body: `<div class="banner error">${icon('i-alert', 'sm')}<div>${esc((e && e.message) || '邀请链接无效或已过期')}</div></div>`,
    });
    return;
  }
  const iv = info || {};
  openModal({
    title: '接受邀请',
    subtitle: `角色：${iv.roleLabel || iv.role || ''}${iv.org ? ' · 组织：' + iv.org : ''}`,
    submitText: '创建账号并登录',
    body: `<div class="banner" style="margin-bottom:12px">${icon('i-info', 'sm')}<div>你被邀请加入 Airu，请设置用户名与密码完成账号创建。${iv.expiresAt ? ` 邀请有效期至 ${esc(fmtDateTime(iv.expiresAt))}。` : ''}</div></div>
      <div class="form-grid">
        <div class="field"><label for="inv-acc-username">用户名</label><input class="input mono" id="inv-acc-username" autocomplete="username" placeholder="your-name"></div>
        <div class="field"><label for="inv-acc-password">密码</label><input class="input" id="inv-acc-password" type="password" autocomplete="new-password" placeholder="8-128 位，含大小写/数字/特殊字符"></div>
        <div class="field"><label for="inv-acc-password2">确认密码</label><input class="input" id="inv-acc-password2" type="password" autocomplete="new-password"></div>
      </div>`,
    onSubmit: async ({ form }) => {
      const username = form.querySelector('#inv-acc-username').value.trim();
      const password = form.querySelector('#inv-acc-password').value;
      const password2 = form.querySelector('#inv-acc-password2').value;
      if (!username) throw new Error('请填写用户名');
      if (!password) throw new Error('请填写密码');
      if (password !== password2) throw new Error('两次输入的密码不一致');
      await api('/api/auth/accept-invite', { method: 'POST', body: { token, username, password }, auth: false });
      const login = await api('/api/auth/login', { method: 'POST', body: { username, password }, auth: false });
      state.token = login.token;
      storageSet('gw-auth-token', login.token);
      closeModal(true);
      try {
        const url = new URL(location.href);
        url.searchParams.delete('invite');
        history.replaceState(null, '', url.pathname + url.search + url.hash);
      } catch { /* ignore */ }
      await boot();
      toast(`账号已创建并登录：${login.username}`, 'success');
    },
  });
}

function renderUsersTable() {
  const tb = document.getElementById('users-tbody');
  if (!tb) return;
  if (!state.users.length) { tb.innerHTML = '<tr><td colspan="7" class="faint">暂无用户</td></tr>'; return; }
  tb.innerHTML = state.users.map((u) => {
    const perms = (u.permissions || []).length ? (u.permissions || []).map((p) => `<code class="inline-code">${esc(p)}</code>`).join(' ') : '<span class="faint">角色默认</span>';
    const actions = [];
    if (!u.builtin) actions.push(`<button type="button" class="btn btn-sm" data-action="user-edit" data-username="${esc(u.username)}">编辑</button>`);
    if (u.mfaEnabled) actions.push(`<button type="button" class="btn btn-sm" data-action="user-reset-mfa" data-username="${esc(u.username)}">重置 MFA</button>`);
    if (!u.builtin) actions.push(`<button type="button" class="btn btn-sm btn-danger" data-action="user-delete" data-username="${esc(u.username)}">删除</button>`);
    return `<tr>
      <td><span class="mono">${esc(u.username)}</span>${u.builtin ? ' <span class="pill neutral">内置</span>' : ''}</td>
      <td>${esc(u.roleLabel || roleLabel(u.role))} <span class="faint mono">${esc(u.role)}</span></td>
      <td>${u.org ? esc(u.org) : '<span class="faint">—</span>'}</td>
      <td>${perms}</td>
      <td>${u.mfaEnabled ? '<span class="pill good">已启用</span>' : '<span class="faint">未启用</span>'}</td>
      <td>${u.disabled ? '<span class="pill critical">已禁用</span>' : '<span class="pill good">正常</span>'}</td>
      <td><div class="table-actions">${actions.join(' ') || '<span class="faint">—</span>'}</div></td>
    </tr>`;
  }).join('');
}

function openUserModal(username) {
  const editing = username != null;
  const existing = editing ? state.users.find((u) => u.username === username) : null;
  const u = existing || { username: '', role: 'viewer', org: '', permissions: [], disabled: false };
  const roles = ['viewer', 'admin', 'org_admin', 'superuser'];
  const allPerms = ['config:read', 'config:write', 'keys:manage', 'audit:read', 'billing:read', 'reports:manage', 'users:manage', 'super:manage', 'cache:manage'];
  openModal({
    title: editing ? `编辑用户 ${u.username}` : '新增本地用户',
    subtitle: 'org_admin 为租户管理员（绑定组织，只能管理本组织 API Key/账单，不能改全局配置）',
    body: `<div class="form-grid">
      <div class="field"><label for="usr-name">用户名</label><input class="input mono" id="usr-name" value="${esc(u.username)}" ${editing ? 'disabled' : ''}></div>
      <div class="field"><label for="usr-password">${editing ? '新密码（留空不改）' : '初始密码'}</label><input class="input" id="usr-password" type="password" autocomplete="new-password" placeholder="需包含大小写字母、数字、特殊字符，8-128 位"></div>
      <div class="field"><label for="usr-role">角色</label><select class="input" id="usr-role">${roles.map((r) => `<option value="${r}" ${u.role === r ? 'selected' : ''}>${esc(roleLabel(r))} (${r})</option>`).join('')}</select></div>
      <div class="field"><label for="usr-org">组织（可选）</label><input class="input mono" id="usr-org" value="${esc(u.org || '')}" placeholder="如 acme；org_admin 必填"></div>
      <div class="field span-all"><label for="usr-perms">额外权限（逗号分隔，可选）</label><input class="input mono" id="usr-perms" value="${esc((u.permissions || []).join(', '))}" placeholder="${esc(allPerms.join(', '))}"></div>
      <div class="field span-all"><label class="check"><input type="checkbox" id="usr-disabled" ${u.disabled ? 'checked' : ''}><span>禁用该用户（立即失效并注销会话）</span></label></div>
    </div>`,
    onSubmit: async ({ form }) => {
      const name = form.querySelector('#usr-name').value.trim();
      const password = form.querySelector('#usr-password').value;
      const role = form.querySelector('#usr-role').value;
      const org = form.querySelector('#usr-org').value.trim();
      const perms = form.querySelector('#usr-perms').value.split(/[,，\n]/).map((x) => x.trim()).filter(Boolean);
      const disabled = form.querySelector('#usr-disabled').checked;
      const body = { username: name, role, org, permissions: perms, disabled };
      if (password) body.password = password;
      if (editing) await api('/api/users/' + encodeURIComponent(username), { method: 'PUT', body });
      else await api('/api/users', { method: 'POST', body });
      closeModal(true);
      toast(editing ? '用户已更新' : '用户已创建', 'success');
      await loadUsersPage();
    },
  });
}

async function deleteUser(username) {
  const ok = await confirmDialog('删除用户', `确定删除本地用户「<b>${esc(username)}</b>」吗？`, { confirmText: '删除用户' });
  if (!ok) return;
  try {
    await api('/api/users/' + encodeURIComponent(username), { method: 'DELETE' });
    toast('用户已删除', 'success');
    await loadUsersPage();
  } catch (e) { handleActionError(e); }
}

async function resetUserMFA(username) {
  try {
    await api('/api/users/' + encodeURIComponent(username) + '/mfa/reset', { method: 'POST', body: {} });
    toast('已重置该用户的 MFA', 'success');
    await loadUsersPage();
  } catch (e) { handleActionError(e); }
}
