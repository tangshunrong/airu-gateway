/* ===== web/js/config.js ===== */
/* 配置中心：模型路由 / 服务实例 / 数据源 / 调度设置 的页面渲染、弹窗表单与保存逻辑 */

function saveConfig(nextConfig, successMsg) {
  return api('/api/config', { method: 'PUT', body: { config: nextConfig }, timeoutMs: 15000 }).then((res) => {
    state.config = res.config;
    state.revision = res.revision || state.revision + 1;
    state.lastHotReload = { revision: res.revision != null ? res.revision : state.revision, at: Date.now() };
    const rev = res.revision != null ? `r${res.revision}` : `r${state.revision}`;
    const base = successMsg || res.message || '配置已保存';
    const hotMsg = /热生效/.test(base) ? base : `${base}，已热生效`;
    toast(`${hotMsg}（配置版本 ${rev}，无需重启）`, 'success');
    updateTopStatus();
    void refreshOverview();
    return res;
  });
}

function overviewUpstream(id) {
  const ov = state.overview;
  if (!ov) return null;
  return (ov.upstreams || []).find((u) => u.id === id) || null;
}

function livePill(statusInfo) {
  if (!statusInfo) return '<span class="pill neutral">未采集</span>';
  const meta = STATUS_META[statusInfo.status] || STATUS_META.local;
  return `<span class="pill ${meta.tone}">${icon(statusIcon(statusInfo.status), 'sm')}${esc(statusInfo.statusText || meta.label)}</span>`;
}

// ===========================================================================
// 模型路由
// ===========================================================================

function modelsPageHtml() {
  const cfg = state.config;
  const models = cfg.models || [];
  const ups = cfg.upstreams || [];
  const upName = (id) => { const u = ups.find((x) => x.id === id); return u ? u.name : id; };
  const ovModels = new Map(((state.overview && state.overview.models) || []).map((m) => [m.name, m]));
  const rows = models.map((m) => {
    const live = ovModels.get(m.name);
    const routes = (m.upstreams || []).map((id) => {
      const info = overviewUpstream(id);
      const disabled = info ? !info.enabled : false;
      const tone = info ? statusTone(info.status) : 'neutral';
      const u = ups.find((x) => x.id === id);
      return `<span class="route-item" title="${esc(u ? u.baseUrl : '实例不存在')}"><span class="dot tone-${tone}"></span><span class="chip ${disabled ? 'tag-disabled' : ''}">${esc(upName(id))}</span></span>`;
    }).join('');
    const listenerPorts = ((state.overview && state.overview.listeners) || [])
      .filter((l) => !l.adminOnly && (l.models.length === 0 || l.models.includes(m.name)))
      .map((l) => `:${l.actualPort || l.port}`);
    const portsHtml = listenerPorts.length
      ? listenerPorts.map((p) => `<span class="chip mono">${esc(p)}</span>`).join(' ')
      : '<span class="faint">未开放</span>';
    return `<tr>
      <td>
        <div class="cell-main mono">${esc(m.name)}</div>
        ${(m.aliases && m.aliases.length) ? `<div class="cell-sub">别名：<span class="mono">${esc(m.aliases.join(', '))}</span></div>` : ''}
        ${(Number(m.inputPricePer1M) > 0 || Number(m.outputPricePer1M) > 0) ? `<div class="cell-sub" title="输入 / 输出单价（USD / 1M tokens）">价格：输入 $${esc(String(m.inputPricePer1M || 0))} · 输出 $${esc(String(m.outputPricePer1M || 0))} / 1M</div>` : ''}
        ${m.upstreamModel ? `<div class="cell-sub">上游模型名：<span class="mono">${esc(m.upstreamModel)}</span></div>` : ''}
        ${(m.upstreamModels && Object.keys(m.upstreamModels).length) ? `<div class="cell-sub">按实例模型名：<span class="mono">${esc(Object.entries(m.upstreamModels).map(([k, v]) => `${k} → ${v}`).join(', '))}</span></div>` : ''}
        ${(m.weightedRouting && m.weightedRouting.enabled) ? `<div class="cell-sub">加权分配：<span class="mono">${esc((m.upstreams || []).map((id) => `${upName(id)} ${Number((m.weightedRouting.weights || {})[id]) || 0}`).join(' · '))}</span></div>` : ''}
        ${(m.tokenSchedule && (((m.tokenSchedule.allDayTokens || []).length) || ((m.tokenSchedule.offPeakTokens || []).length))) ? `<div class="cell-sub">${esc(uiT('全时段 Token'))}${state.lang === 'zh' ? '：' : ': '}<span class="mono">${esc((m.tokenSchedule.allDayTokens || []).join(', ') || '—')}</span> · ${esc(uiT('仅闲时 Token'))}${state.lang === 'zh' ? '：' : ': '}<span class="mono">${esc((m.tokenSchedule.offPeakTokens || []).join(', ') || '—')}</span></div>` : ''}
        <div class="cell-sub">排队上限：${m.maxQueue != null ? `<span class="mono">${esc(String(m.maxQueue))}</span>（每实例${Number(m.maxQueue) === 0 ? '，不排队' : ''}）` : '<span class="faint">沿用全局</span>'}</div>
        ${m.note ? `<div class="cell-sub">${esc(m.note)}</div>` : ''}
      </td>
      <td>${m.enabled ? '<span class="pill good">启用</span>' : '<span class="pill neutral">停用</span>'}</td>
      <td><div style="display:flex;gap:4px;flex-wrap:wrap">${portsHtml}</div></td>
      <td><div style="display:flex;gap:6px;flex-wrap:wrap">${routes || '<span class="faint">未关联实例</span>'}</div></td>
      <td class="num">${live ? esc(fmtInt(live.activeRequests)) : '—'}</td>
      <td class="num">${live ? esc(fmtInt(live.requests1m)) : '—'}</td>
      <td class="num">${live ? esc(fmtMs(live.avgTtftMs1m)) : '—'}</td>
      <td>${canEdit() ? `<div class="table-actions">
        <button type="button" class="btn btn-sm" data-action="model-edit" data-id="${esc(m.name)}">${icon('i-edit', 'sm')}编辑</button>
        <button type="button" class="btn btn-sm btn-danger" data-action="model-delete" data-id="${esc(m.name)}">${icon('i-trash', 'sm')}删除</button>
      </div>` : '<span class="faint">只读</span>'}</td>
    </tr>`;
  }).join('');
  const body = models.length
    ? `<div class="panel"><div class="table-wrap"><table class="table">
        <thead><tr><th>模型名称</th><th>状态</th><th>调用端口</th><th>候选服务实例（按负载分自动分流）</th><th class="num">当前并发</th><th class="num">近 1 分钟</th><th class="num">平均首字</th><th style="text-align:right">操作</th></tr></thead>
        <tbody>${rows}</tbody>
      </table></div></div>`
    : `<div class="card"><div class="empty">
        <div class="empty-title">还没有模型路由</div>
        <div class="empty-desc">模型路由把客户端请求里的 <code class="inline-code">model</code> 名称，映射到一个或多个服务实例 URL。先添加服务实例，再在这里勾选候选实例即可。</div>
        <div class="empty-actions">
          ${canEdit() ? `${ups.length ? '' : `<button type="button" class="btn" data-action="goto-tab" data-tab="upstreams">${icon('i-server')}先添加服务实例</button>`}
          <button type="button" class="btn btn-primary" data-action="model-new">${icon('i-plus')}新增模型路由</button>` : '<span class="faint">当前为访客只读模式，登录管理员后可编辑模型路由</span>'}
        </div>
      </div></div>`;
  return `
    <div class="page-head">
      <div>
        <h1 class="page-title">模型路由</h1>
        <p class="page-desc">${state.lang === 'zh'
        ? `客户端调用 <code class="inline-code">/v1/chat/completions</code> 时按请求体中的 <code class="inline-code">model</code> 字段匹配这里配置的模型，再在候选服务实例之间做智能分流。也支持 Anthropic 兼容的 <code class="inline-code">/v1/messages</code>（自动转换为 OpenAI 格式发往所选实例，供 Claude SDK / Claude Code 使用）。`
        : `Requests to <code class="inline-code">/v1/chat/completions</code> are matched against the configured model by the request body <code class="inline-code">model</code> field and balanced across candidate upstreams. Anthropic-compatible <code class="inline-code">/v1/messages</code> is also supported (translated to OpenAI format for the selected upstream, for Claude SDK / Claude Code).`}</p>
      </div>
      ${canEdit() ? `<div class="page-actions">
        ${(state.config.modelDiscovery || {}).enabled ? `<button type="button" class="btn" data-action="models-discover">${icon('i-refresh', 'sm')}立即探知模型</button>` : ''}
        <button type="button" class="btn btn-primary" data-action="model-new">${icon('i-plus')}新增模型</button>
      </div>` : ''}
    </div>
    <div class="banner">${icon('i-info')}<div>
      <b>共享服务实例：</b> 多个模型可以共用同一个服务实例（例如 vLLM 通过 <code>--served-model-name</code> 暴露多个模型名，或同一 host:port 下的不同路径）。
      <b>独立服务实例：</b> 每个模型只选择自己的实例；如需改写上游模型名，请填写「上游模型名」。
      <b>独立调用端口：</b> 在「调度设置 → 模型监听端口」为不同模型分配端口。
    </div></div>
    ${body}`;
}

function openModelModal(originalName) {
  const editing = originalName != null;
  const existing = editing ? (state.config.models || []).find((m) => m.name === originalName) : null;
  if (editing && !existing) { toast('模型不存在，可能已被删除', 'error'); return; }
  const model = existing ? clone(existing) : { name: '', enabled: true, upstreams: [], upstreamModel: '', upstreamModels: {}, aliases: [], fallbackModels: [], defaultParams: {}, overrideParams: {}, removeParams: [], routeRules: [], inputPricePer1M: 0, outputPricePer1M: 0, note: '' };
  const ups = state.config.upstreams || [];
  const syncUpstreamModelRows = (form) => {
    const wrap = form.querySelector('#md-upstreamModels');
    if (!wrap) return;
    const prev = {};
    form.querySelectorAll('.md-um-input').forEach((inp) => { prev[inp.dataset.upstream] = inp.value; });
    const saved = model.upstreamModels || {};
    const selected = Array.from(form.querySelectorAll('input[name="upstreams"]:checked')).map((el) => el.value);
    if (!selected.length) {
      wrap.innerHTML = '<div class="faint">先勾选候选服务实例后，可为每个实例填写不同的上游模型名</div>';
      return;
    }
    wrap.innerHTML = selected.map((id) => {
      const u = ups.find((x) => x.id === id) || { name: id };
      const val = prev[id] !== undefined ? prev[id] : (saved[id] || '');
      return `<div style="display:flex;gap:8px;align-items:center;margin-bottom:6px">
        <span class="mono" style="min-width:150px">${esc(u.name)} <span class="faint">${esc(id)}</span></span>
        <input class="input mono md-um-input" data-upstream="${esc(id)}" value="${esc(val)}" placeholder="留空 = 使用统一上游模型名" autocomplete="off">
      </div>`;
    }).join('');
  };
  const syncWeightedRows = (form) => {
    const wrap = form.querySelector('#md-weightedWeights');
    if (!wrap) return;
    const prev = {};
    wrap.querySelectorAll('.md-w-input').forEach((inp) => { prev[inp.dataset.upstream] = inp.value; });
    const saved = (model.weightedRouting && model.weightedRouting.weights) || {};
    const selected = Array.from(form.querySelectorAll('input[name="upstreams"]:checked')).map((el) => el.value);
    if (!selected.length) {
      wrap.innerHTML = '<div class="faint">先勾选候选服务实例后，为每个实例填写权重</div>';
      return;
    }
    wrap.innerHTML = selected.map((id) => {
      const u = ups.find((x) => x.id === id) || { name: id };
      const val = prev[id] !== undefined ? prev[id] : (saved[id] != null ? String(saved[id]) : '1');
      return `<div style="display:flex;gap:8px;align-items:center;margin-bottom:6px">
        <span class="mono" style="min-width:150px">${esc(u.name)} <span class="faint">${esc(id)}</span></span>
        <input class="input mono md-w-input" data-upstream="${esc(id)}" type="number" min="1" max="1000000" step="1" value="${esc(val)}" placeholder="权重（正整数）" autocomplete="off">
      </div>`;
    }).join('');
  };
  const syncRoutingSubsets = (form) => {
    const selected = Array.from(form.querySelectorAll('input[name="upstreams"]:checked')).map((el) => el.value);
    const renderGroup = (sel, groupName, savedList) => {
      const box = form.querySelector(sel);
      if (!box) return;
      const prev = {};
      box.querySelectorAll('input[type="checkbox"]').forEach((el) => { prev[el.value] = el.checked; });
      const saved = new Set(savedList || []);
      box.innerHTML = selected.length
        ? selected.map((id) => {
            const u = ups.find((x) => x.id === id) || { name: id };
            const checked = prev[id] !== undefined ? prev[id] : saved.has(id);
            return `<label class="check" style="margin-right:10px"><input type="checkbox" name="${groupName}" value="${esc(id)}" ${checked ? 'checked' : ''}><span class="mono">${esc(u.name || id)}</span></label>`;
          }).join('')
        : '<span class="faint">先勾选候选服务实例</span>';
    };
    renderGroup('#md-costSimple', 'costSimple', (model.costRouting && model.costRouting.simpleUpstreams) || []);
    renderGroup('#md-costComplex', 'costComplex', (model.costRouting && model.costRouting.complexUpstreams) || []);
    renderGroup('#md-canaryUpstreams', 'canaryUpstreams', (model.canary && model.canary.upstreams) || []);
    syncWeightedRows(form);
  };
  const cards = ups.length ? ups.map((u) => {
    const checked = model.upstreams.includes(u.id);
    const live = overviewUpstream(u.id);
    return `<label class="check-card">
      <input type="checkbox" name="upstreams" value="${esc(u.id)}" ${checked ? 'checked' : ''}>
      <div>
        <div class="cc-name">${esc(u.name)} ${u.enabled ? '' : '<span class="pill neutral" style="padding:1px 6px;font-size:11px">已停用</span>'} ${live ? `<span class="pill ${statusTone(live.status)}" style="padding:1px 6px;font-size:11px">${esc(live.statusText)}</span>` : ''}</div>
        <div class="cc-sub mono">${esc(u.baseUrl)}</div>
      </div>
    </label>`;
  }).join('') : `<div class="empty" style="grid-column:1/-1;padding:18px">
      <div class="empty-desc">还没有服务实例。请先到「服务实例」添加模型 URL 与 NPU 数据关联。</div>
      <button type="button" class="btn btn-sm" data-action="goto-tab" data-tab="upstreams">${icon('i-server', 'sm')}去添加服务实例</button>
    </div>`;

  const body = `
    <div class="form-grid">
      <div class="field">
        <label for="md-name">模型名称 <span class="req">*</span></label>
        <input class="input mono" id="md-name" value="${esc(model.name)}" placeholder="例如 llama-3-8b" autocomplete="off">
        <p class="hint">客户端请求体中的 <code>model</code> 字段，也是 <code>/v1/models</code> 返回的名称。</p>
      </div>
      <div class="field">
        <label for="md-upstreamModel">上游模型名（可选）</label>
        <input class="input mono" id="md-upstreamModel" value="${esc(model.upstreamModel || '')}" placeholder="留空 = 使用本路由模型名称">
        <p class="hint">需要把转发给上游的 <code>model</code> 字段改成别的名字时填写（所有未单独覆盖的实例生效）；留空时使用本路由模型名称（客户端用别名调用时会改写为路由模型名）。</p>
      </div>
      <div class="field">
        <label for="md-aliases">模型别名（可选）</label>
        <input class="input mono" id="md-aliases" value="${esc((model.aliases || []).join(', '))}" placeholder="逗号分隔，例如 gpt-4o, chat-default" autocomplete="off">
        <p class="hint">客户端可用别名调用，网关解析到本模型并按本模型统计/计费；别名在全部模型名与别名中必须唯一。</p>
      </div>
      <div class="field">
        <label for="md-inputPrice">输入单价（USD / 1M tokens，可选）</label>
        <input class="input mono" id="md-inputPrice" type="number" min="0" step="0.0001" value="${model.inputPricePer1M ? esc(String(model.inputPricePer1M)) : ''}" placeholder="0 = 未配置">
        <p class="hint">用于 API Key 花费统计与预算控制（按输入 Token 估算）。</p>
      </div>
      <div class="field">
        <label for="md-outputPrice">输出单价（USD / 1M tokens，可选）</label>
        <input class="input mono" id="md-outputPrice" type="number" min="0" step="0.0001" value="${model.outputPricePer1M ? esc(String(model.outputPricePer1M)) : ''}" placeholder="0 = 未配置">
        <p class="hint">用于 API Key 花费统计与预算控制。</p>
      </div>
      <div class="field">
        <label for="md-maxQueue">排队上限（可选）</label>
        <input class="input mono" id="md-maxQueue" type="number" min="0" max="100000" step="1" value="${model.maxQueue != null ? esc(String(model.maxQueue)) : ''}" placeholder="留空 = 沿用全局 maxQueue">
        <p class="hint">该模型在<strong>单个实例</strong>动态连接池中的最大排队数：<code>0</code> = 不排队（并发已满立即返回 503），留空 = 沿用「调度设置 → 动态连接池」的全局最大排队数。开启「按机器维度」时此值同样按每台机器填写，实际 = 值 × 实例机器数；普通/VIP/低优先级队列分别计数。</p>
      </div>
      <div class="field">
        <label for="md-fallbackModels">降级模型链（可选）</label>
        <input class="input mono" id="md-fallbackModels" value="${esc((model.fallbackModels || []).join(', '))}" placeholder="逗号分隔，如 backup-model, backup2" autocomplete="off">
        <p class="hint">主模型全部候选失败（首字节前）时按顺序切换的模型名；需已在模型路由中配置，禁止循环。</p>
      </div>
      <div class="field">
        <label for="md-removeParams">移除请求字段（可选）</label>
        <input class="input mono" id="md-removeParams" value="${esc((model.removeParams || []).join(', '))}" placeholder="逗号分隔，如 logprobs, stream_options">
        <p class="hint">转发前从请求 JSON 顶层移除的字段（不能包含 model / stream）。</p>
      </div>
      <div class="field span-all">
        <details>
          <summary style="cursor:pointer;font-weight:600">高级：请求参数默认值/强制覆盖（JSON）与按 Header/租户路由规则</summary>
          <div class="form-grid" style="margin-top:10px">
            <div class="field">
              <label for="md-defaultParams">默认参数 defaultParams（JSON 对象）</label>
              <textarea class="textarea mono" id="md-defaultParams" rows="3" placeholder='{"temperature":0.2,"max_tokens":1024}'>${esc(JSON.stringify(model.defaultParams || {}, null, 2).replace(/^\{\}$/, ''))}</textarea>
              <p class="hint">请求中不存在该字段时补充，不覆盖客户端显式值。</p>
            </div>
            <div class="field">
              <label for="md-overrideParams">强制覆盖 overrideParams（JSON 对象）</label>
              <textarea class="textarea mono" id="md-overrideParams" rows="3" placeholder='{"max_tokens":512}'>${esc(JSON.stringify(model.overrideParams || {}, null, 2).replace(/^\{\}$/, ''))}</textarea>
              <p class="hint">总是覆盖客户端同名字段（可用于强制上限）。不能覆盖 model / stream。</p>
            </div>
            <div class="field span-all">
              <label for="md-routeRules">路由规则 routeRules（JSON 数组）</label>
              <textarea class="textarea mono" id="md-routeRules" rows="3" placeholder='[{"header":"x-tenant","value":"gold","upstreams":["u1"]}]'>${esc(Array.isArray(model.routeRules) && model.routeRules.length ? JSON.stringify(model.routeRules, null, 2) : '')}</textarea>
              <p class="hint">首条匹配规则把候选实例限制为 upstreams 子集；支持 header/value、apiKeyName、apiKeyId、team 条件组合（AND）。</p>
            </div>
          </div>
        </details>
      </div>
      <div class="field">
        <label for="md-maxConcurrency">最大并发（可选）</label>
        <input class="input mono" id="md-maxConcurrency" type="number" min="0" max="100000" step="1" value="${model.maxConcurrency != null ? esc(String(model.maxConcurrency)) : ''}" placeholder="留空 = 不限">
        <p class="hint">该模型在整个网关内的最大在途请求数（跨全部上游）；达到上限返回 429 <code>model_concurrency_exceeded</code>。</p>
      </div>
      <div class="field">
        <label for="md-requestTimeout">请求总超时（ms，可选）</label>
        <input class="input mono" id="md-requestTimeout" type="number" min="0" max="3600000" step="100" value="${model.requestTimeoutMs != null ? esc(String(model.requestTimeoutMs)) : ''}" placeholder="0 / 留空 = 不限">
        <p class="hint">覆盖整个请求（排队 + 上游重试 + 流式输出）；超时返回 504 <code>model_timeout</code>。</p>
      </div>
      <div class="field">
        <label for="md-idleTimeout">上游空闲超时（ms，可选）</label>
        <input class="input mono" id="md-idleTimeout" type="number" min="0" max="3600000" step="1000" value="${model.idleTimeoutMs != null ? esc(String(model.idleTimeoutMs)) : ''}" placeholder="0 / 留空 = 沿用全局">
        <p class="hint">覆盖 <code>proxy.upstreamIdleTimeoutMs</code>：上游多久没有响应字节即判超时。</p>
      </div>
      <div class="field span-all">
        <details open>
          <summary style="cursor:pointer;font-weight:600">租户、区域、缓存 TTL、加权分配、成本路由与金丝雀（可选）</summary>
          <div class="form-grid" style="margin-top:10px">
            <div class="field">
              <label for="md-org">所属组织 org（可选）</label>
              <input class="input mono" id="md-org" value="${esc(model.org || '')}" placeholder="留空 = 全局模型；填写后仅该组织租户可见可路由" autocomplete="off">
              <p class="hint">需与「组织与租户限流」中的组织名一致；组织模型只能引用本组织或全局上游。</p>
            </div>
            <div class="field">
              <label for="md-regions">跨区域故障切换顺序 regions（可选）</label>
              <input class="input mono" id="md-regions" value="${esc((model.regions || []).join(', '))}" placeholder="逗号分隔，例如 east, west" autocomplete="off">
              <p class="hint">按顺序匹配服务实例的 region 字段分层；未列出的区域排在最后。</p>
            </div>
            <div class="field">
              <label for="md-cacheTtl">模型缓存 TTL（毫秒，可选）</label>
              <input class="input mono" id="md-cacheTtl" type="number" min="0" max="86400000" step="100" value="${model.cacheTtlMs ? esc(String(model.cacheTtlMs)) : ''}" placeholder="0 / 留空 = 沿用全局 cache.ttlMs">
              <p class="hint">开启响应缓存时覆盖该模型的缓存过期时间（100-86400000 ms）。</p>
            </div>
            <div class="field">
              <label for="md-tokenAllDay">全时段可用 Token（可选，API Key ID 或名称）</label>
              <input class="input mono" id="md-tokenAllDay" value="${esc(((model.tokenSchedule && model.tokenSchedule.allDayTokens) || []).join(', '))}" placeholder="逗号分隔，如 key-id 或 生产调度" autocomplete="off">
              <p class="hint">Token 指网关签发的 API Key，可用 Key ID 或名称匹配。填写任一 Token 列表后启用模型级时段限制：仅列出的 Token 可访问本模型；两个列表都留空 = 所有 Token 全时段可用。</p>
            </div>
            <div class="field">
              <label for="md-tokenOffPeak">仅闲时可用 Token（可选，API Key ID 或名称）</label>
              <input class="input mono" id="md-tokenOffPeak" value="${esc(((model.tokenSchedule && model.tokenSchedule.offPeakTokens) || []).join(', '))}" placeholder="逗号分隔，如 batch-key" autocomplete="off">
              <p class="hint">仅在全局「忙闲时」判定为闲时可调用，忙时返回 403 model_offpeak_only；同一 Token 不能同时出现在两个列表。未列入任一列表的 Token（含匿名请求）无法访问该模型。</p>
            </div>
            <div class="field span-all">
              <label class="check"><input type="checkbox" id="md-costEnabled" ${model.costRouting && model.costRouting.enabled ? 'checked' : ''}><span>启用语义/复杂度成本路由 costRouting</span></label>
              <div class="form-grid" style="margin-top:8px">
                <div class="field">
                  <label for="md-costMaxTokens">简单请求 Prompt Token 阈值</label>
                  <input class="input mono" id="md-costMaxTokens" type="number" min="1" max="10000000" step="1" value="${model.costRouting && model.costRouting.simpleMaxPromptTokens ? esc(String(model.costRouting.simpleMaxPromptTokens)) : '512'}" placeholder="512">
                  <p class="hint">估算 prompt tokens 超过阈值、包含图片/工具调用或命中复杂关键词时走复杂上游，否则走简单上游。</p>
                </div>
                <div class="field">
                  <label for="md-costKeywords">复杂关键词（逗号分隔）</label>
                  <input class="input mono" id="md-costKeywords" value="${esc(((model.costRouting && model.costRouting.complexKeywords) || []).join(', '))}" placeholder="例如 证明, 代码重构, 数学推理" autocomplete="off">
                </div>
                <div class="field span-all">
                  <span class="field-label">简单请求上游（留空 = 其他上游）</span>
                  <div id="md-costSimple" class="listener-model-list"></div>
                </div>
                <div class="field span-all">
                  <span class="field-label">复杂请求上游（留空 = 非简单上游）</span>
                  <div id="md-costComplex" class="listener-model-list"></div>
                </div>
              </div>
            </div>
            <div class="field span-all">
              <label class="check"><input type="checkbox" id="md-canaryEnabled" ${model.canary && model.canary.enabled ? 'checked' : ''}><span>启用金丝雀分流 canary</span></label>
              <div class="form-grid" style="margin-top:8px">
                <div class="field">
                  <label for="md-canaryPercent">金丝雀比例（%）</label>
                  <input class="input mono" id="md-canaryPercent" type="number" min="0" max="100" step="0.1" value="${model.canary && model.canary.percent != null ? esc(String(model.canary.percent)) : '10'}">
                </div>
                <div class="field">
                  <label for="md-canarySticky">粘性键 stickyBy</label>
                  <select class="select" id="md-canarySticky">
                    ${[['user', 'user（按用户/租户粘性，默认）'], ['request', 'request（按请求随机）'], ['api_key', 'api_key（按 API Key）'], ['team', 'team（按团队）'], ['org', 'org（按组织）'], ['client_ip', 'client_ip（按客户端 IP）'], ['header', 'header（按请求头）']].map(([v, l]) => `<option value="${v}" ${((model.canary && model.canary.stickyBy) || 'user') === v ? 'selected' : ''}>${esc(l)}</option>`).join('')}
                  </select>
                </div>
                <div class="field">
                  <label for="md-canaryHeader">粘性 Header 名（stickyBy=header 时必填）</label>
                  <input class="input mono" id="md-canaryHeader" value="${esc((model.canary && model.canary.header) || '')}" placeholder="例如 x-tenant-id" autocomplete="off">
                </div>
                <div class="field span-all">
                  <span class="field-label">金丝雀上游子集（至少勾选一个）</span>
                  <div id="md-canaryUpstreams" class="listener-model-list"></div>
                </div>
              </div>
            </div>
            <div class="field span-all">
              <label class="check"><input type="checkbox" id="md-weightedEnabled" ${model.weightedRouting && model.weightedRouting.enabled ? 'checked' : ''}><span>启用严格加权流量分配 weightedRouting</span></label>
              <div class="form-grid" style="margin-top:8px">
                <div class="field span-all">
                  <span class="field-label">实例权重（正整数；必须为所有候选实例填写）</span>
                  <div id="md-weightedWeights" class="listener-model-list"></div>
                  <p class="hint">按平滑加权轮询严格按比例分配请求（如 70 / 30，每 100 个请求精确 70/30 且交替平滑发送），忽略负载分、会话亲和与前缀缓存；仍遵循 routeRules / canary / costRouting 的候选子集，冷却中的实例会暂时跳过并在可用实例间按剩余权重重新归一化，失败时仍会重试其他候选。</p>
                </div>
              </div>
            </div>
          </div>
        </details>
      </div>
      <div class="field span-all">
        <label for="md-note">备注（可选）</label>
        <input class="input" id="md-note" value="${esc(model.note || '')}" placeholder="例如：主对话模型">
        <label class="check" style="margin-top:4px"><input type="checkbox" id="md-enabled" ${model.enabled ? 'checked' : ''}><span>启用该模型路由</span></label>
      </div>
      <div class="field span-all">
        <span class="field-label">候选服务实例 <span class="req">*</span>（可多选）</span>
        <div class="check-card-grid">${cards}</div>
        <p class="hint">勾选 1 个实例即固定转发；勾选多个实例时按实时负载分自动分流，每个请求只发往其中一个实例。</p>
      </div>
      <div class="field span-all">
        <span class="field-label">按实例覆盖上游模型名（可选）</span>
        <div id="md-upstreamModels"></div>
        <p class="hint">同一模型路由关联多个实例且各实例提供的模型名不同时填写：转发到该实例时把请求体 <code>model</code> 改为填写的名称；留空则使用上方「上游模型名」，上方也留空时使用本路由模型名称。优先级：实例覆盖 &gt; 上游模型名 &gt; 路由模型名称。</p>
      </div>
    </div>`;

  openModal({
    title: editing ? '编辑模型路由' : '新增模型路由',
    subtitle: '把模型名映射到一个或多个服务实例 URL',
    body,
    size: 'modal-lg',
    onSubmit: async ({ form }) => {
      const name = form.querySelector('#md-name').value.trim();
      const upstreamModel = form.querySelector('#md-upstreamModel').value.trim();
      const note = form.querySelector('#md-note').value.trim();
      const aliasesRaw = form.querySelector('#md-aliases').value.trim();
      const aliases = aliasesRaw ? aliasesRaw.split(/[,，\n]/).map((x) => x.trim()).filter((x) => x && x !== name) : [];
      const inputPriceRaw = form.querySelector('#md-inputPrice').value.trim();
      const outputPriceRaw = form.querySelector('#md-outputPrice').value.trim();
      const maxQueueRaw = form.querySelector('#md-maxQueue').value.trim();
      const fallbackModelsRaw = form.querySelector('#md-fallbackModels').value.trim();
      const fallbackModels = fallbackModelsRaw ? Array.from(new Set(fallbackModelsRaw.split(/[,，\n]/).map((x) => x.trim()).filter((x) => x && x !== name))) : [];
      const removeParamsRaw = form.querySelector('#md-removeParams').value.trim();
      const removeParams = removeParamsRaw ? Array.from(new Set(removeParamsRaw.split(/[,，\n]/).map((x) => x.trim()).filter(Boolean))) : [];
      const parseJsonField = (sel, label, kind) => {
        const raw = form.querySelector(sel).value.trim();
        if (!raw) return null;
        let val;
        try { val = JSON.parse(raw); } catch (e) { throw new Error(`${label} 不是有效 JSON：${e.message}`); }
        if (kind === 'object' && (typeof val !== 'object' || val === null || Array.isArray(val))) throw new Error(`${label} 必须是 JSON 对象`);
        if (kind === 'array' && !Array.isArray(val)) throw new Error(`${label} 必须是 JSON 数组`);
        return val;
      };
      const defaultParams = parseJsonField('#md-defaultParams', '默认参数', 'object');
      const overrideParams = parseJsonField('#md-overrideParams', '强制覆盖参数', 'object');
      const routeRules = parseJsonField('#md-routeRules', '路由规则', 'array');
      const maxConcRaw = form.querySelector('#md-maxConcurrency').value.trim();
      const reqTimeoutRaw = form.querySelector('#md-requestTimeout').value.trim();
      const idleTimeoutRaw = form.querySelector('#md-idleTimeout').value.trim();
      const enabled = form.querySelector('#md-enabled').checked;
      const upstreams = Array.from(form.querySelectorAll('input[name="upstreams"]:checked')).map((el) => el.value);
      const upstreamModels = {};
      form.querySelectorAll('.md-um-input').forEach((inp) => {
        const id = inp.dataset.upstream;
        const val = inp.value.trim();
        if (id && val) upstreamModels[id] = val;
      });
      if (!name) throw new Error('请填写模型名称');
      if (!upstreams.length) throw new Error('请至少勾选一个候选服务实例');
      const next = clone(state.config);
      const obj = { name, enabled, upstreams, upstreamModel, note };
      if (Object.keys(upstreamModels).length) obj.upstreamModels = upstreamModels;
      if (aliases.length) obj.aliases = Array.from(new Set(aliases));
      if (fallbackModels.length) obj.fallbackModels = fallbackModels;
      if (removeParams.length) obj.removeParams = removeParams;
      if (defaultParams && Object.keys(defaultParams).length) obj.defaultParams = defaultParams;
      if (overrideParams && Object.keys(overrideParams).length) obj.overrideParams = overrideParams;
      if (routeRules && routeRules.length) obj.routeRules = routeRules;
      if (inputPriceRaw !== '') {
        const p = Number(inputPriceRaw);
        if (!Number.isFinite(p) || p < 0) throw new Error('输入单价必须是非负数字');
        obj.inputPricePer1M = p;
      }
      if (outputPriceRaw !== '') {
        const p = Number(outputPriceRaw);
        if (!Number.isFinite(p) || p < 0) throw new Error('输出单价必须是非负数字');
        obj.outputPricePer1M = p;
      }
      if (maxQueueRaw !== '') {
        const maxQueue = Number(maxQueueRaw);
        if (!Number.isInteger(maxQueue) || maxQueue < 0 || maxQueue > 100000) throw new Error('排队上限必须是 0-100000 的整数');
        obj.maxQueue = maxQueue;
      }
      if (maxConcRaw !== '') {
        const mc = Number(maxConcRaw);
        if (!Number.isInteger(mc) || mc < 0 || mc > 100000) throw new Error('最大并发必须是 0-100000 的整数（0=不限）');
        obj.maxConcurrency = mc;
      }
      if (reqTimeoutRaw !== '') {
        const rt = Number(reqTimeoutRaw);
        if (!Number.isInteger(rt) || rt < 0 || rt > 3600000) throw new Error('请求总超时必须是 0-3600000 的整数（0=不限）');
        obj.requestTimeoutMs = rt;
      }
      if (idleTimeoutRaw !== '') {
        const it = Number(idleTimeoutRaw);
        if (!Number.isInteger(it) || it < 0 || it > 3600000 || (it > 0 && it < 1000)) throw new Error('上游空闲超时必须为 0（沿用全局）或 1000-3600000 的整数');
        obj.idleTimeoutMs = it;
      }
      const orgVal = form.querySelector('#md-org').value.trim();
      if (orgVal) obj.org = orgVal; else delete obj.org;
      const regionsRaw = form.querySelector('#md-regions').value.trim();
      const regions = regionsRaw ? Array.from(new Set(regionsRaw.split(/[,，\s]+/).map((x) => x.trim()).filter(Boolean))) : [];
      if (regions.length) obj.regions = regions; else delete obj.regions;
      const cacheTtlRaw = form.querySelector('#md-cacheTtl').value.trim();
      if (cacheTtlRaw !== '') {
        const ct = Number(cacheTtlRaw);
        if (!Number.isInteger(ct) || ct < 0 || ct > 86400000 || (ct > 0 && ct < 100)) throw new Error('模型缓存 TTL 必须为 0 或 100-86400000 的整数毫秒');
        if (ct > 0) obj.cacheTtlMs = ct; else delete obj.cacheTtlMs;
      }
      if (form.querySelector('#md-costEnabled').checked) {
        const maxTok = Number(form.querySelector('#md-costMaxTokens').value.trim() || '512');
        if (!Number.isInteger(maxTok) || maxTok < 1 || maxTok > 10000000) throw new Error('成本路由 Prompt Token 阈值必须是 1-10000000 的整数');
        const kws = Array.from(new Set(form.querySelector('#md-costKeywords').value.split(/[,，\n]/).map((x) => x.trim()).filter(Boolean)));
        const simpleUps = Array.from(form.querySelectorAll('input[name="costSimple"]:checked')).map((el) => el.value);
        const complexUps = Array.from(form.querySelectorAll('input[name="costComplex"]:checked')).map((el) => el.value);
        obj.costRouting = { enabled: true, simpleMaxPromptTokens: maxTok, complexKeywords: kws, simpleUpstreams: simpleUps, complexUpstreams: complexUps };
      }
      if (form.querySelector('#md-canaryEnabled').checked) {
        const pct = Number(form.querySelector('#md-canaryPercent').value.trim());
        if (!Number.isFinite(pct) || pct < 0 || pct > 100) throw new Error('金丝雀比例必须在 0-100 之间');
        const stickyBy = form.querySelector('#md-canarySticky').value || 'user';
        const header = form.querySelector('#md-canaryHeader').value.trim();
        if (stickyBy === 'header' && !header) throw new Error('金丝雀粘性键为 header 时必须填写 Header 名');
        const canaryUps = Array.from(form.querySelectorAll('input[name="canaryUpstreams"]:checked')).map((el) => el.value);
        if (!canaryUps.length) throw new Error('启用金丝雀时必须至少勾选一个金丝雀上游');
        obj.canary = { enabled: true, percent: pct, upstreams: canaryUps, stickyBy, header };
      }
      const tokenAllDayRaw = form.querySelector('#md-tokenAllDay').value.trim();
      const tokenOffPeakRaw = form.querySelector('#md-tokenOffPeak').value.trim();
      const tokenAllDay = tokenAllDayRaw ? Array.from(new Set(tokenAllDayRaw.split(/[,，\n]/).map((x) => x.trim()).filter(Boolean))) : [];
      const tokenOffPeak = tokenOffPeakRaw ? Array.from(new Set(tokenOffPeakRaw.split(/[,，\n]/).map((x) => x.trim()).filter(Boolean))) : [];
      const tokenOverlap = tokenAllDay.find((t) => tokenOffPeak.includes(t));
      if (tokenOverlap) throw new Error(`Token「${tokenOverlap}」不能同时出现在全时段与闲时 Token 列表中`);
      if (tokenAllDay.length || tokenOffPeak.length) {
        obj.tokenSchedule = { allDayTokens: tokenAllDay, offPeakTokens: tokenOffPeak };
      }
      if (form.querySelector('#md-weightedEnabled').checked) {
        const weights = {};
        let total = 0;
        form.querySelectorAll('.md-w-input').forEach((inp) => {
          const id = inp.dataset.upstream;
          if (!id) return;
          const w = Number(String(inp.value || '').trim());
          if (!Number.isInteger(w) || w < 1 || w > 1000000) throw new Error(`实例 ${id} 的权重必须是 1-1000000 的整数`);
          weights[id] = w;
          total += w;
        });
        for (const id of upstreams) {
          if (!weights[id]) throw new Error(`启用加权流量分配时必须为所有候选实例填写权重（缺少 ${id}）`);
        }
        if (!(total > 0)) throw new Error('加权流量分配至少需要一个正权重');
        obj.weightedRouting = { enabled: true, weights };
      }
      if (editing) {
        const idx = (next.models || []).findIndex((m) => m.name === originalName);
        if (idx === -1) throw new Error('模型已不存在，请刷新页面');
        next.models[idx] = obj;
      } else {
        next.models = next.models || [];
        next.models.push(obj);
      }
      await saveConfig(next, editing ? `模型「${name}」已更新` : `模型「${name}」已创建`);
      closeModal(true);
      renderPage();
    },
    onMount: ({ form }) => {
      syncUpstreamModelRows(form);
      syncRoutingSubsets(form);
      form.querySelectorAll('input[name="upstreams"]').forEach((cb) => cb.addEventListener('change', () => { syncUpstreamModelRows(form); syncRoutingSubsets(form); }));
    },
  });
}

async function deleteModel(name) {
  const ok = await confirmDialog('删除模型路由', `确定删除模型「<b>${esc(name)}</b>」吗？删除后客户端再请求该模型会收到 404，配置立即热生效。`, { confirmText: '删除模型' });
  if (!ok) return;
  try {
    const next = clone(state.config);
    next.models = (next.models || []).filter((m) => m.name !== name);
    // 同步从监听端口的开放模型列表中移除，避免引用不存在的模型
    next.listeners = (next.listeners || []).map((l) => ({ ...l, models: (l.models || []).filter((x) => x !== name) }));
    await saveConfig(next, `模型「${name}」已删除`);
    state.settingsDraft = null;
    renderPage();
  } catch (e) { handleActionError(e); }
}

// ===========================================================================
// 服务实例与 NPU 数据关联
// ===========================================================================

function vllmModeLabel(mode) {
  if (mode === 'auto') return 'auto · 直连优先，普罗兜底';
  if (mode === 'direct') return 'direct · 仅直连 /metrics';
  if (mode === 'prom') return 'prom · 仅普罗米修斯';
  if (mode === 'off') return 'off · 关闭';
  return mode || '—';
}

function upstreamsPageHtml() {
  const cfg = state.config;
  const ups = cfg.upstreams || [];
  const dss = cfg.datasources || [];
  const dsName = (id) => { const d = dss.find((x) => x.id === id); return d ? d.name : ''; };
  const rows = ups.map((u) => {
    const m = u.monitor || {};
    const usedBy = (cfg.models || []).filter((mm) => mm.upstreams.includes(u.id)).map((mm) => mm.name);
    const live = overviewUpstream(u.id);
    const npuText = m.npuEnabled
      ? `<div>${icon('i-database', 'sm')} ${esc(dsName(m.npuSourceId) || m.npuSourceId || '未选择数据源')}</div>
         <div class="cell-sub">target <span class="mono">${esc(m.npuTarget || '—')}</span>${m.npuChips ? ` · ${esc(uiT('卡号'))} <span class="mono">${esc(m.npuChips)}</span>` : ` · ${esc(uiT('全部卡'))}`}</div>`
      : '<span class="faint">未关联 NPU</span>';
    const vllmText = `<div>${esc(vllmModeLabel(m.vllmMode))}</div>` +
      `<div class="cell-sub">匹配：${m.vllmMatchMode === 'model' ? '按模型名（内置写死查询）' : '按 instance（数据源模板）'}</div>` +
      (m.vllmSourceId ? `<div class="cell-sub">普罗源：${esc(dsName(m.vllmSourceId) || m.vllmSourceId)}</div>` : '') +
      (m.vllmTarget ? `<div class="cell-sub">target <span class="mono">${esc(m.vllmTarget)}</span></div>` : '') +
      (m.metricsUrl ? `<div class="cell-sub">metrics：<span class="mono">${esc(m.metricsUrl)}</span></div>` : '');
    return `<tr>
      <td>
        <div class="cell-main">${esc(u.name)}</div>
        <div class="cell-sub">${u.enabled ? '<span class="pill good" style="padding:1px 6px;font-size:11px">启用</span>' : '<span class="pill neutral" style="padding:1px 6px;font-size:11px">停用</span>'} <span class="faint mono">权重 ×${esc(fmtNum(u.weight, 1))}</span></div>
        ${(u.org || u.region || Number(u.latencySloMs) > 0) ? `<div class="cell-sub">${u.org ? `组织 <span class="mono">${esc(u.org)}</span>` : ''}${u.org && u.region ? ' · ' : ''}${u.region ? `区域 <span class="mono">${esc(u.region)}</span>` : ''}${(u.org || u.region) && Number(u.latencySloMs) > 0 ? ' · ' : ''}${Number(u.latencySloMs) > 0 ? `SLO ${esc(String(u.latencySloMs))}ms` : ''}</div>` : ''}
      </td>
      <td><div class="mono" style="font-size:12.5px;word-break:break-all">${esc(u.baseUrl)}</div>${u.apiKey ? '<div class="cell-sub">已配置上游 API Key</div>' : ''}</td>
      <td>${usedBy.length ? usedBy.map((n) => `<span class="chip mono">${esc(n)}</span>`).join(' ') : '<span class="faint">未被模型引用</span>'}</td>
      <td style="font-size:12.5px">${npuText}</td>
      <td style="font-size:12.5px">${vllmText}</td>
      <td>${live ? `<div>${livePill(live)}</div><div class="cell-sub">负载分 ${live.score != null ? esc(fmtScore(live.score)) : '—'}</div>` : '<span class="pill neutral">未采集</span>'}</td>
      <td>${canEdit() ? `<div class="table-actions">
        <button type="button" class="btn btn-sm" data-action="upstream-edit" data-id="${esc(u.id)}">${icon('i-edit', 'sm')}编辑</button>
        <button type="button" class="btn btn-sm btn-danger" data-action="upstream-delete" data-id="${esc(u.id)}">${icon('i-trash', 'sm')}删除</button>
      </div>` : '<span class="faint">只读</span>'}</td>
    </tr>`;
  }).join('');
  const body = ups.length
    ? `<div class="panel"><div class="table-wrap"><table class="table">
        <thead><tr><th>实例</th><th>基础 URL</th><th>被哪些模型引用</th><th>NPU 数据关联</th><th>vLLM 引擎指标</th><th>实时状态</th><th style="text-align:right">操作</th></tr></thead>
        <tbody>${rows}</tbody>
      </table></div></div>`
    : `<div class="card"><div class="empty">
        <div class="empty-title">还没有服务实例</div>
        <div class="empty-desc">服务实例是一个 vLLM / OpenAI 兼容服务的访问地址（例如 <code class="inline-code">http://10.0.1.11:8000</code>）。在这里配置 URL，并可选关联加速卡数据源、实例标识与卡号。</div>
        <div class="empty-actions">${canEdit() ? `<button type="button" class="btn btn-primary" data-action="upstream-new">${icon('i-plus')}新增服务实例</button>` : '<span class="faint">当前为访客只读模式，登录管理员后可编辑服务实例</span>'}</div>
      </div></div>`;
  return `
    <div class="page-head">
      <div>
        <h1 class="page-title">服务实例</h1>
        <p class="page-desc">配置上游服务 URL 与可选的加速卡指标。网关会读取 <code class="inline-code">{URL}/metrics</code> 获取 vLLM 指标，并通过 Prometheus 查询加速卡利用率、HBM 显存与温度。</p>
      </div>
      ${canEdit() ? `<div class="page-actions">
        <button type="button" class="btn btn-primary" data-action="upstream-new">${icon('i-plus')}新增服务实例</button>
      </div>` : ''}
    </div>
    <div class="banner">${icon('i-info')}<div>同一个 URL 可被多个模型复用（在「模型路由」中勾选）；一个模型也可以关联多个实例 URL 实现负载均衡。加速卡关联里的「NPU 实例标识 target」要与 Prometheus 查询模板中的 <code>{target}</code>对应。</div></div>
    ${body}`;
}

function openUpstreamModal(id) {
  const editing = id != null;
  const existing = editing ? (state.config.upstreams || []).find((u) => u.id === id) : null;
  if (editing && !existing) { toast('服务实例不存在，可能已被删除', 'error'); return; }
  const up = existing ? clone(existing) : {
    id: genId('up'), name: '', baseUrl: '', apiKey: '', enabled: true, weight: 1,
    monitor: { npuEnabled: false, npuSourceId: '', npuTarget: '', npuChips: '', vllmMode: 'off', vllmMatchMode: 'instance', vllmSourceId: '', vllmTarget: '', metricsUrl: '' },
  };
  up.monitor = Object.assign({
    npuEnabled: false, npuSourceId: '', npuTarget: '', npuChips: '',
    vllmMode: 'off', vllmMatchMode: 'instance', vllmSourceId: '', vllmTarget: '', metricsUrl: '',
  }, up.monitor || {});
  const m = up.monitor;
  const dss = state.config.datasources || [];
  const dsOptions = (selected, emptyLabel) => `<option value="">${esc(emptyLabel)}</option>` +
    dss.map((d) => `<option value="${esc(d.id)}" ${d.id === selected ? 'selected' : ''}>${esc(d.name)}${d.chipLabel ? '' : '（节点级）'}</option>`).join('');
  const npuDsHint = dss.length
    ? '选择在「数据源」中配置好的普罗米修斯数据源；其 NPU 查询模板里用 <code>{target}</code> 与 <code>{chips}</code> 引用这里的标识与卡号。'
    : '还没有数据源。请先到「数据源」添加普罗米修斯数据源，再回来关联 NPU。';
  const modeOptions = [['auto', 'auto（直连 /metrics 优先，失败回退普罗）'], ['direct', 'direct（仅直连 /metrics）'], ['prom', 'prom（仅普罗米修斯查询）'], ['off', 'off（关闭 vLLM 引擎指标）']]
    .map(([v, label]) => `<option value="${v}" ${m.vllmMode === v ? 'selected' : ''}>${esc(label)}</option>`).join('');

  const body = `
    <div class="form-section">
      <div class="form-section-head"><h3 class="form-section-title">${icon('i-server', 'sm')}基础信息</h3></div>
      <div class="form-grid">
        <div class="field">
          <label for="up-name">实例名称 <span class="req">*</span></label>
          <input class="input" id="up-name" value="${esc(up.name)}" placeholder="例如 GPU-Node-01" autocomplete="off">
        </div>
        <div class="field">
          <label for="up-baseUrl">基础 URL <span class="req">*</span></label>
          <input class="input mono" id="up-baseUrl" value="${esc(up.baseUrl)}" placeholder="http://10.0.1.11:8000" autocomplete="off">
          <p class="hint">写到 <code>http://host:8000</code> 或 <code>http://host:8000/v1</code> 均可；请求 <code>/v1/chat/completions</code> 会自动拼接，<code>/metrics</code> 从根路径推导。</p>
        </div>
        <div class="field">
          <label for="up-apiKey">上游 API Key（可选）</label>
          <input class="input mono" id="up-apiKey" type="password" value="${esc(up.apiKey || '')}" placeholder="留空 = 透传客户端的 Authorization" autocomplete="new-password">
          <p class="hint">填写后转发时使用 <code>Authorization: Bearer &lt;API Key&gt;</code> 覆盖客户端请求头。</p>
        </div>
        <div class="field">
          <label for="up-weight">调度权重</label>
          <div class="unit-input"><input class="input" id="up-weight" type="number" min="0.1" max="10" step="0.1" value="${esc(up.weight)}"><span class="unit">0.1 ~ 10</span></div>
          <p class="hint">默认 1。权重越大，负载分被除得越小，越容易被优先选中；用于给性能更强的实例多分流量。</p>
        </div>
        <div class="field">
          <label for="up-machineCount">机器数（可选）</label>
          <div class="unit-input"><input class="input mono" id="up-machineCount" type="number" min="0" max="1000" step="1" value="${up.machineCount != null && Number(up.machineCount) > 0 ? esc(String(up.machineCount)) : ''}" placeholder="留空 = 自动按 NPU 目标数"><span class="unit">台</span></div>
          <p class="hint">该服务实例背后的物理机器数；用于「按机器维度」动态连接池（每实例并发/排队上限 = 单机值 × 机器数，例如单机 30 并发：8 台=240、4 台=120）。留空或 0 = 自动按下方 NPU 实例标识（target）去重主机数计算；无 NPU 关联时按 1 台。</p>
        </div>
        <div class="field">
          <label for="up-org">所属组织 org（可选）</label>
          <input class="input mono" id="up-org" value="${esc(up.org || '')}" placeholder="留空 = 全局共享实例" autocomplete="off">
          <p class="hint">填写后仅该组织租户的模型/Key 可使用；模型路由归属组织需与之一致。</p>
        </div>
        <div class="field">
          <label for="up-region">区域标签 region（可选）</label>
          <input class="input mono" id="up-region" value="${esc(up.region || '')}" placeholder="例如 east / west / zone-a" autocomplete="off">
          <p class="hint">配合模型路由的 regions 顺序实现跨区域故障切换分层。</p>
        </div>
        <div class="field">
          <label for="up-latencySlo">延迟目标 SLO（毫秒，可选）</label>
          <input class="input mono" id="up-latencySlo" type="number" min="0" max="3600000" step="50" value="${Number(up.latencySloMs) > 0 ? esc(String(up.latencySloMs)) : ''}" placeholder="0 / 留空 = 不启用">
          <p class="hint">用于调度设置中的延迟 SLO 自动权重/惩罚（0-3600000 ms）。</p>
        </div>
        <div class="field span-all">
          <label class="check"><input type="checkbox" id="up-enabled" ${up.enabled ? 'checked' : ''}><span>启用该实例（停用后不参与调度，也不采集指标）</span></label>
        </div>
      </div>
    </div>

    <div class="form-section">
      <div class="form-section-head">
        <h3 class="form-section-title">${icon('i-database', 'sm')}NPU 数据关联</h3>
        <label class="check"><input type="checkbox" id="up-npuEnabled" ${m.npuEnabled ? 'checked' : ''}><span>启用 NPU 数据关联</span></label>
      </div>
      <div id="up-npu-fields" class="${m.npuEnabled ? '' : 'hidden'}">
        <div class="form-grid">
          <div class="field span-all">
            <label for="up-npuSourceId">NPU 数据源</label>
            <select class="select" id="up-npuSourceId">${dsOptions(m.npuSourceId, '请选择普罗米修斯数据源')}</select>
            <p class="hint">${npuDsHint}</p>
          </div>
          <div class="field span-all">
            <label for="up-npuTarget-input">NPU 实例标识（target）<span class="req">*</span></label>
            <div class="tag-editor" id="up-npuTarget-editor">
              <div class="tag-list" id="up-npuTarget-list"></div>
              <div class="tag-entry">
                <input class="input mono" id="up-npuTarget-input" placeholder="输入 instance 或 node_ip，回车 / 逗号 / 点「添加」可加入多个" autocomplete="off">
                <button type="button" class="btn" id="up-npuTarget-add">${icon('i-plus', 'sm')}添加</button>
              </div>
              <input type="hidden" id="up-npuTarget" value="${esc(m.npuTarget)}">
            </div>
            <p class="hint">对应 Prometheus 中加速卡 exporter 的 <code>instance</code>（如 <code>10.0.1.11:9100</code>）或节点级指标的 <code>node_ip</code>（如 <code>10.0.1.11</code>）。<b>可添加多个</b>：逐个添加，或直接输入 IP 段（如 <code>10.0.1.11-14:9100</code>、<code>10.0.1.11-10.0.1.14</code>、<code>10.0.1.8/29</code>，保存时自动展开为多个 target）；采集器按每个 target 分别查询后聚合（利用率取平均，HBM / 温度取最高）。</p>
          </div>
          <div class="field">
            <label for="up-npuChips">占用的 NPU 卡号（可选）</label>
            <input class="input mono" id="up-npuChips" value="${esc(m.npuChips)}" placeholder="例如 0,1,2,3 或 0-3；留空 = 全部" autocomplete="off">
            <p class="hint">会按数据源的「芯片标签名」展开为 <code>{chips}</code>，例如 <code>, id=~"0|1|2|3"</code>。节点级指标（无芯片 id）请留空。</p>
          </div>
        </div>
      </div>
      <p class="hint" id="up-npu-off-hint" style="${m.npuEnabled ? 'display:none' : ''}">开启后，调度器会读取该实例的 NPU 利用率、HBM 显存与温度参与负载打分与过载保护。</p>
    </div>

    <div class="form-section">
      <div class="form-section-head"><h3 class="form-section-title">${icon('i-activity', 'sm')}vLLM 引擎指标</h3></div>
      <div class="form-grid">
        <div class="field">
          <label for="up-vllmMode">vLLM 指标模式</label>
          <select class="select" id="up-vllmMode">${modeOptions}</select>
          <p class="hint"><b>auto</b> 每 1 秒直连 <code>{URL}/metrics</code>（毫秒级），直连失败时改用普罗查询兜底；两者都不可用时退化为网关本地飞行中 Token 估算。</p>
        </div>
        <div class="field" id="up-vllm-source-field">
          <label for="up-vllmSourceId">vLLM 普罗数据源 <span class="req" id="up-vllm-source-req">*</span><span class="opt muted" id="up-vllm-source-opt" style="font-weight:400;font-size:11.5px">（可选兜底）</span></label>
          <select class="select" id="up-vllmSourceId">${dsOptions(m.vllmSourceId, '不使用普罗兜底 / 未选择')}</select>
          <p class="hint">数据源的 <code>vllmRunning / vllmWaiting / vllmKvCache</code> 模板仅在「按实例 instance」模式使用；「按模型名」模式用网关内置写死的查询，不依赖这些模板。</p>
        </div>
        <div class="field">
          <label for="up-vllmMatchMode">vLLM 普罗匹配方式</label>
          <select class="select" id="up-vllmMatchMode">
            <option value="instance" ${m.vllmMatchMode !== 'model' ? 'selected' : ''}>按实例 instance（填 IP / IP 段 / host:port）</option>
            <option value="model" ${m.vllmMatchMode === 'model' ? 'selected' : ''}>按模型名（只填模型名，使用内置 vLLM 模型标签查询）</option>
          </select>
          <p class="hint" id="up-vllm-match-hint"></p>
        </div>
        <div class="field">
          <label for="up-vllmTarget" id="up-vllmTarget-label">vLLM Prometheus 标识（target）</label>
          <input class="input mono" id="up-vllmTarget" value="${esc(m.vllmTarget)}" placeholder="留空 = 基础 URL 的 host:port" autocomplete="off">
          <p class="hint" id="up-vllmTarget-hint"></p>
        </div>
        <div class="field">
          <label for="up-metricsUrl">自定义 /metrics 地址（可选）</label>
          <input class="input mono" id="up-metricsUrl" value="${esc(m.metricsUrl)}" placeholder="留空 = 由基础 URL 自动推导" autocomplete="off">
          <p class="hint">仅在直连地址与 <code>{URL}/metrics</code> 不一致时填写。</p>
        </div>
      </div>
    </div>

    <div class="form-section">
      <div class="form-section-head" style="margin-bottom:0">
        <button type="button" class="btn btn-sm" data-action="upstream-test">${icon('i-flask', 'sm')}测试连通性（探测上游是否可达）</button>
        <p class="hint" style="margin-top:6px">会请求 <code>GET {基础 URL}/v1/models</code>；上游没有 <code>/v1/models</code>（返回 404/405）也会判定为「服务可达」，不影响转发——网关自己的 <code>/v1/models</code> 由本地返回已配置的模型。</p>
      </div>
      <div id="up-test-result" class="hidden"></div>
    </div>`;

  openModal({
    title: editing ? '编辑服务实例' : '新增服务实例',
    subtitle: '配置模型服务 URL 与模型 ↔ NPU 数据关联',
    body,
    size: 'modal-lg',
    onMount: ({ form }) => {
      // NPU 实例标识多值标签编辑器（存储到隐藏字段 #up-npuTarget，以逗号连接，兼容旧配置单值）
      const hiddenTarget = form.querySelector('#up-npuTarget');
      const targetEditor = form.querySelector('#up-npuTarget-editor');
      const targetListEl = form.querySelector('#up-npuTarget-list');
      const targetInput = form.querySelector('#up-npuTarget-input');
      let targets = Array.from(new Set(String(m.npuTarget || '').split(/[,\s，]+/).map((x) => x.trim()).filter(Boolean)));
      const renderTargets = () => {
        hiddenTarget.value = targets.join(',');
        targetListEl.innerHTML = targets.length
          ? targets.map((t, i) => `<span class="tag"><span class="mono">${esc(t)}</span><button type="button" class="tag-x" data-tag-remove="${i}" aria-label="移除 ${esc(t)}" title="移除">${icon('i-close', 'sm')}</button></span>`).join('')
          : '<span class="tag-empty">尚未添加 NPU 实例标识</span>';
      };
      const addTargetsFromInput = () => {
        if (targetInput.disabled) return;
        const raw = targetInput.value.trim();
        if (!raw) return;
        let changed = false;
        for (const part of raw.split(/[,\s，]+/).map((x) => x.trim()).filter(Boolean)) {
          if (!targets.includes(part)) { targets.push(part); changed = true; }
        }
        targetInput.value = '';
        if (changed) renderTargets();
      };
      targetEditor.addEventListener('click', (ev) => {
        const rm = ev.target.closest ? ev.target.closest('[data-tag-remove]') : null;
        if (rm) {
          targets.splice(Number(rm.dataset.tagRemove), 1);
          renderTargets();
          return;
        }
        if (ev.target.closest && ev.target.closest('#up-npuTarget-add')) addTargetsFromInput();
      });
      targetInput.addEventListener('keydown', (ev) => {
        if (ev.key === 'Enter' || ev.key === ',' || ev.key === '，') {
          ev.preventDefault();
          addTargetsFromInput();
        } else if (ev.key === 'Backspace' && targetInput.value === '' && targets.length > 0) {
          targets.pop();
          renderTargets();
        }
      });
      targetInput.addEventListener('blur', () => addTargetsFromInput());
      renderTargets();

      const syncVllmMatch = () => {
        const modelMode = form.querySelector('#up-vllmMatchMode').value === 'model';
        const label = form.querySelector('#up-vllmTarget-label');
        const input = form.querySelector('#up-vllmTarget');
        const mHint = form.querySelector('#up-vllm-match-hint');
        const tHint = form.querySelector('#up-vllmTarget-hint');
        if (label) label.textContent = modelMode ? 'vLLM 模型名（name）' : 'vLLM 实例标识（instance / IP 段）';
        if (input) input.placeholder = modelMode ? '例如 llama-3-8b；多个模型名用逗号分隔' : '留空 = 基础 URL 的 host:port；支持 IP 段如 10.0.1.11-14:8000';
        if (mHint) {
          mHint.innerHTML = modelMode
            ? '只填模型名，网关内置常见模型标签查询（<code>model_name / model / served_model_name / modelName / model_id / deployment</code> 6 种标签 + 新旧指标名），不使用数据源里的 vLLM 模板；同模型多实例会聚合（running 求和、KV 取平均）。'
            : '写死常用写法：按普罗 <code>instance</code> 标签过滤到单实例，使用数据源里的 vLLM 模板；填 IP、IP 段（如 <code>10.0.1.11-14:8000</code>）或 <code>host:port</code>。完全自定义 PromQL 请到「数据源」编辑 vLLM 模板。';
        }
        if (tHint) {
          tHint.innerHTML = modelMode
            ? '填普罗里 vLLM 指标的模型名（<code>model_name</code> 等标签的值）。按模型名匹配时同一模型的多个实例会被合并评估；要按单实例精准分流，用 instance 模式或直连 <code>/metrics</code>。'
            : '必须与普罗里 vLLM 指标的 <code>instance</code> 标签值一致（如 <code>10.0.1.11:8000</code> 或 <code>vllm-a</code>）；留空默认取基础 URL 的 <code>host:port</code>。模型服务经网关 / Nginx 转发或端口变化时，请填普罗上实际的 <code>instance</code> 值；查询为空时先在普罗执行 <code>vllm:num_requests_running</code> 核对。';
        }
      };

      const sync = () => {
        const npuOn = form.querySelector('#up-npuEnabled').checked;
        const wrap = form.querySelector('#up-npu-fields');
        wrap.classList.toggle('hidden', !npuOn);
        const offHint = form.querySelector('#up-npu-off-hint');
        if (offHint) offHint.style.display = npuOn ? 'none' : '';
        wrap.querySelectorAll('input, select, button').forEach((el) => { el.disabled = !npuOn; });
        const mode = form.querySelector('#up-vllmMode').value;
        const srcField = form.querySelector('#up-vllm-source-field');
        const showSrc = mode === 'auto' || mode === 'prom';
        srcField.classList.toggle('hidden', !showSrc);
        form.querySelector('#up-vllm-source-req').classList.toggle('hidden', mode !== 'prom');
        form.querySelector('#up-vllm-source-opt').classList.toggle('hidden', mode !== 'auto');
        srcField.querySelectorAll('select').forEach((el) => { el.disabled = !showSrc; });
        syncVllmMatch();
      };
      form.querySelector('#up-npuEnabled').addEventListener('change', sync);
      form.querySelector('#up-vllmMode').addEventListener('change', sync);
      form.querySelector('#up-vllmMatchMode').addEventListener('change', syncVllmMatch);
      sync();
    },
    onSubmit: async ({ form }) => {
      const val = (sel) => form.querySelector(sel).value;
      const name = val('#up-name').trim();
      const baseUrl = val('#up-baseUrl').trim();
      const apiKey = val('#up-apiKey');
      const enabled = form.querySelector('#up-enabled').checked;
      const weight = Number(val('#up-weight'));
      const orgVal = val('#up-org').trim();
      const regionVal = val('#up-region').trim();
      const sloRaw = val('#up-latencySlo').trim();
      const machineCountRaw = val('#up-machineCount').trim();
      const npuEnabled = form.querySelector('#up-npuEnabled').checked;
      const npuSourceId = val('#up-npuSourceId');
      const npuTarget = val('#up-npuTarget').trim();
      const npuChips = val('#up-npuChips').trim();
      const vllmMode = val('#up-vllmMode');
      const vllmMatchMode = val('#up-vllmMatchMode') === 'model' ? 'model' : 'instance';
      const vllmSourceId = val('#up-vllmSourceId');
      const vllmTarget = val('#up-vllmTarget').trim();
      const metricsUrl = val('#up-metricsUrl').trim();
      if (!name) throw new Error('请填写实例名称');
      if (!baseUrl) throw new Error('请填写基础 URL');
      if (!Number.isFinite(weight) || weight < 0.1 || weight > 10) throw new Error('调度权重应在 0.1 ~ 10 之间');
      let machineCount = 0;
      if (machineCountRaw !== '') {
        machineCount = Number(machineCountRaw);
        if (!Number.isInteger(machineCount) || machineCount < 0 || machineCount > 1000) throw new Error('机器数必须是 0-1000 的整数');
      }
      if (npuEnabled) {
        if (!npuSourceId) throw new Error('启用 NPU 关联时，请选择 NPU 数据源');
        if (!npuTarget) throw new Error('启用 NPU 关联时，请至少添加一个 NPU 实例标识（target）');
      }
      if (vllmMode === 'prom' && !vllmSourceId) throw new Error('vLLM 指标模式为 prom 时，请选择 vLLM 普罗数据源');
      if (vllmMatchMode === 'model' && vllmMode !== 'off' && vllmMode !== 'direct' && !vllmTarget) {
        throw new Error('vLLM 普罗匹配方式为「按模型名」时，请填写模型名');
      }
      const next = clone(state.config);
      const obj = {
        ...up,
        id: up.id, name, baseUrl, apiKey, enabled, weight,
        monitor: {
          npuEnabled, npuSourceId, npuTarget, npuChips, vllmMode, vllmMatchMode,
          vllmSourceId, vllmTarget, metricsUrl,
        },
      };
      if (orgVal) obj.org = orgVal; else delete obj.org;
      if (regionVal) obj.region = regionVal; else delete obj.region;
      if (sloRaw !== '') {
        const slo = Number(sloRaw);
        if (!Number.isInteger(slo) || slo < 0 || slo > 3600000) throw new Error('延迟目标 SLO 必须是 0-3600000 的整数毫秒');
        if (slo > 0) obj.latencySloMs = slo; else delete obj.latencySloMs;
      }
      if (machineCount > 0) obj.machineCount = machineCount;
      else delete obj.machineCount;
      next.upstreams = next.upstreams || [];
      if (editing) {
        const idx = next.upstreams.findIndex((u) => u.id === up.id);
        if (idx === -1) throw new Error('实例已不存在，请刷新页面');
        next.upstreams[idx] = obj;
      } else {
        next.upstreams.push(obj);
      }
      await saveConfig(next, editing ? `服务实例「${name}」已更新` : `服务实例「${name}」已创建`);
      closeModal(true);
      state.settingsDraft = null;
      renderPage();
    },
  });
}

function setTestResult(el, stateName, html) {
  if (!el) return;
  el.className = `test-result ${stateName}`;
  el.classList.remove('hidden');
  el.innerHTML = html;
}

async function runUpstreamTest() {
  const form = byId('modal-form');
  if (!form) return;
  const baseUrl = form.querySelector('#up-baseUrl').value.trim();
  const apiKey = form.querySelector('#up-apiKey').value;
  const out = form.querySelector('#up-test-result');
  if (!baseUrl) { setTestResult(out, 'fail', `${icon('i-alert', 'sm')}<span>请先填写基础 URL</span>`); return; }
  setTestResult(out, 'pending', `${icon('i-refresh', 'sm')}<span>正在请求 ${esc(baseUrl)}/v1/models …</span>`);
  try {
    const res = await api('/api/upstreams/test', { method: 'POST', body: { baseUrl, apiKey }, timeoutMs: 6000 });
    if (res.ok && res.noModelsEndpoint) {
      setTestResult(out, 'ok', `${icon('i-check', 'sm')}<span>${esc(res.note || `服务可达，但未提供 /v1/models（HTTP ${res.status}）`)}（${esc(res.latencyMs)} ms）</span>`);
    } else if (res.ok) {
      const models = (res.models || []).length ? `；返回模型：${res.models.map((x) => esc(x)).join('、')}${res.modelCount > res.models.length ? ` 等 ${res.modelCount} 个` : ''}` : '';
      setTestResult(out, 'ok', `${icon('i-check', 'sm')}<span>连接成功（HTTP ${esc(res.status)}，${esc(res.latencyMs)} ms）${models}</span>`);
    } else {
      setTestResult(out, 'fail', `${icon('i-alert', 'sm')}<span>连接失败${res.status ? `（HTTP ${esc(res.status)}）` : ''}：${esc(res.error || '未知错误')}</span>`);
    }
  } catch (e) {
    if (e && e.code === 'UNAUTHORIZED') { handleUnauthorized(); return; }
    setTestResult(out, 'fail', `${icon('i-alert', 'sm')}<span>测试失败：${esc(e.message || String(e))}</span>`);
  }
}

async function deleteUpstream(id) {
  const cfg = state.config;
  const up = (cfg.upstreams || []).find((u) => u.id === id);
  if (!up) { toast('实例不存在', 'error'); return; }
  const referencing = (cfg.models || []).filter((m) => m.upstreams.includes(id));
  const orphan = referencing.filter((m) => m.upstreams.filter((x) => x !== id).length === 0);
  if (orphan.length > 0) {
    toast(`模型「${orphan.map((m) => m.name).join('、')}」仅关联了该实例，请先在「模型路由」中为其添加其他候选实例或删除该模型`, 'error');
    return;
  }
  const extra = referencing.length
    ? `<br><br>该实例正被模型 <b>${esc(referencing.map((m) => m.name).join('、'))}</b> 使用；删除后会同时从这些模型的候选实例中移除。`
    : '';
  const ok = await confirmDialog('删除服务实例', `确定删除实例「<b>${esc(up.name)}</b>」（<span class="mono">${esc(up.baseUrl)}</span>）吗？${extra}`, { confirmText: '删除实例' });
  if (!ok) return;
  try {
    const next = clone(cfg);
    next.upstreams = (next.upstreams || []).filter((u) => u.id !== id);
    next.models = (next.models || []).map((m) => ({ ...m, upstreams: m.upstreams.filter((x) => x !== id) }));
    await saveConfig(next, `服务实例「${up.name}」已删除`);
    state.settingsDraft = null;
    renderPage();
  } catch (e) { handleActionError(e); }
}

// ===========================================================================
// 数据源（普罗米修斯）
// ===========================================================================

function datasourcesPageHtml() {
  const dss = state.config.datasources || [];
  const ovDs = new Map(((state.overview && state.overview.datasources) || []).map((d) => [d.id, d]));
  const rows = dss.map((ds) => {
    const live = ovDs.get(ds.id);
    const authText = ds.auth === 'none' ? '无认证' : (ds.auth === 'bearer' ? 'Bearer Token' : `Basic · ${ds.username}`);
    let statusHtml = '<span class="pill neutral">等待采集</span>';
    if (live) {
      if (live.healthy === null) statusHtml = '<span class="pill neutral">等待采集</span>';
      else if (live.healthy) statusHtml = `<span class="pill good">${icon('i-check', 'sm')}正常</span><div class="cell-sub">${live.lastLatencyMs != null ? `延迟 ${Math.round(live.lastLatencyMs)} ms` : ''}${live.lastOkAt ? ` · ${fmtAge(Date.now() - live.lastOkAt)}前` : ''}</div>`;
      else statusHtml = `<span class="pill critical">${icon('i-alert', 'sm')}异常</span><div class="cell-sub">${live.lastLatencyMs != null ? esc(uiT(`最近耗时 ${Math.round(live.lastLatencyMs)} ms`)) : ''}</div>`;
      if (live.lastError) statusHtml += `<div class="src-err">${esc(translateLogFragment(live.lastError))}</div>`;
      else if (live.lastWarning) statusHtml += `<div class="src-err" style="color:var(--warning-ink)">${esc(translateLogFragment(live.lastWarning))}</div>`;
    }
    const active = ['npuUtil', 'npuHbm', 'npuTemp', 'vllmRunning', 'vllmWaiting', 'vllmKvCache', 'vllmPrefixCache'].filter((k) => ds.queries && String(ds.queries[k] || '').trim()).length;
    return `<tr>
      <td><div class="cell-main">${esc(ds.name)}</div><div class="cell-sub">${active} 条查询模板 · ${ds.insecure ? '跳过 TLS 校验' : '校验 TLS'}${ds.hostHeader ? ` · Host: ${esc(ds.hostHeader)}` : ''}</div></td>
      <td><div class="mono" style="font-size:12.5px;word-break:break-all">${esc(ds.url)}</div></td>
      <td>${esc(authText)}</td>
      <td style="font-size:12.5px">${statusHtml}</td>
      <td>${canEdit() ? `<div class="table-actions">
        <button type="button" class="btn btn-sm" data-action="datasource-test" data-id="${esc(ds.id)}">${icon('i-flask', 'sm')}测试</button>
        <button type="button" class="btn btn-sm" data-action="datasource-edit" data-id="${esc(ds.id)}">${icon('i-edit', 'sm')}编辑</button>
        <button type="button" class="btn btn-sm btn-danger" data-action="datasource-delete" data-id="${esc(ds.id)}">${icon('i-trash', 'sm')}删除</button>
      </div>` : '<span class="faint">只读</span>'}</td>
    </tr>`;
  }).join('');
  const body = dss.length
    ? `<div class="panel"><div class="table-wrap"><table class="table">
        <thead><tr><th>数据源</th><th>地址</th><th>认证</th><th>最近状态</th><th style="text-align:right">操作</th></tr></thead>
        <tbody>${rows}</tbody>
      </table></div></div>`
    : `<div class="card"><div class="empty">
        <div class="empty-title">还没有普罗米修斯数据源</div>
        <div class="empty-desc">支持标准 Prometheus（Basic / Bearer 认证、自定义 Host 头、域名→IP 映射、可选跳过 TLS 校验）。加速卡指标与 vLLM 兜底指标都通过这里的 PromQL 模板查询。</div>
        <div class="empty-actions">${canEdit() ? `<button type="button" class="btn btn-primary" data-action="datasource-new">${icon('i-plus')}新增数据源</button>` : '<span class="faint">当前为访客只读模式，登录管理员后可编辑数据源</span>'}</div>
      </div></div>`;
  return `
    <div class="page-head">
      <div>
        <h1 class="page-title">数据源</h1>
        <p class="page-desc">配置 Prometheus 地址、认证方式与查询模板；支持多个数据源（例如加速卡指标与 vLLM 兜底指标分属不同数据源）。</p>
      </div>
      ${canEdit() ? `<div class="page-actions">
        <button type="button" class="btn btn-primary" data-action="datasource-new">${icon('i-plus')}新增数据源</button>
      </div>` : ''}
    </div>
    <div class="banner">${icon('i-info')}<div>查询通过 Prometheus HTTP API（<code>{URL}/api/v1/query</code>）完成。模板中的 <code>{target}</code> 会替换为实例的加速卡 / vLLM 标识，<code>{chips}</code> 会展开为芯片标签过滤条件（如 <code>, id=~"0|1|2|3"</code>）；留空的模板表示跳过该项指标。</div></div>
    ${body}`;
}

const QUERY_META = [
  { key: 'npuUtil', label: '加速卡利用率（%）', hint: 'avg(accelerator_utilization{instance="{target}"{chips}})' },
  { key: 'npuHbm', label: '加速卡显存占用（%，留空禁用）', hint: 'sum(accelerator_memory_used_bytes{instance="{target}"{chips}}) / sum(accelerator_memory_total_bytes{instance="{target}"{chips}}) * 100' },
  { key: 'npuTemp', label: '加速卡温度（℃，留空禁用）', hint: 'max(accelerator_temperature_celsius{instance="{target}"{chips}})' },
  { key: 'vllmRunning', label: 'vLLM 运行中请求（running）', hint: 'sum(vllm:num_requests_running{instance="{target}"})' },
  { key: 'vllmWaiting', label: 'vLLM 排队请求（waiting）', hint: 'sum(vllm:num_requests_waiting{instance="{target}"})' },
  { key: 'vllmKvCache', label: 'vLLM KV Cache 占用率（0~1 比例或 %）', hint: 'avg(vllm:kv_cache_usage_perc{instance="{target}"})' },
  { key: 'vllmPrefixCache', label: 'vLLM 前缀缓存命中率（0~1 比例或 %，可选）', hint: 'avg(vllm:gpu_prefix_cache_hit_rate{instance="{target}"})' },
];

function hostsToText(hosts) {
  return Object.entries(hosts || {}).map(([k, v]) => `${k}=${v}`).join('\n');
}

function parseHostsText(text) {
  const out = {};
  const lines = String(text || '').split(/\r?\n/);
  for (let i = 0; i < lines.length; i++) {
    const s = lines[i].trim();
    if (!s || s.startsWith('#')) continue;
    const m = /^([^\s=]+)\s*[=\s]\s*(\S+)$/.exec(s);
    if (!m) throw new Error(`hosts 映射第 ${i + 1} 行格式无效，应为「域名=IP」：${s}`);
    out[m[1]] = m[2];
  }
  return out;
}

function queryFieldHtml(meta, value, defaultValue) {
  const id = `ds-q-${meta.key}`;
  return `<div class="query-item">
    <div class="qlabel"><label class="field-label" for="${id}">${esc(meta.label)}</label><span class="opt">留空 = 不采集</span></div>
    <textarea class="textarea mono" id="${id}" data-qkey="${meta.key}" rows="2" spellcheck="false" placeholder="${esc(defaultValue || meta.hint)}">${esc(value || '')}</textarea>
  </div>`;
}

function openDatasourceModal(id) {
  const editing = id != null;
  const existing = editing ? (state.config.datasources || []).find((d) => d.id === id) : null;
  if (editing && !existing) { toast('数据源不存在，可能已被删除', 'error'); return; }
  const ds = existing ? clone(existing) : {
    id: genId('ds'), name: '', url: '', timeoutMs: 3000, auth: 'none', token: '', username: '', password: '',
    insecure: false, hostHeader: '', hosts: {}, chipLabel: 'id', queries: clone(state.presets.queriesStandard),
  };
  ds.queries = Object.assign({}, state.presets.queriesStandard, ds.queries || {});
  const auth = ds.auth || 'none';
  const std = state.presets.queriesStandard;
  const queryHtml = QUERY_META.map((meta) => queryFieldHtml(meta, ds.queries[meta.key], std[meta.key])).join('');

  const body = `
    <div class="form-section">
      <div class="form-section-head"><h3 class="form-section-title">${icon('i-database', 'sm')}连接配置</h3></div>
      <div class="form-grid">
        <div class="field">
          <label for="ds-name">数据源名称 <span class="req">*</span></label>
          <input class="input" id="ds-name" value="${esc(ds.name)}" placeholder="例如 prod-prometheus" autocomplete="off">
        </div>
        <div class="field">
          <label for="ds-timeoutMs">查询超时</label>
          <div class="unit-input"><input class="input" id="ds-timeoutMs" type="number" min="200" max="60000" step="100" value="${esc(ds.timeoutMs)}"><span class="unit">ms</span></div>
          <p class="hint">采集器实际使用「调度设置 → 指标采集 → 普罗查询超时」，此处用于连通性测试与单源参考。</p>
        </div>
        <div class="field span-all">
          <label for="ds-url">Prometheus 地址 <span class="req">*</span></label>
          <input class="input mono" id="ds-url" value="${esc(ds.url)}" placeholder="http://10.0.1.10:9090 或 https://prom.example.internal" autocomplete="off">
          <p class="hint">网关会在该地址后追加 <code>/api/v1/query</code>；不要带查询参数或 # 片段。</p>
        </div>
        <div class="field">
          <label for="ds-auth">认证方式</label>
          <select class="select" id="ds-auth">
            <option value="none" ${auth === 'none' ? 'selected' : ''}>无认证</option>
            <option value="bearer" ${auth === 'bearer' ? 'selected' : ''}>Bearer Token</option>
            <option value="basic" ${auth === 'basic' ? 'selected' : ''}>Basic 用户名 / 密码</option>
          </select>
        </div>
        <div class="field" id="ds-auth-token-row">
          <label for="ds-token">Bearer Token</label>
          <input class="input mono" id="ds-token" type="password" value="${esc(ds.token || '')}" placeholder="令牌" autocomplete="new-password">
        </div>
        <div class="field" id="ds-auth-basic-row">
          <label for="ds-username">Basic 用户名</label>
          <input class="input mono" id="ds-username" value="${esc(ds.username || '')}" placeholder="用户名" autocomplete="off">
        </div>
        <div class="field" id="ds-auth-pass-row">
          <label for="ds-password">Basic 密码</label>
          <input class="input mono" id="ds-password" type="password" value="${esc(ds.password || '')}" placeholder="密码" autocomplete="new-password">
        </div>
        <div class="field">
          <label for="ds-hostHeader">Host 头（可选）</label>
          <input class="input mono" id="ds-hostHeader" value="${esc(ds.hostHeader || '')}" placeholder="例如 prom.example.internal" autocomplete="off">
          <p class="hint">直连 IP 时可显式携带 <code>Host</code> 头（按 Host 路由的网关/反代），HTTPS 时同步用作 SNI。</p>
        </div>
        <div class="field">
          <label for="ds-chipLabel">芯片标签名（{chips} 使用）</label>
          <input class="input mono" id="ds-chipLabel" value="${esc(ds.chipLabel || '')}" placeholder="id；节点级数据源留空" autocomplete="off">
          <p class="hint">由监控系统的标签决定（如 <code>id</code> / <code>gpu</code> / <code>chip</code> 等）；节点级指标没有芯片维度时留空。</p>
        </div>
        <div class="field span-all">
          <label for="ds-hosts">域名 → IP 映射（可选，每行一条：域名=IP）</label>
          <textarea class="textarea mono" id="ds-hosts" rows="3" spellcheck="false" placeholder="prom.example.internal=10.0.0.10">${esc(hostsToText(ds.hosts))}</textarea>
          <p class="hint">在应用内完成解析，无需修改服务器 <code>/etc/hosts</code>；值必须是 IPv4 / IPv6 地址。</p>
        </div>
        <div class="field span-all">
          <label class="check"><input type="checkbox" id="ds-insecure" ${ds.insecure ? 'checked' : ''}><span>跳过 TLS 证书校验（自签 / 内网 IP 证书场景；仅对可信内网使用）</span></label>
        </div>
      </div>
    </div>

    <div class="form-section">
      <div class="form-section-head">
        <h3 class="form-section-title">${icon('i-activity', 'sm')}PromQL 查询模板</h3>
        <div class="preset-row">
          <button type="button" class="btn btn-sm" data-action="datasource-preset" data-preset="standard">${icon('i-refresh', 'sm')}通用加速卡模板（示例指标）</button>
          
        </div>
      </div>
      <p class="hint" style="margin-bottom:10px">占位符：<code>{target}</code> = 实例的 NPU / vLLM 标识；<code>{chips}</code> = 由实例卡号与上方「芯片标签名」生成的过滤后缀，例如 <code>, id=~"0|1|2|3"</code>。留空的模板不会采集。vLLM 模板已兼容冒号 / 下划线及 kv_cache / gpu_cache 新旧指标名。</p>
      <div class="query-grid">${queryHtml}</div>
      <div class="query-item" style="margin-top:10px">
        <p class="hint">测试连接会使用当前表单内容向 <code>{地址}/api/v1/query</code> 发送 <code>vector(1)</code>，用于验证网络、认证、Host 头、hosts 映射与 TLS 配置（不会保存配置）。</p>
        <div style="margin-top:8px"><button type="button" class="btn btn-sm" data-action="datasource-test-form">${icon('i-flask', 'sm')}测试连接</button></div>
        <div id="ds-test-result" class="hidden"></div>
      </div>
    </div>`;

  openModal({
    title: editing ? '编辑数据源' : '新增数据源',
    subtitle: '配置普罗米修斯连接与 NPU / vLLM 查询模板',
    body,
    size: 'modal-xl',
    onMount: ({ form }) => {
      const sync = () => {
        const a = form.querySelector('#ds-auth').value;
        form.querySelector('#ds-auth-token-row').classList.toggle('hidden', a !== 'bearer');
        form.querySelector('#ds-auth-basic-row').classList.toggle('hidden', a !== 'basic');
        form.querySelector('#ds-auth-pass-row').classList.toggle('hidden', a !== 'basic');
      };
      form.querySelector('#ds-auth').addEventListener('change', sync);
      sync();
    },
    onSubmit: async ({ form }) => {
      const dsNew = readDatasourceForm(form, ds);
      if (!dsNew.name) throw new Error('请填写数据源名称');
      if (!dsNew.url) throw new Error('请填写 Prometheus 地址');
      if (!Number.isFinite(dsNew.timeoutMs)) throw new Error('查询超时必须是数字');
      const next = clone(state.config);
      next.datasources = next.datasources || [];
      if (editing) {
        const idx = next.datasources.findIndex((d) => d.id === ds.id);
        if (idx === -1) throw new Error('数据源已不存在，请刷新页面');
        next.datasources[idx] = dsNew;
      } else {
        next.datasources.push(dsNew);
      }
      await saveConfig(next, editing ? `数据源「${dsNew.name}」已更新` : `数据源「${dsNew.name}」已创建`);
      closeModal(true);
      state.settingsDraft = null;
      renderPage();
    },
  });
}

function readDatasourceForm(form, base) {
  const val = (sel) => form.querySelector(sel).value;
  const auth = val('#ds-auth');
  const queries = {};
  form.querySelectorAll('[data-qkey]').forEach((el) => { queries[el.dataset.qkey] = el.value.trim(); });
  return {
    id: base.id,
    name: val('#ds-name').trim(),
    url: val('#ds-url').trim(),
    timeoutMs: val('#ds-timeoutMs') === '' ? NaN : Number(val('#ds-timeoutMs')),
    auth,
    token: auth === 'bearer' ? val('#ds-token') : '',
    username: auth === 'basic' ? val('#ds-username').trim() : '',
    password: auth === 'basic' ? val('#ds-password') : '',
    insecure: form.querySelector('#ds-insecure').checked,
    hostHeader: val('#ds-hostHeader').trim(),
    hosts: parseHostsText(val('#ds-hosts')),
    chipLabel: val('#ds-chipLabel').trim(),
    queries,
  };
}

function applyDatasourcePreset(preset) {
  const form = byId('modal-form');
  if (!form) return;
  const q = state.presets.queriesStandard;
  if (!q) { toast('模板不可用', 'error'); return; }
  form.querySelectorAll('[data-qkey]').forEach((el) => {
    const key = el.dataset.qkey;
    el.value = q[key] != null ? q[key] : '';
  });
  const chip = form.querySelector('#ds-chipLabel');
  if (chip) chip.value = 'id';
  toast('已填入通用加速卡示例模板（请按实际监控系统替换指标名）', 'info');
}

async function runDatasourceTest() {
  const form = byId('modal-form');
  if (!form) return;
  const out = form.querySelector('#ds-test-result');
  let ds;
  try {
    const base = (state.config.datasources || []).find((d) => d.name === form.querySelector('#ds-name').value.trim()) || { id: 'test-source' };
    ds = readDatasourceForm(form, base);
    if (!ds.name) throw new Error('请先填写数据源名称');
    if (!ds.url) throw new Error('请先填写 Prometheus 地址');
    if (!Number.isFinite(ds.timeoutMs)) throw new Error('查询超时必须是数字');
  } catch (e) {
    setTestResult(out, 'fail', `${icon('i-alert', 'sm')}<span>${esc(e.message)}</span>`);
    return;
  }
  setTestResult(out, 'pending', `${icon('i-refresh', 'sm')}<span>正在连接 ${esc(ds.url)} …</span>`);
  try {
    const res = await api('/api/datasources/test', { method: 'POST', body: { datasource: ds }, timeoutMs: 12000 });
    if (res.ok) setTestResult(out, 'ok', `${icon('i-check', 'sm')}<span>连接成功：Prometheus 返回正常（${esc(res.latencyMs)} ms）</span>`);
    else setTestResult(out, 'fail', `${icon('i-alert', 'sm')}<span>连接失败：${esc(res.error || '未知错误')}</span>`);
  } catch (e) {
    if (e && e.code === 'UNAUTHORIZED') { handleUnauthorized(); return; }
    setTestResult(out, 'fail', `${icon('i-alert', 'sm')}<span>测试失败：${esc(e.message || String(e))}</span>`);
  }
}

async function testDatasourceById(id) {
  const ds = (state.config.datasources || []).find((d) => d.id === id);
  if (!ds) { toast('数据源不存在', 'error'); return; }
  toast(`正在测试数据源「${ds.name}」…`, 'info');
  try {
    const res = await api('/api/datasources/test', { method: 'POST', body: { datasource: ds }, timeoutMs: 12000 });
    if (res.ok) toast(`数据源「${ds.name}」连接成功（${res.latencyMs} ms）`, 'success');
    else toast(`数据源「${ds.name}」连接失败：${res.error || '未知错误'}`, 'error');
  } catch (e) { handleActionError(e); }
}

async function deleteDatasource(id) {
  const cfg = state.config;
  const ds = (cfg.datasources || []).find((d) => d.id === id);
  if (!ds) { toast('数据源不存在', 'error'); return; }
  const refs = (cfg.upstreams || []).filter((u) => u.monitor && (u.monitor.npuSourceId === id || u.monitor.vllmSourceId === id)).map((u) => u.name);
  if (refs.length > 0) {
    toast(`数据源「${ds.name}」正被服务实例「${refs.join('、')}」引用，请先修改这些实例的 NPU / vLLM 数据源关联`, 'error');
    return;
  }
  const ok = await confirmDialog('删除数据源', `确定删除数据源「<b>${esc(ds.name)}</b>」（<span class="mono">${esc(ds.url)}</span>）吗？`, { confirmText: '删除数据源' });
  if (!ok) return;
  try {
    const next = clone(cfg);
    next.datasources = (next.datasources || []).filter((d) => d.id !== id);
    await saveConfig(next, `数据源「${ds.name}」已删除`);
    state.settingsDraft = null;
    renderPage();
  } catch (e) { handleActionError(e); }
}

// ===========================================================================
// 调度设置
// ===========================================================================

function cloneSettings(cfg) {
  const src = cfg || {};
  const out = {};
  // 按当前角色下发的配置字段保留（管理员配置不包含超级用户专属项，避免保存时误覆盖）
  for (const key of ['scheduler', 'collector', 'proxy', 'logging', 'watchdog', 'affinity', 'dynamicPool', 'rateLimit', 'report', 'ipBlock', 'lowPriorityIps', 'vip', 'cache', 'distributed', 'modelDiscovery', 'mfaPolicy', 'organizations', 'teams', 'cluster', 'observability', 'hooks', 'guardrails', 'securityHeaders', 'sso', 'oidc', 'ldap', 'jwtAuth', 'encryption', 'billing', 'cors']) {
    if (src[key] !== undefined) out[key] = clone(src[key]);
  }
  out.timeSchedule = clone(src.timeSchedule || { enabled: false, timezone: 'Local', mode: 'busy', windows: [] });
  out.listeners = clone(src.listeners || []);
  return out;
}

function getPath(obj, pathStr) {
  return String(pathStr).split('.').reduce((o, k) => (o == null ? undefined : o[k]), obj);
}
function setPath(obj, pathStr, value) {
  const parts = String(pathStr).split('.');
  let cur = obj;
  for (let i = 0; i < parts.length - 1; i++) {
    if (!cur[parts[i]] || typeof cur[parts[i]] !== 'object') cur[parts[i]] = {};
    cur = cur[parts[i]];
  }
  cur[parts[parts.length - 1]] = value;
}

function settingField({ path, label, value, unit = '', hint = '', min = null, max = null, step = 1, kind = '', span = '' }) {
  const id = `set-${path.replace(/\./g, '-')}`;
  let display;
  if (kind === 'mb') display = Number.isFinite(Number(value)) ? String(Math.round((Number(value) / 1048576) * 100) / 100) : '';
  else if (kind === 'list') display = Array.isArray(value) ? value.join(', ') : '';
  else if (kind === 'strlist') display = Array.isArray(value) ? value.join(', ') : '';
  else display = value == null ? '' : String(value);
  const inputAttrs = kind === 'list'
    ? `type="text" class="input mono" placeholder="例如 502, 503, 504"`
    : (kind === 'strlist'
      ? `type="text" class="input mono" placeholder="" autocomplete="off"`
      : (kind === 'text'
        ? `type="text" class="input mono" placeholder="" autocomplete="off"`
        : (kind === 'password'
          ? `type="password" class="input mono" placeholder="" autocomplete="new-password"`
          : `type="number" class="input" ${min != null ? `min="${min}"` : ''} ${max != null ? `max="${max}"` : ''} step="${step}"`)));
  return `<div class="field ${span}">
    <label for="${id}">${esc(label)}</label>
    <div class="unit-input"><input id="${id}" data-setting="${esc(path)}" ${kind ? `data-kind="${kind}"` : ''} ${inputAttrs} value="${esc(display)}">${unit ? `<span class="unit">${esc(unit)}</span>` : ''}</div>
    ${hint ? `<p class="hint">${hint}</p>` : ''}
  </div>`;
}

function boolField({ path, label, value, desc = '', hint = '', span = '' }) {
  const id = `set-${path.replace(/\./g, '-')}`;
  return `<div class="field ${span}">
    <span class="field-label">${esc(label)}</span>
    <label class="check" style="min-height:36px"><input id="${id}" type="checkbox" data-setting="${esc(path)}" ${value ? 'checked' : ''}><span>${esc(desc || label)}</span></label>
    ${hint ? `<p class="hint">${hint}</p>` : ''}
  </div>`;
}

function selectField({ path, label, value, options = [], hint = '', span = '' }) {
  const id = `set-${path.replace(/\./g, '-')}`;
  const cur = value == null ? '' : String(value);
  return `<div class="field ${span}">
    <label for="${id}">${esc(label)}</label>
    <select class="select" id="${id}" data-setting="${esc(path)}" data-kind="text">${options.map(([v, l]) => `<option value="${esc(v)}" ${cur === String(v) ? 'selected' : ''}>${esc(l)}</option>`).join('')}</select>
    ${hint ? `<p class="hint">${hint}</p>` : ''}
  </div>`;
}

function jsonField({ path, label, value, rows = 3, array = false, hint = '', span = '' }) {
  const id = `set-${path.replace(/\./g, '-')}`;
  const text = value == null ? (array ? '[]' : '{}') : JSON.stringify(value, null, 2);
  return `<div class="field ${span}">
    <label for="${id}">${esc(label)}</label>
    <textarea class="textarea mono" id="${id}" data-json-setting="${esc(path)}" data-json-type="${array ? 'array' : 'object'}" rows="${rows}">${esc(text)}</textarea>
    ${hint ? `<p class="hint">${hint}</p>` : ''}
  </div>`;
}

function kvRowHtml(k = '', v = '') {
  return `<div class="kv-row">
    <input class="input mono kv-key" value="${esc(k)}" placeholder="Name" aria-label="Name" autocomplete="off">
    <input class="input mono kv-val" value="${esc(v)}" placeholder="Value" aria-label="Value" autocomplete="off">
    <button type="button" class="btn btn-sm btn-danger" data-action="kv-remove" aria-label="Remove entry" title="Remove entry">${icon('i-trash', 'sm')}</button>
  </div>`;
}

function kvRowsHtml(map) {
  const obj = map && typeof map === 'object' && !Array.isArray(map) ? map : {};
  const keys = Object.keys(obj);
  return keys.length ? keys.map((k) => kvRowHtml(k, obj[k] == null ? '' : String(obj[k]))).join('') : '';
}

function kvField({ path, label, value, hint = '', span = '' }) {
  const id = `kv-${path.replace(/[^a-zA-Z0-9]/g, '-')}`;
  return `<div class="field ${span}">
    <span class="field-label">${esc(label)}</span>
    <div class="kv-editor" id="${id}" data-kv-path="${esc(path)}">${kvRowsHtml(value || {})}</div>
    <div><button type="button" class="btn btn-sm" data-action="kv-add" data-target="${id}">${icon('i-plus', 'sm')}添加条目</button></div>
    ${hint ? `<p class="hint">${hint}</p>` : ''}
  </div>`;
}

function addKvRow(target) {
  const box = byId(target);
  if (!box) return;
  box.insertAdjacentHTML('beforeend', kvRowHtml('', ''));
  const rows = box.querySelectorAll('.kv-row');
  const last = rows[rows.length - 1];
  if (last) { const k = last.querySelector('.kv-key'); if (k) k.focus(); }
  if (typeof validateSettingsLive === 'function') validateSettingsLive();
}

function removeKvRow(el) {
  const row = el && el.closest ? el.closest('.kv-row') : null;
  if (row) row.remove();
  if (typeof validateSettingsLive === 'function') validateSettingsLive();
}

function readKvRowsBox(box) {
  const out = {};
  if (!box) return out;
  box.querySelectorAll('.kv-row').forEach((row) => {
    const kEl = row.querySelector('.kv-key');
    const vEl = row.querySelector('.kv-val');
    const k = kEl ? String(kEl.value || '').trim() : '';
    const v = vEl ? String(vEl.value || '') : '';
    if (!k && !v) return;
    if (!k) throw new Error('键名不能为空');
    out[k] = v;
  });
  return out;
}

function readKvRows(targetOrEl) {
  const box = typeof targetOrEl === 'string' ? byId(targetOrEl) : targetOrEl;
  return readKvRowsBox(box);
}

function providerRowHtml(p = {}) {
  const mode = p.mode === 'http' ? 'http' : 'local';
  return `<div class="provider-row">
    <select class="select provider-field" data-provider-field="mode" aria-label="Provider mode">
      <option value="local" ${mode === 'local' ? 'selected' : ''}>local（本地哈希向量）</option>
      <option value="http" ${mode === 'http' ? 'selected' : ''}>http（OpenAI 兼容 /embeddings）</option>
    </select>
    <input class="input mono provider-field" data-provider-field="url" value="${esc(p.url || '')}" placeholder="https://api.example.com/v1/embeddings" aria-label="Embedding URL" autocomplete="off">
    <input class="input mono provider-field" data-provider-field="model" value="${esc(p.model || '')}" placeholder="model" aria-label="Embedding model" autocomplete="off">
    <input class="input mono provider-field" data-provider-field="apiKey" type="password" value="${esc(p.apiKey || '')}" placeholder="apiKey" aria-label="Embedding API Key" autocomplete="off">
    <input class="input mono provider-field" data-provider-field="timeoutMs" type="number" min="100" step="100" value="${p.timeoutMs ? esc(String(p.timeoutMs)) : ''}" placeholder="timeout ms" aria-label="Embedding timeout ms">
    <button type="button" class="btn btn-sm btn-danger" data-action="provider-remove" aria-label="Remove provider" title="Remove provider">${icon('i-trash', 'sm')}</button>
  </div>`;
}

function embeddingProviderRowsHtml(list) {
  const arr = Array.isArray(list) ? list : [];
  return arr.length ? arr.map((p) => providerRowHtml(p || {})).join('') : '<div class="faint provider-empty">尚未配置多提供方；留空会使用上方传统单提供方设置。</div>';
}

function addEmbeddingProviderRow() {
  const box = byId('cache-providers-editor');
  if (!box) return;
  const empty = box.querySelector('.provider-empty'); if (empty) empty.remove();
  box.insertAdjacentHTML('beforeend', providerRowHtml({ mode: 'http' }));
  const rows = box.querySelectorAll('.provider-row');
  const last = rows[rows.length - 1];
  if (last) { const inp = last.querySelector('[data-provider-field="url"]'); if (inp) inp.focus(); }
  if (typeof validateSettingsLive === 'function') validateSettingsLive();
}

function removeEmbeddingProviderRow(el) {
  const row = el && el.closest ? el.closest('.provider-row') : null;
  if (row) row.remove();
  if (typeof validateSettingsLive === 'function') validateSettingsLive();
}

function readEmbeddingProvidersFromDom() {
  const box = byId('cache-providers-editor');
  if (!box) return [];
  const out = [];
  Array.from(box.querySelectorAll('.provider-row')).forEach((row, idx) => {
    const get = (f) => { const el = row.querySelector(`[data-provider-field="${f}"]`); return el ? String(el.value || '').trim() : ''; };
    const mode = get('mode') === 'http' ? 'http' : 'local';
    if (mode === 'local') { out.push({ mode: 'local' }); return; }
    const url = get('url');
    if (!url) throw new Error(`第 ${idx + 1} 个 Embedding 提供方缺少 URL`);
    const item = { mode: 'http', url };
    const model = get('model'); if (model) item.model = model;
    const key = row.querySelector('[data-provider-field="apiKey"]');
    if (key && key.value) item.apiKey = key.value;
    const timeoutRaw = get('timeoutMs');
    if (timeoutRaw !== '') {
      const n = Number(timeoutRaw);
      if (!Number.isFinite(n) || n < 100) throw new Error(`第 ${idx + 1} 个 Embedding 提供方超时必须是 >=100 的毫秒数`);
      item.timeoutMs = n;
    }
    out.push(item);
  });
  return out;
}

function maskDiffValue(path, val) {
  if (/(password|secret|apikey|hmac|token)/i.test(path)) return '***';
  if (val === undefined) return 'undefined';
  const s = JSON.stringify(val);
  return s == null ? 'null' : s;
}

function diffConfigValues(before, after, path, out) {
  if (out.length >= 400) return;
  if (JSON.stringify(before) === JSON.stringify(after)) return;
  const bothObj = before && after && typeof before === 'object' && typeof after === 'object' && !Array.isArray(before) && !Array.isArray(after);
  if (bothObj) {
    const keys = Array.from(new Set([...Object.keys(before), ...Object.keys(after)]));
    for (const k of keys) {
      const p = path ? `${path}.${k}` : k;
      diffConfigValues(before[k], after[k], p, out);
    }
    return;
  }
  const bothArr = Array.isArray(before) && Array.isArray(after);
  if (bothArr && before.length === after.length) {
    for (let i = 0; i < before.length; i += 1) diffConfigValues(before[i], after[i], `${path}[${i}]`, out);
    return;
  }
  if (before === undefined) { out.push({ type: 'add', path, text: `+ ${path}: ${maskDiffValue(path, after)}` }); return; }
  if (after === undefined) { out.push({ type: 'rem', path, text: `- ${path}: ${maskDiffValue(path, before)}` }); return; }
  out.push({ type: 'chg', path, text: `~ ${path}: ${maskDiffValue(path, before)} → ${maskDiffValue(path, after)}` });
}

function previewConfigDiff() {
  if (!state.settingsDraft) state.settingsDraft = cloneSettings(state.config);
  let draft;
  try { draft = collectSettingsDraft(); } catch (e) { showSettingsError(e.message); if (typeof validateSettingsLive === 'function') validateSettingsLive(); return; }
  const before = {};
  const after = {};
  const keys = Array.from(new Set([...Object.keys(draft), ...Object.keys(cloneSettings(state.config))]));
  const cur = cloneSettings(state.config);
  for (const k of keys) { before[k] = cur[k]; after[k] = draft[k]; }
  const diff = [];
  diffConfigValues(before, after, '', diff);
  const html = diff.length
    ? `<pre class="diff-view mono" role="log" aria-label="Configuration diff">${diff.map((d) => `<span class="diff-line diff-${d.type}">${esc(d.text)}</span>`).join('\n')}</pre>${diff.length >= 400 ? '<p class="hint">仅显示前 400 行差异。</p>' : ''}`
    : `<div class="empty"><div class="empty-title">没有待保存的变更</div><div class="empty-desc">修改任意设置后再次预览。</div></div>`;
  openModal({ title: '配置变更预览', subtitle: '仅显示与当前已保存配置的差异；敏感字段值会脱敏显示', body: html, hideSubmit: true, cancelText: '关闭' });
}

function validateSettingsLive() {
  const form = byId('settings-form');
  if (!form) return true;
  const el = byId('settings-live-validation');
  if (!el) return true;
  try {
    collectSettingsDraft();
    el.className = 'settings-live-validation is-ok';
    el.textContent = '全部字段校验通过';
    return true;
  } catch (e) {
    el.className = 'settings-live-validation is-error';
    el.innerHTML = `<span>校验错误：</span><span>${esc((e && e.message) || String(e))}</span>`;
    return false;
  }
}

const SETTINGS_CATS = [
  ['routing', '路由与调度', 'i-route'],
  ['traffic', '流量与限流', 'i-shield'],
  ['observability', '可观测性', 'i-activity'],
  ['security', '安全与身份', 'i-shield'],
  ['integrations', '集成与计费', 'i-zap'],
  ['storage', '存储与集群', 'i-database'],
  ['orgs', '组织与团队', 'i-server'],
];

function settingsCatNavHtml() {
  return `<div class="settings-cat-nav" role="tablist" aria-label="设置分类">
    ${SETTINGS_CATS.map(([id, label, ic]) => `<button type="button" class="btn btn-sm settings-cat-btn ${state.settingsCat === id ? 'is-active' : ''}" role="tab" aria-selected="${state.settingsCat === id}" data-action="settings-cat" data-cat="${id}">${icon(ic, 'sm')}${esc(label)}</button>`).join('')}
  </div>`;
}

function applySettingsCategory() {
  const form = byId('settings-form');
  if (!form) return;
  const ids = new Set(SETTINGS_CATS.map((c) => c[0]));
  if (!ids.has(state.settingsCat)) state.settingsCat = 'routing';
  form.querySelectorAll('.settings-cat-btn').forEach((btn) => {
    const on = btn.dataset.cat === state.settingsCat;
    btn.classList.toggle('is-active', on);
    btn.setAttribute('aria-selected', on ? 'true' : 'false');
  });
  form.querySelectorAll('.settings-card[data-cat]').forEach((card) => {
    card.hidden = card.dataset.cat !== state.settingsCat;
  });
}

function advancedSettingsCardsHtml(d) {
  const enc = d.encryption || {};
  const sh = d.securityHeaders || {};
  const cors = d.cors || {};
  const obs = d.observability || {};
  const tr = obs.tracing || {};
  const aud = obs.audit || {};
  const ship = aud.ship || {};
  const hk = d.hooks || {};
  const pre = hk.preRequest || {};
  const post = hk.postResponse || {};
  const gr = d.guardrails || {};
  const pii = gr.pii || {};
  const pi = gr.promptInjection || {};
  const mod = gr.moderation || {};
  const bill = d.billing || {};
  const bw = bill.webhook || {};
  const cl = d.cluster || {};
  const oidc = d.oidc || {};
  const ldap = d.ldap || {};
  const jwt = d.jwtAuth || {};
  const sso = d.sso || {};
  const textKind = 'text';
  const roleOpts = [['viewer', '读者 viewer'], ['admin', '管理员 admin']];
  return `
    <section class="card settings-card" data-cat="security" id="identity-providers-card" style="grid-column:1/-1">
      <div class="settings-card-head">
        <h2 class="settings-card-title">${icon('i-shield', 'sm')}身份认证（OIDC / LDAP / JWT / 反向代理 SSO）</h2>
        <span class="pill outline">secrets 仅管理员/超级用户可见</span>
      </div>
      <details class="settings-subsection" open>
        <summary>OpenID Connect（浏览器登录）</summary>
        <div class="form-grid cols-3">
          ${boolField({ path: 'oidc.enabled', label: 'OpenID Connect 登录', value: oidc.enabled, desc: '允许通过授权码 + PKCE 浏览器登录', span: 'span-all' })}
          ${settingField({ path: 'oidc.issuer', label: 'OIDC Issuer', value: oidc.issuer, kind: textKind, hint: 'HTTPS Issuer，例如 https://idp.example.com/realms/main' })}
          ${settingField({ path: 'oidc.clientId', label: 'OIDC Client ID', value: oidc.clientId, kind: textKind })}
          ${settingField({ path: 'oidc.clientSecret', label: 'OIDC Client Secret', value: oidc.clientSecret, kind: 'password' })}
          ${settingField({ path: 'oidc.redirectUrl', label: 'OIDC Redirect URL', value: oidc.redirectUrl, kind: textKind, hint: '例如 https://gateway.example.com/api/auth/oidc/callback' })}
          ${settingField({ path: 'oidc.scopes', label: 'Scopes', value: oidc.scopes, kind: 'strlist', hint: '逗号分隔，默认 openid, profile, email' })}
          ${selectField({ path: 'oidc.defaultRole', label: '默认角色', value: oidc.defaultRole || 'viewer', options: roleOpts })}
          ${settingField({ path: 'oidc.usernameClaim', label: '用户名 Claim', value: oidc.usernameClaim, kind: textKind, hint: '默认 preferred_username' })}
          ${settingField({ path: 'oidc.emailClaim', label: '邮箱 Claim', value: oidc.emailClaim, kind: textKind, hint: '默认 email' })}
          ${settingField({ path: 'oidc.groupsClaim', label: '组 Claim', value: oidc.groupsClaim, kind: textKind, hint: '默认 groups' })}
          ${settingField({ path: 'oidc.orgClaim', label: '组织 Claim', value: oidc.orgClaim, kind: textKind, hint: '默认 org' })}
          ${settingField({ path: 'oidc.adminGroups', label: '管理员组', value: oidc.adminGroups, kind: 'strlist', hint: '逗号分隔' })}
          ${settingField({ path: 'oidc.orgAdminGroups', label: '租户管理员组', value: oidc.orgAdminGroups, kind: 'strlist', hint: '逗号分隔' })}
          ${settingField({ path: 'oidc.superuserGroups', label: '超级用户组', value: oidc.superuserGroups, kind: 'strlist', hint: '逗号分隔' })}
          ${settingField({ path: 'oidc.allowedDomains', label: '允许的邮箱域', value: oidc.allowedDomains, kind: 'strlist', hint: '逗号分隔，留空不限制' })}
          ${settingField({ path: 'oidc.timeoutMs', label: '请求超时', value: oidc.timeoutMs, unit: 'ms', min: 100, max: 60000, step: 100 })}
          ${settingField({ path: 'oidc.tlsCaFile', label: 'TLS CA 文件', value: oidc.tlsCaFile, kind: textKind })}
          ${boolField({ path: 'oidc.insecureSkipVerify', label: '跳过 TLS 校验', value: oidc.insecureSkipVerify, desc: '仅测试/自签环境使用', span: 'span-all' })}
        </div>
      </details>
      <details class="settings-subsection">
        <summary>LDAP / Active Directory（浏览器登录）</summary>
        <div class="form-grid cols-3">
          ${boolField({ path: 'ldap.enabled', label: '启用 LDAP', value: ldap.enabled, desc: '启用 LDAP/AD 登录', span: 'span-all' })}
          ${settingField({ path: 'ldap.url', label: 'LDAP URL', value: ldap.url, kind: textKind, hint: 'ldap://host:389 或 ldaps://host:636' })}
          ${boolField({ path: 'ldap.startTls', label: 'StartTLS', value: ldap.startTls, desc: '连接后升级 TLS' })}
          ${selectField({ path: 'ldap.defaultRole', label: '默认角色', value: ldap.defaultRole || 'viewer', options: roleOpts })}
          ${settingField({ path: 'ldap.bindDn', label: '服务绑定 DN', value: ldap.bindDn, kind: textKind })}
          ${settingField({ path: 'ldap.bindPassword', label: '服务绑定密码', value: ldap.bindPassword, kind: 'password' })}
          ${settingField({ path: 'ldap.baseDn', label: 'Base DN', value: ldap.baseDn, kind: textKind, hint: '例如 ou=users,dc=example,dc=com' })}
          ${settingField({ path: 'ldap.userFilter', label: '用户过滤器', value: ldap.userFilter, kind: textKind, hint: '默认 (uid={username})' })}
          ${settingField({ path: 'ldap.groupAttribute', label: '组属性', value: ldap.groupAttribute, kind: textKind, hint: '默认 memberOf' })}
          ${settingField({ path: 'ldap.orgAttribute', label: '组织属性', value: ldap.orgAttribute, kind: textKind, hint: '可选，例如 department / o' })}
          ${settingField({ path: 'ldap.adminGroups', label: '管理员组', value: ldap.adminGroups, kind: 'strlist', hint: '逗号分隔' })}
          ${settingField({ path: 'ldap.orgAdminGroups', label: '租户管理员组', value: ldap.orgAdminGroups, kind: 'strlist', hint: '逗号分隔' })}
          ${settingField({ path: 'ldap.superuserGroups', label: '超级用户组', value: ldap.superuserGroups, kind: 'strlist', hint: '逗号分隔' })}
          ${settingField({ path: 'ldap.timeoutMs', label: '连接/查询超时', value: ldap.timeoutMs, unit: 'ms', min: 100, max: 60000, step: 100 })}
          ${settingField({ path: 'ldap.tlsCaFile', label: 'TLS CA 文件', value: ldap.tlsCaFile, kind: textKind })}
          ${boolField({ path: 'ldap.insecureSkipVerify', label: '跳过 TLS 校验', value: ldap.insecureSkipVerify, desc: '仅测试/自签环境使用', span: 'span-all' })}
        </div>
      </details>
      <details class="settings-subsection">
        <summary>推理接口 JWT 认证（/v1/* Bearer Token）</summary>
        <div class="form-grid cols-3">
          ${boolField({ path: 'jwtAuth.enabled', label: '启用 JWT 认证', value: jwt.enabled, desc: '对 /v1/* 校验 JWT/OIDC Bearer Token', span: 'span-all' })}
          ${settingField({ path: 'jwtAuth.issuer', label: 'JWT Issuer', value: jwt.issuer, kind: textKind })}
          ${settingField({ path: 'jwtAuth.audience', label: 'JWT Audience', value: jwt.audience, kind: textKind })}
          ${settingField({ path: 'jwtAuth.jwksUrl', label: 'JWKS URL', value: jwt.jwksUrl, kind: textKind, hint: '优先使用非对称 JWKS' })}
          ${settingField({ path: 'jwtAuth.hmacSecret', label: 'HMAC Secret', value: jwt.hmacSecret, kind: 'password', hint: '对称 HS* 校验时使用，优先 JWKS' })}
          ${settingField({ path: 'jwtAuth.algorithms', label: '允许算法', value: jwt.algorithms, kind: 'strlist', hint: '逗号分隔，例如 RS256, ES256；拒绝 alg=none' })}
          ${settingField({ path: 'jwtAuth.userClaim', label: '用户 Claim', value: jwt.userClaim, kind: textKind, hint: '默认 sub' })}
          ${settingField({ path: 'jwtAuth.groupsClaim', label: '组 Claim', value: jwt.groupsClaim, kind: textKind, hint: '默认 groups' })}
          ${settingField({ path: 'jwtAuth.allowedGroups', label: '允许的组', value: jwt.allowedGroups, kind: 'strlist', hint: '逗号分隔，留空不限制' })}
          ${settingField({ path: 'jwtAuth.modelsClaim', label: '模型 Claim', value: jwt.modelsClaim, kind: textKind, hint: '默认 models' })}
          ${settingField({ path: 'jwtAuth.allowedModels', label: '允许的模型', value: jwt.allowedModels, kind: 'strlist', hint: '逗号分隔，留空不限制' })}
          ${settingField({ path: 'jwtAuth.teamClaim', label: '团队 Claim', value: jwt.teamClaim, kind: textKind, hint: '默认 team' })}
          ${settingField({ path: 'jwtAuth.defaultTeam', label: '默认团队', value: jwt.defaultTeam, kind: textKind })}
          ${settingField({ path: 'jwtAuth.orgClaim', label: '组织 Claim', value: jwt.orgClaim, kind: textKind, hint: '默认 org' })}
          ${settingField({ path: 'jwtAuth.jwksRefreshSec', label: 'JWKS 刷新间隔', value: jwt.jwksRefreshSec, unit: '秒', min: 30, max: 86400, step: 30 })}
          ${settingField({ path: 'jwtAuth.timeoutMs', label: '请求超时', value: jwt.timeoutMs, unit: 'ms', min: 100, max: 60000, step: 100 })}
          ${settingField({ path: 'jwtAuth.tlsCaFile', label: 'TLS CA 文件', value: jwt.tlsCaFile, kind: textKind })}
          ${boolField({ path: 'jwtAuth.insecureSkipVerify', label: '跳过 TLS 校验', value: jwt.insecureSkipVerify, desc: '仅测试/自签环境使用', span: 'span-all' })}
        </div>
      </details>
      <details class="settings-subsection">
        <summary>反向代理 Header SSO（oauth2-proxy / Authentik / Authelia）</summary>
        <div class="form-grid cols-3">
          ${boolField({ path: 'sso.enabled', label: '启用 Header SSO', value: sso.enabled, desc: '仅信任 trustedProxies 中的来源', span: 'span-all' })}
          ${settingField({ path: 'sso.headerUser', label: '用户 Header', value: sso.headerUser, kind: textKind, hint: '例如 X-Auth-Request-User' })}
          ${settingField({ path: 'sso.headerEmail', label: '邮箱 Header', value: sso.headerEmail, kind: textKind })}
          ${settingField({ path: 'sso.headerGroups', label: '组 Header', value: sso.headerGroups, kind: textKind })}
          ${settingField({ path: 'sso.adminGroups', label: '管理员组', value: sso.adminGroups, kind: 'strlist', hint: '逗号分隔' })}
          ${settingField({ path: 'sso.superuserGroups', label: '超级用户组', value: sso.superuserGroups, kind: 'strlist', hint: '逗号分隔' })}
          ${selectField({ path: 'sso.defaultRole', label: '默认角色', value: sso.defaultRole || 'viewer', options: roleOpts })}
          ${settingField({ path: 'sso.trustedProxies', label: '受信任代理 CIDR', value: sso.trustedProxies, kind: 'strlist', hint: '逗号分隔，例如 10.0.0.0/8, 192.168.0.0/16' })}
        </div>
      </details>
    </section>

    <section class="card settings-card" data-cat="security" id="security-encryption-card" style="grid-column:1/-1">
      <div class="settings-card-head">
        <h2 class="settings-card-title">${icon('i-shield', 'sm')}静态加密、安全响应头与 CORS</h2>
      </div>
      <details class="settings-subsection" open>
        <summary>静态加密（encryption）</summary>
        <div class="form-grid cols-3">
          ${boolField({ path: 'encryption.enabled', label: '启用静态加密', value: enc.enabled, desc: '对 config.json 与 api-keys.json 的敏感字段做字段级加密', span: 'span-all', hint: '主密钥/Token 只从环境变量（AIRU_MASTER_KEY / VAULT_ADDR+AIRU_VAULT_TOKEN / AWS_*）或 0600 密钥文件读取；密钥缺失或错误时拒绝启动。' })}
          ${selectField({ path: 'encryption.keySource', label: '密钥来源', value: enc.keySource || 'local', options: [['local', 'local（本地 AES-256-GCM）'], ['vault', 'vault（Vault KV v2 拉取主密钥）'], ['vault-transit', 'vault-transit（Vault Transit）'], ['aws-kms', 'aws-kms（AWS KMS）']] })}
          ${settingField({ path: 'encryption.keyFile', label: '本地密钥文件', value: enc.keyFile, kind: textKind, hint: '0600 权限，含 32 字节主密钥' })}
          ${settingField({ path: 'encryption.previousKeyFiles', label: '旧密钥文件列表', value: enc.previousKeyFiles, kind: 'strlist', hint: '逗号分隔，用于 --rekey 轮换时解密旧密文' })}
          ${settingField({ path: 'encryption.vaultAddr', label: 'Vault 地址', value: enc.vaultAddr, kind: textKind, hint: '留空取 VAULT_ADDR / AIRU_VAULT_ADDR' })}
          ${settingField({ path: 'encryption.vaultSecretPath', label: 'Vault Secret 路径', value: enc.vaultSecretPath, kind: textKind, hint: '默认 secret/data/airu' })}
          ${settingField({ path: 'encryption.vaultKeyField', label: 'Vault 密钥字段', value: enc.vaultKeyField, kind: textKind, hint: '默认 masterKey' })}
          ${settingField({ path: 'encryption.vaultTransitKey', label: 'Vault Transit Key', value: enc.vaultTransitKey, kind: textKind })}
          ${settingField({ path: 'encryption.awsRegion', label: 'AWS 区域', value: enc.awsRegion, kind: textKind, hint: '留空取 AWS_REGION / AWS_DEFAULT_REGION' })}
          ${settingField({ path: 'encryption.awsKmsKeyId', label: 'AWS KMS Key ID', value: enc.awsKmsKeyId, kind: textKind })}
          ${settingField({ path: 'encryption.awsKmsEndpoint', label: 'AWS KMS Endpoint', value: enc.awsKmsEndpoint, kind: textKind, hint: '可选，VPC Endpoint 或本地兼容服务' })}
        </div>
      </details>
      <details class="settings-subsection">
        <summary>安全响应头与 CORS</summary>
        <div class="form-grid cols-3">
          ${boolField({ path: 'securityHeaders.enabled', label: '启用安全响应头', value: sh.enabled, desc: 'CSP / nosniff / X-Frame-Options / Referrer-Policy / Permissions-Policy' })}
          ${settingField({ path: 'securityHeaders.csp', label: 'Content-Security-Policy', value: sh.csp, kind: textKind, span: 'span-2' })}
          ${settingField({ path: 'securityHeaders.frameOptions', label: 'X-Frame-Options', value: sh.frameOptions, kind: textKind })}
          ${settingField({ path: 'securityHeaders.referrerPolicy', label: 'Referrer-Policy', value: sh.referrerPolicy, kind: textKind })}
          ${settingField({ path: 'securityHeaders.permissionsPolicy', label: 'Permissions-Policy', value: sh.permissionsPolicy, kind: textKind })}
          ${boolField({ path: 'cors.enabled', label: '启用 CORS', value: cors.enabled, desc: '允许浏览器跨域直接调用推理接口' })}
          ${settingField({ path: 'cors.allowOrigins', label: '允许的 Origins', value: cors.allowOrigins, kind: 'strlist', hint: '逗号分隔；allowCredentials=true 时不能使用 *' })}
          ${settingField({ path: 'cors.allowMethods', label: '允许的 Methods', value: cors.allowMethods, kind: 'strlist', hint: '逗号分隔' })}
          ${settingField({ path: 'cors.allowHeaders', label: '允许的 Headers', value: cors.allowHeaders, kind: 'strlist', hint: '逗号分隔' })}
          ${settingField({ path: 'cors.exposeHeaders', label: '暴露的 Headers', value: cors.exposeHeaders, kind: 'strlist', hint: '逗号分隔' })}
          ${boolField({ path: 'cors.allowCredentials', label: '允许凭据', value: cors.allowCredentials, desc: 'Access-Control-Allow-Credentials: true' })}
          ${settingField({ path: 'cors.maxAgeSec', label: '预检缓存时间', value: cors.maxAgeSec, unit: '秒', min: 0, max: 86400, step: 60 })}
        </div>
      </details>
    </section>

    <section class="card settings-card" data-cat="observability" id="observability-card" style="grid-column:1/-1">
      <div class="settings-card-head">
        <h2 class="settings-card-title">${icon('i-activity', 'sm')}指标、Tracing 与审计外发（observability）</h2>
      </div>
      <details class="settings-subsection" open>
        <summary>Prometheus / pprof</summary>
        <div class="form-grid cols-3">
          ${boolField({ path: 'observability.metricsEnabled', label: '启用 /metrics', value: obs.metricsEnabled, desc: '暴露 Prometheus 指标' })}
          ${settingField({ path: 'observability.metricsPath', label: '指标路径', value: obs.metricsPath, kind: textKind, hint: '默认 /metrics' })}
          ${boolField({ path: 'observability.metricsRequireAuth', label: '指标需要认证', value: obs.metricsRequireAuth, desc: '要求管理员/令牌认证后访问 /metrics' })}
          ${boolField({ path: 'observability.pprofEnabled', label: '启用 pprof', value: obs.pprofEnabled, desc: '需要管理员认证的 /debug/pprof/' })}
        </div>
      </details>
      <details class="settings-subsection">
        <summary>OpenTelemetry Tracing（OTLP/HTTP JSON）</summary>
        <div class="form-grid cols-3">
          ${boolField({ path: 'observability.tracing.enabled', label: '启用 Tracing', value: tr.enabled, desc: '导出推理请求 span 到 OTLP/HTTP 端点', span: 'span-all' })}
          ${settingField({ path: 'observability.tracing.otlpEndpoint', label: 'OTLP Endpoint', value: tr.otlpEndpoint, kind: textKind, hint: '例如 http://collector:4318/v1/traces' })}
          ${settingField({ path: 'observability.tracing.serviceName', label: 'Service Name', value: tr.serviceName, kind: textKind, hint: '默认 airu' })}
          ${settingField({ path: 'observability.tracing.sampleRate', label: '采样率', value: tr.sampleRate, unit: '0-1', min: 0, max: 1, step: 0.01 })}
          ${boolField({ path: 'observability.tracing.insecure', label: '跳过 TLS 校验', value: tr.insecure, desc: '仅测试/受信网络使用' })}
          ${settingField({ path: 'observability.tracing.tlsCaFile', label: 'TLS CA 文件', value: tr.tlsCaFile, kind: textKind })}
          ${settingField({ path: 'observability.tracing.timeoutMs', label: '导出超时', value: tr.timeoutMs, unit: 'ms', min: 100, max: 60000, step: 100 })}
          ${settingField({ path: 'observability.tracing.batchSize', label: '批量大小', value: tr.batchSize, unit: '条', min: 1, max: 10000, step: 1 })}
          ${settingField({ path: 'observability.tracing.flushIntervalMs', label: 'Flush 间隔', value: tr.flushIntervalMs, unit: 'ms', min: 100, max: 600000, step: 100 })}
          ${settingField({ path: 'observability.tracing.maxQueueSize', label: '队列上限', value: tr.maxQueueSize, unit: '条', min: 1, max: 1000000, step: 1 })}
          ${settingField({ path: 'observability.tracing.retryMax', label: '最大重试次数', value: tr.retryMax, unit: '次', min: 0, max: 20, step: 1 })}
          ${settingField({ path: 'observability.tracing.retryBackoffMs', label: '重试退避', value: tr.retryBackoffMs, unit: 'ms', min: 0, max: 60000, step: 100 })}
          ${kvField({ path: 'observability.tracing.headers', label: 'OTLP 请求头', value: tr.headers || {}, span: 'span-all', hint: 'Bearer Token / API Key 等；启用静态加密时随配置封存' })}
        </div>
      </details>
      <details class="settings-subsection">
        <summary>审计日志文件与外发（audit / ship）</summary>
        <div class="form-grid cols-3">
          ${boolField({ path: 'observability.audit.enabled', label: '启用审计日志', value: aud.enabled, desc: '记录管理操作到 audit.jsonl' })}
          ${settingField({ path: 'observability.audit.maxEntries', label: '内存最大条数', value: aud.maxEntries, unit: '条', min: 100, max: 1000000, step: 100 })}
          ${settingField({ path: 'observability.audit.maxFileMb', label: '审计文件大小上限', value: aud.maxFileMb, unit: 'MB', min: 1, max: 4096, step: 1 })}
          ${boolField({ path: 'observability.audit.ship.enabled', label: '启用审计外发', value: ship.enabled, desc: '异步推送审计条目，不阻塞请求', span: 'span-all' })}
          ${selectField({ path: 'observability.audit.ship.type', label: '外发类型', value: ship.type || 'webhook', options: [['webhook', 'Webhook（JSON POST）'], ['syslog', 'Syslog（RFC5424）']] })}
          ${settingField({ path: 'observability.audit.ship.url', label: '目标地址', value: ship.url, kind: textKind, hint: 'Webhook URL 或 syslog host:port / udp:// / tcp://' })}
          ${selectField({ path: 'observability.audit.ship.protocol', label: 'Syslog 协议', value: ship.protocol || 'udp', options: [['udp', 'UDP'], ['tcp', 'TCP']] })}
          ${settingField({ path: 'observability.audit.ship.timeoutMs', label: '外发超时', value: ship.timeoutMs, unit: 'ms', min: 100, max: 60000, step: 100 })}
          ${kvField({ path: 'observability.audit.ship.headers', label: '外发 Headers', value: ship.headers || {}, span: 'span-all', hint: 'Webhook 自定义请求头；敏感值启用静态加密时封存' })}
        </div>
      </details>
    </section>

    <section class="card settings-card" data-cat="integrations" id="policy-integrations-card" style="grid-column:1/-1">
      <div class="settings-card-head">
        <h2 class="settings-card-title">${icon('i-zap', 'sm')}策略钩子、护栏与内容审核</h2>
      </div>
      <details class="settings-subsection" open>
        <summary>外部策略钩子（hooks.preRequest / postResponse）</summary>
        <div class="form-grid cols-3">
          ${boolField({ path: 'hooks.enabled', label: '启用策略钩子', value: hk.enabled, desc: '转发前后调用外部 HTTP 策略服务', span: 'span-all' })}
        </div>
        <div class="form-grid cols-2" style="margin-top:10px">
          <div>
            <div class="field-label" style="margin-bottom:6px">前置钩子 preRequest</div>
            <div class="form-grid cols-2">
              ${boolField({ path: 'hooks.preRequest.enabled', label: '启用前置钩子', value: pre.enabled, desc: '请求转发前调用' })}
              ${selectField({ path: 'hooks.preRequest.failureMode', label: '失败策略', value: pre.failureMode || 'open', options: [['open', 'fail-open（放行）'], ['closed', 'fail-closed（拒绝）']] })}
              ${settingField({ path: 'hooks.preRequest.url', label: 'URL', value: pre.url, kind: 'text', span: 'span-all' })}
              ${settingField({ path: 'hooks.preRequest.timeoutMs', label: '超时', value: pre.timeoutMs, unit: 'ms', min: 100, max: 60000, step: 100, span: 'span-all' })}
              ${kvField({ path: 'hooks.preRequest.headers', label: 'Headers', value: pre.headers || {}, span: 'span-all' })}
            </div>
          </div>
          <div>
            <div class="field-label" style="margin-bottom:6px">后置钩子 postResponse</div>
            <div class="form-grid cols-2">
              ${boolField({ path: 'hooks.postResponse.enabled', label: '启用后置钩子', value: post.enabled, desc: '收到上游响应后调用（非流式）' })}
              ${selectField({ path: 'hooks.postResponse.failureMode', label: '失败策略', value: post.failureMode || 'open', options: [['open', 'fail-open（放行）'], ['closed', 'fail-closed（拒绝）']] })}
              ${settingField({ path: 'hooks.postResponse.url', label: 'URL', value: post.url, kind: 'text', span: 'span-all' })}
              ${settingField({ path: 'hooks.postResponse.timeoutMs', label: '超时', value: post.timeoutMs, unit: 'ms', min: 100, max: 60000, step: 100, span: 'span-all' })}
              ${kvField({ path: 'hooks.postResponse.headers', label: 'Headers', value: post.headers || {}, span: 'span-all' })}
            </div>
          </div>
        </div>
      </details>
      <details class="settings-subsection">
        <summary>内置护栏（guardrails）与外部审核（moderation）</summary>
        <div class="form-grid cols-3">
          ${boolField({ path: 'guardrails.enabled', label: '启用护栏', value: gr.enabled, desc: '启用内置 PII 脱敏 / 提示词注入 / 内容拦截规则', span: 'span-all' })}
          ${boolField({ path: 'guardrails.pii.enabled', label: 'PII 脱敏', value: pii.enabled, desc: '按正则识别并脱敏邮箱/手机号/证件/银行卡等', span: 'span-all' })}
          ${settingField({ path: 'guardrails.pii.types', label: 'PII 类型', value: pii.types, kind: 'strlist', hint: '逗号分隔，例如 email, phone, idcard, bankcard' })}
          ${settingField({ path: 'guardrails.pii.replacement', label: '脱敏占位符', value: pii.replacement, kind: 'text', hint: '默认 [REDACTED]' })}
          ${boolField({ path: 'guardrails.promptInjection.enabled', label: '提示词注入检测', value: pi.enabled, desc: '检测常见注入模式' })}
          ${selectField({ path: 'guardrails.promptInjection.action', label: '注入处理动作', value: pi.action || 'block', options: [['block', 'block（拦截）'], ['log', 'log（仅记录）']] })}
          ${settingField({ path: 'guardrails.promptInjection.extraPatterns', label: '额外注入正则', value: pi.extraPatterns, kind: 'strlist', hint: '逗号分隔（复杂正则建议用 JSON 导入）' })}
          ${settingField({ path: 'guardrails.blockPatterns', label: '自定义拦截正则', value: gr.blockPatterns, kind: 'strlist', hint: '逗号分隔；命中即拦截' })}
          ${settingField({ path: 'guardrails.maxPromptChars', label: '最大提示词字符数', value: gr.maxPromptChars, unit: '字符', min: 0, max: 1000000, step: 1000, hint: '0 = 不限制' })}
          ${boolField({ path: 'guardrails.moderation.enabled', label: '启用外部内容审核', value: mod.enabled, desc: '调用 OpenAI 兼容 /moderations 或简单 JSON 服务', span: 'span-all' })}
          ${settingField({ path: 'guardrails.moderation.url', label: '审核服务 URL', value: mod.url, kind: 'text' })}
          ${settingField({ path: 'guardrails.moderation.apiKey', label: '审核 API Key', value: mod.apiKey, kind: 'password' })}
          ${settingField({ path: 'guardrails.moderation.model', label: '审核模型', value: mod.model, kind: 'text', hint: '可选' })}
          ${settingField({ path: 'guardrails.moderation.timeoutMs', label: '审核超时', value: mod.timeoutMs, unit: 'ms', min: 100, max: 60000, step: 100 })}
          ${selectField({ path: 'guardrails.moderation.failureMode', label: '审核失败策略', value: mod.failureMode || 'open', options: [['open', 'fail-open'], ['closed', 'fail-closed']] })}
          ${selectField({ path: 'guardrails.moderation.action', label: '审核命中动作', value: mod.action || 'block', options: [['block', 'block（拦截）'], ['log', 'log（仅记录）']] })}
          ${boolField({ path: 'guardrails.moderation.checkInput', label: '检查输入', value: mod.checkInput, desc: '审核请求内容' })}
          ${boolField({ path: 'guardrails.moderation.checkOutput', label: '检查输出', value: mod.checkOutput, desc: '审核非流式响应内容' })}
          ${kvField({ path: 'guardrails.moderation.headers', label: '审核 Headers', value: mod.headers || {}, span: 'span-all' })}
        </div>
      </details>
    </section>

    <section class="card settings-card" data-cat="integrations" id="billing-config-card" style="grid-column:1/-1">
      <div class="settings-card-head">
        <h2 class="settings-card-title">${icon('i-activity', 'sm')}计费、发票与 Webhook（billing）</h2>
      </div>
      <div class="form-grid cols-3">
        ${settingField({ path: 'billing.currency', label: '货币代码', value: bill.currency, kind: 'text', hint: '默认 USD' })}
        ${boolField({ path: 'billing.ledgerEnabled', label: '启用用量账本', value: bill.ledgerEnabled, desc: '持久化月度与小时账本' })}
        ${settingField({ path: 'billing.ledgerMaxMonths', label: '账本保留月数', value: bill.ledgerMaxMonths, unit: '月', min: 1, max: 120, step: 1 })}
        ${settingField({ path: 'billing.taxRatePercent', label: '税率', value: bill.taxRatePercent, unit: '%', min: 0, max: 100, step: 0.01 })}
        ${settingField({ path: 'billing.invoicePrefix', label: '发票编号前缀', value: bill.invoicePrefix, kind: 'text', hint: '默认 INV' })}
      </div>
      <details class="settings-subsection">
        <summary>外部计费 Webhook（billing.webhook）</summary>
        <div class="form-grid cols-3">
          ${boolField({ path: 'billing.webhook.enabled', label: '启用计费 Webhook', value: bw.enabled, desc: '结算/同步时推送发票 JSON' })}
          ${boolField({ path: 'billing.webhook.autoPush', label: '结算自动推送', value: bw.autoPush, desc: '归档发票后自动推送' })}
          ${settingField({ path: 'billing.webhook.timeoutMs', label: '推送超时', value: bw.timeoutMs, unit: 'ms', min: 100, max: 30000, step: 100 })}
          ${settingField({ path: 'billing.webhook.url', label: 'Webhook URL', value: bw.url, kind: 'text', span: 'span-2' })}
          ${settingField({ path: 'billing.webhook.secret', label: 'HMAC Secret', value: bw.secret, kind: 'password', hint: '接收端校验 X-Airu-Signature: sha256=<HMAC>' })}
          ${kvField({ path: 'billing.webhook.headers', label: 'Webhook Headers', value: bw.headers || {}, span: 'span-all' })}
        </div>
      </details>
    </section>

    <section class="card settings-card" data-cat="storage" id="cluster-card" style="grid-column:1/-1">
      <div class="settings-card-head">
        <h2 class="settings-card-title">${icon('i-server', 'sm')}集群控制面同步与选主（cluster）</h2>
        <span class="pill outline">实验性 · HMAC 签名不加密</span>
      </div>
      <div class="form-grid cols-3">
        ${boolField({ path: 'cluster.enabled', label: '启用集群同步', value: cl.enabled, desc: 'Peer 间同步配置 / API Key / auth-state 与登出撤销', span: 'span-all', hint: '需设置环境变量 AIRU_CLUSTER_SECRET；Peer 快照为明文/HMAC 签名，请使用可信网络或 TLS。' })}
        ${settingField({ path: 'cluster.nodeId', label: '节点 ID', value: cl.nodeId, kind: 'text', hint: '留空自动生成' })}
        ${settingField({ path: 'cluster.peers', label: 'Peer 地址列表', value: cl.peers, kind: 'strlist', hint: '逗号分隔，例如 http://10.0.0.2:8080, http://10.0.0.3:8080' })}
        ${settingField({ path: 'cluster.syncIntervalMs', label: '同步间隔', value: cl.syncIntervalMs, unit: 'ms', min: 500, max: 600000, step: 500 })}
        ${boolField({ path: 'cluster.leaderElection', label: 'Redis 租约选主', value: cl.leaderElection, desc: '启用分布式 Redis 时选主，由 leader 协调控制面快照' })}
        ${settingField({ path: 'cluster.leaderTtlSec', label: 'Leader 租约 TTL', value: cl.leaderTtlSec, unit: '秒', min: 5, max: 300, step: 1 })}
      </div>
    </section>

    <section class="card settings-card" data-cat="orgs" id="orgs-page-link-card" style="grid-column:1/-1">
      <div class="settings-card-head">
        <h2 class="settings-card-title">${icon('i-server', 'sm')}团队与预算（teams）</h2>
      </div>
      <p class="hint" style="margin-top:0">团队（归属组织、团队日/月预算）已迁移到独立的「组织与团队」页面进行结构化编辑；点击下方按钮前往。</p>
      <button type="button" class="btn btn-primary" data-action="goto-tab" data-tab="organizations">${icon('i-server', 'sm')}打开组织与团队页面</button>
    </section>`;
}

function settingsFormulaText(w, fs) {
  const f = fs || {};
  const waitFull = Number(f.waiting) > 0 ? Number(f.waiting) : 4;
  const runFull = Number(f.running) > 0 ? Number(f.running) : 32;
  if (state.lang === 'zh') {
    return `Score_i = (${fmtNum(w.kvCache, 1)}·KV Cache + ${fmtNum(w.waiting, 1)}·min(排队/${waitFull}, 1) + ${fmtNum(w.running, 1)}·min(运行中/${runFull}, 1) + ${fmtNum(w.npuUtil, 1)}·NPU利用率 + ${fmtNum(w.npuHbm, 1)}·HBM + ${fmtNum(w.npuTemp, 1)}·温度惩罚 + ${fmtNum(w.inflight, 1)}·在途Token/容量 + ${fmtNum(w.queue, 1)}·(活跃+排队)/(并发上限+排队) + ${fmtNum(w.prefixCache, 1)}·(1-前缀缓存命中率)) ÷ 实例权重`;
  }
  return `Score_i = (${fmtNum(w.kvCache, 1)}·KV Cache + ${fmtNum(w.waiting, 1)}·min(queue/${waitFull}, 1) + ${fmtNum(w.running, 1)}·min(running/${runFull}, 1) + ${fmtNum(w.npuUtil, 1)}·accelerator util + ${fmtNum(w.npuHbm, 1)}·HBM + ${fmtNum(w.npuTemp, 1)}·temp penalty + ${fmtNum(w.inflight, 1)}·in-flight tokens/capacity + ${fmtNum(w.queue, 1)}·(active+queued)/(limit+queued) + ${fmtNum(w.prefixCache, 1)}·(1-prefix cache hit rate)) ÷ upstream weight`;
}

// ---- 模型调用端口（listeners）编辑 ----
function listenerRowHtml(l, idx, models) {
  const selected = new Set(Array.isArray(l && l.models) ? l.models : []);
  const checks = (models || []).map((m) => `<label class="check listener-model"><input type="checkbox" data-listener-models="${idx}" value="${esc(m.name)}" ${selected.has(m.name) ? 'checked' : ''}><span class="mono">${esc(m.name)}</span></label>`).join('');
  return `<div class="listener-row" data-listener-row="${idx}">
    <div class="field listener-port-field">
      <label for="listener-port-${idx}">端口 <span class="req">*</span></label>
      <input class="input mono" id="listener-port-${idx}" type="number" min="1" max="65535" step="1" data-listener-field="port" data-listener-index="${idx}" value="${esc(l && l.port != null ? l.port : '')}" placeholder="例如 8081">
    </div>
    <div class="field listener-host-field">
      <label for="listener-host-${idx}">监听地址（可选）</label>
      <input class="input mono" id="listener-host-${idx}" data-listener-field="host" data-listener-index="${idx}" value="${esc((l && l.host) || '')}" placeholder="留空 = 默认监听地址" autocomplete="off">
    </div>
    <div class="field listener-models-field">
      <span class="field-label">开放模型（都不勾选 = 该端口开放全部模型）</span>
      <div class="listener-model-list">${checks || '<span class="faint">尚未配置模型路由，请先在「模型路由」中添加模型</span>'}</div>
    </div>
    <div class="listener-row-actions">
      <button type="button" class="btn btn-sm btn-danger" data-action="listener-remove" data-index="${idx}" title="删除该监听端口">${icon('i-trash', 'sm')}删除</button>
    </div>
  </div>`;
}

function listenersEditorHtml(list, models) {
  const arr = Array.isArray(list) ? list : [];
  return arr.length
    ? arr.map((l, i) => listenerRowHtml(l, i, models)).join('')
    : '<div class="listener-empty">尚未添加独立监听端口：当前使用网关主端口（默认 8080）统一提供全部模型。点击右上角「添加监听端口」可按模型分配不同端口。</div>';
}

function renderListenersEditor() {
  const box = byId('listeners-editor');
  if (!box) return;
  const draft = state.settingsDraft || {};
  const models = (state.config && state.config.models) || [];
  box.innerHTML = listenersEditorHtml(draft.listeners || [], models);
}

function readListenerRowsFromDom() {
  const box = byId('listeners-editor');
  if (!box) return [];
  return Array.from(box.querySelectorAll('[data-listener-row]')).map((row) => {
    const portEl = row.querySelector('[data-listener-field="port"]');
    const hostEl = row.querySelector('[data-listener-field="host"]');
    const rawPort = portEl ? String(portEl.value).trim() : '';
    const port = rawPort === '' ? NaN : Number(rawPort);
    const host = hostEl ? hostEl.value.trim() : '';
    const models = Array.from(row.querySelectorAll('input[data-listener-models]:checked')).map((el) => el.value);
    return { port, host, models };
  });
}

function syncListenersDraftFromDom() {
  if (!state.settingsDraft) state.settingsDraft = cloneSettings(state.config);
  state.settingsDraft.listeners = readListenerRowsFromDom().map((r) => ({
    port: Number.isFinite(r.port) ? r.port : '',
    host: r.host,
    models: r.models.slice(),
  }));
}

function addListenerRow() {
  if (!state.settingsDraft) state.settingsDraft = cloneSettings(state.config);
  syncListenersDraftFromDom();
  const list = Array.isArray(state.settingsDraft.listeners) ? state.settingsDraft.listeners : [];
  const used = new Set(list.map((l) => Number(l.port)).filter((n) => Number.isFinite(n)));
  let nextPort = 8081;
  while (used.has(nextPort) || nextPort === 8080) nextPort += 1;
  list.push({ port: nextPort, host: '', models: [] });
  state.settingsDraft.listeners = list;
  renderListenersEditor();
  const input = byId(`listener-port-${list.length - 1}`);
  if (input) {
    try { input.focus(); input.select(); } catch { /* ignore */ }
  }
}

function removeListenerRow(index) {
  if (!state.settingsDraft) state.settingsDraft = cloneSettings(state.config);
  syncListenersDraftFromDom();
  const list = Array.isArray(state.settingsDraft.listeners) ? state.settingsDraft.listeners : [];
  if (!Number.isInteger(index) || index < 0 || index >= list.length) return;
  list.splice(index, 1);
  state.settingsDraft.listeners = list;
  renderListenersEditor();
}

// ---- 忙闲时（timeSchedule）编辑 ----
const SCHEDULE_DAYS = [['mon', '周一'], ['tue', '周二'], ['wed', '周三'], ['thu', '周四'], ['fri', '周五'], ['sat', '周六'], ['sun', '周日']];

function scheduleWindowRowHtml(w, idx) {
  const selected = new Set(Array.isArray(w && w.days) ? w.days.map((d) => String(d).toLowerCase()) : []);
  const days = SCHEDULE_DAYS.map(([v, label]) => `<label class="check schedule-day"><input type="checkbox" data-schedule-day value="${v}" ${selected.has(v) ? 'checked' : ''}><span>${label}</span></label>`).join('');
  const start = (w && w.start) || '09:00';
  const end = (w && w.end) || '18:00';
  return `<div class="schedule-row" data-schedule-row="${idx}">
    <div class="field schedule-days-field">
      <span class="field-label">星期（可多选）</span>
      <div class="schedule-days">${days}</div>
    </div>
    <div class="field">
      <label for="schedule-start-${idx}">开始时间</label>
      <input class="input mono" id="schedule-start-${idx}" type="time" data-schedule-field="start" value="${esc(start)}" aria-label="开始时间">
    </div>
    <div class="field">
      <label for="schedule-end-${idx}">结束时间</label>
      <input class="input mono" id="schedule-end-${idx}" type="time" data-schedule-field="end" value="${esc(end)}" aria-label="结束时间">
    </div>
    <div class="schedule-row-actions">
      <button type="button" class="btn btn-sm btn-danger" data-action="schedule-remove" data-index="${idx}" title="删除该时段">${icon('i-trash', 'sm')}删除</button>
    </div>
  </div>`;
}

function scheduleWindowsHtml(list) {
  const arr = Array.isArray(list) ? list : [];
  return arr.length ? arr.map((w, i) => scheduleWindowRowHtml(w || {}, i)).join('') : '<div class="listener-empty">尚未配置时段。启用忙闲时后至少需要添加一个时段。</div>';
}

function renderTimeScheduleEditor() {
  const box = byId('time-schedule-windows');
  if (!box) return;
  const draft = state.settingsDraft || cloneSettings(state.config);
  const ts = draft.timeSchedule || {};
  box.innerHTML = scheduleWindowsHtml(ts.windows || []);
}

function readScheduleWindowsRawFromDom() {
  const box = byId('time-schedule-windows');
  if (!box) return [];
  return Array.from(box.querySelectorAll('[data-schedule-row]')).map((row) => {
    const days = Array.from(row.querySelectorAll('input[data-schedule-day]:checked')).map((el) => el.value);
    const startEl = row.querySelector('[data-schedule-field="start"]');
    const endEl = row.querySelector('[data-schedule-field="end"]');
    return { days, start: startEl ? String(startEl.value || '') : '', end: endEl ? String(endEl.value || '') : '' };
  });
}

function readScheduleWindowsFromDom() {
  const box = byId('time-schedule-windows');
  if (!box) return [];
  return readScheduleWindowsRawFromDom().map((w, idx) => {
    const label = `第 ${idx + 1} 个时段`;
    if (!w.days.length) throw new Error(`${label}至少需要选择一天`);
    if (!w.start || !w.end) throw new Error(`${label}请填写开始与结束时间`);
    if (!/^([01][0-9]|2[0-3]):[0-5][0-9]$/.test(w.start) || !/^([01][0-9]|2[0-3]):[0-5][0-9]$/.test(w.end)) throw new Error(`${label}的时间格式无效`);
    if (w.start === w.end) throw new Error(`${label}的开始与结束时间不能相同`);
    return w;
  });
}

function syncTimeScheduleDraftFromDom() {
  if (!state.settingsDraft) state.settingsDraft = cloneSettings(state.config);
  if (!state.settingsDraft.timeSchedule || typeof state.settingsDraft.timeSchedule !== 'object') {
    state.settingsDraft.timeSchedule = { enabled: false, timezone: 'Local', mode: 'busy', windows: [] };
  }
  state.settingsDraft.timeSchedule.windows = readScheduleWindowsRawFromDom();
}

function addScheduleRow() {
  if (!state.settingsDraft) state.settingsDraft = cloneSettings(state.config);
  syncTimeScheduleDraftFromDom();
  const ts = state.settingsDraft.timeSchedule;
  ts.windows = Array.isArray(ts.windows) ? ts.windows : [];
  ts.windows.push({ days: ['mon', 'tue', 'wed', 'thu', 'fri'], start: '09:00', end: '18:00' });
  renderTimeScheduleEditor();
  const rows = document.querySelectorAll('#time-schedule-windows [data-schedule-row]');
  const last = rows[rows.length - 1];
  if (last) { const input = last.querySelector('[data-schedule-field="start"]'); if (input) { try { input.focus(); } catch { /* ignore */ } } }
  validateSettingsLive();
}

function removeScheduleRow(index) {
  if (!state.settingsDraft) state.settingsDraft = cloneSettings(state.config);
  syncTimeScheduleDraftFromDom();
  const list = state.settingsDraft.timeSchedule.windows || [];
  if (!Number.isInteger(index) || index < 0 || index >= list.length) return;
  list.splice(index, 1);
  state.settingsDraft.timeSchedule.windows = list;
  renderTimeScheduleEditor();
  validateSettingsLive();
}

function openTimeScheduleSettings() {
  state.settingsCat = 'traffic';
  setTab('settings');
  setTimeout(() => {
    const card = byId('time-schedule-card');
    if (card) { try { card.scrollIntoView({ block: 'start', behavior: 'smooth' }); } catch { /* ignore */ } }
  }, 80);
}

function previewUpstreamMachineCount(up) {
  const explicit = Number(up && up.machineCount);
  if (Number.isFinite(explicit) && explicit >= 1) return { n: Math.max(1, Math.trunc(explicit)), auto: false };
  const raw = String((up && up.monitor && up.monitor.npuTarget) || '');
  const hosts = new Set();
  for (const part of raw.split(/[,\s，]+/)) {
    let h = part.trim().toLowerCase();
    if (!h) continue;
    h = h.replace(/^[a-z][a-z0-9+.-]*:\/\//, '');
    const slash = h.indexOf('/');
    if (slash >= 0) h = h.slice(0, slash);
    if (h.startsWith('[')) { const end = h.indexOf(']'); if (end > 0) { hosts.add(h.slice(0, end + 1)); continue; } }
    const colon = h.indexOf(':');
    if (colon > 0 && h.indexOf(':', colon + 1) === -1) h = h.slice(0, colon);
    if (h) hosts.add(h);
  }
  return { n: hosts.size || 1, auto: true };
}

const ORG_RATE_FIELDS = [
  ['rpm', 'RPM'], ['tpm', 'TPM'], ['concurrency', '并发'], ['dailyRequests', '日请求'],
  ['dailyTokens', '日 Token'], ['monthlyRequests', '月请求'], ['monthlyTokens', '月 Token'],
];

function orgRowHtml(org, idx) {
  const o = org || {};
  const rl = o.rateLimit || {};
  const num = (v) => (Number.isFinite(Number(v)) ? esc(String(Number(v))) : '');
  return `<details class="card" style="padding:10px 12px;margin-bottom:8px" data-org-row="${idx}">
    <summary style="cursor:pointer;font-weight:600">${esc(o.name || `未命名组织 #${idx + 1}`)} ${o.dailyBudgetUsd || o.monthlyBudgetUsd ? `<span class="faint">预算 $${esc(String(o.dailyBudgetUsd || 0))}/日 · $${esc(String(o.monthlyBudgetUsd || 0))}/月</span>` : ''}</summary>
    <div class="form-grid cols-3" style="margin-top:10px">
      <div class="field"><label>组织名称 <span class="req">*</span></label><input class="input mono" data-org-field="name" value="${esc(o.name || '')}" placeholder="例如 acme"></div>
      <div class="field"><label>每日预算（USD，0=不限）</label><input class="input mono" type="number" min="0" step="0.01" data-org-field="dailyBudgetUsd" value="${num(o.dailyBudgetUsd)}"></div>
      <div class="field"><label>每月预算（USD，0=不限）</label><input class="input mono" type="number" min="0" step="0.01" data-org-field="monthlyBudgetUsd" value="${num(o.monthlyBudgetUsd)}"></div>
      ${ORG_RATE_FIELDS.map(([key, label]) => `<div class="field"><label>组织限流 ${esc(label)}（0=不限）</label><input class="input mono" type="number" min="0" step="1" data-org-field="rateLimit.${key}" value="${num(rl[key])}"></div>`).join('')}
      <div class="field span-all"><button type="button" class="btn btn-sm btn-danger" data-action="org-remove" data-index="${idx}">${icon('i-trash', 'sm')}删除该组织</button></div>
    </div>
  </details>`;
}

function orgsEditorHtml(list) {
  const arr = Array.isArray(list) ? list : [];
  return arr.length ? arr.map((o, i) => orgRowHtml(o, i)).join('') : '<div class="listener-empty">尚未配置组织。添加组织后可在模型/服务实例/API Key 中按组织隔离并设置组织级预算与限流。</div>';
}

function renderOrgsEditor() {
  const box = byId('orgs-editor');
  if (!box) return;
  const draft = state.settingsDraft || cloneSettings(state.config);
  box.innerHTML = orgsEditorHtml(draft.organizations || []);
}

function readOrgsFromDom() {
  const box = byId('orgs-editor');
  if (!box) return [];
  const out = [];
  const names = new Set();
  Array.from(box.querySelectorAll('[data-org-row]')).forEach((row, idx) => {
    const get = (field) => {
      const el = row.querySelector(`[data-org-field="${field}"]`);
      return el ? String(el.value).trim() : '';
    };
    const name = get('name');
    if (!name) throw new Error(`第 ${idx + 1} 个组织缺少名称`);
    if (names.has(name)) throw new Error(`组织名称重复：${name}`);
    names.add(name);
    const readNum = (field, label) => {
      const raw = get(field);
      if (raw === '') return 0;
      const n = Number(raw);
      if (!Number.isFinite(n) || n < 0) throw new Error(`组织「${name}」的${label}必须是非负数字`);
      return n;
    };
    const rateLimit = {};
    for (const [key, label] of ORG_RATE_FIELDS) rateLimit[key] = readNum(`rateLimit.${key}`, `限流 ${label}`);
    out.push({
      name, dailyBudgetUsd: readNum('dailyBudgetUsd', '每日预算'), monthlyBudgetUsd: readNum('monthlyBudgetUsd', '每月预算'),
      rateLimit,
    });
  });
  return out;
}

function addOrgRow() {
  if (!state.settingsDraft) state.settingsDraft = cloneSettings(state.config);
  const list = Array.isArray(state.settingsDraft.organizations) ? state.settingsDraft.organizations.slice() : [];
  let n = list.length + 1;
  const names = new Set(list.map((o) => o && o.name));
  while (names.has(`org-${n}`)) n += 1;
  list.push({ name: `org-${n}`, dailyBudgetUsd: 0, monthlyBudgetUsd: 0, rateLimit: { rpm: 0, tpm: 0, concurrency: 0, dailyRequests: 0, dailyTokens: 0, monthlyRequests: 0, monthlyTokens: 0 } });
  state.settingsDraft.organizations = list;
  renderOrgsEditor();
}

function removeOrgRow(index) {
  if (!state.settingsDraft) state.settingsDraft = cloneSettings(state.config);
  const list = Array.isArray(state.settingsDraft.organizations) ? state.settingsDraft.organizations.slice() : [];
  if (!Number.isInteger(index) || index < 0 || index >= list.length) return;
  list.splice(index, 1);
  state.settingsDraft.organizations = list;
  renderOrgsEditor();
}

function settingsPageHtml() {
  const d = state.settingsDraft || cloneSettings(state.config);
  const s = d.scheduler, w = s.weights, th = s.thresholds, fs = s.fullScale || {};
  const c = d.collector, p = d.proxy, lg = d.logging, wd = d.watchdog;
  const af = d.affinity || {};
  const dp = d.dynamicPool || {};
  const rl = d.rateLimit || {};
  const rp = d.report || {};
  const ib = d.ipBlock || {};
  const lp = d.lowPriorityIps || {};
  const vp = d.vip || {};
  const ts = d.timeSchedule || { enabled: false, timezone: 'Local', mode: 'busy', windows: [] };
  const tsLive = state.overview && state.overview.timeSchedule;
  const tsLivePill = tsLive
    ? `<span class="pill ${tsLive.enabled ? (tsLive.busy ? 'warn' : 'good') : 'neutral'}">${tsLive.enabled ? (tsLive.busy ? '当前：忙时' : '当前：闲时') : '忙闲时未启用'}</span>${tsLive.now ? ` <span class="faint mono">${esc(tsLive.now)}</span>` : ''}`
    : '';
  const formula = settingsFormulaText(w, fs);
  const machineSummary = ((state.config && state.config.upstreams) || [])
    .map((u) => {
      const mc = previewUpstreamMachineCount(u);
      const mode = state.lang === 'en' ? (mc.auto ? 'auto' : 'manual') : (mc.auto ? '自动' : '手动');
      const unit = state.lang === 'en' ? '' : ' 台';
      return `${u.name || u.id} ${mode} ×${mc.n}${unit}`;
    }).join(state.lang === 'en' ? ', ' : '、') || (state.lang === 'en' ? 'No upstreams' : '暂无服务实例');

  return `
    <form id="settings-form" novalidate>
      <div class="page-head">
        <div>
          <h1 class="page-title">调度设置</h1>
          <p class="page-desc">配置调度、流量、可观测性、安全、集成与存储。保存后立即生效，无需重启，也不会中断在途流式请求。</p>
        </div>
        <div class="page-actions">
          <button type="button" class="btn" data-action="settings-diff">${icon('i-info')}预览变更</button>
          <button type="button" class="btn" data-action="settings-import">${icon('i-upload')}导入配置</button>
          <button type="button" class="btn" data-action="settings-export">${icon('i-download')}导出配置</button>
          <button type="button" class="btn" data-action="settings-revert">${icon('i-refresh')}撤销未保存修改</button>
          <button type="button" class="btn btn-primary" data-action="settings-save">${icon('i-check')}保存并热生效</button>
        </div>
      </div>
      ${settingsCatNavHtml()}
      <div id="settings-live-validation" class="settings-live-validation" role="status" aria-live="polite"></div>
      ${!isSuperuser() ? `<div class="banner" style="margin-bottom:12px">${icon('i-info', 'sm')}<div>当前以管理员身份编辑：可修改路由、调度、可观测性、安全与集成等配置。限流与限额、IP 屏蔽、VIP 优先放行和 MFA 策略仅超级用户可修改。</div></div>` : ''}
      <div class="form-error hidden" id="settings-error" role="alert" style="margin-bottom:12px"></div>
      <div class="settings-layout">
        <div class="settings-grid">

          <section class="card settings-card" data-cat="routing" id="listeners-card" style="grid-column:1/-1">
            <div class="settings-card-head">
              <h2 class="settings-card-title">${icon('i-route', 'sm')}模型调用端口（不同模型使用不同端口）</h2>
              <button type="button" class="btn btn-sm" data-action="listener-add">${icon('i-plus', 'sm')}添加监听端口</button>
            </div>
            <div class="banner" style="margin-bottom:10px">${icon('i-info', 'sm')}<div>
              <b>不添加监听端口时：</b> 主端口（<code class="inline-code">--port</code>，默认 8080）统一提供全部模型。
              <b>添加监听端口后：</b> 模型调用只通过下列端口提供，主端口仅保留看板、<code class="inline-code">/healthz</code> 与管理接口；如需在主端口继续转发模型，请把主端口加入列表并选择开放模型。
              上游端口与此无关，以「服务实例」中的基础 URL（含端口与路径）为准。保存后立即生效。
            </div></div>
            <div id="listeners-editor" class="listeners-editor">${listenersEditorHtml(d.listeners, (state.config && state.config.models) || [])}</div>
            <p class="hint" style="margin-top:8px">每个端口可单独勾选开放的模型（都不勾选 = 该端口开放全部模型）；同一模型仍按「模型路由」里的候选实例做负载均衡。保存后立即热生效，无需重启；移除端口会立即关闭该端口的监听。JSON 配置对应 <code class="inline-code">listeners</code> 数组，例如 <code class="inline-code">[{"port":8081,"host":"","models":["chat-model"]}]</code>。</p>
          </section>

          <section class="card settings-card" data-cat="routing" id="affinity-card" style="grid-column:1/-1">
            <div class="settings-card-head">
              <h2 class="settings-card-title">${icon('i-route', 'sm')}会话亲和（SSE / 多轮对话粘性）</h2>
            </div>
            <div class="banner" style="margin-bottom:10px">${icon('i-info', 'sm')}<div>
              同一会话 / 同一对话的多轮请求（含 SSE 流式）优先落到上次选中的服务实例，提高 vLLM KV Cache / Prefix Cache 命中率；绑定的实例过载、故障冷却或停用时会自动回退到正常负载分选路并改绑到新实例。绑定仅保存在内存，重启或超过 TTL 自动失效。
            </div></div>
            <div class="form-grid cols-3">
              <div class="field">
                <span class="field-label">开关</span>
                <label class="check" style="min-height:30px"><input type="checkbox" data-setting="affinity.enabled" ${af.enabled !== false ? 'checked' : ''}><span>启用会话亲和</span></label>
                <label class="check" style="min-height:30px"><input type="checkbox" data-setting="affinity.contentHash" ${af.contentHash !== false ? 'checked' : ''}><span>无会话 ID 时按内容指纹（system + 首条用户消息）</span></label>
                <label class="check" style="min-height:30px"><input type="checkbox" data-setting="affinity.streamOnly" ${af.streamOnly ? 'checked' : ''}><span>仅对 SSE 流式请求（stream:true）生效</span></label>
              </div>
              ${settingField({ path: 'affinity.ttlMs', label: '绑定有效期 TTL', value: af.ttlMs != null ? af.ttlMs : 1800000, unit: 'ms', min: 1000, max: 86400000, step: 1000, hint: '每次命中会刷新 TTL；默认 1800000ms（30 分钟）' })}
              ${settingField({ path: 'affinity.maxEntries', label: '最大绑定条目数', value: af.maxEntries != null ? af.maxEntries : 20000, unit: '条', min: 100, max: 1000000, step: 100, hint: '内存 LRU 上限，超出后淘汰最久未使用的会话；默认 20000' })}
              ${settingField({ path: 'affinity.headers', label: '会话 ID 请求头（逗号分隔，优先级最高）', value: af.headers, kind: 'strlist', span: 'span-all', hint: '默认 x-session-id, x-conversation-id, x-chat-id, x-session-affinity；留空 = 不按请求头识别' })}
              ${settingField({ path: 'affinity.bodyFields', label: '会话 ID 请求体字段（逗号分隔，支持 metadata.xxx 路径）', value: af.bodyFields, kind: 'strlist', span: 'span-all', hint: '默认 session_id, conversation_id, chat_id, sessionId, conversationId, chatId, thread_id, threadId, metadata.session_id, metadata.conversation_id' })}
            </div>
            <p class="hint" style="margin-top:8px">识别顺序：请求头 → 请求体字段 → 内容指纹（system/instructions + 第一条 user 消息；多轮对话前缀不变，所以后续轮次保持同一指纹；首条用户消息为空时不生成指纹，避免把所有空会话粘到同一实例）。所有键都附带模型名，原始会话内容不落盘、只在内存中保存 SHA-256 哈希。</p>
          </section>

          <section class="card settings-card" data-cat="routing">
            <div class="settings-card-head">
              <h2 class="settings-card-title">${icon('i-sliders', 'sm')}调度权重</h2>
              <button type="button" class="btn btn-sm btn-ghost" data-action="scheduler-defaults">填入默认调度参数</button>
            </div>
            <div class="form-grid cols-3">
              ${settingField({ path: 'scheduler.weights.kvCache', label: 'KV Cache 权重', value: w.kvCache, min: 0, max: 100, step: 0.1 })}
              ${settingField({ path: 'scheduler.weights.waiting', label: '排队等待权重（waiting）', value: w.waiting, min: 0, max: 100, step: 0.1, hint: '默认 1.0；排队数越高负载分越高' })}
              ${settingField({ path: 'scheduler.weights.running', label: '运行中请求权重（running）', value: w.running, min: 0, max: 100, step: 0.1, hint: '默认 0.4；与排队一起计入负载分' })}
              ${settingField({ path: 'scheduler.weights.npuUtil', label: 'NPU 利用率权重', value: w.npuUtil, min: 0, max: 100, step: 0.1 })}
              ${settingField({ path: 'scheduler.weights.npuHbm', label: 'HBM 显存权重', value: w.npuHbm, min: 0, max: 100, step: 0.1 })}
              ${settingField({ path: 'scheduler.weights.npuTemp', label: '温度惩罚权重', value: w.npuTemp, min: 0, max: 100, step: 0.1 })}
              ${settingField({ path: 'scheduler.weights.inflight', label: '在途 Token 权重', value: w.inflight, min: 0, max: 100, step: 0.1 })}
              ${settingField({ path: 'scheduler.weights.queue', label: '连接池排队权重', value: w.queue != null ? w.queue : 0.8, min: 0, max: 100, step: 0.1, hint: '默认 0.8；按 (active+queued)/(当前并发上限+queued) 归一化后计入负载分，槽位满载或排队越长分越高' })}
              ${settingField({ path: 'scheduler.weights.prefixCache', label: '前缀缓存命中率权重', value: w.prefixCache != null ? w.prefixCache : 0.15, min: 0, max: 100, step: 0.1, hint: '默认 0.15；按 (1 - 命中率/100) 计入负载分，命中率越高分越低（无该指标时不惩罚）' })}
            </div>
            <div class="subhead">${icon('i-activity', 'sm')}当前公式（数字随上方权重实时更新；分数越低越优先）</div>
            <pre class="formula" id="settings-formula">${esc(formula)}</pre>
            <div class="form-grid" style="margin-top:10px">
              ${settingField({ path: 'scheduler.fullScale.waiting', label: '排队满值（每台机器）', value: fs.waiting != null ? fs.waiting : 4, unit: '个', min: 1, max: 1000000, step: 1, hint: '每台机器值（评估实例时 × 机器数）；默认 4：排队数 / (满值 × 机器数)（上限 1）× 排队权重计入负载分' })}
              ${settingField({ path: 'scheduler.fullScale.running', label: '运行中满值（每台机器）', value: fs.running != null ? fs.running : 32, unit: '个', min: 1, max: 1000000, step: 1, hint: '每台机器值（评估实例时 × 机器数）；默认 32：运行中数 / (满值 × 机器数)（上限 1）× 运行中权重计入负载分' })}
            </div>
            <p class="hint" style="margin-top:8px">各分项先归一化到 0~1 再加权求和，最后除以实例权重。排队（waiting）与运行中（running）的权重和满值采用通用模型负载分口径（默认权重 1.0 / 0.4、满值 4 / 32），排队高或运行中多的实例负载分会明显升高。某实例某项指标缺失时用同池均值代替，避免「无数据 = 0 分」吸走全部流量；KV Cache 全员缺失时改用本地飞行中 Token 估算；NPU 指标全员缺失时对应项不计分。</p>
          </section>

          <section class="card settings-card" data-cat="routing">
            <div class="settings-card-head">
              <h2 class="settings-card-title">${icon('i-route', 'sm')}前缀缓存亲和（Prefix-Cache Routing）</h2>
            </div>
            ${(() => { const pc = (s.prefixCache || {}); return `<div class="form-grid cols-3">
              <div class="field"><label class="check" style="min-height:30px"><input type="checkbox" data-setting="scheduler.prefixCache.enabled" ${pc.enabled ? 'checked' : ''}><span>启用前缀缓存亲和（软偏好）</span></label><p class="hint">按提示词前缀哈希记住最近选中的实例；再次出现相同前缀时在健康实例中给予加分（不硬绑定，过载/冷却/排队高时自动让位）。默认关闭。</p></div>
              ${settingField({ path: 'scheduler.prefixCache.weight', label: '亲和加分权重', value: pc.weight != null ? pc.weight : 0.5, min: 0, max: 10, step: 0.05, hint: '默认 0.5：命中前缀的首选实例负载分减该值后再比较' })}
              ${settingField({ path: 'scheduler.prefixCache.ttlMs', label: '前缀映射 TTL', value: pc.ttlMs != null ? pc.ttlMs : 600000, unit: 'ms', min: 1000, max: 86400000, step: 1000 })}
              ${settingField({ path: 'scheduler.prefixCache.maxEntries', label: '最大前缀条目数', value: pc.maxEntries != null ? pc.maxEntries : 20000, min: 100, max: 1000000, step: 100 })}
              ${settingField({ path: 'scheduler.prefixCache.prefixChars', label: '前缀指纹长度', value: pc.prefixChars != null ? pc.prefixChars : 1024, unit: '字符', min: 32, max: 32768, step: 32, hint: '取 system/instructions/tools + 消息内容的前 N 个字符计算 SHA-256' })}
              ${settingField({ path: 'scheduler.prefixCache.minChars', label: '最小前缀长度', value: pc.minChars != null ? pc.minChars : 128, unit: '字符', min: 16, max: 32768, step: 16, hint: '提示词前缀短于该值时不启用前缀亲和，避免短提示把流量粘到单个实例' })}
            </div>`; })()}
          </section>

          <section class="card settings-card" data-cat="routing">
            <div class="settings-card-head">
              <h2 class="settings-card-title">${icon('i-alert', 'sm')}过载阈值、长上下文与重试</h2>
            </div>
            <div class="form-grid cols-3">
              ${settingField({ path: 'scheduler.thresholds.kvCache', label: 'KV Cache 过载阈值', value: th.kvCache, unit: '%', min: 1, max: 100, step: 1, hint: '达到即视为过载（默认 90%）' })}
              ${settingField({ path: 'scheduler.thresholds.waiting', label: 'vLLM 排队过载阈值（每台机器）', value: th.waiting, unit: '个', min: 0, max: 10000, step: 1, hint: '每台机器值（实际阈值 = 值 × 实例机器数）；vLLM waiting 严格大于实际阈值即判过载 → 调度避开该实例，动态连接池同时暂缓放行（并发降到过载并发上限×机器数），并触发指标压力线性收缩。默认每台 2：8 台实例总 waiting>16、4 台实例>8 时触发' })}
              ${settingField({ path: 'scheduler.thresholds.npuUtil', label: 'NPU 利用率过载阈值', value: th.npuUtil, unit: '%', min: 1, max: 100, step: 1, hint: '达到即过载（默认 95%）' })}
              ${settingField({ path: 'scheduler.thresholds.npuHbm', label: 'HBM 显存过载阈值', value: th.npuHbm, unit: '%', min: 1, max: 100, step: 1, hint: '达到即过载（默认 95%）' })}
              ${settingField({ path: 'scheduler.thresholds.npuTemp', label: 'NPU 温度过载阈值', value: th.npuTemp, unit: '℃', min: 1, max: 200, step: 1, hint: '达到即过载（默认 90℃）' })}
              ${settingField({ path: 'scheduler.tempWarn', label: '温度预警线', value: s.tempWarn, unit: '℃', min: 0, max: 200, step: 1, hint: '超过后开始线性增加温度惩罚分（默认 80℃）' })}
              ${settingField({ path: 'scheduler.longContextThreshold', label: '长上下文阈值', value: s.longContextThreshold, unit: 'Token', min: 0, max: 100000000, step: 1000, hint: '预估输入达到该值即强制路由到 KV Cache 最低的实例；0 = 关闭（默认 16000）' })}
              ${settingField({ path: 'scheduler.inflightTokenCapacity', label: '在途 Token 归一化容量（每台机器）', value: s.inflightTokenCapacity, unit: 'Token', min: 1000, max: 100000000, step: 1000, hint: '每台机器值（评估实例时 × 机器数）；单实例在途 Token 达到「值 × 机器数」时该项记满分（默认每台 131072）' })}
              ${settingField({ path: 'scheduler.maxAttempts', label: '最大尝试次数', value: s.maxAttempts, unit: '次', min: 1, max: 8, step: 1, hint: '包含首次请求；首字节写出前失败才会重试（默认 2）' })}
              ${settingField({ path: 'scheduler.failureCooldownMs', label: '失败冷却时间', value: s.failureCooldownMs, unit: 'ms', min: 0, max: 600000, step: 100, hint: '上游网络错误或返回重试状态码后暂时绕开该实例（默认 3000）' })}
              <div class="field span-2">
                ${settingField({ path: 'scheduler.retryOnStatuses', label: '触发重试的 HTTP 状态码', value: s.retryOnStatuses, kind: 'list', hint: '逗号分隔，默认 502, 503, 504。尚未向客户端写出任何字节时自动切换到下一候选实例。' })}
              </div>
            </div>
            <p class="hint" style="margin-top:8px">所有实例都过载时不拒绝请求，而是在非冷却实例中选负载分最低者兜底；全部实例都在冷却时仍会选择分数最低者尝试。</p>
          </section>

          <section class="card settings-card" data-cat="observability">
            <div class="settings-card-head">
              <h2 class="settings-card-title">${icon('i-activity', 'sm')}指标采集</h2>
            </div>
            <div class="form-grid cols-3">
              ${settingField({ path: 'collector.directIntervalMs', label: '直连 /metrics 间隔', value: c.directIntervalMs, unit: 'ms', min: 250, max: 60000, step: 50, hint: '默认 1000ms' })}
              ${settingField({ path: 'collector.directTimeoutMs', label: '直连 /metrics 超时', value: c.directTimeoutMs, unit: 'ms', min: 200, max: 60000, step: 100, hint: '默认 2000ms' })}
              ${settingField({ path: 'collector.promIntervalMs', label: '普罗采集间隔', value: c.promIntervalMs, unit: 'ms', min: 500, max: 120000, step: 100, hint: '默认 2500ms' })}
              ${settingField({ path: 'collector.promQueryTimeoutMs', label: '普罗查询超时', value: c.promQueryTimeoutMs, unit: 'ms', min: 200, max: 60000, step: 100, hint: '单条 PromQL 查询超时，默认 3000ms' })}
              ${settingField({ path: 'collector.staleAfterMs', label: '监控数据过期时间', value: c.staleAfterMs, unit: 'ms', min: 1000, max: 600000, step: 500, hint: '超过该时间未更新的指标视为缺失（默认 10000ms，需 ≥ 采集间隔的 1.5 倍）' })}
            </div>
            <p class="hint" style="margin-top:8px">采集全部在后台异步执行，调度路径只读内存缓存，不会因监控抖动或普罗故障阻塞转发。直连失败且配置了 vLLM 普罗兜底数据源时，自动改用普罗查询 vLLM 指标。</p>
          </section>

          <section class="card settings-card" data-cat="traffic">
            <div class="settings-card-head">
              <h2 class="settings-card-title">${icon('i-server', 'sm')}代理与连接池</h2>
            </div>
            <div class="form-grid cols-3">
              ${settingField({ path: 'proxy.maxBodyBytes', label: '请求体上限', value: p.maxBodyBytes, unit: 'MB', kind: 'mb', min: 0.001, step: 0.5, hint: '默认 16 MB；超限返回 413' })}
              ${settingField({ path: 'proxy.connectTimeoutMs', label: '上游连接超时', value: p.connectTimeoutMs, unit: 'ms', min: 200, max: 60000, step: 100, hint: '仅 TCP / TLS 建连阶段，默认 3000ms' })}
              ${settingField({ path: 'proxy.upstreamIdleTimeoutMs', label: '上游空闲超时', value: p.upstreamIdleTimeoutMs, unit: 'ms', min: 1000, max: 3600000, step: 1000, hint: '无任何字节收发的最大时长，默认 600000ms（10 分钟）' })}
              ${settingField({ path: 'proxy.maxSocketsPerHost', label: '每实例最大连接数', value: p.maxSocketsPerHost, unit: '个', min: 1, max: 2000, step: 10, hint: '长连接池上限，需大于单实例可能的峰值并发；默认 500' })}
            </div>
            <p class="hint" style="margin-top:8px">网关关闭 HTTP 请求总超时并逐块透传 SSE（不缓冲），禁止对上游协商压缩；客户端断开时立即销毁上游请求并释放计数。</p>
          </section>

          <section class="card settings-card" data-cat="traffic" id="time-schedule-card" style="grid-column:1/-1">
            <div class="settings-card-head">
              <h2 class="settings-card-title">${icon('i-clock', 'sm')}忙闲时设置（timeSchedule）</h2>
              <span class="faint">${tsLivePill}</span>
            </div>
            <div class="banner" style="margin-bottom:10px">${icon('i-info', 'sm')}<div>
              自定义每周循环的忙时/闲时时段，供 API Key 的「仅闲时可用模型」使用：忙时调用仅闲时模型返回 403 model_offpeak_only，闲时全部允许。时段按所选时区的本地时间计算；结束时间早于开始时间表示跨午夜（例如周五 22:00-06:00 覆盖周六 00:00-06:00）。关闭开关后所有时间按闲时处理，仅闲时模型不受限制。保存后立即热生效。
            </div></div>
            <div class="form-grid cols-3">
              ${boolField({ path: 'timeSchedule.enabled', label: '启用忙闲时', value: !!ts.enabled, desc: '启用后按下方时段区分忙时与闲时', span: 'span-all' })}
              ${selectField({ path: 'timeSchedule.mode', label: '定义方式', value: ts.mode || 'busy', options: [['busy', '忙时时段（列表外自动为闲时）'], ['offPeak', '闲时时段（列表外自动为忙时）']] })}
              ${settingField({ path: 'timeSchedule.timezone', label: '时区', value: ts.timezone || 'Local', kind: 'text', hint: 'Local / UTC / ±HH:MM（如 +08:00）/ IANA 名称（如 Asia/Shanghai，需系统时区数据）' })}
            </div>
            <div class="field" style="margin-top:10px">
              <span class="field-label">时段列表（每周循环，可添加多个）</span>
              <div id="time-schedule-windows" class="schedule-windows">${scheduleWindowsHtml(ts.windows || [])}</div>
              <div style="margin-top:8px"><button type="button" class="btn btn-sm" data-action="schedule-add">${icon('i-plus', 'sm')}添加时段</button></div>
            </div>
            <p class="hint" style="margin-top:8px">API Key 配置：在「API Keys」创建或编辑 Key 时填写「全时段可用模型」与「仅闲时可用模型」。两个列表都留空表示全部模型全时段可用；只填「仅闲时模型」表示该 Key 没有全时段可用模型。时区留空按服务器本地时区；固定偏移不依赖系统时区数据库。</p>
          </section>

          <section class="card settings-card" data-cat="traffic" id="dynamic-pool-card" style="grid-column:1/-1">
            <div class="settings-card-head">
              <h2 class="settings-card-title">${icon('i-server', 'sm')}动态连接池（网关在途请求 → vLLM 的自适应并发上限与排队）</h2>
            </div>
            <div class="banner" style="margin-bottom:10px">${icon('i-info', 'sm')}<div>
              在把请求真正发往 vLLM 之前，每个实例先申请一个“在途并发槽位”。上限不是固定的：根据实例实时负载值（KV Cache、排队 waiting、运行中 running、NPU 利用率、HBM、温度、在途 Token）动态计算健康上限（越接近/超过过载阈值，上限越低；过载或故障冷却时降到“重载并发上限”）；请求失败/超时还会按系数下调自适应上限，随后按时间逐步恢复。达到上限时请求在该实例的 FIFO 队列中排队等待，超时或队列满再按规则失败/切其他实例。<br>
              <b>按机器维度（默认开启）：</b>最小/最大/初始/过载并发、恢复步长与最大排队数均按每台机器填写，网关按实例机器数自动换算（例如每台 30 并发：8 台 = 240，4 台 = 120）。机器数取自服务实例的「机器数」；未填写时按 NPU target 去重主机数，无关联按 1 台。
            </div></div>
            <p class="hint" id="pool-machine-summary" style="margin:0 0 10px">当前实例机器数：${machineSummary}（可在「服务实例 → 编辑 → 机器数」手动覆盖；自动 = 按 NPU target 去重主机数）</p>
            <div class="form-grid cols-3">
              <div class="field">
                <span class="field-label">开关</span>
                <label class="check" style="min-height:30px"><input type="checkbox" data-setting="dynamicPool.enabled" ${dp.enabled !== false ? 'checked' : ''}><span>启用动态连接池</span></label>
                <label class="check" style="min-height:30px"><input type="checkbox" data-setting="dynamicPool.perMachine" ${dp.perMachine !== false ? 'checked' : ''}><span>按机器维度计算（单机值 × 实例机器数）</span></label>
                <label class="check" style="min-height:30px"><input type="checkbox" data-setting="dynamicPool.metricPressure" ${dp.metricPressure !== false ? 'checked' : ''}><span>根据指标负载值动态收缩上限</span></label>
              </div>
              ${settingField({ path: 'dynamicPool.minConcurrency', label: '最小并发下限（单机）', value: dp.minConcurrency != null ? dp.minConcurrency : 4, unit: '个', min: 1, max: 2000, step: 1, hint: '按机器维度时是每台机器的下限（实际 = 值 × 机器数）；关闭按机器维度时是整个实例下限。默认 4' })}
              ${settingField({ path: 'dynamicPool.maxConcurrency', label: '最大并发上限（单机）', value: dp.maxConcurrency != null ? dp.maxConcurrency : 0, unit: '个', min: 0, max: 2000, step: 1, hint: '按机器维度时是每台机器的上限（× 机器数，且不超过 proxy.maxSocketsPerHost）；0 = 跟随每实例最大连接数（不乘机器数）' })}
              ${settingField({ path: 'dynamicPool.initialConcurrency', label: '初始并发上限（单机）', value: dp.initialConcurrency != null ? dp.initialConcurrency : 0, unit: '个', min: 0, max: 2000, step: 1, hint: '启动/新建实例时初始值（按机器维度时 × 机器数）；0 = 从最大值开始' })}
              ${settingField({ path: 'dynamicPool.overloadConcurrency', label: '过载 / 冷却并发上限（单机）', value: dp.overloadConcurrency != null ? dp.overloadConcurrency : 1, unit: '个', min: 0, max: 2000, step: 1, hint: '实例过载或故障冷却期间的上限（按机器维度时 × 机器数）；默认 1' })}
              ${settingField({ path: 'dynamicPool.decreaseFactor', label: '失败下调系数', value: dp.decreaseFactor != null ? dp.decreaseFactor : 0.5, min: 0.1, max: 0.99, step: 0.05, hint: '每次请求失败/超时后：上限 × 系数（向下取整），默认 0.5' })}
              ${settingField({ path: 'dynamicPool.recoveryIntervalMs', label: '恢复间隔', value: dp.recoveryIntervalMs != null ? dp.recoveryIntervalMs : 2000, unit: 'ms', min: 100, max: 600000, step: 100, hint: '每隔该时长恢复一次上限；默认 2000ms' })}
              ${settingField({ path: 'dynamicPool.recoveryStep', label: '每次恢复步长（单机）', value: dp.recoveryStep != null ? dp.recoveryStep : 0, unit: '个', min: 0, max: 2000, step: 1, hint: '按机器维度时 × 机器数；0 = 自动（有效最大上限的 10%，至少 1）' })}
              ${settingField({ path: 'dynamicPool.pressureStart', label: '压力起始比例', value: dp.pressureStart != null ? dp.pressureStart : 0.6, min: 0, max: 0.95, step: 0.05, hint: '指标/阈值比例低于该值不收缩，之后线性收缩到最小上限；默认 0.6' })}
              ${settingField({ path: 'dynamicPool.queueTimeoutMs', label: '排队超时', value: dp.queueTimeoutMs != null ? dp.queueTimeoutMs : 30000, unit: 'ms', min: 0, max: 3600000, step: 1000, hint: '0 = 不超时（等待到槽位空闲或客户端断开）；默认 30000ms' })}
              ${settingField({ path: 'dynamicPool.maxQueue', label: '最大排队数（单机）', value: dp.maxQueue != null ? dp.maxQueue : 2000, unit: '个', min: 0, max: 100000, step: 100, hint: '按机器维度时是每台机器每优先级队列的上限（× 机器数）；可在「模型路由」给单个模型设置 maxQueue 覆盖（同样 × 机器数）；0 = 不排队' })}
            </div>
            <p class="hint" style="margin-top:8px">单个模型可在「模型路由 → 编辑」中填写「排队上限」覆盖这里的全局最大排队数（仅统计该模型在该实例当前优先级队列中的等待数；开启按机器维度时同样 × 机器数；0 = 该模型不排队；留空 = 沿用全局）。排队期间请求已占用网关统计/在途 Token，但尚未发往 vLLM；首字延迟从进入队列开始计。排队超时优先切到其他候选实例重试，没有其他候选时返回 504（<code class="inline-code">pool_queue_timeout</code>）或 503（<code class="inline-code">pool_queue_full</code>）；实例恢复健康或失败后经过恢复间隔，上限会自动回升。仅限制发往上游的在途请求数，TCP 连接池上限仍由「每实例最大连接数」硬限制。</p>
          </section>

          <section class="card settings-card" data-cat="traffic" id="rate-limit-card" style="grid-column:1/-1">
            <div class="settings-card-head">
              <h2 class="settings-card-title">${icon('i-shield', 'sm')}限流与限额（按请求头 key / 全局：RPM、TPM、并发、Token 上限）</h2>
              <span class="pill outline">0 = 不限制</span>
            </div>
            <div class="banner" style="margin-bottom:10px">${icon('i-info', 'sm')}<div>
              按请求头字段识别用户 key（按列表顺序取第一个非空值；<code class="inline-code">Authorization</code> 自动去掉 <code class="inline-code">Bearer </code> 前缀；都没有时可按客户端 IP 兜底），内存中只保存 key 的 SHA-256。采用固定窗口（默认 60 秒），在「路由校验之后、选路/转发之前」检查：每 key / 全局 RPM（请求数）、TPM（估算 Token：输入在放行时计入，输出在请求完成时按 usage 或响应内容估算补记）、在途并发，以及单请求输入 Token 上限和请求声明的 <code class="inline-code">max_tokens</code> 上限。拒绝返回 429（<code class="inline-code">rate_limit_error</code>，带 <code class="inline-code">Retry-After</code> 与 <code class="inline-code">X-RateLimit-*</code> 头）或 400（Token 上限），并计入报表的“限流/限额拦截”。任意一项为 0 表示不限制该项。
            </div></div>
            <div class="form-grid cols-3">
              <div class="field">
                <span class="field-label">开关</span>
                <label class="check" style="min-height:30px"><input type="checkbox" data-setting="rateLimit.enabled" ${rl.enabled !== false ? 'checked' : ''}><span>启用限流与限额</span></label>
                <label class="check" style="min-height:30px"><input type="checkbox" data-setting="rateLimit.keyFallbackToIp" ${rl.keyFallbackToIp !== false ? 'checked' : ''}><span>没有 key 请求头时按客户端 IP 兜底</span></label>
              </div>
              ${settingField({ path: 'rateLimit.windowMs', label: '统计窗口', value: rl.windowMs != null ? rl.windowMs : 60000, unit: 'ms', min: 1000, max: 3600000, step: 1000, hint: '固定窗口时长；默认 60000ms（1 分钟，即 RPM/TPM 口径）' })}
              ${settingField({ path: 'rateLimit.keyHeaders', label: '识别 key 的请求头（按优先级，逗号分隔）', value: rl.keyHeaders, kind: 'strlist', span: 'span-all', hint: '默认 authorization, x-api-key, x-user-id；Authorization 的 Bearer 前缀会自动去掉；留空 + 按 IP 兜底 = 按客户端 IP 限流' })}
              ${settingField({ path: 'rateLimit.rpmPerKey', label: '每 key 请求频率上限', value: rl.rpmPerKey != null ? rl.rpmPerKey : 0, unit: '次/窗口', min: 0, max: 100000000, step: 10, hint: '每个 key 每窗口最多请求数（RPM）；0 = 不限' })}
              ${settingField({ path: 'rateLimit.rpmGlobal', label: '全局请求频率上限', value: rl.rpmGlobal != null ? rl.rpmGlobal : 0, unit: '次/窗口', min: 0, max: 100000000, step: 10, hint: '网关整体每窗口最多请求数；0 = 不限' })}
              ${settingField({ path: 'rateLimit.tpmPerKey', label: '每 key Token 频率上限', value: rl.tpmPerKey != null ? rl.tpmPerKey : 0, unit: 'Token/窗口', min: 0, max: 1000000000000, step: 1000, hint: '每个 key 每窗口最多 Token（输入估算 + 输出估算/usage）；0 = 不限' })}
              ${settingField({ path: 'rateLimit.tpmGlobal', label: '全局 Token 频率上限', value: rl.tpmGlobal != null ? rl.tpmGlobal : 0, unit: 'Token/窗口', min: 0, max: 1000000000000, step: 1000, hint: '网关整体每窗口最多 Token；0 = 不限' })}
              ${settingField({ path: 'rateLimit.concurrencyPerKey', label: '每 key 在途并发上限', value: rl.concurrencyPerKey != null ? rl.concurrencyPerKey : 0, unit: '个', min: 0, max: 100000, step: 1, hint: '每个 key 同时进行的请求数（含 SSE 生命周期）；0 = 不限' })}
              ${settingField({ path: 'rateLimit.concurrencyGlobal', label: '全局在途并发上限', value: rl.concurrencyGlobal != null ? rl.concurrencyGlobal : 0, unit: '个', min: 0, max: 1000000, step: 1, hint: '网关整体同时进行的请求数；0 = 不限（动态连接池仍按实例限制）' })}
              ${settingField({ path: 'rateLimit.maxPromptTokens', label: '单请求输入 Token 上限', value: rl.maxPromptTokens != null ? rl.maxPromptTokens : 0, unit: 'Token', min: 0, max: 100000000, step: 1000, hint: '请求体估算输入 Token 超过即返回 400 prompt_tokens_exceeded；0 = 不限' })}
              ${settingField({ path: 'rateLimit.maxOutputTokens', label: '单请求输出 Token 上限', value: rl.maxOutputTokens != null ? rl.maxOutputTokens : 0, unit: 'Token', min: 0, max: 100000000, step: 1000, hint: '请求声明的 max_tokens / max_completion_tokens 超过即返回 400 max_output_tokens_exceeded；0 = 不限' })}
            </div>
            <div class="subhead" style="margin-top:12px">${icon('i-clock', 'sm')}按天限额 / 按月限额（自然日、自然月，本地时区 00:00 重置；Token 口径与 TPM 相同：输入估算预扣 + 输出 usage/估算补记；使用量落盘到 dataDir/quota-state.json，重启不清零）</div>
            <div class="form-grid cols-3" style="margin-top:8px">
              ${settingField({ path: 'rateLimit.dailyRequestsPerKey', label: '每 key 每日请求限额', value: rl.dailyRequestsPerKey != null ? rl.dailyRequestsPerKey : 0, unit: '次/天', min: 0, max: 1000000000, step: 100, hint: '每个 key 每天最多请求数；0 = 不限' })}
              ${settingField({ path: 'rateLimit.dailyRequestsGlobal', label: '全局每日请求限额', value: rl.dailyRequestsGlobal != null ? rl.dailyRequestsGlobal : 0, unit: '次/天', min: 0, max: 10000000000, step: 100, hint: '网关每天最多请求数；0 = 不限' })}
              ${settingField({ path: 'rateLimit.dailyTokensPerKey', label: '每 key 每日 Token 限额', value: rl.dailyTokensPerKey != null ? rl.dailyTokensPerKey : 0, unit: 'Token/天', min: 0, max: 1000000000000, step: 100000, hint: '每个 key 每天最多 Token；0 = 不限' })}
              ${settingField({ path: 'rateLimit.dailyTokensGlobal', label: '全局每日 Token 限额', value: rl.dailyTokensGlobal != null ? rl.dailyTokensGlobal : 0, unit: 'Token/天', min: 0, max: 10000000000000, step: 100000, hint: '网关每天最多 Token；0 = 不限' })}
              ${settingField({ path: 'rateLimit.monthlyRequestsPerKey', label: '每 key 每月请求限额', value: rl.monthlyRequestsPerKey != null ? rl.monthlyRequestsPerKey : 0, unit: '次/月', min: 0, max: 30000000000, step: 1000, hint: '每个 key 每月（自然月）最多请求数；0 = 不限' })}
              ${settingField({ path: 'rateLimit.monthlyRequestsGlobal', label: '全局每月请求限额', value: rl.monthlyRequestsGlobal != null ? rl.monthlyRequestsGlobal : 0, unit: '次/月', min: 0, max: 300000000000, step: 1000, hint: '网关每月最多请求数；0 = 不限' })}
              ${settingField({ path: 'rateLimit.monthlyTokensPerKey', label: '每 key 每月 Token 限额', value: rl.monthlyTokensPerKey != null ? rl.monthlyTokensPerKey : 0, unit: 'Token/月', min: 0, max: 100000000000000, step: 1000000, hint: '每个 key 每月最多 Token；0 = 不限' })}
              ${settingField({ path: 'rateLimit.monthlyTokensGlobal', label: '全局每月 Token 限额', value: rl.monthlyTokensGlobal != null ? rl.monthlyTokensGlobal : 0, unit: 'Token/月', min: 0, max: 1000000000000000, step: 1000000, hint: '网关每月最多 Token；0 = 不限' })}
            </div>
            <p class="hint" style="margin-top:8px">错误码：<code class="inline-code">rate_limit_rpm_exceeded</code> / <code class="inline-code">rate_limit_global_rpm_exceeded</code> / <code class="inline-code">rate_limit_tpm_exceeded</code> / <code class="inline-code">rate_limit_global_tpm_exceeded</code>（429）；<code class="inline-code">rate_limit_concurrency_exceeded</code> / <code class="inline-code">rate_limit_global_concurrency_exceeded</code>（429）；每日/每月：<code class="inline-code">daily_request_quota_exceeded</code> / <code class="inline-code">daily_global_request_quota_exceeded</code> / <code class="inline-code">daily_token_quota_exceeded</code> / <code class="inline-code">daily_global_token_quota_exceeded</code> / <code class="inline-code">monthly_request_quota_exceeded</code> / <code class="inline-code">monthly_global_request_quota_exceeded</code> / <code class="inline-code">monthly_token_quota_exceeded</code> / <code class="inline-code">monthly_global_token_quota_exceeded</code>（429，Retry-After=距重置秒数，X-RateLimit-Reset=日/月结束 Unix 秒）；<code class="inline-code">prompt_tokens_exceeded</code> / <code class="inline-code">max_output_tokens_exceeded</code>（400）。响应头 <code class="inline-code">X-RateLimit-Scope</code> 标明触发的具体项；被拒绝的请求不计入活动并发与完成统计，但会写入日志与报表。</p>
          </section>

          <section class="card settings-card" data-cat="traffic" id="ip-block-card" style="grid-column:1/-1">
            <div class="settings-card-head">
              <h2 class="settings-card-title">${icon('i-shield', 'sm')}IP 段屏蔽</h2>
              <span class="pill outline">静默断开 · 不返回任何报错</span>
            </div>
            <div class="banner" style="margin-bottom:10px">${icon('i-info', 'sm')}<div>
              命中屏蔽规则的请求会被网关<strong>直接断开连接（静默丢弃）</strong>，不返回任何 HTTP 状态码、响应体或报错（客户端表现为连接被关闭/无响应），并计入概览的 <code class="inline-code">ipBlock.blocked</code>，内部日志记录 <code class="inline-code">[IP屏蔽]</code>（同一 IP 60 秒最多一条）。规则同时匹配 TCP 对端 IP 与 <code class="inline-code">X-Forwarded-For</code> 第一跳 / <code class="inline-code">X-Real-IP</code> 识别出的客户端 IP，避免直连伪造请求头绕过；对模型端口、主端口与所有路径（<code class="inline-code">/v1/*</code>、看板、<code class="inline-code">/api/*</code>、<code class="inline-code">/healthz</code>）统一生效。
            </div></div>
            <div class="form-grid cols-3">
              <div class="field">
                <span class="field-label">开关</span>
                <label class="check" style="min-height:30px"><input type="checkbox" data-setting="ipBlock.enabled" ${ib.enabled !== false ? 'checked' : ''}><span>启用 IP 段屏蔽</span></label>
              </div>
              ${settingField({ path: 'ipBlock.rules', label: '屏蔽规则（逗号/空格/换行分隔，最多 1000 条）', value: ib.rules, kind: 'strlist', span: 'span-all', hint: '支持：单个 IPv4/IPv6（203.0.113.7、2001:db8::1）、CIDR（10.0.0.0/8、2001:db8::/32）、IPv4/IPv6 范围（192.168.1.10-192.168.1.20）、IPv4 通配（172.16.*.*）；无效规则保存时会报校验错误' })}
            </div>
            <p class="hint" style="margin-top:8px">JSON 配置对应顶层 <code class="inline-code">ipBlock: { "enabled": true, "rules": ["203.0.113.7", "10.0.0.0/8", "192.168.1.10-192.168.1.20", "172.16.*.*"] }</code>；保存后立即热生效，无需重启。</p>
          </section>

          <section class="card settings-card" data-cat="traffic" id="report-card" style="grid-column:1/-1">
            <div class="settings-card-head">
              <h2 class="settings-card-title">${icon('i-activity', 'sm')}高峰报表记录（持续历史 + 手动/自动高峰记录）</h2>
            </div>
            <div class="banner" style="margin-bottom:10px">${icon('i-info', 'sm')}<div>
              记录器在服务端后台持续采样并保存到 <code class="inline-code">dataDir/reports/</code>（不依赖页面打开，刷新页面或进程重启后继续）：① 始终保留最近若干小时的<strong>分钟级历史摘要</strong>，错过点击开始也能在「高峰报表」按任意历史区间补生成报告；② 在「高峰报表」点击「开始记录 / 停止并生成报告」保存高峰记录；③ 可配置每日自动高峰时段（如 <code class="inline-code">09:00-12:00</code>、<code class="inline-code">18:00-22:00</code>，本地时间，支持跨夜如 <code class="inline-code">22:00-02:00</code>），到点自动开始、结束自动停止并生成报告。报告包含 QPS/并发/TTFT/Token/错误/限流/模型/实例/动态连接池统计与建议，不记录任何提示词或响应内容；可导出独立 HTML、CSV、JSON 或打印 PDF。
            </div></div>
            <div class="form-grid cols-3">
              <div class="field">
                <span class="field-label">开关</span>
                <label class="check" style="min-height:30px"><input type="checkbox" data-setting="report.enabled" ${rp.enabled !== false ? 'checked' : ''}><span>启用报表记录器（关闭会停止自动采样与自动高峰记录）</span></label>
                <label class="check" style="min-height:30px"><input type="checkbox" data-setting="report.autoPeakEnabled" ${rp.autoPeakEnabled ? 'checked' : ''}><span>按高峰时段自动开始 / 停止记录</span></label>
              </div>
              ${settingField({ path: 'report.sampleIntervalMs', label: '采样间隔', value: rp.sampleIntervalMs != null ? rp.sampleIntervalMs : 5000, unit: 'ms', min: 1000, max: 60000, step: 1000, hint: '同时用于高峰记录采样与历史分钟桶累计；默认 5000ms' })}
              ${settingField({ path: 'report.historyHours', label: '历史保留时长', value: rp.historyHours != null ? rp.historyHours : 24, unit: '小时', min: 1, max: 168, step: 1, hint: '分钟级历史滚动保留；默认 24 小时' })}
              ${settingField({ path: 'report.maxSessionHours', label: '单次最长记录时长', value: rp.maxSessionHours != null ? rp.maxSessionHours : 12, unit: '小时', min: 1, max: 72, step: 1, hint: '达到后自动停止并生成报告；默认 12 小时' })}
              ${settingField({ path: 'report.maxSessions', label: '最多保留记录数', value: rp.maxSessions != null ? rp.maxSessions : 20, unit: '份', min: 5, max: 200, step: 1, hint: '已完成记录超过后自动删除最旧的；默认 20 份' })}
              ${settingField({ path: 'report.autoPeakWindows', label: '自动高峰时段（HH:MM-HH:MM，逗号分隔）', value: rp.autoPeakWindows, kind: 'strlist', span: 'span-all', hint: '例如 09:00-12:00, 18:00-22:00；支持跨夜 22:00-02:00；仅勾选上方「按高峰时段自动开始/停止记录」后生效' })}
            </div>
            <p class="hint" style="margin-top:8px">记录期间关闭浏览器不影响采集；同一时间仅允许一个进行中的记录（手动优先，自动时段不会打断手动记录）。报告 API：<code class="inline-code">GET /api/reports/status</code>、<code class="inline-code">POST /api/reports/recordings/start|stop</code>、<code class="inline-code">POST /api/reports/history</code>、<code class="inline-code">GET /api/reports/sessions/:id</code>、<code class="inline-code">.../export?format=csv|json</code>、<code class="inline-code">DELETE /api/reports/sessions/:id</code>（均需管理令牌）。</p>
          </section>

          <section class="card settings-card" data-cat="traffic" id="vip-card" style="grid-column:1/-1">
            <div class="settings-card-head">
              <h2 class="settings-card-title">${icon('i-zap', 'sm')}VIP 优先放行（VIP Token 列表）</h2>
              <span class="pill outline">VIP 优先放行</span>
            </div>
            <div class="banner" style="margin-bottom:10px">${icon('i-info', 'sm')}<div>
              在下方填写 VIP 用户 token（每行/逗号分隔；与请求头 <code class="inline-code">Authorization</code>（自动去掉 Bearer 前缀）/ <code class="inline-code">x-api-key</code> / <code class="inline-code">x-user-id</code> 等“识别 key 的请求头”精确匹配，token 原文只保存在配置文件中，内存只存 SHA-256，日志与接口快照不暴露原文）。命中 VIP 的请求：
              <strong>①</strong> 勾选“跳过限流与日/月限额”时，不受 RPM、TPM、并发、每日/每月请求与 Token 限额拦截，且不占用普通用户额度（直接放行）；<strong>②</strong> 勾选“跳过单请求 Token 上限”时，不受单请求输入/输出 Token 上限拦截；<strong>③</strong> 勾选“动态连接池优先放行”时，每实例在普通有效上限之外额外允许 VIP 使用 <code class="inline-code">poolReserve</code> 个预留并发槽位：普通请求占满健康上限时 VIP 仍优先放行，但<strong>普通用户容量保底</strong>——普通排队时 VIP 最多只用预留槽位，普通队列清空后 VIP 才使用剩余总容量，普通请求始终可使用最多 <code class="inline-code">limit</code> 个槽位，不会被大量 VIP 饿死；VIP 队列与普通队列分开且 VIP 排队同样受 <code class="inline-code">maxQueue</code> 限制（满时返回 503，仍受排队超时约束）。路由日志会带 <code class="inline-code">VIP=是</code>，概览的 <code class="inline-code">vip.matched / rateLimit.totals.vipBypassed</code> 可查看命中的 VIP 放行次数。
            </div></div>
            <div class="form-grid cols-3">
              <div class="field">
                <span class="field-label">开关与策略</span>
                <label class="check" style="min-height:30px"><input type="checkbox" data-setting="vip.enabled" ${vp.enabled !== false ? 'checked' : ''}><span>启用 VIP 优先放行</span></label>
                <label class="check" style="min-height:30px"><input type="checkbox" data-setting="vip.bypassRateLimit" ${vp.bypassRateLimit !== false ? 'checked' : ''}><span>跳过限流与每日/每月限额（429）</span></label>
                <label class="check" style="min-height:30px"><input type="checkbox" data-setting="vip.bypassTokenCaps" ${vp.bypassTokenCaps !== false ? 'checked' : ''}><span>跳过单请求输入/输出 Token 上限（400）</span></label>
                <label class="check" style="min-height:30px"><input type="checkbox" data-setting="vip.poolPriority" ${vp.poolPriority !== false ? 'checked' : ''}><span>动态连接池优先放行（VIP 预留槽位 + 普通容量保底）</span></label>
              </div>
              ${settingField({ path: 'vip.poolReserve', label: '每实例 VIP 预留并发槽位', value: vp.poolReserve != null ? vp.poolReserve : 2, unit: '个', min: 0, max: 1000, step: 1, hint: '在动态连接池普通有效上限之外额外允许 VIP 使用的并发槽位数（总容量上限 = 普通 limit + poolReserve，且不超过每实例最大连接数）；普通排队时 VIP 最多占用该预留数，普通请求始终保底可用最多 limit 个槽位，普通队列清空后 VIP 才可使用剩余总容量；未配置 VIP（关闭或 VIP token 列表为空）时不预留 VIP 槽位，整个动态连接池有效上限都归普通用户；0 = 不预留，VIP 仅在普通无排队时使用空闲容量' })}
              ${settingField({ path: 'vip.tokens', label: 'VIP 用户 Token 列表（逗号/空格/换行分隔，最多 10000 个）', value: vp.tokens, kind: 'strlist', span: 'span-all', hint: '填写客户端请求头中的原始 token（Authorization 的 Bearer 前缀可写可不写）；精确匹配；请妥善保管配置（导出配置会包含这些 token）' })}
            </div>
            <p class="hint" style="margin-top:8px">JSON 配置对应顶层 <code class="inline-code">vip: { "enabled": true, "tokens": ["sk-vip-1"], "bypassRateLimit": true, "bypassTokenCaps": true, "poolPriority": true, "poolReserve": 2 }</code>；保存后立即热生效。VIP 请求仍会正常计入完成统计、日志与报表，并正常参与实例负载均衡与失败重试，只是不被普通限流/排队拦住；VIP 过多时也不会挤占普通用户的保底容量（普通排队时 VIP 仅使用额外预留槽位，VIP 队列同样受 maxQueue 与排队超时限制）。没有配置 VIP（关闭或 token 列表为空）时不预留 VIP 槽位，整个动态连接池有效上限都归普通用户使用。</p>
          </section>

          <section class="card settings-card" data-cat="traffic" id="low-priority-card" style="grid-column:1/-1">
            <div class="settings-card-head">
              <h2 class="settings-card-title">${icon('i-shield', 'sm')}低优先级 IP 段（排队靠后）</h2>
              <span class="pill outline">VIP &gt; 普通 &gt; 低优先级 IP</span>
            </div>
            <div class="banner" style="margin-bottom:10px">${icon('i-info', 'sm')}<div>
              在下方填写需要<strong>降低排队优先级</strong>的客户端 IP 段（<strong>不是屏蔽</strong>，命中后仍可正常调用，不返回错误）。动态连接池排队优先级为 <strong>VIP &gt; 普通用户 &gt; 低优先级 IP</strong>：低优先级 IP 的请求只在没有普通/VIP 排队、且实例活跃数低于普通有效上限 <code class="inline-code">limit</code> 时使用空闲容量，不使用 VIP 预留槽位；普通请求始终优先于低优先级排队请求，普通/VIP 排队时低优先级请求继续等待。没有配置 VIP（VIP 关闭或 token 列表为空）时不预留 VIP 槽位，整个动态连接池有效上限都归普通用户使用。匹配按客户端 IP（<code class="inline-code">X-Forwarded-For</code> 第一跳 → <code class="inline-code">X-Real-IP</code> → TCP 对端）；同时命中 VIP token 的请求按 VIP 处理，不会降级。路由日志带 <code class="inline-code">低优先级=是</code> 且结构化字段 <code class="inline-code">lowPriority:true</code>，概览 <code class="inline-code">lowPriorityIps.matched</code> 与连接池 <code class="inline-code">lowActive / lowQueued</code> 可观测。
            </div></div>
            <div class="form-grid cols-3">
              <div class="field">
                <span class="field-label">开关</span>
                <label class="check" style="min-height:30px"><input type="checkbox" data-setting="lowPriorityIps.enabled" ${lp.enabled !== false ? 'checked' : ''}><span>启用低优先级 IP 段</span></label>
              </div>
              ${settingField({ path: 'lowPriorityIps.rules', label: '低优先级 IP 段规则（逗号/空格/换行分隔，最多 1000 条）', value: lp.rules, kind: 'strlist', span: 'span-all', hint: '支持：单个 IPv4/IPv6（203.0.113.7、2001:db8::1）、CIDR（10.0.0.0/8、2001:db8::/32）、IPv4/IPv6 范围（192.168.1.10-192.168.1.20）、IPv4 通配（172.16.*.*）；无效规则保存时会报校验错误' })}
            </div>
            <p class="hint" style="margin-top:8px">JSON 配置对应顶层 <code class="inline-code">lowPriorityIps: { "enabled": true, "rules": ["203.0.113.0/24", "192.168.1.10-192.168.1.20"] }</code>；保存后立即热生效，无需重启。低优先级请求仍正常受 RPM/TPM/并发/日/月限额、IP 屏蔽、会话亲和、失败重试约束，只是连接池排队时靠后。</p>
          </section>

          <section class="card settings-card" data-cat="observability">
            <div class="settings-card-head">
              <h2 class="settings-card-title">${icon('i-shield', 'sm')}看门狗与守护</h2>
            </div>
            <div class="form-grid">
              ${settingField({ path: 'watchdog.intervalMs', label: '进程内看门狗检查间隔', value: wd.intervalMs, unit: 'ms', min: 500, max: 60000, step: 100, hint: '默认 2000ms' })}
              ${settingField({ path: 'watchdog.unhealthyThreshold', label: '连续异常次数阈值', value: wd.unhealthyThreshold, unit: '次', min: 1, max: 20, step: 1, hint: '连续达到后触发工作进程自愈退出，由守护进程拉起（默认 3）' })}
              ${settingField({ path: 'watchdog.maxRssMb', label: '内存上限 RSS', value: wd.maxRssMb, unit: 'MB', min: 0, max: 65536, step: 64, hint: '超过后判定异常；0 = 关闭内存检测（默认 2048）' })}
              ${settingField({ path: 'watchdog.eventLoopLagWarnMs', label: '事件循环延迟告警线', value: wd.eventLoopLagWarnMs, unit: 'ms', min: 200, max: 60000, step: 100, hint: '单次检查窗口内最大延迟达到该值即记异常（默认 1500）' })}
            </div>
            <p class="hint" style="margin-top:8px">使用 <code>--daemon</code> 运行时，父进程还会独立探测 <code>/healthz</code>（默认每 2s，连续 3 次失败即强制重启卡死的工作进程）；相关环境变量：<code>AIRU_WATCHDOG_INTERVAL_MS</code>、<code>AIRU_WATCHDOG_TIMEOUT_MS</code>、<code>AIRU_WATCHDOG_FAILURES</code>、<code>AIRU_WATCHDOG_GRACE_MS</code>。</p>
          </section>

          <section class="card settings-card" data-cat="observability">
            <div class="settings-card-head">
              <h2 class="settings-card-title">${icon('i-terminal', 'sm')}日志</h2>
            </div>
            <div class="form-grid cols-3">
              <div class="field">
                <span class="field-label">控制台实时打印</span>
                <label class="check" style="min-height:36px"><input type="checkbox" data-setting="logging.stdout" ${lg.stdout ? 'checked' : ''}><span>输出到 stdout（systemd journal / 终端）</span></label>
              </div>
              ${settingField({ path: 'logging.ringSize', label: '内存环形缓冲区', value: lg.ringSize, unit: '条', min: 100, max: 100000, step: 100, hint: '默认 3000' })}
              ${settingField({ path: 'logging.flushIntervalMs', label: 'SSE 批量推送间隔', value: lg.flushIntervalMs, unit: 'ms', min: 50, max: 5000, step: 10, hint: '默认 200ms，攒批推送避免前端卡顿' })}
              ${settingField({ path: 'logging.maxStreamClients', label: 'SSE 日志最大连接数', value: lg.maxStreamClients, unit: '个', min: 1, max: 200, step: 1, hint: '默认 20；慢客户端超过 1MB 积压时自动跳帧' })}
            </div>
          </section>

          <section class="card settings-card" data-cat="routing" style="grid-column:1/-1">
            <div class="settings-card-head">
              <h2 class="settings-card-title">${icon('i-route', 'sm')}高级路由与模型自动探知</h2>
            </div>
            <div class="form-grid cols-3">
              ${settingField({ path: 'scheduler.smartRouting.sloWeight', label: '延迟 SLO 惩罚权重', value: (d.scheduler.smartRouting || {}).sloWeight, unit: '0-100', min: 0, max: 100, step: 0.1, hint: '实例配置 latencySloMs 且平均耗时超标时扣分（0=关闭）' })}
              ${settingField({ path: 'scheduler.smartRouting.sloMinSamples', label: 'SLO 最少样本数', value: (d.scheduler.smartRouting || {}).sloMinSamples, unit: '个', min: 1, max: 10000, step: 1, hint: '样本数达到后才启用自动权重/SLO 惩罚' })}
              <div class="field"><span class="field-label">延迟 SLO 自动权重</span><label class="check" style="min-height:36px"><input type="checkbox" data-setting="scheduler.smartRouting.sloAutoWeight" ${(d.scheduler.smartRouting || {}).sloAutoWeight ? 'checked' : ''}><span>按平均耗时/SLO 自动缩放实例权重（0.25-2 倍）</span></label></div>
              <div class="field"><span class="field-label">同请求对冲 hedging</span><label class="check" style="min-height:36px"><input type="checkbox" data-setting="scheduler.hedging.enabled" ${(d.scheduler.hedging || {}).enabled ? 'checked' : ''}><span>启用非流式同请求对冲（先成功者返回）</span></label></div>
              ${settingField({ path: 'scheduler.hedging.delayMs', label: '对冲延迟', value: (d.scheduler.hedging || {}).delayMs, unit: 'ms', min: 1, max: 60000, step: 50, hint: '主候选超过该延迟未完成时启动下一候选' })}
              ${settingField({ path: 'scheduler.hedging.maxParallel', label: '最大并行候选数', value: (d.scheduler.hedging || {}).maxParallel, unit: '2-4', min: 2, max: 4, step: 1, hint: '同一请求最多并行的上游数' })}
              <div class="field"><span class="field-label">模型自动探知 modelDiscovery</span><label class="check" style="min-height:36px"><input type="checkbox" data-setting="modelDiscovery.enabled" ${(d.modelDiscovery || {}).enabled ? 'checked' : ''}><span>周期探测上游 /v1/models</span></label></div>
              ${settingField({ path: 'modelDiscovery.intervalMs', label: '探测间隔', value: (d.modelDiscovery || {}).intervalMs, unit: 'ms', min: 1000, max: 86400000, step: 1000, hint: '1000-86400000 ms' })}
              ${settingField({ path: 'modelDiscovery.timeoutMs', label: '探测超时', value: (d.modelDiscovery || {}).timeoutMs, unit: 'ms', min: 100, max: 60000, step: 100, hint: '100-60000 ms' })}
              <div class="field"><span class="field-label">发现模型自动路由</span><label class="check" style="min-height:36px"><input type="checkbox" data-setting="modelDiscovery.autoRoute" ${(d.modelDiscovery || {}).autoRoute ? 'checked' : ''}><span>未声明的模型自动路由到发现的上游</span></label></div>
              <div class="field"><span class="field-label">暴露未声明发现模型</span><label class="check" style="min-height:36px"><input type="checkbox" data-setting="modelDiscovery.exposeUnconfigured" ${(d.modelDiscovery || {}).exposeUnconfigured ? 'checked' : ''}><span>在 /v1/models 中合并显示发现模型</span></label></div>
              <div class="field span-all"><p class="hint">模型级组织/区域/成本路由/金丝雀/缓存 TTL 在「模型路由」编辑弹窗中配置；服务实例的组织/区域/延迟 SLO 在「服务实例」编辑弹窗中配置。</p></div>
            </div>
          </section>

          <section class="card settings-card" data-cat="orgs" style="grid-column:1/-1">
            <div class="settings-card-head">
              <h2 class="settings-card-title">${icon('i-database', 'sm')}组织与租户限流</h2>
              <button type="button" class="btn btn-sm" data-action="org-add">${icon('i-plus', 'sm')}添加组织</button>
            </div>
            <div id="orgs-editor" class="listeners-editor">${orgsEditorHtml(d.organizations)}</div>
            <p class="hint" style="margin-top:8px">组织级预算与限流对组织下所有 API Key / JWT 聚合生效；启用分布式 Redis 后跨副本共享计数。</p>
          </section>

          ${d.mfaPolicy !== undefined ? `<section class="card settings-card" data-cat="security" style="grid-column:1/-1">
            <div class="settings-card-head">
              <h2 class="settings-card-title">${icon('i-shield', 'sm')}强制 MFA 策略（超级用户）</h2>
            </div>
            <div class="form-grid cols-3">
              <div class="field"><span class="field-label">强制启用 MFA</span><label class="check" style="min-height:36px"><input type="checkbox" data-setting="mfaPolicy.enforce" ${d.mfaPolicy.enforce ? 'checked' : ''}><span>命中角色的本地账号未绑定 MFA 时限制访问并引导绑定</span></label></div>
              ${settingField({ path: 'mfaPolicy.roles', label: '适用角色（逗号分隔）', value: d.mfaPolicy.roles, kind: 'strlist', hint: '可选 viewer / admin / org_admin / superuser' })}
            </div>
          </section>` : ''}

          <section class="card settings-card" data-cat="storage" style="grid-column:1/-1">
            <div class="settings-card-head">
              <h2 class="settings-card-title">${icon('i-server', 'sm')}响应缓存、Redis 集群/TLS 与语义缓存</h2>
            </div>
            <div class="form-grid cols-3">
              <div class="field"><span class="field-label">启用响应缓存</span><label class="check" style="min-height:36px"><input type="checkbox" data-setting="cache.enabled" ${(d.cache || {}).enabled ? 'checked' : ''}><span>cache.enabled</span></label></div>
              ${settingField({ path: 'cache.ttlMs', label: '默认缓存 TTL', value: (d.cache || {}).ttlMs, unit: 'ms', min: 100, max: 86400000, step: 100 })}
              ${settingField({ path: 'cache.maxEntries', label: '最大缓存条目', value: (d.cache || {}).maxEntries, unit: '条', min: 1, max: 1000000, step: 1 })}
              <div class="field"><span class="field-label">缓存静态加密</span><label class="check" style="min-height:36px"><input type="checkbox" data-setting="cache.encrypt" ${(d.cache || {}).encrypt ? 'checked' : ''}><span>磁盘/Redis 缓存密文存储（需启用 encryption）</span></label></div>
              ${settingField({ path: 'cache.redisAddr', label: '缓存 Redis 地址', value: (d.cache || {}).redisAddr, kind: 'text', hint: '单机：127.0.0.1:6379' })}
              ${settingField({ path: 'cache.redisAddrs', label: '缓存 Redis 集群节点', value: (d.cache || {}).redisAddrs, kind: 'strlist', hint: '逗号分隔种子节点，如 10.0.0.1:6379, 10.0.0.2:6379' })}
              <div class="field"><span class="field-label">缓存 Redis Cluster</span><label class="check" style="min-height:36px"><input type="checkbox" data-setting="cache.redisCluster" ${(d.cache || {}).redisCluster ? 'checked' : ''}><span>启用 MOVED/ASK 集群重定向</span></label></div>
              ${settingField({ path: 'cache.redisSentinelAddrs', label: '缓存 Sentinel 地址', value: (d.cache || {}).redisSentinelAddrs, kind: 'strlist', hint: '逗号分隔 Sentinel 节点' })}
              ${settingField({ path: 'cache.redisMasterName', label: '缓存 Sentinel Master 名', value: (d.cache || {}).redisMasterName, kind: 'text' })}
              <div class="field"><span class="field-label">缓存 Redis TLS</span><label class="check" style="min-height:36px"><input type="checkbox" data-setting="cache.redisTls" ${(d.cache || {}).redisTls ? 'checked' : ''}><span>启用 TLS</span></label></div>
              ${settingField({ path: 'cache.redisTlsCaFile', label: '缓存 Redis TLS CA 文件', value: (d.cache || {}).redisTlsCaFile, kind: 'text' })}
              <div class="field"><span class="field-label">缓存 Redis TLS 跳过校验</span><label class="check" style="min-height:36px"><input type="checkbox" data-setting="cache.redisTlsSkipVerify" ${(d.cache || {}).redisTlsSkipVerify ? 'checked' : ''}><span>仅测试/受信网络使用</span></label></div>
              ${settingField({ path: 'cache.redisPassword', label: '缓存 Redis 密码', value: (d.cache || {}).redisPassword, kind: 'password' })}
              <div class="field"><span class="field-label">语义缓存</span><label class="check" style="min-height:36px"><input type="checkbox" data-setting="cache.semantic.enabled" ${((d.cache || {}).semantic || {}).enabled ? 'checked' : ''}><span>启用 semantic cache</span></label></div>
              <div class="field"><span class="field-label">语义缓存 Rerank</span><label class="check" style="min-height:36px"><input type="checkbox" data-setting="cache.semantic.rerank.enabled" ${(((d.cache || {}).semantic || {}).rerank || {}).enabled ? 'checked' : ''}><span>启用候选 rerank</span></label></div>
              ${settingField({ path: 'cache.semantic.rerank.url', label: 'Rerank URL', value: (((d.cache || {}).semantic || {}).rerank || {}).url, kind: 'text', hint: 'OpenAI/Jina/Cohere 兼容 /rerank 地址' })}
              ${settingField({ path: 'cache.semantic.rerank.model', label: 'Rerank 模型', value: (((d.cache || {}).semantic || {}).rerank || {}).model, kind: 'text' })}
              ${settingField({ path: 'cache.semantic.rerank.apiKey', label: 'Rerank API Key', value: (((d.cache || {}).semantic || {}).rerank || {}).apiKey, kind: 'password' })}
              ${settingField({ path: 'cache.semantic.rerank.topK', label: 'Rerank 候选数', value: (((d.cache || {}).semantic || {}).rerank || {}).topK, min: 1, max: 50, step: 1 })}
              ${settingField({ path: 'cache.semantic.rerank.minScore', label: 'Rerank 最低分', value: (((d.cache || {}).semantic || {}).rerank || {}).minScore, min: 0, max: 1, step: 0.01 })}
              ${settingField({ path: 'cache.semantic.rerank.candidateThreshold', label: 'Rerank 候选相似度下限', value: (((d.cache || {}).semantic || {}).rerank || {}).candidateThreshold, min: 0, max: 1, step: 0.01, hint: '0=自动取 similarityThreshold-0.15' })}
              ${settingField({ path: 'cache.semantic.similarityThreshold', label: '语义相似度阈值', value: ((d.cache || {}).semantic || {}).similarityThreshold, min: 0, max: 1, step: 0.01 })}
              <div class="field span-all">
                <span class="field-label">多 Embedding 提供方（顺序容错）</span>
                <div id="cache-providers-editor" class="provider-editor" data-provider-editor>${embeddingProviderRowsHtml(((((d.cache || {}).semantic || {}).embeddingProviders) || []))}</div>
                <div><button type="button" class="btn btn-sm" data-action="provider-add">${icon('i-plus', 'sm')}添加提供方</button></div>
                <p class="hint">留空使用上方传统单提供方配置；每项支持 local（本地哈希向量）或 http（OpenAI 兼容 /embeddings + url/model/apiKey/timeoutMs），按顺序尝试直到成功。</p>
              </div>
            </div>
          </section>

          <section class="card settings-card" data-cat="storage" style="grid-column:1/-1">
            <div class="settings-card-head">
              <h2 class="settings-card-title">${icon('i-shield', 'sm')}分布式共享状态（Redis 集群 / Sentinel / TLS）</h2>
            </div>
            <div class="form-grid cols-3">
              <div class="field"><span class="field-label">启用分布式 Redis</span><label class="check" style="min-height:36px"><input type="checkbox" data-setting="distributed.enabled" ${(d.distributed || {}).enabled ? 'checked' : ''}><span>共享限流/配额/账本/审计/会话/API Key 统计/报表</span></label></div>
              ${settingField({ path: 'distributed.redisAddr', label: 'Redis 地址', value: (d.distributed || {}).redisAddr, kind: 'text' })}
              ${settingField({ path: 'distributed.redisAddrs', label: 'Redis 集群节点', value: (d.distributed || {}).redisAddrs, kind: 'strlist' })}
              <div class="field"><span class="field-label">Redis Cluster</span><label class="check" style="min-height:36px"><input type="checkbox" data-setting="distributed.redisCluster" ${(d.distributed || {}).redisCluster ? 'checked' : ''}><span>启用集群重定向</span></label></div>
              ${settingField({ path: 'distributed.redisSentinelAddrs', label: 'Sentinel 地址', value: (d.distributed || {}).redisSentinelAddrs, kind: 'strlist' })}
              ${settingField({ path: 'distributed.redisMasterName', label: 'Sentinel Master 名', value: (d.distributed || {}).redisMasterName, kind: 'text' })}
              <div class="field"><span class="field-label">Redis TLS</span><label class="check" style="min-height:36px"><input type="checkbox" data-setting="distributed.redisTls" ${(d.distributed || {}).redisTls ? 'checked' : ''}><span>启用 TLS</span></label></div>
              ${settingField({ path: 'distributed.redisTlsCaFile', label: 'Redis TLS CA 文件', value: (d.distributed || {}).redisTlsCaFile, kind: 'text' })}
              ${settingField({ path: 'distributed.redisTlsServerName', label: 'Redis TLS ServerName', value: (d.distributed || {}).redisTlsServerName, kind: 'text' })}
              <div class="field"><span class="field-label">Redis TLS 跳过校验</span><label class="check" style="min-height:36px"><input type="checkbox" data-setting="distributed.redisTlsSkipVerify" ${(d.distributed || {}).redisTlsSkipVerify ? 'checked' : ''}><span>仅测试/受信网络使用</span></label></div>
              ${settingField({ path: 'distributed.redisPassword', label: 'Redis 密码', value: (d.distributed || {}).redisPassword, kind: 'password' })}
              ${settingField({ path: 'distributed.keyPrefix', label: 'Key 前缀', value: (d.distributed || {}).keyPrefix, kind: 'text' })}
              ${settingField({ path: 'distributed.timeoutMs', label: 'Redis 超时', value: (d.distributed || {}).timeoutMs, unit: 'ms', min: 100, max: 30000, step: 100 })}
              <div class="field"><span class="field-label">Redis 失败放行 failOpen</span><label class="check" style="min-height:36px"><input type="checkbox" data-setting="distributed.failOpen" ${(d.distributed || {}).failOpen ? 'checked' : ''}><span>Redis 不可用时放行请求</span></label></div>
              ${settingField({ path: 'distributed.leaseTtlSec', label: '并发租约 TTL', value: (d.distributed || {}).leaseTtlSec, unit: '秒', min: 30, max: 86400, step: 10 })}
            </div>
          </section>

          ${advancedSettingsCardsHtml(d)}
        </div>
        <div class="settings-save-bar">
          <div class="left">${icon('i-info', 'sm')} 保存后立即热生效并原子写入 <code class="inline-code">config.json</code>（旧版本自动备份为 <code class="inline-code">config.json.bak</code>）；校验失败不会改动当前配置。</div>
          <div class="page-actions">
            <button type="submit" class="btn btn-primary" id="settings-submit">${icon('i-check')}保存并热生效</button>
          </div>
        </div>
      </div>
    </form>`;
}

function setSettingInput(el, value) {
  if (el.type === 'checkbox') { el.checked = !!value; return; }
  if (el.dataset.kind === 'mb') {
    el.value = Number.isFinite(Number(value)) ? String(Math.round((Number(value) / 1048576) * 100) / 100) : '';
  } else if (el.dataset.kind === 'list' || el.dataset.kind === 'strlist') {
    el.value = Array.isArray(value) ? value.join(', ') : '';
  } else {
    el.value = value == null ? '' : String(value);
  }
}

function applyDraftToSettingsInputs(draft, prefix = '') {
  document.querySelectorAll('#settings-form [data-setting]').forEach((el) => {
    const path = el.dataset.setting;
    if (prefix && !path.startsWith(prefix)) return;
    setSettingInput(el, getPath(draft, path));
  });
  document.querySelectorAll('#settings-form [data-json-setting]').forEach((el) => {
    const path = el.dataset.jsonSetting;
    if (prefix && !path.startsWith(prefix)) return;
    const val = getPath(draft, path);
    el.value = JSON.stringify(val == null ? (el.dataset.jsonType === 'array' ? [] : {}) : val, null, 2);
  });
  document.querySelectorAll('#settings-form [data-kv-path]').forEach((box) => {
    const path = box.dataset.kvPath;
    if (prefix && !path.startsWith(prefix)) return;
    box.innerHTML = kvRowsHtml(getPath(draft, path) || {});
  });
  const provBox = byId('cache-providers-editor');
  if (provBox) {
    const list = getPath(draft, 'cache.semantic.embeddingProviders');
    provBox.innerHTML = embeddingProviderRowsHtml(Array.isArray(list) ? list : []);
  }
  const schedBox = byId('time-schedule-windows');
  if (schedBox) {
    schedBox.innerHTML = scheduleWindowsHtml(getPath(draft, 'timeSchedule.windows') || []);
  }
}

function collectSettingsDraft() {
  const draft = clone(state.settingsDraft);
  document.querySelectorAll('#settings-form [data-setting]').forEach((el) => {
    const path = el.dataset.setting;
    if (el.type === 'checkbox') { setPath(draft, path, !!el.checked); return; }
    const labelEl = el.closest('.field') ? el.closest('.field').querySelector('label') : null;
    const label = ((labelEl && labelEl.textContent) || path).replace(/\s+/g, ' ').trim();
    const kind = el.dataset.kind || '';
    if (kind === 'list') {
      const items = el.value.split(/[,\s，]+/).filter(Boolean).map((x) => Number(x));
      if (items.some((x) => !Number.isInteger(x))) throw new Error(`「${label}」请填写逗号分隔的整数状态码，例如 502, 503, 504`);
      setPath(draft, path, items);
      return;
    }
    if (kind === 'strlist') {
      const items = Array.from(new Set(el.value.split(/[,，\s]+/).map((x) => x.trim()).filter(Boolean)));
      setPath(draft, path, items);
      return;
    }
    if (kind === 'text') {
      setPath(draft, path, el.value.trim());
      return;
    }
    if (kind === 'password') {
      setPath(draft, path, el.value);
      return;
    }
    const raw = el.value.trim();
    if (raw === '' || !Number.isFinite(Number(raw))) throw new Error(`「${label}」必须是有效数字`);
    const numVal = Number(raw);
    if (el.min !== '' && numVal < Number(el.min)) throw new Error(`「${label}」不能小于 ${el.min}`);
    if (el.max !== '' && numVal > Number(el.max)) throw new Error(`「${label}」不能大于 ${el.max}`);
    if (kind === 'mb') setPath(draft, path, Math.round(numVal * 1048576));
    else setPath(draft, path, numVal);
  });
  document.querySelectorAll('#settings-form [data-kv-path]').forEach((box) => {
    const path = box.dataset.kvPath;
    const labelEl = box.closest('.field') ? box.closest('.field').querySelector('.field-label') : null;
    const label = ((labelEl && labelEl.textContent) || path).replace(/\s+/g, ' ').trim();
    try { setPath(draft, path, readKvRowsBox(box)); } catch (e) { throw new Error(`「${label}」${e.message}`); }
  });
  if (byId('cache-providers-editor')) {
    setPath(draft, 'cache.semantic.embeddingProviders', readEmbeddingProvidersFromDom());
  }
  document.querySelectorAll('#settings-form [data-json-setting]').forEach((el) => {
    const path = el.dataset.jsonSetting;
    const type = el.dataset.jsonType || 'object';
    const labelEl = el.closest('.field') ? el.closest('.field').querySelector('label') : null;
    const label = ((labelEl && labelEl.textContent) || path).replace(/\s+/g, ' ').trim();
    const raw = el.value.trim();
    let parsed;
    if (raw === '') parsed = type === 'array' ? [] : {};
    else {
      try { parsed = JSON.parse(raw); } catch (e) { throw new Error(`「${label}」不是有效 JSON：${e.message}`); }
    }
    if (type === 'array' && !Array.isArray(parsed)) throw new Error(`「${label}」必须是 JSON 数组`);
    if (type === 'object' && (parsed === null || Array.isArray(parsed) || typeof parsed !== 'object')) throw new Error(`「${label}」必须是 JSON 对象`);
    setPath(draft, path, parsed);
  });
  if (document.querySelector('#orgs-editor')) {
    draft.organizations = readOrgsFromDom();
  }
  // 监听端口：从独立编辑器读取（端口 / 可选监听地址 / 开放模型）
  const modelNames = new Set(((state.config && state.config.models) || []).map((m) => m.name));
  const seenPorts = new Set();
  const listeners = [];
  readListenerRowsFromDom().forEach((r, i) => {
    const label = `第 ${i + 1} 个监听端口`;
    if (!Number.isInteger(r.port) || r.port < 0 || r.port > 65535) {
      throw new Error(`「${label}」的端口无效，请填写 0-65535 的整数（如 8081）`);
    }
    if (seenPorts.has(r.port)) throw new Error(`监听端口重复：${r.port}`);
    seenPorts.add(r.port);
    if (r.host && /[\u0000-\u001f\u007f\s]/.test(r.host)) throw new Error(`「${label}」的监听地址无效`);
    for (const name of r.models) {
      if (!modelNames.has(name)) throw new Error(`「${label}」引用了不存在的模型：${name}`);
    }
    listeners.push({ port: r.port, host: r.host, models: r.models });
  });
  draft.listeners = listeners;
  if (byId('time-schedule-windows')) {
    if (!draft.timeSchedule || typeof draft.timeSchedule !== 'object') draft.timeSchedule = { enabled: false, timezone: 'Local', mode: 'busy', windows: [] };
    draft.timeSchedule.windows = readScheduleWindowsFromDom();
    const tsEnabled = document.querySelector('#settings-form [data-setting="timeSchedule.enabled"]');
    if (tsEnabled && tsEnabled.checked && !draft.timeSchedule.windows.length) {
      throw new Error('启用忙闲时后至少需要一个时段');
    }
  }
  return draft;
}

function updateSettingsFormulaPreview() {
  const el = byId('settings-formula');
  if (!el) return;
  const read = (path) => {
    const input = document.querySelector(`#settings-form [data-setting="${path}"]`);
    const n = input ? Number(input.value) : NaN;
    return Number.isFinite(n) ? n : 0;
  };
  el.textContent = settingsFormulaText({
    kvCache: read('scheduler.weights.kvCache'),
    waiting: read('scheduler.weights.waiting'),
    running: read('scheduler.weights.running'),
    npuUtil: read('scheduler.weights.npuUtil'),
    npuHbm: read('scheduler.weights.npuHbm'),
    npuTemp: read('scheduler.weights.npuTemp'),
    inflight: read('scheduler.weights.inflight'),
    queue: read('scheduler.weights.queue'),
    prefixCache: read('scheduler.weights.prefixCache'),
  }, {
    waiting: read('scheduler.fullScale.waiting'),
    running: read('scheduler.fullScale.running'),
  });
}

function onSettingsInput(ev) {
  if (!ev.target || !ev.target.dataset) return;
  const path = ev.target.dataset.setting || '';
  if (path.startsWith('scheduler.weights.') || path.startsWith('scheduler.fullScale.')) updateSettingsFormulaPreview();
  validateSettingsLive();
}

function showSettingsError(message) {
  const el = byId('settings-error');
  if (!el) { toast(message, 'error'); return; }
  el.textContent = message;
  el.classList.remove('hidden');
  try { el.scrollIntoView({ block: 'nearest', behavior: 'smooth' }); } catch { /* ignore */ }
}

function hideSettingsError() {
  const el = byId('settings-error');
  if (el) { el.classList.add('hidden'); el.textContent = ''; }
}

function revertSettingsDraft() {
  state.settingsDraft = cloneSettings(state.config);
  applyDraftToSettingsInputs(state.settingsDraft);
  renderListenersEditor();
  renderOrgsEditor();
  hideSettingsError();
  updateSettingsFormulaPreview();
  validateSettingsLive();
  toast('已恢复到当前已保存的配置', 'info');
}

function resetSchedulerDefaults() {
  if (!state.settingsDraft) return;
  let draft;
  try { draft = collectSettingsDraft(); } catch { draft = clone(state.settingsDraft); }
  draft.scheduler = clone(state.presets.scheduler);
  state.settingsDraft = draft;
  applyDraftToSettingsInputs(draft, 'scheduler.');
  updateSettingsFormulaPreview();
  toast('已填入默认调度参数，点击「保存并热生效」后生效', 'info');
}

async function saveSettings() {
  if (state.savingSettings) return;
  hideSettingsError();
  if (!state.settingsDraft) state.settingsDraft = cloneSettings(state.config);
  let draft;
  try {
    draft = collectSettingsDraft();
  } catch (e) {
    showSettingsError(e.message);
    return;
  }
  state.savingSettings = true;
  const btn = byId('settings-submit');
  const oldLabel = btn ? btn.textContent : '';
  if (btn) { btn.disabled = true; btn.textContent = '保存中…'; }
  try {
    const next = { ...clone(state.config), ...draft };
    const res = await saveConfig(next, '调度设置已保存并热生效');
    state.config = res.config;
    state.settingsDraft = cloneSettings(state.config);
    if (state.tab === 'settings') renderPage();
  } catch (e) {
    if (e && e.code === 'UNAUTHORIZED') { handleUnauthorized(); return; }
    showSettingsError((e && e.message) || '保存失败');
    toast((e && e.message) || '保存失败', 'error');
  } finally {
    state.savingSettings = false;
    if (btn && btn.isConnected) { btn.disabled = false; btn.textContent = oldLabel || '保存并热生效'; }
  }
}

function exportConfig() {
  try {
    const blob = new Blob([`${JSON.stringify(state.config, null, 2)}\n`], { type: 'application/json' });
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    const d = new Date();
    a.href = url;
    a.download = `airu-config-${d.getFullYear()}${pad2(d.getMonth() + 1)}${pad2(d.getDate())}-${pad2(d.getHours())}${pad2(d.getMinutes())}.json`;
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
    toast('已导出配置（文件包含普罗认证信息与上游 API Key，请妥善保管）', 'info');
  } catch (e) {
    toast(`导出失败：${e.message || e}`, 'error');
  }
}

function openImportModal() {
  const body = `
    <div class="field">
      <label for="import-file">从 JSON 文件读取（可选）</label>
      <input class="input" type="file" id="import-file" accept=".json,application/json">
    </div>
    <div class="field" style="margin-top:12px">
      <label for="import-text">配置 JSON</label>
      <textarea class="textarea mono" id="import-text" rows="14" spellcheck="false" placeholder="粘贴 config.json 的内容，或导出文件里的 JSON…"></textarea>
    </div>
    <p class="hint" style="margin-top:8px">导入会整体替换当前配置并立即热生效；服务端校验不通过时不会改动任何运行中的配置。建议先导出当前配置做备份。</p>`;
  openModal({
    title: '导入配置',
    subtitle: '从 JSON 文件或粘贴内容恢复 / 迁移网关配置',
    body,
    size: 'modal-lg',
    submitText: '校验并导入',
    onMount: ({ form }) => {
      const fileInput = form.querySelector('#import-file');
      const text = form.querySelector('#import-text');
      fileInput.addEventListener('change', () => {
        const f = fileInput.files && fileInput.files[0];
        if (!f) return;
        if (f.size > 4 * 1024 * 1024) { setModalError('文件超过 4 MB，无法导入'); return; }
        const reader = new FileReader();
        reader.onload = () => { text.value = String(reader.result || ''); setModalError(''); };
        reader.onerror = () => setModalError('读取文件失败');
        reader.readAsText(f, 'utf8');
      });
    },
    onSubmit: async ({ form }) => {
      const text = form.querySelector('#import-text').value.trim();
      if (!text) throw new Error('请粘贴配置 JSON 或选择文件');
      let parsed;
      try { parsed = JSON.parse(text); } catch (e) { throw new Error(`JSON 解析失败：${e.message}`); }
      const raw = parsed && parsed.config !== undefined ? parsed.config : parsed;
      const res = await saveConfig(raw, '配置已导入并热生效');
      state.config = res.config;
      state.settingsDraft = null;
      closeModal(true);
      renderPage();
      void refreshOverview();
    },
  });
}

