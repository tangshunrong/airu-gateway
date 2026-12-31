/* ===== web/js/ops.js ===== */
/* 运维与自助页面：在线调试 Playground、用量与账单、租户配置、缓存失效与模型发现刷新 */

function accessLockedHtml(title, desc, perm) {
  const authed = !!(state.meta && state.meta.authenticated);
  return `
    <div class="page-head">
      <div>
        <h1 class="page-title">${esc(title)}</h1>
        <p class="page-desc">${esc(desc)}</p>
      </div>
    </div>
    <div class="card card-pad">
      <div class="empty">
        <div class="empty-title">${authed ? `需要权限：${esc(perm || '')}` : '需要登录后访问'}</div>
        <div class="empty-desc">${authed ? '当前账号权限不足，请联系管理员或超级用户授权。' : '当前为访客只读模式，请先登录具备相应权限的账号。'}</div>
        <div class="empty-actions">
          ${authed ? '' : `<button type="button" class="btn btn-primary" data-action="auth-login">${icon('i-key')}登录</button>`}
        </div>
      </div>
    </div>`;
}

// ===========================================================================
// 内置无障碍自检（?a11y=1 或控制台 AiruA11yAudit()）
// ===========================================================================
function runAccessibilityAudit() {
  const issues = [];
  const add = (rule, detail) => issues.push({ rule, detail });
  const visible = (el) => {
    if (!el) return false;
    if (el.closest && el.closest('[hidden], [aria-hidden="true"]')) return false;
    const st = window.getComputedStyle ? getComputedStyle(el) : null;
    if (st && (st.display === 'none' || st.visibility === 'hidden')) return false;
    return true;
  };
  const accName = (el) => {
    const aria = el.getAttribute && (el.getAttribute('aria-label') || '');
    if (aria && aria.trim()) return aria.trim();
    const labelledby = el.getAttribute && el.getAttribute('aria-labelledby');
    if (labelledby) return labelledby.split(/\s+/).map((id) => { const t = document.getElementById(id); return t ? (t.textContent || '').trim() : ''; }).join(' ').trim();
    const txt = (el.textContent || '').replace(/\s+/g, ' ').trim();
    if (txt) return txt;
    const title = el.getAttribute && (el.getAttribute('title') || '');
    return title.trim();
  };
  if (!document.querySelector('a.skip-link')) add('skip-link', 'missing skip link to main content');
  if (!document.querySelector('main')) add('landmark-main', 'missing <main> landmark');
  if (!document.querySelector('nav')) add('landmark-nav', 'missing <nav> landmark');
  if (!document.documentElement.getAttribute('lang')) add('html-lang', 'missing html lang attribute');
  if (!document.querySelector('meta[name="viewport"]')) add('viewport', 'missing viewport meta');
  if (!document.title || !document.title.trim()) add('title', 'empty document title');
  const idCounts = {};
  document.querySelectorAll('[id]').forEach((el) => { const id = el.id; idCounts[id] = (idCounts[id] || 0) + 1; });
  Object.keys(idCounts).forEach((id) => { if (idCounts[id] > 1) add('duplicate-id', `id="${id}" appears ${idCounts[id]} times`); });
  let buttonCount = 0;
  let unnamedButtons = 0;
  document.querySelectorAll('button, [role="button"]').forEach((el) => {
    if (!visible(el)) return;
    buttonCount += 1;
    if (!accName(el)) { unnamedButtons += 1; add('button-name', `button missing accessible name: ${(el.outerHTML || '').slice(0, 160)}`); }
  });
  let inputCount = 0;
  let unlabeledInputs = 0;
  document.querySelectorAll('input:not([type="hidden"]), select, textarea').forEach((el) => {
    if (!visible(el)) return;
    inputCount += 1;
    let named = !!(el.getAttribute('aria-label') || el.getAttribute('aria-labelledby'));
    if (!named && el.id) {
      try { named = !!document.querySelector(`label[for="${CSS.escape(el.id)}"]`); } catch { named = !!document.querySelector(`label[for="${el.id}"]`); }
    }
    if (!named && el.closest && el.closest('label')) named = true;
    if (!named && el.getAttribute('title')) named = true;
    if (!named) {
      unlabeledInputs += 1;
      add('label', `form control missing label: ${el.tagName.toLowerCase()}${el.id ? '#' + el.id : ''}${el.getAttribute('name') ? '[name=' + el.getAttribute('name') + ']' : ''}`);
    }
  });
  let imgCount = 0;
  document.querySelectorAll('img').forEach((el) => {
    if (!visible(el)) return;
    imgCount += 1;
    if (!el.hasAttribute('alt')) add('image-alt', `img missing alt: ${(el.getAttribute('src') || '').slice(0, 100)}`);
  });
  let linkCount = 0;
  document.querySelectorAll('a[href]').forEach((el) => {
    if (!visible(el)) return;
    linkCount += 1;
    if (!accName(el)) add('link-name', `link missing accessible name: ${(el.getAttribute('href') || '').slice(0, 100)}`);
  });
  const headings = Array.from(document.querySelectorAll('h1,h2,h3,h4,h5,h6')).filter(visible).map((el) => ({ level: Number(el.tagName.slice(1)), text: (el.textContent || '').replace(/\s+/g, ' ').trim().slice(0, 80) }));
  if (!headings.some((h) => h.level === 1) && !document.querySelector('.auth-gate')) add('heading-h1', 'no visible h1 heading');
  for (let i = 1; i < headings.length; i += 1) {
    if (headings[i].level - headings[i - 1].level > 1) {
      add('heading-order', `heading level jumps from h${headings[i - 1].level} to h${headings[i].level} (${headings[i].text})`);
    }
  }
  document.querySelectorAll('[tabindex]').forEach((el) => {
    const v = Number(el.getAttribute('tabindex'));
    if (Number.isFinite(v) && v > 0) add('tabindex', `positive tabindex on ${el.tagName.toLowerCase()}: ${v}`);
  });
  document.querySelectorAll('[aria-labelledby]').forEach((el) => {
    (el.getAttribute('aria-labelledby') || '').split(/\s+/).filter(Boolean).forEach((id) => {
      if (!document.getElementById(id)) add('aria-labelledby', `aria-labelledby references missing id "${id}"`);
    });
  });
  const report = {
    generatedAt: Date.now(), url: location.pathname + location.hash, lang: state.lang,
    counts: { buttons: buttonCount, inputs: inputCount, links: linkCount, images: imgCount, headings: headings.length, issues: issues.length },
    issues,
  };
  let el = document.getElementById('a11y-report');
  if (!el) { el = document.createElement('pre'); el.id = 'a11y-report'; el.className = 'sr-only'; document.body.appendChild(el); }
  el.textContent = JSON.stringify(report);
  if (document.documentElement) document.documentElement.setAttribute('data-a11y-audit', issues.length ? 'fail' : 'pass');
  return report;
}

// ===========================================================================
// 在线调试 Playground（Chat / Embeddings / Responses + 会话历史）
// ===========================================================================
function pgModelOptions(models, selected) {
  if (!models.length) return '<option value="">暂无可用模型</option>';
  return models.map((m) => `<option value="${esc(m.name)}" ${m.name === selected ? 'selected' : ''}>${esc(m.name)}${m.aliases && m.aliases.length ? ` (${esc(m.aliases.join(', '))})` : ''}</option>`).join('');
}

function pgListenerList() {
  const ov = state.overview;
  if (ov && Array.isArray(ov.listeners) && ov.listeners.length) return ov.listeners;
  const cfg = state.config || {};
  if (!Array.isArray(cfg.listeners)) return [];
  return cfg.listeners.map((l) => ({
    port: Number(l.port) || 0,
    actualPort: Number(l.port) || 0,
    host: (l && l.host) || '',
    models: Array.isArray(l && l.models) ? l.models : [],
    primary: false,
    adminOnly: false,
  }));
}

function pgResolveTarget(model, apiPath) {
  const path = apiPath || '/v1/chat/completions';
  const listeners = pgListenerList();
  if (!listeners.length) return { url: path, port: '', missing: false };
  const route = ((state.config && state.config.models) || []).find((m) => m.name === model);
  const names = new Set([model]);
  if (route && Array.isArray(route.aliases)) route.aliases.forEach((a) => names.add(a));
  const candidates = listeners.filter((l) => !l.adminOnly && (!Array.isArray(l.models) || l.models.length === 0 || l.models.some((n) => names.has(n))));
  if (!candidates.length) return { url: '', port: '', missing: true };
  const curPort = String(Number(location.port) || (location.protocol === 'https:' ? 443 : 80));
  const portOf = (l) => String(Number(l.actualPort) || Number(l.port) || '');
  const chosen = candidates.find((l) => portOf(l) === curPort) || candidates.find((l) => portOf(l) !== '') || candidates[0];
  const port = portOf(chosen);
  if (!port || port === curPort) return { url: path, port: port || '', missing: false };
  return { url: `/api/playground/port/${encodeURIComponent(port)}${path}`, port, missing: false };
}

function pgMissingListenerMsg(model) {
  return `模型「${model || ''}」未开放到任何模型监听端口，请先在「调度设置 → 模型调用端口」中配置。`;
}

function pgTargetHintHtml(model, apiPath) {
  const t = pgResolveTarget(model, apiPath);
  if (t.missing || !t.port) return '';
  return esc(`模型监听端口：:${t.port}（控制台同源转发）`);
}

function pgTargetWarnHtml(model, apiPath) {
  const t = pgResolveTarget(model, apiPath);
  if (!t.missing) return '';
  return `<div class="banner warn">${icon('i-alert', 'sm')}<div>${esc(pgMissingListenerMsg(model))}</div></div>`;
}

function playgroundPageHtml() {
  const cfg = state.config || {};
  const models = (cfg.models || []).filter((m) => m.enabled !== false);
  const pg = state.playground;
  const modelNames = models.map((m) => m.name);
  if (!pg.model || !modelNames.includes(pg.model)) pg.model = modelNames[0] || '';
  const modes = [['chat', '对话 Chat', 'i-zap'], ['embeddings', '向量 Embeddings', 'i-database'], ['responses', '响应 Responses', 'i-activity']];
  const modeTabs = `<div class="seg-tabs" role="tablist" aria-label="调试模式">
    ${modes.map(([id, label, ic]) => `<button type="button" class="tab-btn ${pg.mode === id ? 'is-active' : ''}" role="tab" aria-selected="${pg.mode === id}" data-action="pg-mode" data-mode="${id}">${icon(ic, 'sm')}${esc(label)}</button>`).join('')}
  </div>`;
  const modelField = (apiPath) => `
    <div class="field">
      <label for="pg-model">模型</label>
      <select class="select mono" id="pg-model">${pgModelOptions(models, pg.model)}</select>
      <p class="hint" id="pg-target-hint">${pgTargetHintHtml(pg.model, apiPath)}</p>
    </div>
    <div class="field">
      <label for="pg-api-key">API Key（可选）</label>
      <input class="input mono" id="pg-api-key" type="password" value="${esc(pg.apiKey || '')}" placeholder="airu_..." autocomplete="off">
      <p class="hint">仅保存在当前页面内存中；若网关已开启强制 API Key 校验，请填写网关签发的 Key。</p>
    </div>`;
  const warn = models.length ? '' : `<div class="banner warn">${icon('i-alert', 'sm')}<div>当前没有可用的模型路由，请先在「模型路由」中创建模型。</div></div>`;
  if (pg.mode === 'embeddings') {
    return `
      <div class="page-head">
        <div>
          <h1 class="page-title">在线调试</h1>
          <p class="page-desc">直接在浏览器里调用 <code class="inline-code">/v1/embeddings</code> 测试 Embedding 模型；不会在服务端保存输入内容。</p>
        </div>
        <div class="page-actions">${modeTabs}</div>
      </div>
      ${warn}
      ${pgTargetWarnHtml(pg.model, '/v1/embeddings')}
      <div class="playground-layout">
        <section class="card card-pad playground-config" aria-label="调试参数">
          <h2 class="section-title" style="margin:0 0 10px">调用参数</h2>
          ${modelField('/v1/embeddings')}
          <div class="field">
            <label for="pg-embed-dimensions">输出维度（可选）</label>
            <input class="input mono" id="pg-embed-dimensions" type="number" min="0" step="1" value="${esc(String(pg.embedDimensions || 0))}" placeholder="0 = 使用模型默认">
          </div>
          <p class="hint">请求以 <code class="inline-code">POST /v1/embeddings</code> 发送；可在右侧输入单条或多行文本（每行一条独立输入）。</p>
        </section>
        <section class="card card-pad" aria-label="Embedding 输入与结果">
          <div class="field">
            <label for="pg-embed-input">输入文本（每行一条）</label>
            <textarea class="textarea mono" id="pg-embed-input" rows="6" placeholder="hello world">${esc(pg.embedInput || '')}</textarea>
          </div>
          <div class="page-actions" style="margin:10px 0">
            <button type="button" class="btn btn-primary" data-action="pg-embed-run" ${models.length && !pg.embedBusy && !pgResolveTarget(pg.model, '/v1/embeddings').missing ? '' : 'disabled'}>${icon('i-play', 'sm')}${pg.embedBusy ? '请求中…' : '生成向量'}</button>
          </div>
          ${renderEmbeddingsResultHtml()}
        </section>
      </div>`;
  }
  if (pg.mode === 'responses') {
    return `
      <div class="page-head">
        <div>
          <h1 class="page-title">在线调试</h1>
          <p class="page-desc">直接在浏览器里调用 <code class="inline-code">/v1/responses</code>（OpenAI Responses API 兼容）测试模型；不会在服务端保存输入内容。</p>
        </div>
        <div class="page-actions">${modeTabs}</div>
      </div>
      ${warn}
      ${pgTargetWarnHtml(pg.model, '/v1/responses')}
      <div class="playground-layout">
        <section class="card card-pad playground-config" aria-label="调试参数">
          <h2 class="section-title" style="margin:0 0 10px">调用参数</h2>
          ${modelField('/v1/responses')}
          <div class="field">
            <label for="pg-resp-instructions">Instructions（system，可选）</label>
            <textarea class="textarea" id="pg-resp-instructions" rows="4" placeholder="You are a helpful assistant.">${esc(pg.systemPrompt || '')}</textarea>
          </div>
          <div class="field">
            <label for="pg-max-tokens">Max output tokens</label>
            <input class="input mono" id="pg-max-tokens" type="number" min="0" step="1" value="${esc(String(pg.maxTokens || 0))}" placeholder="0 = 不发送">
          </div>
          <p class="hint">请求以 <code class="inline-code">POST /v1/responses</code> 非流式发送，展示输出文本与原始 JSON。</p>
        </section>
        <section class="card card-pad" aria-label="Responses 输入与结果">
          <div class="field">
            <label for="pg-resp-input">输入</label>
            <textarea class="textarea" id="pg-resp-input" rows="6" placeholder="Say hello in one sentence.">${esc(pg.respInput || '')}</textarea>
          </div>
          <div class="page-actions" style="margin:10px 0">
            <button type="button" class="btn btn-primary" data-action="pg-resp-run" ${models.length && !pg.respBusy && !pgResolveTarget(pg.model, '/v1/responses').missing ? '' : 'disabled'}>${icon('i-play', 'sm')}${pg.respBusy ? '请求中…' : '发送请求'}</button>
          </div>
          ${renderResponsesResultHtml()}
        </section>
      </div>`;
  }
  const modelsCount = models.length;
  return `
    <div class="page-head">
      <div>
        <h1 class="page-title">在线调试</h1>
        <p class="page-desc">直接在浏览器里调用 <code class="inline-code">/v1/chat/completions</code> 测试模型、流式输出、工具调用与多模态输入；会话历史仅保存在浏览器本地。</p>
      </div>
      <div class="page-actions">
        ${modeTabs}
        <button type="button" class="btn" data-action="playground-clear">${icon('i-trash', 'sm')}清空对话</button>
      </div>
    </div>
    ${warn}
    ${pgTargetWarnHtml(pg.model, '/v1/chat/completions')}
    <div class="playground-layout">
      <section class="card card-pad playground-config" aria-label="调试参数">
        <h2 class="section-title" style="margin:0 0 10px">调用参数</h2>
        ${modelField('/v1/chat/completions')}
        <div class="field">
          <label for="pg-system">System Prompt（可选）</label>
          <textarea class="textarea" id="pg-system" rows="4" placeholder="You are a helpful assistant.">${esc(pg.systemPrompt || '')}</textarea>
        </div>
        <div class="form-grid cols-2">
          <div class="field">
            <label for="pg-temperature">Temperature</label>
            <input class="input mono" id="pg-temperature" type="number" min="0" max="2" step="0.1" value="${esc(String(pg.temperature != null ? pg.temperature : 0.7))}">
          </div>
          <div class="field">
            <label for="pg-max-tokens">Max tokens</label>
            <input class="input mono" id="pg-max-tokens" type="number" min="0" step="1" value="${esc(String(pg.maxTokens || 0))}" placeholder="0 = 不发送">
          </div>
        </div>
        <div class="field">
          <label class="check" style="min-height:36px"><input type="checkbox" id="pg-streaming" ${pg.streaming ? 'checked' : ''}><span>流式输出（SSE）</span></label>
        </div>
        <details class="settings-subsection" style="margin-top:6px">
          <summary>工具调用与多模态（可选）</summary>
          <div class="field">
            <label for="pg-tools">Tools（OpenAI tools JSON 数组，可选）</label>
            <textarea class="textarea mono" id="pg-tools" rows="3" placeholder='[{"type":"function","function":{"name":"get_weather","description":"Get weather","parameters":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}}}]'>${esc(pg.tools || '')}</textarea>
          </div>
          <div class="field">
            <label for="pg-image-urls">图片 URL（每行一个，附加到下一条用户消息）</label>
            <textarea class="textarea mono" id="pg-image-urls" rows="2" placeholder="https://example.com/image.png">${esc(pg.imageUrls || '')}</textarea>
          </div>
        </details>
        <details class="settings-subsection" open>
          <summary>会话历史（本地保存，共 ${(pg.conversations || []).length} 条）</summary>
          <div class="field">
            <label for="pg-conv-name">会话名称（可选）</label>
            <input class="input" id="pg-conv-name" value="${esc(pg.convName || '')}" placeholder="留空自动命名" autocomplete="off">
          </div>
          <div class="page-actions">
            <button type="button" class="btn btn-sm" data-action="pg-save-conv" ${pg.messages && pg.messages.length ? '' : 'disabled'}>${icon('i-download', 'sm')}保存当前会话</button>
          </div>
          <div class="playground-history" id="pg-history">${renderPlaygroundHistoryHtml()}</div>
        </details>
      </section>
      <section class="card playground-chat" aria-label="对话内容">
        <div class="playground-messages" id="pg-messages" aria-live="polite">${renderPlaygroundMessagesHtml()}</div>
        <div class="playground-composer">
          <label for="pg-input" class="sr-only">输入消息</label>
          <textarea class="textarea" id="pg-input" rows="3" placeholder="输入消息，Ctrl/Cmd + Enter 发送">${esc(pg.input || '')}</textarea>
          <div class="playground-composer-actions">
            ${pg.busy
              ? `<button type="button" class="btn btn-danger" data-action="playground-stop">${icon('i-stop', 'sm')}停止生成</button>`
              : `<button type="button" class="btn btn-primary" data-action="playground-send" ${modelsCount && !pgResolveTarget(pg.model, '/v1/chat/completions').missing ? '' : 'disabled'}>${icon('i-play', 'sm')}发送</button>`}
          </div>
        </div>
      </section>
    </div>`;
}

function renderPlaygroundHistoryHtml() {
  const list = state.playground.conversations || [];
  if (!list.length) return '<div class="faint" style="padding:8px 0">暂无已保存会话</div>';
  return list.map((c) => `<div class="playground-history-item">
    <button type="button" class="btn btn-sm" data-action="pg-history-load" data-id="${esc(c.id)}" title="加载会话">${esc(c.name || '未命名会话')}</button>
    <span class="faint">${esc(c.model || '')}</span>
    <button type="button" class="btn btn-sm btn-danger" data-action="pg-history-delete" data-id="${esc(c.id)}" aria-label="删除会话" title="删除会话">${icon('i-trash', 'sm')}</button>
  </div>`).join('');
}

function renderPlaygroundMessagesHtml() {
  const pg = state.playground;
  const msgs = Array.isArray(pg.messages) ? pg.messages : [];
  const sys = String(pg.systemPrompt || '').trim();
  if (!msgs.length && !sys) {
    return `<div class="empty playground-empty"><div class="empty-title">开始一次测试对话</div><div class="empty-desc">选择模型并输入消息；流式模式会逐字显示上游返回的内容。你可以在左侧填写 System Prompt、API Key、Temperature、Max tokens、工具与图片 URL。</div></div>`;
  }
  let html = '';
  if (sys) html += `<div class="playground-msg is-system"><div class="playground-msg-role">System</div><div class="playground-msg-content">${esc(sys)}</div></div>`;
  html += msgs.map((m, i) => {
    const role = m.role === 'user' ? 'user' : 'assistant';
    const cls = role === 'user' ? 'is-user' : 'is-assistant';
    const label = role === 'user' ? '你' : '助手';
    const pending = m.pending ? '<span class="playground-typing" aria-label="生成中">…</span>' : '';
    const imgs = (m.images || []).length ? `<div class="playground-msg-images">${m.images.map((u) => `<div class="faint mono">[image] ${esc(u)}</div>`).join('')}</div>` : '';
    const tools = (m.toolCalls || []).length ? `<div class="playground-toolcalls">${m.toolCalls.map((tc) => `<div class="playground-toolcall"><strong>${esc(tc.name || 'tool')}</strong> <span class="mono">${esc(tc.arguments || '')}</span></div>`).join('')}</div>` : '';
    return `<div class="playground-msg ${cls}" data-msg-index="${i}">
      <div class="playground-msg-role">${esc(label)}${m.pending ? ' · 生成中…' : ''}</div>
      <div class="playground-msg-content" id="pg-msg-${i}">${esc(m.content || '')}${pending}</div>
      ${imgs}${tools}
    </div>`;
  }).join('');
  return html;
}

function writePlaygroundPage() {
  const root = byId('page-root');
  if (!root) return;
  root.innerHTML = playgroundPageHtml();
  bindPlaygroundPage();
}

function renderPlaygroundMessages() {
  const box = byId('pg-messages');
  if (!box) return;
  box.innerHTML = renderPlaygroundMessagesHtml();
  box.scrollTop = box.scrollHeight;
}

function updatePlaygroundAssistantNode(index) {
  const el = byId(`pg-msg-${index}`);
  const msg = state.playground.messages[index];
  if (el && msg) el.textContent = msg.content || '';
  const box = byId('pg-messages');
  if (box) box.scrollTop = box.scrollHeight;
}

function bindPlaygroundPage() {
  const modelSel = byId('pg-model');
  if (modelSel) {
    modelSel.addEventListener('change', () => {
      syncPlaygroundFields();
      if (state.tab === 'playground') writePlaygroundPage();
    });
  }
  const input = byId('pg-input');
  if (input) {
    input.addEventListener('keydown', (ev) => {
      if (ev.key === 'Enter' && (ev.ctrlKey || ev.metaKey)) {
        ev.preventDefault();
        void sendPlaygroundMessage();
      }
    });
  }
}

function setPlaygroundMode(mode) {
  const pg = state.playground;
  syncPlaygroundFields();
  pg.mode = ['chat', 'embeddings', 'responses'].includes(mode) ? mode : 'chat';
  if (state.tab === 'playground') writePlaygroundPage();
}

function clearPlayground() {
  const pg = state.playground;
  if (pg.abort) { try { pg.abort.abort(); } catch { /* ignore */ } }
  pg.messages = [];
  pg.input = '';
  pg.error = '';
  pg.busy = false;
  pg.abort = null;
  pg.imageUrls = '';
  pg.systemPrompt = '';
  pg.tools = '';
  pg.convName = '';
  if (state.tab === 'playground') writePlaygroundPage();
}

function stopPlayground() {
  if (state.playground.abort) { try { state.playground.abort.abort(); } catch { /* ignore */ } }
}

function syncPlaygroundFields() {
  const pg = state.playground;
  const get = (id) => { const el = byId(id); return el ? el.value : undefined; };
  const model = get('pg-model'); if (model !== undefined) pg.model = model;
  const key = get('pg-api-key'); if (key !== undefined) pg.apiKey = key.trim();
  const temp = get('pg-temperature'); if (temp !== undefined && temp !== '') { const n = Number(temp); if (Number.isFinite(n)) pg.temperature = n; }
  const mt = get('pg-max-tokens'); if (mt !== undefined && mt !== '') { const n = Number(mt); if (Number.isFinite(n)) pg.maxTokens = Math.max(0, Math.floor(n)); }
  const stream = byId('pg-streaming'); if (stream) pg.streaming = !!stream.checked;
  const sys = get('pg-system'); if (sys !== undefined) pg.systemPrompt = sys;
  const tools = get('pg-tools'); if (tools !== undefined) pg.tools = tools;
  const imgs = get('pg-image-urls'); if (imgs !== undefined) pg.imageUrls = imgs;
  const name = get('pg-conv-name'); if (name !== undefined) pg.convName = name;
  const inp = get('pg-input'); if (inp !== undefined) pg.input = inp;
  const ei = get('pg-embed-input'); if (ei !== undefined) pg.embedInput = ei;
  const ed = get('pg-embed-dimensions'); if (ed !== undefined && ed !== '') { const n = Number(ed); if (Number.isFinite(n)) pg.embedDimensions = Math.max(0, Math.floor(n)); }
  const ri = get('pg-resp-input'); if (ri !== undefined) pg.respInput = ri;
  const rinst = get('pg-resp-instructions'); if (rinst !== undefined) pg.systemPrompt = rinst;
}

function pgAuthHeaders(json = true) {
  const pg = state.playground;
  const h = {};
  if (json) h['Content-Type'] = 'application/json';
  if (pg.apiKey) h.Authorization = `Bearer ${pg.apiKey}`;
  return h;
}

async function pgReadError(resp) {
  let msg = `HTTP ${resp.status}`;
  try {
    const j = await resp.json();
    msg = (j && j.error && (j.error.message || j.error.code)) || (j && (j.message || j.error)) || msg;
  } catch { /* ignore */ }
  return String(msg);
}

async function sendPlaygroundMessage() {
  const pg = state.playground;
  if (pg.busy) return;
  syncPlaygroundFields();
  const text = String(pg.input || '').trim();
  if (!text) { toast('请输入消息内容', 'info'); return; }
  if (!pg.model) { toast('请先配置并选择模型', 'error'); return; }
  const target = pgResolveTarget(pg.model, '/v1/chat/completions');
  if (target.missing) { toast(pgMissingListenerMsg(pg.model), 'error'); return; }
  let tools = null;
  if (String(pg.tools || '').trim()) {
    try {
      tools = JSON.parse(pg.tools);
      if (!Array.isArray(tools)) throw new Error('tools 必须是 JSON 数组');
    } catch (e) { toast(`tools JSON 无效：${e.message}`, 'error'); return; }
  }
  const images = String(pg.imageUrls || '').split(/[\n,]+/).map((x) => x.trim()).filter(Boolean);
  pg.error = '';
  pg.messages.push({ role: 'user', content: text, images });
  pg.messages.push({ role: 'assistant', content: '', pending: true, toolCalls: [] });
  const assistant = pg.messages[pg.messages.length - 1];
  const assistantIndex = pg.messages.length - 1;
  pg.input = '';
  pg.imageUrls = '';
  pg.busy = true;
  const ctrl = new AbortController();
  pg.abort = ctrl;
  if (state.tab === 'playground') {
    const inp = byId('pg-input'); if (inp) inp.value = '';
    const imgEl = byId('pg-image-urls'); if (imgEl) imgEl.value = '';
    writePlaygroundPage();
  }
  const headers = pgAuthHeaders(true);
  headers.Accept = pg.streaming ? 'text/event-stream' : 'application/json';
  const chatMsgs = [];
  if (String(pg.systemPrompt || '').trim()) chatMsgs.push({ role: 'system', content: String(pg.systemPrompt).trim() });
  for (const m of pg.messages) {
    if (m.pending) continue;
    const imgs = Array.isArray(m.images) ? m.images : [];
    if (m.role === 'user' && imgs.length) {
      chatMsgs.push({ role: 'user', content: [{ type: 'text', text: m.content }, ...imgs.map((u) => ({ type: 'image_url', image_url: { url: u } }))] });
    } else if (m.content !== '') {
      chatMsgs.push({ role: m.role, content: m.content });
    }
  }
  const body = { model: pg.model, messages: chatMsgs, stream: !!pg.streaming };
  if (Number.isFinite(Number(pg.temperature))) body.temperature = Number(pg.temperature);
  if (Number(pg.maxTokens) > 0) body.max_tokens = Number(pg.maxTokens);
  if (tools) body.tools = tools;
  const toolAcc = [];
  const applyToolDeltas = (arr) => {
    if (!Array.isArray(arr)) return;
    for (const tc of arr) {
      const idx = Number.isInteger(tc.index) ? tc.index : toolAcc.length;
      if (!toolAcc[idx]) toolAcc[idx] = { name: '', arguments: '' };
      const fn = tc.function || {};
      if (fn.name) toolAcc[idx].name += fn.name;
      if (fn.arguments) toolAcc[idx].arguments += fn.arguments;
    }
    assistant.toolCalls = toolAcc.filter(Boolean);
  };
  try {
    const res = await fetch(target.url, { method: 'POST', headers, body: JSON.stringify(body), signal: ctrl.signal });
    if (!res.ok) throw new Error(await pgReadError(res));
    const ct = res.headers.get('content-type') || '';
    if (pg.streaming && res.body && ct.includes('text/event-stream')) {
      const reader = res.body.getReader();
      const dec = new TextDecoder();
      let buf = '';
      for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        buf += dec.decode(value, { stream: true });
        let idx;
        while ((idx = buf.indexOf('\n')) >= 0) {
          const line = buf.slice(0, idx).trim();
          buf = buf.slice(idx + 1);
          if (!line.startsWith('data:')) continue;
          const payload = line.slice(5).trim();
          if (!payload || payload === '[DONE]') continue;
          try {
            const j = JSON.parse(payload);
            const ch = j && j.choices && j.choices[0];
            const delta = ch && (ch.delta || ch.message || {});
            const piece = (delta && (delta.content || delta.reasoning_content)) || '';
            if (piece) { assistant.content += piece; updatePlaygroundAssistantNode(assistantIndex); }
            if (delta && delta.tool_calls) applyToolDeltas(delta.tool_calls);
          } catch { /* ignore malformed SSE chunk */ }
        }
      }
      if (!assistant.content && !(assistant.toolCalls || []).length) assistant.content = '(上游未返回文本内容)';
    } else {
      const j = await res.json();
      const ch = j && j.choices && j.choices[0];
      const message = ch && (ch.message || ch.delta);
      const content = message && (message.content || message.reasoning_content);
      const errObj = j && j.error ? (j.error.message || j.error.code || JSON.stringify(j.error)) : '';
      if (!ch && errObj) throw new Error(errObj);
      assistant.content = content || '';
      if (message && message.tool_calls) applyToolDeltas(message.tool_calls.map((tc, i) => ({ ...tc, index: i })));
      if (!assistant.content && !(assistant.toolCalls || []).length) assistant.content = '(上游未返回文本内容)';
    }
  } catch (e) {
    if (e && e.name === 'AbortError') {
      if (!assistant.content) assistant.content = '(已停止生成)';
    } else {
      pg.error = (e && e.message) || String(e);
      if (!assistant.content) assistant.content = `请求失败：${pg.error}`;
      toast(`请求失败：${pg.error}`, 'error');
    }
  } finally {
    assistant.pending = false;
    pg.busy = false;
    pg.abort = null;
    if (state.tab === 'playground' && pg.mode === 'chat') {
      renderPlaygroundMessages();
      const btnWrap = document.querySelector('.playground-composer-actions');
      if (btnWrap) {
        const hasModels = (state.config && (state.config.models || []).filter((m) => m.enabled !== false).length) > 0;
        const canSend = hasModels && !pgResolveTarget(pg.model, '/v1/chat/completions').missing;
        btnWrap.innerHTML = `<button type="button" class="btn btn-primary" data-action="playground-send" ${canSend ? '' : 'disabled'}>${icon('i-play', 'sm')}发送</button>`;
      }
    }
  }
}

function renderEmbeddingsResultHtml() {
  const pg = state.playground;
  if (pg.embedBusy) return `<div class="banner">${icon('i-refresh', 'sm')}<div>正在请求 /v1/embeddings…</div></div>`;
  if (pg.embedError) return `<div class="banner error">${icon('i-alert', 'sm')}<div>请求失败：${esc(pg.embedError)}</div></div>`;
  const r = pg.embedResult;
  if (!r) return `<div class="empty"><div class="empty-desc">点击“生成向量”查看结果。</div></div>`;
  const preview = (r.preview || []).map((v) => Number(v).toFixed(6)).join(', ');
  return `<div class="card card-pad" style="margin-top:8px">
    <div class="kpi-grid" style="grid-template-columns:repeat(auto-fit,minmax(150px,1fr))">
      <div class="kpi-tile"><div class="kpi-label">向量数量</div><div class="kpi-value">${esc(fmtInt(r.count))}</div></div>
      <div class="kpi-tile"><div class="kpi-label">向量维度</div><div class="kpi-value">${esc(fmtInt(r.dimensions))}</div></div>
      <div class="kpi-tile"><div class="kpi-label">Prompt tokens</div><div class="kpi-value">${esc(fmtInt(r.promptTokens))}</div></div>
    </div>
    <div class="field" style="margin-top:10px"><span class="field-label">首条向量预览</span><code class="inline-code" style="white-space:pre-wrap">[${esc(preview)}${r.dimensions > r.preview.length ? ', …' : ''}]</code></div>
    <details class="settings-subsection"><summary>原始 JSON</summary><pre class="code-block mono" style="white-space:pre-wrap;overflow:auto">${esc(JSON.stringify(r.raw, null, 2))}</pre></details>
  </div>`;
}

function renderResponsesResultHtml() {
  const pg = state.playground;
  if (pg.respBusy) return `<div class="banner">${icon('i-refresh', 'sm')}<div>正在请求 /v1/responses…</div></div>`;
  if (pg.respError) return `<div class="banner error">${icon('i-alert', 'sm')}<div>请求失败：${esc(pg.respError)}</div></div>`;
  const r = pg.respResult;
  if (!r) return `<div class="empty"><div class="empty-desc">点击“发送请求”查看结果。</div></div>`;
  return `<div class="card card-pad" style="margin-top:8px">
    <div class="field"><span class="field-label">输出文本</span><div class="playground-msg-content" style="white-space:pre-wrap">${esc(r.text || '(无输出文本)')}</div></div>
    ${r.usage ? `<p class="hint">Usage：${esc(JSON.stringify(r.usage))}</p>` : ''}
    <details class="settings-subsection"><summary>原始 JSON</summary><pre class="code-block mono" style="white-space:pre-wrap;overflow:auto">${esc(JSON.stringify(r.raw, null, 2))}</pre></details>
  </div>`;
}

async function runPlaygroundEmbeddings() {
  const pg = state.playground;
  if (pg.embedBusy) return;
  syncPlaygroundFields();
  const lines = String(pg.embedInput || '').split('\n').map((x) => x.trim()).filter(Boolean);
  if (!lines.length) { toast('请输入 Embedding 输入文本', 'info'); return; }
  if (!pg.model) { toast('请先配置并选择模型', 'error'); return; }
  const target = pgResolveTarget(pg.model, '/v1/embeddings');
  if (target.missing) { toast(pgMissingListenerMsg(pg.model), 'error'); return; }
  pg.embedBusy = true; pg.embedError = '';
  let body = { model: pg.model, input: lines.length === 1 ? lines[0] : lines };
  if (Number(pg.embedDimensions) > 0) body.dimensions = Number(pg.embedDimensions);
  try {
    const res = await fetch(target.url, { method: 'POST', headers: pgAuthHeaders(true), body: JSON.stringify(body) });
    if (!res.ok) throw new Error(await pgReadError(res));
    const j = await res.json();
    const data = Array.isArray(j.data) ? j.data : [];
    const first = data[0] && Array.isArray(data[0].embedding) ? data[0].embedding : [];
    pg.embedResult = { count: data.length, dimensions: first.length, preview: first.slice(0, 8), promptTokens: (j.usage && j.usage.prompt_tokens) || (j.usage && j.usage.total_tokens) || 0, raw: j };
  } catch (e) {
    pg.embedError = (e && e.message) || String(e);
    toast(`请求失败：${pg.embedError}`, 'error');
  } finally {
    pg.embedBusy = false;
    if (state.tab === 'playground' && pg.mode === 'embeddings') writePlaygroundPage();
  }
}

async function runPlaygroundResponses() {
  const pg = state.playground;
  if (pg.respBusy) return;
  syncPlaygroundFields();
  const input = String(pg.respInput || '').trim();
  if (!input) { toast('请输入 Responses 输入', 'info'); return; }
  if (!pg.model) { toast('请先配置并选择模型', 'error'); return; }
  const target = pgResolveTarget(pg.model, '/v1/responses');
  if (target.missing) { toast(pgMissingListenerMsg(pg.model), 'error'); return; }
  pg.respBusy = true; pg.respError = '';
  const body = { model: pg.model, input };
  if (String(pg.systemPrompt || '').trim()) body.instructions = String(pg.systemPrompt).trim();
  if (Number(pg.maxTokens) > 0) body.max_output_tokens = Number(pg.maxTokens);
  try {
    const res = await fetch(target.url, { method: 'POST', headers: pgAuthHeaders(true), body: JSON.stringify(body) });
    if (!res.ok) throw new Error(await pgReadError(res));
    const j = await res.json();
    let text = typeof j.output_text === 'string' ? j.output_text : '';
    if (!text && Array.isArray(j.output)) {
      const parts = [];
      for (const item of j.output) {
        for (const c of (item && item.content) || []) {
          if (c && typeof c.text === 'string') parts.push(c.text);
          else if (c && c.type === 'output_text' && typeof c.text === 'string') parts.push(c.text);
        }
      }
      text = parts.join('\n');
    }
    pg.respResult = { text, usage: j.usage || null, raw: j };
  } catch (e) {
    pg.respError = (e && e.message) || String(e);
    toast(`请求失败：${pg.respError}`, 'error');
  } finally {
    pg.respBusy = false;
    if (state.tab === 'playground' && pg.mode === 'responses') writePlaygroundPage();
  }
}

function persistPlaygroundConversations() {
  const pg = state.playground;
  const list = (pg.conversations || []).slice(0, 30);
  pg.conversations = list;
  try { localSet('gw-pg-convs', JSON.stringify(list)); } catch { /* ignore */ }
}

function savePlaygroundConversation() {
  const pg = state.playground;
  syncPlaygroundFields();
  const msgs = (pg.messages || []).filter((m) => !m.pending).map((m) => ({ role: m.role, content: m.content, images: m.images || [], toolCalls: m.toolCalls || [] }));
  if (!msgs.length) { toast('当前没有可保存的对话', 'info'); return; }
  let name = String(pg.convName || '').trim();
  if (!name) {
    const first = msgs.find((m) => m.role === 'user');
    name = first ? `Chat · ${String(first.content || '').slice(0, 32)}` : `Chat · ${fmtDateTime(Date.now())}`;
  }
  const entry = { id: `c-${Date.now()}`, name, model: pg.model, timestamp: Date.now(), systemPrompt: pg.systemPrompt || '', messages: msgs };
  const list = [entry, ...(pg.conversations || [])].slice(0, 30);
  pg.conversations = list;
  persistPlaygroundConversations();
  pg.convName = '';
  toast('会话已保存到本地浏览器', 'success');
  if (state.tab === 'playground') writePlaygroundPage();
}

function loadPlaygroundConversation(id) {
  const pg = state.playground;
  const c = (pg.conversations || []).find((x) => x.id === id);
  if (!c) return;
  pg.mode = 'chat';
  pg.model = c.model || pg.model;
  pg.systemPrompt = c.systemPrompt || '';
  pg.messages = (c.messages || []).map((m) => ({ role: m.role, content: m.content || '', images: m.images || [], toolCalls: m.toolCalls || [] }));
  pg.convName = c.name || '';
  pg.input = '';
  pg.error = '';
  toast(`已加载会话：${c.name || ''}`, 'info');
  if (state.tab === 'playground') writePlaygroundPage();
}

function deletePlaygroundConversation(id) {
  const pg = state.playground;
  pg.conversations = (pg.conversations || []).filter((x) => x.id !== id);
  persistPlaygroundConversations();
  if (state.tab === 'playground') writePlaygroundPage();
}

function copyTextFromElement(targetId) {
  const el = byId(targetId);
  if (!el) return;
  const text = el.value != null ? String(el.value) : String(el.textContent || '');
  const fallback = () => {
    try {
      const ta = document.createElement('textarea');
      ta.value = text; ta.style.position = 'fixed'; ta.style.opacity = '0';
      document.body.appendChild(ta); ta.select();
      document.execCommand('copy'); ta.remove();
      toast('已复制到剪贴板', 'success');
    } catch { toast('复制失败，请手动选择复制', 'error'); }
  };
  if (navigator.clipboard && typeof navigator.clipboard.writeText === 'function') {
    navigator.clipboard.writeText(text).then(() => toast('已复制到剪贴板', 'success')).catch(fallback);
  } else fallback();
}

// ===========================================================================
// 用量与账单
// ===========================================================================
function billingPageHtml() {
  const b = state.billing;
  const tabs = [
    ['usage', '用量明细'],
    ['invoices', '发票与结算'],
    ['reconcile', '对账与同步'],
  ];
  return `
    <div class="page-head">
      <div>
        <h1 class="page-title">用量与账单</h1>
        <p class="page-desc">查看账本按小时/日/月的用量明细，结算并导出发票，管理外部账单对账与计费 Webhook 同步。${state.meta && state.meta.org ? `当前组织：<span class="chip">${esc(state.meta.org)}</span>` : ''}</p>
      </div>
      <div class="page-actions">
        <div class="seg-tabs" role="tablist" aria-label="账单视图">
          ${tabs.map(([id, label]) => `<button type="button" class="tab-btn ${b.tab === id ? 'is-active' : ''}" role="tab" aria-selected="${b.tab === id}" data-action="billing-tab" data-tab="${id}">${esc(label)}</button>`).join('')}
        </div>
      </div>
    </div>
    <div id="billing-body">${billingTabHtml()}</div>`;
}

function billingTabHtml() {
  const b = state.billing;
  if (b.tab === 'invoices') return billingInvoicesTabHtml();
  if (b.tab === 'reconcile') return billingReconcileTabHtml();
  return billingUsageTabHtml();
}

function billingUsageTabHtml() {
  const b = state.billing;
  const orgBound = !!(state.meta && state.meta.org);
  const opts = [['hour', '按小时'], ['day', '按日'], ['month', '按月']];
  return `
    <div class="card card-pad" style="margin-bottom:12px">
      <div class="form-grid cols-4">
        <div class="field">
          <label for="bu-gran">时间粒度</label>
          <select class="select" id="bu-gran">${opts.map(([v, l]) => `<option value="${v}" ${b.gran === v ? 'selected' : ''}>${esc(l)}</option>`).join('')}</select>
        </div>
        <div class="field"><label for="bu-from">起始时间（可选）</label><input class="input mono" id="bu-from" value="${esc(b.from || '')}" placeholder="YYYY-MM-DD / RFC3339 / Unix ms"></div>
        <div class="field"><label for="bu-to">结束时间（可选）</label><input class="input mono" id="bu-to" value="${esc(b.to || '')}" placeholder="留空 = 现在"></div>
        ${orgBound ? `<div class="field"><label>组织</label><div class="input mono" style="opacity:.7">${esc(state.meta.org)}</div></div>` : `<div class="field"><label for="bu-org">组织（可选）</label><input class="input mono" id="bu-org" value="${esc(b.org || '')}" placeholder="例如 acme"></div>`}
        <div class="field"><label for="bu-team">团队（可选）</label><input class="input mono" id="bu-team" value="${esc(b.team || '')}" placeholder="team name"></div>
        <div class="field"><label for="bu-model">模型（可选）</label><input class="input mono" id="bu-model" value="${esc(b.model || '')}" placeholder="model name"></div>
        <div class="field"><label for="bu-keyid">API Key ID（可选）</label><input class="input mono" id="bu-keyid" value="${esc(b.keyId || '')}" placeholder="key id"></div>
        <div class="field" style="justify-content:flex-end">
          <span class="field-label">&nbsp;</span>
          <div class="page-actions">
            <button type="button" class="btn btn-primary" data-action="billing-usage-load">${icon('i-refresh', 'sm')}查询</button>
            <button type="button" class="btn" data-action="billing-usage-export">${icon('i-download', 'sm')}导出 CSV</button>
          </div>
        </div>
      </div>
      <p class="hint" style="margin:8px 0 0">小时明细保留最近 90 天，月度聚合按账本保留策略保存；CSV 导出与查询使用相同筛选条件。</p>
    </div>
    <div id="billing-usage-result">${renderBillingUsageHtml()}</div>`;
}

function readUsageFilters() {
  const b = state.billing;
  const val = (id, fallback) => { const el = byId(id); return el ? el.value.trim() : fallback; };
  b.gran = val('bu-gran', b.gran) || 'day';
  b.from = val('bu-from', b.from);
  b.to = val('bu-to', b.to);
  if (byId('bu-org')) b.org = val('bu-org', b.org);
  b.team = val('bu-team', b.team);
  b.model = val('bu-model', b.model);
  b.keyId = val('bu-keyid', b.keyId);
}

function usageQueryString(format) {
  const b = state.billing;
  const p = new URLSearchParams();
  p.set('granularity', b.gran || 'day');
  if (b.from) p.set('from', b.from);
  if (b.to) p.set('to', b.to);
  if (b.org) p.set('org', b.org);
  if (b.team) p.set('team', b.team);
  if (b.model) p.set('model', b.model);
  if (b.keyId) p.set('keyId', b.keyId);
  if (format) p.set('format', format);
  return p.toString();
}

function renderBillingUsageHtml() {
  const b = state.billing;
  if (b.loadingUsage) return `<div class="card"><div class="empty"><div class="empty-desc">正在加载用量明细…</div></div></div>`;
  if (b.usageError) return `<div class="banner error">${icon('i-alert', 'sm')}<div>加载失败：${esc(b.usageError)}</div></div>`;
  const u = b.usage;
  if (!u) return `<div class="card"><div class="empty"><div class="empty-desc">点击“查询”加载用量明细。</div></div></div>`;
  const buckets = u.buckets || [];
  const totals = buckets.reduce((acc, x) => {
    for (const k of ['requests', 'promptTokens', 'completionTokens', 'cachedTokens', 'audioPromptTokens', 'audioCompletionTokens', 'images', 'estimatedRequests']) acc[k] += Number(x[k]) || 0;
    for (const k of ['inputCost', 'cachedCost', 'audioInputCost', 'audioOutputCost', 'imageCost', 'costUsd']) acc[k] += Number(x[k]) || 0;
    return acc;
  }, { requests: 0, promptTokens: 0, completionTokens: 0, cachedTokens: 0, audioPromptTokens: 0, audioCompletionTokens: 0, images: 0, estimatedRequests: 0, inputCost: 0, cachedCost: 0, audioInputCost: 0, audioOutputCost: 0, imageCost: 0, costUsd: 0 });
  const rows = buckets.map((x) => `<tr>
    <td class="mono">${esc(x.bucket || '—')}</td>
    <td class="num">${esc(fmtInt(x.requests))}</td>
    <td class="num">${esc(fmtInt(x.promptTokens))}</td>
    <td class="num">${esc(fmtInt(x.completionTokens))}</td>
    <td class="num">${esc(fmtInt(x.cachedTokens))}</td>
    <td class="num">${esc(fmtInt(x.images))}</td>
    <td class="num">$${Number(x.costUsd || 0).toFixed(6)}</td>
    <td class="num">${esc(fmtInt(x.estimatedRequests))}</td>
  </tr>`).join('');
  return `<div class="panel">
    <div class="panel-head" style="display:flex;justify-content:space-between;gap:8px;flex-wrap:wrap;padding:12px 14px">
      <div><strong>${esc(({ hour: '小时', day: '日', month: '月' }[u.granularity] || String(u.granularity || '')) + '粒度')}</strong> · 共 ${buckets.length} 个时间桶</div>
      <div class="faint">${u.from ? esc(fmtDateTime(u.from)) : '—'} ~ ${u.to ? esc(fmtDateTime(u.to)) : '—'}${u.org ? ` · 组织 ${esc(u.org)}` : ''}</div>
    </div>
    ${buckets.length ? `<div class="table-wrap"><table class="table">
      <thead><tr><th>时间桶</th><th class="num">请求数</th><th class="num">输入 Token</th><th class="num">输出 Token</th><th class="num">缓存命中 Token</th><th class="num">图片</th><th class="num">费用（USD）</th><th class="num">估算请求</th></tr></thead>
      <tbody>${rows}
        <tr><td><strong>合计</strong></td><td class="num"><strong>${esc(fmtInt(totals.requests))}</strong></td><td class="num"><strong>${esc(fmtInt(totals.promptTokens))}</strong></td><td class="num"><strong>${esc(fmtInt(totals.completionTokens))}</strong></td><td class="num"><strong>${esc(fmtInt(totals.cachedTokens))}</strong></td><td class="num"><strong>${esc(fmtInt(totals.images))}</strong></td><td class="num"><strong>$${totals.costUsd.toFixed(6)}</strong></td><td class="num"><strong>${esc(fmtInt(totals.estimatedRequests))}</strong></td></tr>
      </tbody>
    </table></div>` : '<div class="empty"><div class="empty-title">该时间范围内暂无账本数据</div><div class="empty-desc">等待有推理请求产生用量后，或调整时间范围/过滤条件重试。</div></div>'}
  </div>`;
}

async function loadBillingUsage() {
  readUsageFilters();
  const b = state.billing;
  b.loadingUsage = true;
  b.usageError = '';
  const box = byId('billing-usage-result');
  if (box) box.innerHTML = renderBillingUsageHtml();
  try {
    const res = await api('/api/billing/usage?' + usageQueryString(''));
    b.usage = res;
    state.billing.usage = res;
  } catch (e) {
    if (e && e.code === 'UNAUTHORIZED') { handleUnauthorized(); return; }
    b.usageError = (e && e.message) || String(e);
  } finally {
    b.loadingUsage = false;
  }
  const box2 = byId('billing-usage-result');
  if (box2) box2.innerHTML = renderBillingUsageHtml();
}

async function exportBillingUsage() {
  readUsageFilters();
  try {
    const resp = await fetch('/api/billing/usage?' + usageQueryString('csv'), { headers: state.token ? { Authorization: 'Bearer ' + state.token } : {} });
    if (!resp.ok) throw new Error(`导出失败（HTTP ${resp.status}）`);
    const blob = await resp.blob();
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url; a.download = `airu-usage-${state.billing.gran || 'day'}.csv`;
    document.body.appendChild(a); a.click(); a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  } catch (e) { handleActionError(e); }
}

function billingInvoicesTabHtml() {
  const b = state.billing;
  const curMonth = new Date().toISOString().slice(0, 7);
  const month = b.invoiceMonth || curMonth;
  return `
    <div class="card card-pad" style="margin-bottom:12px">
      <div class="form-grid cols-4">
        <div class="field">
          <label for="bi-month">账期（YYYY-MM）</label>
          <input class="input mono" id="bi-month" value="${esc(month)}" placeholder="2026-12">
        </div>
        <div class="field" style="justify-content:flex-end">
          <span class="field-label">&nbsp;</span>
          <div class="page-actions">
            <button type="button" class="btn btn-primary" data-action="billing-invoice-load">${icon('i-refresh', 'sm')}加载发票</button>
            <button type="button" class="btn" data-action="billing-invoice-close">${icon('i-check', 'sm')}结算归档</button>
            <button type="button" class="btn" data-action="billing-invoice-sync">${icon('i-upload', 'sm')}推送 Webhook</button>
          </div>
        </div>
      </div>
      <p class="hint" style="margin:8px 0 0">结算归档会冻结当月发票快照（幂等）；推送 Webhook 需要配置 <code class="inline-code">billing.webhook.enabled=true</code>。</p>
    </div>
    <div class="panel-grid" style="align-items:start">
      <div class="panel">
        <div class="panel-head" style="padding:12px 14px"><strong>已结算发票</strong></div>
        <div id="billing-invoice-list">${renderBillingInvoiceListHtml()}</div>
      </div>
      <div id="billing-invoice-detail">${renderBillingInvoiceDetailHtml()}</div>
    </div>`;
}

function renderBillingInvoiceListHtml() {
  const b = state.billing;
  if (!b.invoices) return `<div class="empty"><div class="empty-desc">正在加载…</div></div>`;
  if (b.invoiceError) return `<div class="banner error">${icon('i-alert', 'sm')}<div>${esc(b.invoiceError)}</div></div>`;
  const closed = b.invoices.closed || [];
  const months = b.invoices.months || [];
  if (!closed.length && !months.length) return `<div class="empty"><div class="empty-desc">暂无月度账本与已结算发票。</div></div>`;
  return `${closed.length ? `<div class="table-wrap"><table class="table"><thead><tr><th>发票 / 账期</th><th class="num">总额</th><th>状态</th><th></th></tr></thead><tbody>
    ${closed.map((inv) => `<tr><td><div class="cell-main mono">${esc(inv.id)}</div><div class="cell-sub">${esc(inv.month || '')}${inv.org ? ' · ' + esc(inv.org) : ''}</div></td><td class="num">${esc(inv.currency || '')} ${Number(inv.total || 0).toFixed(6)}</td><td><span class="pill good">${esc(inv.status || 'closed')}</span></td><td><button type="button" class="btn btn-sm" data-action="billing-invoice-load" data-month="${esc(inv.month || '')}">查看</button></td></tr>`).join('')}
  </tbody></table></div>` : '<div class="empty"><div class="empty-desc">暂无已结算发票。</div></div>'}
  ${months.length ? `<div style="padding:10px 14px"><div class="faint" style="margin-bottom:6px">有账本数据的账期：</div><div style="display:flex;gap:6px;flex-wrap:wrap">${months.map((m) => `<button type="button" class="btn btn-sm mono" data-action="billing-invoice-load" data-month="${esc(m)}">${esc(m)}</button>`).join('')}</div></div>` : ''}`;
}

function renderBillingInvoiceDetailHtml() {
  const b = state.billing;
  if (b.loadingInvoice) return `<div class="panel"><div class="empty"><div class="empty-desc">正在加载发票…</div></div></div>`;
  const inv = b.invoice;
  if (!inv) return `<div class="panel"><div class="empty"><div class="empty-desc">选择账期或已结算发票查看明细。</div></div></div>`;
  const lines = inv.lines || [];
  const rows = lines.map((l) => `<tr>
    <td>${l.org ? esc(l.org) : '—'}</td><td>${l.team ? esc(l.team) : '—'}</td>
    <td class="mono">${esc(l.keyName || l.keyId || '—')}</td><td class="mono">${esc(l.model || '—')}</td>
    <td class="num">${esc(fmtInt(l.requests))}</td><td class="num">${esc(fmtInt(l.promptTokens))}</td><td class="num">${esc(fmtInt(l.completionTokens))}</td>
    <td class="num">$${Number(l.costUsd || 0).toFixed(6)}</td>
  </tr>`).join('');
  return `<div class="panel">
    <div class="panel-head" style="display:flex;justify-content:space-between;gap:8px;flex-wrap:wrap;padding:12px 14px">
      <div><strong class="mono">${esc(inv.id || '')}</strong> <span class="pill ${inv.status === 'closed' ? 'good' : 'warn'}">${esc(inv.status || 'open')}</span></div>
      <div class="page-actions">
        <button type="button" class="btn btn-sm" data-action="billing-invoice-export" data-format="json">导出 JSON</button>
        <button type="button" class="btn btn-sm" data-action="billing-invoice-export" data-format="csv">导出 CSV</button>
        <button type="button" class="btn btn-sm" data-action="billing-invoice-export" data-format="html">导出 HTML</button>
      </div>
    </div>
    <div class="card-pad" style="padding-top:0">
      <div class="muted" style="margin-bottom:8px">账期 ${esc(inv.month || '')}${inv.org ? ' · 组织 ' + esc(inv.org) : ''} · 币种 ${esc(inv.currency || '')}${inv.closedAt ? ' · 结算于 ' + esc(fmtDateTime(inv.closedAt)) : ''}</div>
      ${lines.length ? `<div class="table-wrap"><table class="table">
        <thead><tr><th>组织</th><th>团队</th><th>Key</th><th>模型</th><th class="num">请求</th><th class="num">输入</th><th class="num">输出</th><th class="num">费用</th></tr></thead>
        <tbody>${rows}</tbody>
      </table></div>` : '<div class="empty"><div class="empty-desc">该账期暂无用量记录。</div></div>'}
      <div class="invoice-totals">
        <div><span>小计</span><b>${esc(inv.currency || '')} ${Number(inv.subtotal || 0).toFixed(6)}</b></div>
        <div><span>税率 ${Number(inv.taxRatePercent || 0).toFixed(2)}%</span><b>${esc(inv.currency || '')} ${Number(inv.taxUsd || 0).toFixed(6)}</b></div>
        <div class="total"><span>合计</span><b>${esc(inv.currency || '')} ${Number(inv.total || 0).toFixed(6)}</b></div>
      </div>
      ${inv.push ? `<p class="hint">上次 Webhook 推送：${esc(JSON.stringify(inv.push))}</p>` : ''}
    </div>
  </div>`;
}

async function loadBillingInvoices() {
  const b = state.billing;
  if (byId('bi-month')) b.invoiceMonth = byId('bi-month').value.trim() || b.invoiceMonth;
  try {
    const res = await api('/api/billing/invoices');
    b.invoices = res;
    if (!b.invoiceMonth) b.invoiceMonth = new Date().toISOString().slice(0, 7);
    const listEl = byId('billing-invoice-list');
    if (listEl) listEl.innerHTML = renderBillingInvoiceListHtml();
  } catch (e) {
    if (e && e.code === 'UNAUTHORIZED') { handleUnauthorized(); return; }
    b.invoiceError = (e && e.message) || String(e);
    const listEl = byId('billing-invoice-list');
    if (listEl) listEl.innerHTML = renderBillingInvoiceListHtml();
    return;
  }
  await loadInvoice(b.invoiceMonth || '');
}

function readInvoiceMonth() {
  const el = byId('bi-month');
  if (el && el.value.trim()) state.billing.invoiceMonth = el.value.trim();
  return state.billing.invoiceMonth || new Date().toISOString().slice(0, 7);
}

async function loadInvoice(month) {
  const b = state.billing;
  if (month) b.invoiceMonth = month;
  const m = readInvoiceMonth();
  b.loadingInvoice = true;
  b.invoiceError = '';
  const detail = byId('billing-invoice-detail');
  if (detail) detail.innerHTML = renderBillingInvoiceDetailHtml();
  try {
    const res = await api('/api/billing/invoice?month=' + encodeURIComponent(m));
    b.invoice = res.invoice || null;
  } catch (e) {
    if (e && e.code === 'UNAUTHORIZED') { handleUnauthorized(); return; }
    b.invoice = null;
    b.invoiceError = (e && e.message) || String(e);
    toast(`加载发票失败：${b.invoiceError}`, 'error');
  } finally {
    b.loadingInvoice = false;
  }
  const d = byId('billing-invoice-detail');
  if (d) d.innerHTML = renderBillingInvoiceDetailHtml();
  const monthInput = byId('bi-month');
  if (monthInput) monthInput.value = b.invoiceMonth || monthInput.value;
}

async function closeInvoice() {
  const month = readInvoiceMonth();
  const ok = await confirmDialog('结算归档发票', '确定结算并归档所选账期的发票吗？结算后会保存不可变快照。', { confirmText: '结算归档', danger: false });
  if (!ok) return;
  try {
    const res = await api('/api/billing/invoices/close', { method: 'POST', body: { month } });
    toast(res.alreadyClosed ? '该月发票已结算' : '发票已结算并归档', 'success');
    await loadBillingInvoices();
  } catch (e) { handleActionError(e); }
}

async function syncBillingWebhook() {
  const month = readInvoiceMonth();
  try {
    const res = await api('/api/billing/sync', { method: 'POST', body: { month } });
    toast(res.pushed ? '已推送计费 Webhook' : `Webhook 推送失败：${(res.result && res.result.error) || '未知错误'}`, res.pushed ? 'success' : 'error');
    await loadInvoice(month);
  } catch (e) { handleActionError(e); }
}

async function exportInvoiceFile(format) {
  const month = readInvoiceMonth();
  const b = state.billing;
  const fmt = ['json', 'csv', 'html'].includes(format) ? format : 'json';
  try {
    const resp = await fetch(`/api/billing/invoice?month=${encodeURIComponent(month)}&format=${fmt}`, { headers: state.token ? { Authorization: 'Bearer ' + state.token } : {} });
    if (!resp.ok) throw new Error(`导出失败（HTTP ${resp.status}）`);
    const blob = await resp.blob();
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    const ext = fmt === 'html' ? 'html' : (fmt === 'csv' ? 'csv' : 'json');
    a.href = url; a.download = `${(b.invoice && b.invoice.id) || ('invoice-' + month)}.${ext}`;
    document.body.appendChild(a); a.click(); a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  } catch (e) { handleActionError(e); }
}

function billingReconcileTabHtml() {
  const b = state.billing;
  return `
    <div class="card card-pad" style="margin-bottom:12px">
      <h2 class="section-title" style="margin:0 0 8px">提交外部账单对账</h2>
      <div class="form-grid cols-4">
        <div class="field"><label for="br-month">账期（YYYY-MM）</label><input class="input mono" id="br-month" value="${esc(b.reconcileMonth || new Date().toISOString().slice(0, 7))}" placeholder="2026-12"></div>
        <div class="field"><label for="br-provider">外部提供方</label><input class="input mono" id="br-provider" value="${esc(b.reconcileProvider || 'external')}" placeholder="openai / billing-system"></div>
        <div class="field span-all">
          <label for="br-items">对账明细（JSON 数组）</label>
          <textarea class="textarea mono" id="br-items" rows="4" placeholder='[{"keyId":"k_xxx","keyName":"prod-key","model":"m1","requests":100,"promptTokens":1200,"completionTokens":800,"costUsd":1.23}]'>${esc(b.reconcileItems || '')}</textarea>
          <p class="hint">每项需包含 <code class="inline-code">keyId</code> 或 <code class="inline-code">keyName</code>，可包含 <code class="inline-code">model</code>、<code class="inline-code">requests</code>、<code class="inline-code">promptTokens</code>/<code class="inline-code">completionTokens</code>、<code class="inline-code">cachedTokens</code>、<code class="inline-code">costUsd</code>。</p>
        </div>
      </div>
      <div class="page-actions" style="margin-top:10px">
        <button type="button" class="btn btn-primary" data-action="billing-reconcile-submit">${icon('i-check', 'sm')}提交对账</button>
        <button type="button" class="btn" data-action="billing-reconcile-refresh">${icon('i-refresh', 'sm')}刷新历史报告</button>
      </div>
    </div>
    <div id="billing-reconcile-report">${renderReconcileSelectedHtml()}</div>
    <div class="panel">
      <div class="panel-head" style="padding:12px 14px"><strong>历史对账报告</strong></div>
      <div id="billing-reconcile-list">${renderReconcileListHtml()}</div>
    </div>`;
}

function renderReconcileListHtml() {
  const b = state.billing;
  if (b.reportsError) return `<div class="banner error">${icon('i-alert', 'sm')}<div>${esc(b.reportsError)}</div></div>`;
  if (!b.reports) return `<div class="empty"><div class="empty-desc">正在加载…</div></div>`;
  if (!b.reports.length) return `<div class="empty"><div class="empty-desc">暂无对账报告。</div></div>`;
  return `<div class="table-wrap"><table class="table">
    <thead><tr><th>报告</th><th>账期</th><th>提供方</th><th class="num">本地 / 外部费用</th><th class="num">差异</th><th>生成时间</th></tr></thead>
    <tbody>${b.reports.map((r) => {
      const t = r.totals || {};
      const sel = b.selectedReport && b.selectedReport.id === r.id;
      return `<tr${sel ? ' style="background:var(--accent-soft)"' : ''}>
        <td class="mono"><button type="button" class="btn btn-sm" data-action="billing-reconcile-view" data-id="${esc(r.id || '')}">${esc(r.id || '—')}</button></td>
        <td class="mono">${esc(r.month || '—')}</td><td>${esc(r.provider || '—')}</td>
        <td class="num">$${Number(t.localCostUsd || 0).toFixed(4)} / $${Number(t.actualCostUsd || 0).toFixed(4)}</td>
        <td class="num">$${Number(t.diffCostUsd || 0).toFixed(4)}</td>
        <td class="cell-sub">${r.generatedAt ? esc(fmtDateTime(r.generatedAt)) : '—'}</td>
      </tr>`;
    }).join('')}</tbody></table></div>`;
}

function renderReconcileSelectedHtml() {
  const r = state.billing.selectedReport;
  if (!r) return '';
  const t = r.totals || {};
  const rows = (r.rows || []).map((x) => `<tr>
    <td class="mono">${esc(x.keyId || x.keyName || '—')}</td><td class="mono">${esc(x.model || '—')}</td>
    <td class="num">${esc(fmtInt(x.localRequests))} / ${esc(fmtInt(x.actualRequests))}</td>
    <td class="num">${esc(fmtInt(x.localTokens))} / ${esc(fmtInt(x.actualTokens))}</td>
    <td class="num">$${Number(x.localCostUsd || 0).toFixed(4)} / $${Number(x.actualCostUsd || 0).toFixed(4)}</td>
    <td class="num">$${Number(x.diffCostUsd || 0).toFixed(4)}</td>
  </tr>`).join('');
  return `<div class="panel" style="margin-bottom:12px">
    <div class="panel-head" style="padding:12px 14px"><strong>对账报告 <span class="mono">${esc(r.id || '')}</span></strong><span class="faint">账期 ${esc(r.month || '')} · ${esc(r.provider || '')}</span></div>
    <div class="card-pad" style="padding-top:0">
      <div class="invoice-totals" style="margin-top:0">
        <div><span>请求 本地/外部</span><b>${esc(fmtInt(t.localRequests))} / ${esc(fmtInt(t.actualRequests))}（差 ${esc(fmtInt(t.diffRequests))}）</b></div>
        <div><span>Token 本地/外部</span><b>${esc(fmtInt(t.localTokens))} / ${esc(fmtInt(t.actualTokens))}（差 ${esc(fmtInt(t.diffTokens))}）</b></div>
        <div class="total"><span>费用差异</span><b>${esc(r.org ? '[' + r.org + '] ' : '')}$${Number(t.diffCostUsd || 0).toFixed(6)}</b></div>
      </div>
      ${(r.rows || []).length ? `<div class="table-wrap"><table class="table"><thead><tr><th>Key</th><th>模型</th><th class="num">请求 本地/外部</th><th class="num">Token 本地/外部</th><th class="num">费用 本地/外部</th><th class="num">差异</th></tr></thead><tbody>${rows}</tbody></table></div>` : ''}
    </div>
  </div>`;
}

async function loadBillingReports() {
  const b = state.billing;
  try {
    const res = await api('/api/billing/reconcile');
    b.reports = res.reports || [];
    b.reportsError = '';
    if (b.selectedReport) {
      const found = b.reports.find((r) => r.id === b.selectedReport.id);
      if (found) b.selectedReport = found;
    }
  } catch (e) {
    if (e && e.code === 'UNAUTHORIZED') { handleUnauthorized(); return; }
    b.reportsError = (e && e.message) || String(e);
  }
  const list = byId('billing-reconcile-list');
  if (list) list.innerHTML = renderReconcileListHtml();
  const rep = byId('billing-reconcile-report');
  if (rep) rep.innerHTML = renderReconcileSelectedHtml();
}

function selectReconcileReport(id) {
  const b = state.billing;
  const r = (b.reports || []).find((x) => x.id === id);
  if (!r) return;
  b.selectedReport = r;
  const rep = byId('billing-reconcile-report');
  if (rep) rep.innerHTML = renderReconcileSelectedHtml();
  const list = byId('billing-reconcile-list');
  if (list) list.innerHTML = renderReconcileListHtml();
}

async function submitReconcile() {
  const b = state.billing;
  const val = (id) => { const el = byId(id); return el ? el.value.trim() : ''; };
  const month = val('br-month') || new Date().toISOString().slice(0, 7);
  const provider = val('br-provider') || 'external';
  const itemsRaw = val('br-items');
  b.reconcileMonth = month; b.reconcileProvider = provider; b.reconcileItems = itemsRaw;
  if (!itemsRaw) { toast('请填写对账明细 JSON', 'error'); return; }
  let items;
  try { items = JSON.parse(itemsRaw); } catch (e) { toast(`对账明细不是有效 JSON：${e.message}`, 'error'); return; }
  if (!Array.isArray(items) || !items.length) { toast('对账明细必须是非空 JSON 数组', 'error'); return; }
  try {
    const res = await api('/api/billing/reconcile', { method: 'POST', body: { month, provider, items } });
    b.selectedReport = res.report || null;
    toast('对账完成', 'success');
    await loadBillingReports();
  } catch (e) { handleActionError(e); }
}

async function bindBillingPage() {
  const b = state.billing;
  if (b.tab === 'invoices') return loadBillingInvoices();
  if (b.tab === 'reconcile') return loadBillingReports();
  return loadBillingUsage();
}

function setBillingTab(tab) {
  const b = state.billing;
  if (tab === b.tab) return;
  if (b.tab === 'usage') readUsageFilters();
  if (b.tab === 'invoices') {
    const m = byId('bi-month'); if (m && m.value.trim()) b.invoiceMonth = m.value.trim();
  }
  if (b.tab === 'reconcile') {
    const val = (id) => { const el = byId(id); return el ? el.value : undefined; };
    const m = val('br-month'); if (m !== undefined) b.reconcileMonth = m.trim();
    const p = val('br-provider'); if (p !== undefined) b.reconcileProvider = p.trim();
    const it = val('br-items'); if (it !== undefined) b.reconcileItems = it;
  }
  b.tab = ['usage', 'invoices', 'reconcile'].includes(tab) ? tab : 'usage';
  if (state.tab === 'billing') renderPage();
}

// ===========================================================================
// 租户自助配置（结构化模型 / 实例 / 团队编辑器）
// ===========================================================================
function tenantPageHtml() {
  const org = (state.meta && state.meta.org) || '';
  return `
    <div class="page-head">
      <div>
        <h1 class="page-title">租户配置</h1>
        <p class="page-desc">组织 <span class="chip mono">${esc(org)}</span> 的自助配置：管理本组织专属模型、服务实例、团队、组织预算与限流。凭据字段在读取时脱敏，留空保存会保留原值。</p>
      </div>
      <div class="page-actions">
        <button type="button" class="btn" data-action="tenant-refresh">${icon('i-refresh', 'sm')}刷新</button>
        ${hasPerm('tenant:manage') ? `<button type="button" class="btn btn-primary" data-action="tenant-save">${icon('i-check', 'sm')}保存并热生效</button>` : ''}
      </div>
    </div>
    <div id="tenant-error"></div>
    <div id="tenant-body">${renderTenantBodyHtml()}</div>`;
}

function renderTenantBodyHtml() {
  const t = state.tenant;
  if (t.loading) return `<div class="card"><div class="empty"><div class="empty-desc">正在加载租户配置…</div></div></div>`;
  if (t.error) return `<div class="banner error">${icon('i-alert', 'sm')}<div>加载失败：${esc(t.error)}</div></div>`;
  if (!t.data) return `<div class="card"><div class="empty"><div class="empty-desc">暂无租户配置。</div></div></div>`;
  const data = t.data;
  const models = data.models || [];
  const upstreams = data.upstreams || [];
  const teams = data.teams || [];
  const rl = t.rateLimit || {};
  const labels = [['rpm', 'RPM'], ['tpm', 'TPM'], ['concurrency', '并发'], ['dailyRequests', '日请求'], ['dailyTokens', '日 Token'], ['monthlyRequests', '月请求'], ['monthlyTokens', '月 Token']];
  const readOnly = !hasPerm('tenant:manage');
  const modelRows = models.map((m, i) => `<tr>
    <td class="mono">${esc(m.name)}${m.aliases && m.aliases.length ? `<div class="cell-sub">别名：${esc(m.aliases.join(', '))}</div>` : ''}</td>
    <td>${m.enabled === false ? '<span class="pill neutral">停用</span>' : '<span class="pill good">启用</span>'}</td>
    <td class="mono">${esc((m.upstreams || []).join(', '))}</td>
    <td class="num">${m.cacheTtlMs ? esc(String(m.cacheTtlMs)) + ' ms' : '默认'}</td>
    <td>${readOnly ? '<span class="faint">只读</span>' : `<div class="table-actions"><button type="button" class="btn btn-sm" data-action="tenant-model-edit" data-index="${i}">${icon('i-edit', 'sm')}编辑</button><button type="button" class="btn btn-sm btn-danger" data-action="tenant-model-delete" data-index="${i}">${icon('i-trash', 'sm')}删除</button></div>`}</td>
  </tr>`).join('');
  const upstreamRows = upstreams.map((u, i) => `<tr>
    <td><div class="cell-main">${esc(u.name || u.id)}</div><div class="cell-sub mono">${esc(u.id)}</div></td>
    <td class="mono">${esc(u.baseUrl || '')}</td>
    <td>${esc(u.region || '—')}</td>
    <td class="num">${u.latencySloMs ? esc(String(u.latencySloMs)) + ' ms' : '—'}</td>
    <td>${readOnly ? '<span class="faint">只读</span>' : `<div class="table-actions"><button type="button" class="btn btn-sm" data-action="tenant-upstream-edit" data-index="${i}">${icon('i-edit', 'sm')}编辑</button><button type="button" class="btn btn-sm btn-danger" data-action="tenant-upstream-delete" data-index="${i}">${icon('i-trash', 'sm')}删除</button></div>`}</td>
  </tr>`).join('');
  const teamRows = teams.map((tm, i) => `<tr>
    <td class="mono">${esc(tm.name)}</td>
    <td class="num">$${Number(tm.dailyBudgetUsd || 0).toFixed(2)}</td>
    <td class="num">$${Number(tm.monthlyBudgetUsd || 0).toFixed(2)}</td>
    <td>${readOnly ? '<span class="faint">只读</span>' : `<div class="table-actions"><button type="button" class="btn btn-sm" data-action="tenant-team-edit" data-index="${i}">${icon('i-edit', 'sm')}编辑</button><button type="button" class="btn btn-sm btn-danger" data-action="tenant-team-delete" data-index="${i}">${icon('i-trash', 'sm')}删除</button></div>`}</td>
  </tr>`).join('');
  return `<div class="banner" style="margin-bottom:12px">${icon('i-info', 'sm')}<div>租户配置接口：<code class="inline-code">GET/PUT /api/tenant/config</code>。只允许修改强制归属本组织的模型与服务实例；上游凭据/请求头/查询参数在读取时为空，保存时服务端保留原值。${readOnly ? ' 当前账号为只读权限。' : ''}</div></div>
    <section class="card settings-card" style="margin-bottom:12px">
      <div class="settings-card-head"><h2 class="settings-card-title">${icon('i-shield', 'sm')}组织预算与限流</h2></div>
      <div class="form-grid cols-3">
        <div class="field"><label for="tenant-daily-budget">每日预算（${esc(data.currency || 'USD')}，0=不限）</label><input class="input mono" id="tenant-daily-budget" type="number" min="0" step="0.01" value="${esc(String(t.dailyBudgetUsd || 0))}" ${readOnly ? 'disabled' : ''}></div>
        <div class="field"><label for="tenant-monthly-budget">每月预算（${esc(data.currency || 'USD')}，0=不限）</label><input class="input mono" id="tenant-monthly-budget" type="number" min="0" step="0.01" value="${esc(String(t.monthlyBudgetUsd || 0))}" ${readOnly ? 'disabled' : ''}></div>
        ${labels.map(([k, label]) => `<div class="field"><label for="tenant-rl-${k}">限流 ${esc(label)}（0=不限）</label><input class="input mono" id="tenant-rl-${k}" type="number" min="0" step="1" value="${esc(String(rl[k] || 0))}" ${readOnly ? 'disabled' : ''}></div>`).join('')}
      </div>
    </section>
    <section class="card settings-card" style="margin-bottom:12px">
      <div class="settings-card-head">
        <h2 class="settings-card-title">${icon('i-route', 'sm')}本组织模型（${models.length}）</h2>
        ${readOnly ? '' : `<button type="button" class="btn btn-sm btn-primary" data-action="tenant-model-add">${icon('i-plus', 'sm')}新增模型</button>`}
      </div>
      ${models.length ? `<div class="table-wrap"><table class="table"><thead><tr><th>模型</th><th>状态</th><th>候选实例</th><th>缓存 TTL</th><th style="text-align:right">操作</th></tr></thead><tbody>${modelRows}</tbody></table></div>` : '<div class="empty"><div class="empty-desc">本组织尚未配置专属模型。</div></div>'}
    </section>
    <section class="card settings-card" style="margin-bottom:12px">
      <div class="settings-card-head">
        <h2 class="settings-card-title">${icon('i-server', 'sm')}本组织服务实例（${upstreams.length}）</h2>
        ${readOnly ? '' : `<button type="button" class="btn btn-sm btn-primary" data-action="tenant-upstream-add">${icon('i-plus', 'sm')}新增服务实例</button>`}
      </div>
      ${upstreams.length ? `<div class="table-wrap"><table class="table"><thead><tr><th>实例</th><th>地址</th><th>区域</th><th>SLO</th><th style="text-align:right">操作</th></tr></thead><tbody>${upstreamRows}</tbody></table></div>` : '<div class="empty"><div class="empty-desc">本组织尚未配置专属服务实例。</div></div>'}
    </section>
    <section class="card settings-card">
      <div class="settings-card-head">
        <h2 class="settings-card-title">${icon('i-shield', 'sm')}本组织团队（${teams.length}）</h2>
        ${readOnly ? '' : `<button type="button" class="btn btn-sm btn-primary" data-action="tenant-team-add">${icon('i-plus', 'sm')}新增团队</button>`}
      </div>
      ${teams.length ? `<div class="table-wrap"><table class="table"><thead><tr><th>团队</th><th>日预算</th><th>月预算</th><th style="text-align:right">操作</th></tr></thead><tbody>${teamRows}</tbody></table></div>` : '<div class="empty"><div class="empty-desc">本组织暂无团队。</div></div>'}
      <p class="hint" style="margin-top:8px">组织级预算与限流对组织下所有 API Key / JWT 聚合生效；启用分布式 Redis 后跨副本共享计数。</p>
    </section>`;
}

function renderTenantPageBody() {
  const box = byId('tenant-body');
  if (box) box.innerHTML = renderTenantBodyHtml();
}

async function loadTenantPage() {
  const t = state.tenant;
  const org = (state.meta && state.meta.org) || '';
  if (!org) { t.error = '当前账号未绑定组织'; renderTenantPageBody(); return; }
  t.loading = true; t.error = '';
  renderTenantPageBody();
  try {
    const res = await api('/api/tenant/config');
    applyTenantData(res.config || {});
  } catch (e) {
    if (e && e.code === 'UNAUTHORIZED') { handleUnauthorized(); return; }
    t.error = (e && e.message) || String(e);
  } finally {
    t.loading = false;
  }
  renderTenantPageBody();
}

function applyTenantData(cfg) {
  const t = state.tenant;
  t.data = cfg || {};
  const orgInfo = t.data.organization || {};
  t.dailyBudgetUsd = Number(orgInfo.dailyBudgetUsd || 0);
  t.monthlyBudgetUsd = Number(orgInfo.monthlyBudgetUsd || 0);
  t.rateLimit = Object.assign({}, orgInfo.rateLimit || t.data.rateLimit || {});
  if (!Array.isArray(t.data.models)) t.data.models = [];
  if (!Array.isArray(t.data.upstreams)) t.data.upstreams = [];
  if (!Array.isArray(t.data.teams)) t.data.teams = [];
}

const TENANT_RL_FIELDS = [['rpm', 'RPM'], ['tpm', 'TPM'], ['concurrency', '并发'], ['dailyRequests', '日请求'], ['dailyTokens', '日 Token'], ['monthlyRequests', '月请求'], ['monthlyTokens', '月 Token']];

function numOrThrow(v, label) {
  const raw = String(v == null ? '' : v).trim();
  if (raw === '') return 0;
  const n = Number(raw);
  if (!Number.isFinite(n) || n < 0) throw new Error(`${label} 必须是非负数字`);
  return n;
}

function readTenantBudgetFields() {
  const t = state.tenant;
  const val = (id) => { const el = byId(id); return el && !el.disabled ? el.value : null; };
  const dailyBudgetUsd = val('tenant-daily-budget') != null ? numOrThrow(val('tenant-daily-budget'), '每日预算') : Number(t.dailyBudgetUsd || 0);
  const monthlyBudgetUsd = val('tenant-monthly-budget') != null ? numOrThrow(val('tenant-monthly-budget'), '每月预算') : Number(t.monthlyBudgetUsd || 0);
  const rateLimit = {};
  for (const [k, label] of TENANT_RL_FIELDS) {
    const v = val('tenant-rl-' + k);
    rateLimit[k] = v != null ? numOrThrow(v, '限流 ' + label) : Number((t.rateLimit || {})[k] || 0);
  }
  return { dailyBudgetUsd, monthlyBudgetUsd, rateLimit };
}

async function persistTenantSave() {
  const t = state.tenant;
  if (!hasPerm('tenant:manage')) throw new Error('需要租户管理权限（tenant:manage）');
  const budget = readTenantBudgetFields();
  const payload = {
    config: {
      models: t.data.models || [],
      upstreams: t.data.upstreams || [],
      teams: t.data.teams || [],
      rateLimit: budget.rateLimit,
      organization: { dailyBudgetUsd: budget.dailyBudgetUsd, monthlyBudgetUsd: budget.monthlyBudgetUsd, rateLimit: budget.rateLimit },
    },
  };
  const res = await api('/api/tenant/config', { method: 'PUT', body: payload });
  t.dailyBudgetUsd = budget.dailyBudgetUsd;
  t.monthlyBudgetUsd = budget.monthlyBudgetUsd;
  t.rateLimit = budget.rateLimit;
  applyTenantData(res.config || {});
  toast(res.message ? `${res.message}（无需重启）` : '租户配置已保存并热生效', 'success');
  void refreshOverview();
  renderTenantPageBody();
}

async function saveTenantConfig() {
  if (!hasPerm('tenant:manage')) { toast('需要租户管理权限（tenant:manage）', 'error'); return; }
  const t = state.tenant;
  t.saving = true;
  try {
    await persistTenantSave();
  } catch (e) {
    if (e && e.code === 'UNAUTHORIZED') { handleUnauthorized(); return; }
    toast((e && e.message) || '保存失败', 'error');
  } finally {
    t.saving = false;
  }
}

function openTenantModelModal(index) {
  if (!hasPerm('tenant:manage')) { toast('需要租户管理权限（tenant:manage）', 'error'); return; }
  const t = state.tenant;
  const editing = index >= 0;
  const orig = editing ? (t.data.models || [])[index] : null;
  if (editing && !orig) return;
  const m = orig ? clone(orig) : { name: '', enabled: true, upstreams: [], upstreamModel: '', aliases: [], fallbackModels: [], maxQueue: null, cacheTtlMs: 0, inputPricePer1M: 0, outputPricePer1M: 0, note: '' };
  const upIds = (t.data.upstreams || []).map((u) => u.id);
  openModal({
    title: editing ? `编辑模型 ${m.name}` : '新增组织模型',
    subtitle: '本组织专属模型；保存时只提交本组织的 models / upstreams / teams',
    submitText: editing ? '保存修改' : '创建模型',
    body: `<div class="form-grid cols-2">
      <div class="field"><label for="tm-name">模型名称 <span class="req">*</span></label><input class="input mono" id="tm-name" value="${esc(m.name || '')}" ${editing ? 'readonly' : ''} placeholder="acme-model"></div>
      <div class="field"><label class="check" style="min-height:36px"><input type="checkbox" id="tm-enabled" ${m.enabled !== false ? 'checked' : ''}><span>启用模型</span></label></div>
      <div class="field span-2"><label for="tm-upstreams">候选服务实例 ID（逗号分隔） <span class="req">*</span></label><input class="input mono" id="tm-upstreams" value="${esc((m.upstreams || []).join(', '))}" list="tm-upstream-list" placeholder="u-acme"><datalist id="tm-upstream-list">${upIds.map((id) => `<option value="${esc(id)}"></option>`).join('')}</datalist></div>
      <div class="field"><label for="tm-upstreamModel">上游模型名（可选）</label><input class="input mono" id="tm-upstreamModel" value="${esc(m.upstreamModel || '')}"></div>
      <div class="field"><label for="tm-aliases">别名（逗号分隔）</label><input class="input mono" id="tm-aliases" value="${esc((m.aliases || []).join(', '))}"></div>
      <div class="field"><label for="tm-fallbackModels">降级模型链（逗号分隔）</label><input class="input mono" id="tm-fallbackModels" value="${esc((m.fallbackModels || []).join(', '))}"></div>
      <div class="field"><label for="tm-maxQueue">排队上限（留空 = 全局）</label><input class="input mono" id="tm-maxQueue" type="number" min="0" step="1" value="${m.maxQueue != null ? esc(String(m.maxQueue)) : ''}"></div>
      <div class="field"><label for="tm-cacheTtl">缓存 TTL（ms，0=默认）</label><input class="input mono" id="tm-cacheTtl" type="number" min="0" step="100" value="${esc(String(m.cacheTtlMs || 0))}"></div>
      <div class="field"><label for="tm-inputPrice">输入单价（USD / 1M）</label><input class="input mono" id="tm-inputPrice" type="number" min="0" step="0.0001" value="${esc(String(m.inputPricePer1M || 0))}"></div>
      <div class="field"><label for="tm-outputPrice">输出单价（USD / 1M）</label><input class="input mono" id="tm-outputPrice" type="number" min="0" step="0.0001" value="${esc(String(m.outputPricePer1M || 0))}"></div>
      <div class="field span-2"><label for="tm-note">备注</label><input class="input" id="tm-note" value="${esc(m.note || '')}"></div>
    </div>`,
    onSubmit: async ({ form }) => {
      const obj = clone(m);
      const val = (id) => form.querySelector(id).value.trim();
      const name = val('#tm-name');
      if (!name) throw new Error('请填写模型名称');
      const upstreams = Array.from(new Set(val('#tm-upstreams').split(/[,，\s]+/).filter(Boolean)));
      if (!upstreams.length) throw new Error('请至少填写一个候选服务实例 ID');
      obj.name = name;
      obj.enabled = form.querySelector('#tm-enabled').checked;
      obj.upstreams = upstreams;
      const um = val('#tm-upstreamModel'); if (um) obj.upstreamModel = um; else delete obj.upstreamModel;
      const aliases = Array.from(new Set(val('#tm-aliases').split(/[,，\s]+/).filter(Boolean)));
      if (aliases.length) obj.aliases = aliases; else delete obj.aliases;
      const fb = Array.from(new Set(val('#tm-fallbackModels').split(/[,，\s]+/).filter(Boolean)));
      if (fb.length) obj.fallbackModels = fb; else delete obj.fallbackModels;
      const mq = val('#tm-maxQueue');
      if (mq !== '') { const n = Number(mq); if (!Number.isInteger(n) || n < 0 || n > 100000) throw new Error('排队上限必须是 0-100000 的整数'); obj.maxQueue = n; } else delete obj.maxQueue;
      const ct = Number(val('#tm-cacheTtl') || '0');
      if (!Number.isInteger(ct) || ct < 0 || ct > 86400000 || (ct > 0 && ct < 100)) throw new Error('缓存 TTL 必须为 0 或 100-86400000 的整数毫秒');
      if (ct > 0) obj.cacheTtlMs = ct; else delete obj.cacheTtlMs;
      const ip = numOrThrow(val('#tm-inputPrice') || '0', '输入单价');
      const op = numOrThrow(val('#tm-outputPrice') || '0', '输出单价');
      if (ip > 0) obj.inputPricePer1M = ip; else delete obj.inputPricePer1M;
      if (op > 0) obj.outputPricePer1M = op; else delete obj.outputPricePer1M;
      const note = val('#tm-note'); if (note) obj.note = note; else delete obj.note;
      const list = (t.data.models || []).slice();
      if (!editing && list.some((x) => x.name === name)) throw new Error('模型名称已存在于本组织');
      if (editing) list[index] = obj; else list.push(obj);
      t.data.models = list;
      await persistTenantSave();
      closeModal(true);
    },
  });
}

function openTenantUpstreamModal(index) {
  if (!hasPerm('tenant:manage')) { toast('需要租户管理权限（tenant:manage）', 'error'); return; }
  const t = state.tenant;
  const editing = index >= 0;
  const orig = editing ? (t.data.upstreams || [])[index] : null;
  if (editing && !orig) return;
  const u = orig ? clone(orig) : { id: '', name: '', baseUrl: '', enabled: true, weight: 1, region: '', latencySloMs: 0, apiKey: '', headers: {} };
  const hdrRows = kvRowsHtml(u.headers || {});
  openModal({
    title: editing ? `编辑服务实例 ${u.name || u.id}` : '新增组织服务实例',
    subtitle: '凭据字段留空保存时保留服务端原值',
    submitText: editing ? '保存修改' : '创建实例',
    body: `<div class="form-grid cols-2">
      <div class="field"><label for="tu-id">实例 ID <span class="req">*</span></label><input class="input mono" id="tu-id" value="${esc(u.id || '')}" ${editing ? 'readonly' : ''} placeholder="u-acme"></div>
      <div class="field"><label for="tu-name">实例名称 <span class="req">*</span></label><input class="input" id="tu-name" value="${esc(u.name || '')}"></div>
      <div class="field span-2"><label for="tu-baseUrl">基础 URL <span class="req">*</span></label><input class="input mono" id="tu-baseUrl" value="${esc(u.baseUrl || '')}" placeholder="http://10.0.0.1:8000"></div>
      <div class="field"><label for="tu-apiKey">API Key（留空保留原值）</label><input class="input mono" id="tu-apiKey" type="password" value="${esc(orig && orig.apiKey ? orig.apiKey : '')}" autocomplete="off" placeholder="留空 = 保留服务端现有值"></div>
      <div class="field"><label class="check" style="min-height:36px"><input type="checkbox" id="tu-enabled" ${u.enabled !== false ? 'checked' : ''}><span>启用实例</span></label></div>
      <div class="field"><label for="tu-weight">调度权重（0.1-10）</label><input class="input mono" id="tu-weight" type="number" min="0.1" max="10" step="0.1" value="${esc(String(u.weight || 1))}"></div>
      <div class="field"><label for="tu-region">区域（可选）</label><input class="input mono" id="tu-region" value="${esc(u.region || '')}" placeholder="east"></div>
      <div class="field"><label for="tu-slo">延迟 SLO（ms，0=不启用）</label><input class="input mono" id="tu-slo" type="number" min="0" step="1" value="${esc(String(u.latencySloMs || 0))}"></div>
      <div class="field span-2"><span class="field-label">自定义 Headers</span><div class="kv-editor" id="tu-headers">${hdrRows}</div><div><button type="button" class="btn btn-sm" data-action="kv-add" data-target="tu-headers">${icon('i-plus', 'sm')}添加 Header</button></div><p class="hint">敏感值读取时脱敏；留空保存会保留服务端原值。</p></div>
    </div>`,
    onSubmit: async ({ form }) => {
      const val = (id) => form.querySelector(id).value.trim();
      const id = val('#tu-id'); const name = val('#tu-name'); const baseUrl = val('#tu-baseUrl');
      if (!id) throw new Error('请填写实例 ID');
      if (!name) throw new Error('请填写实例名称');
      if (!baseUrl) throw new Error('请填写基础 URL');
      const weight = Number(val('#tu-weight'));
      if (!Number.isFinite(weight) || weight < 0.1 || weight > 10) throw new Error('调度权重应在 0.1 ~ 10 之间');
      const slo = numOrThrow(val('#tu-slo') || '0', '延迟 SLO');
      const list = (t.data.upstreams || []).slice();
      if (!editing && list.some((x) => x.id === id)) throw new Error('实例 ID 已存在于本组织');
      // Find existing duplicate id for new? handled above.
      const obj = clone(u);
      obj.id = id; obj.name = name; obj.baseUrl = baseUrl; obj.enabled = form.querySelector('#tu-enabled').checked; obj.weight = weight;
      const key = form.querySelector('#tu-apiKey').value;
      if (key.trim() !== '') obj.apiKey = key;
      const region = val('#tu-region'); if (region) obj.region = region; else delete obj.region;
      if (slo > 0) obj.latencySloMs = slo; else delete obj.latencySloMs;
      obj.headers = readKvRows('tu-headers');
      if (editing) list[index] = obj; else list.push(obj);
      t.data.upstreams = list;
      await persistTenantSave();
      closeModal(true);
    },
  });
}

function openTenantTeamModal(index) {
  if (!hasPerm('tenant:manage')) { toast('需要租户管理权限（tenant:manage）', 'error'); return; }
  const t = state.tenant;
  const editing = index >= 0;
  const orig = editing ? (t.data.teams || [])[index] : null;
  if (editing && !orig) return;
  const tm = orig ? clone(orig) : { name: '', dailyBudgetUsd: 0, monthlyBudgetUsd: 0 };
  openModal({
    title: editing ? `编辑团队 ${tm.name}` : '新增组织团队',
    subtitle: '团队名称在全局范围内唯一，预算为 0 表示不限',
    submitText: editing ? '保存修改' : '创建团队',
    body: `<div class="form-grid">
      <div class="field"><label for="tt-name">团队名称 <span class="req">*</span></label><input class="input mono" id="tt-name" value="${esc(tm.name || '')}"></div>
      <div class="field"><label for="tt-daily">每日预算（USD，0=不限）</label><input class="input mono" id="tt-daily" type="number" min="0" step="0.01" value="${esc(String(tm.dailyBudgetUsd || 0))}"></div>
      <div class="field"><label for="tt-monthly">每月预算（USD，0=不限）</label><input class="input mono" id="tt-monthly" type="number" min="0" step="0.01" value="${esc(String(tm.monthlyBudgetUsd || 0))}"></div>
    </div>`,
    onSubmit: async ({ form }) => {
      const val = (id) => form.querySelector(id).value.trim();
      const name = val('#tt-name'); if (!name) throw new Error('请填写团队名称');
      const obj = { name, org: state.meta.org, dailyBudgetUsd: numOrThrow(val('#tt-daily') || '0', '每日预算'), monthlyBudgetUsd: numOrThrow(val('#tt-monthly') || '0', '每月预算') };
      const list = (t.data.teams || []).slice();
      if (list.some((x, i) => x.name === name && i !== index)) throw new Error('本组织已存在同名团队');
      if (editing) list[index] = obj; else list.push(obj);
      t.data.teams = list;
      await persistTenantSave();
      closeModal(true);
    },
  });
}

async function deleteTenantModel(index) {
  const t = state.tenant;
  const m = (t.data.models || [])[index]; if (!m) return;
  const ok = await confirmDialog('删除组织模型', `确定删除本组织模型「<b>${esc(m.name)}</b>」吗？`, { confirmText: '删除模型' });
  if (!ok) return;
  t.data.models = (t.data.models || []).filter((_, i) => i !== index);
  try { await persistTenantSave(); } catch (e) { handleActionError(e); await loadTenantPage(); }
}
async function deleteTenantUpstream(index) {
  const t = state.tenant;
  const u = (t.data.upstreams || [])[index]; if (!u) return;
  const ok = await confirmDialog('删除组织服务实例', `确定删除本组织服务实例「<b>${esc(u.name || u.id)}</b>」吗？`, { confirmText: '删除实例' });
  if (!ok) return;
  t.data.upstreams = (t.data.upstreams || []).filter((_, i) => i !== index);
  try { await persistTenantSave(); } catch (e) { handleActionError(e); await loadTenantPage(); }
}
async function deleteTenantTeam(index) {
  const t = state.tenant;
  const tm = (t.data.teams || [])[index]; if (!tm) return;
  const ok = await confirmDialog('删除组织团队', `确定删除本组织团队「<b>${esc(tm.name)}</b>」吗？`, { confirmText: '删除团队' });
  if (!ok) return;
  t.data.teams = (t.data.teams || []).filter((_, i) => i !== index);
  try { await persistTenantSave(); } catch (e) { handleActionError(e); await loadTenantPage(); }
}

// ===========================================================================
// 组织与团队（独立管理页，管理员/超级用户）
// ===========================================================================
function orgPageOrgRowHtml(o) {
  const rl = (o && o.rateLimit) || {};
  const num = (v) => (Number.isFinite(Number(v)) ? esc(String(Number(v))) : '');
  return `<div class="orgpage-row orgpage-org card settings-card" style="margin-bottom:10px">
    <div class="form-grid cols-3">
      <div class="field"><label>组织名称 <span class="req">*</span></label><input class="input mono" data-orgpage-org="name" aria-label="组织名称" value="${esc(o && o.name || '')}" placeholder="例如 acme"></div>
      <div class="field"><label>每日预算（USD，0=不限）</label><input class="input mono" type="number" min="0" step="0.01" data-orgpage-org="dailyBudgetUsd" aria-label="每日预算" value="${num(o && o.dailyBudgetUsd)}"></div>
      <div class="field"><label>每月预算（USD，0=不限）</label><input class="input mono" type="number" min="0" step="0.01" data-orgpage-org="monthlyBudgetUsd" aria-label="每月预算" value="${num(o && o.monthlyBudgetUsd)}"></div>
      ${TENANT_RL_FIELDS.map(([k, label]) => `<div class="field"><label>组织限流 ${esc(label)}（0=不限）</label><input class="input mono" type="number" min="0" step="1" data-orgpage-org="rateLimit.${k}" aria-label="组织限流 ${label}" value="${num(rl[k])}"></div>`).join('')}
      <div class="field span-all"><button type="button" class="btn btn-sm btn-danger" data-action="orgpage-remove-org">${icon('i-trash', 'sm')}删除该组织</button></div>
    </div>
  </div>`;
}

function orgPageTeamRowHtml(tm, orgs) {
  const num = (v) => (Number.isFinite(Number(v)) ? esc(String(Number(v))) : '');
  const opts = ['<option value="">全局（不绑定组织）</option>'].concat((orgs || []).map((o) => `<option value="${esc(o.name)}" ${tm && tm.org === o.name ? 'selected' : ''}>${esc(o.name)}</option>`)).join('');
  return `<tr class="orgpage-row orgpage-team">
    <td><input class="input mono" data-orgpage-team="name" aria-label="团队名称" value="${esc(tm && tm.name || '')}" placeholder="team-name"></td>
    <td><select class="select" data-orgpage-team="org" aria-label="所属组织">${opts}</select></td>
    <td><input class="input mono" type="number" min="0" step="0.01" data-orgpage-team="dailyBudgetUsd" aria-label="每日预算" value="${num(tm && tm.dailyBudgetUsd)}"></td>
    <td><input class="input mono" type="number" min="0" step="0.01" data-orgpage-team="monthlyBudgetUsd" aria-label="每月预算" value="${num(tm && tm.monthlyBudgetUsd)}"></td>
    <td><button type="button" class="btn btn-sm btn-danger" data-action="orgpage-remove-team">${icon('i-trash', 'sm')}删除</button></td>
  </tr>`;
}

function organizationsPageHtml() {
  const cfg = state.config || {};
  const orgs = cfg.organizations || [];
  const teams = cfg.teams || [];
  return `
    <div class="page-head">
      <div>
        <h1 class="page-title">组织与团队</h1>
        <p class="page-desc">集中管理组织（预算与组织级限流）与团队（归属组织、团队预算）；修改保存后立即热生效。租户管理员请使用「租户配置」页面管理本组织资源。</p>
      </div>
      <div class="page-actions">
        <button type="button" class="btn btn-primary" data-action="orgpage-save">${icon('i-check')}保存并热生效</button>
      </div>
    </div>
    <section class="card settings-card" style="margin-bottom:14px">
      <div class="settings-card-head">
        <h2 class="settings-card-title">${icon('i-shield', 'sm')}组织（${orgs.length}）</h2>
        <button type="button" class="btn btn-sm btn-primary" data-action="orgpage-add-org">${icon('i-plus', 'sm')}添加组织</button>
      </div>
      <div id="orgpage-orgs">${orgs.length ? orgs.map((o) => orgPageOrgRowHtml(o)).join('') : '<div class="listener-empty">尚未配置组织。添加组织后可在模型/服务实例/API Key 中按组织隔离并设置组织级预算与限流。</div>'}</div>
    </section>
    <section class="card settings-card">
      <div class="settings-card-head">
        <h2 class="settings-card-title">${icon('i-server', 'sm')}团队（${teams.length}）</h2>
        <button type="button" class="btn btn-sm btn-primary" data-action="orgpage-add-team">${icon('i-plus', 'sm')}添加团队</button>
      </div>
      <div class="table-wrap"><table class="table">
        <thead><tr><th>团队名称</th><th>所属组织</th><th>日预算（USD）</th><th>月预算（USD）</th><th>操作</th></tr></thead>
        <tbody id="orgpage-teams">${teams.length ? teams.map((tm) => orgPageTeamRowHtml(tm, orgs)).join('') : '<tr id="orgpage-teams-empty"><td colspan="5" class="faint">尚未配置团队</td></tr>'}</tbody>
      </table></div>
    </section>`;
}

function addOrgPageOrg() {
  const box = byId('orgpage-orgs'); if (!box) return;
  const empty = box.querySelector('.listener-empty'); if (empty) empty.remove();
  box.insertAdjacentHTML('beforeend', orgPageOrgRowHtml({ name: '', dailyBudgetUsd: 0, monthlyBudgetUsd: 0, rateLimit: {} }));
  const rows = box.querySelectorAll('.orgpage-org');
  const last = rows[rows.length - 1];
  if (last) { const inp = last.querySelector('[data-orgpage-org="name"]'); if (inp) inp.focus(); }
}

function addOrgPageTeam() {
  const box = byId('orgpage-teams'); if (!box) return;
  const empty = byId('orgpage-teams-empty'); if (empty) empty.remove();
  const orgs = ((state.config && state.config.organizations) || []);
  box.insertAdjacentHTML('beforeend', orgPageTeamRowHtml({ name: '', org: '', dailyBudgetUsd: 0, monthlyBudgetUsd: 0 }, orgs));
  const rows = box.querySelectorAll('.orgpage-team');
  const last = rows[rows.length - 1];
  if (last) { const inp = last.querySelector('[data-orgpage-team="name"]'); if (inp) inp.focus(); }
}

function removeOrgPageRow(kind, _index) {
  // no-op placeholder retained for signature compatibility; actual removal uses closest row in delegated click
}

async function saveOrganizationsPage() {
  const orgBox = byId('orgpage-orgs');
  const teamBox = byId('orgpage-teams');
  if (!orgBox || !teamBox) return;
  try {
    const orgs = [];
    const orgNames = new Set();
    Array.from(orgBox.querySelectorAll('.orgpage-org')).forEach((row, idx) => {
      const get = (f) => { const el = row.querySelector(`[data-orgpage-org="${f}"]`); return el ? String(el.value).trim() : ''; };
      const name = get('name');
      if (!name) throw new Error(`第 ${idx + 1} 个组织缺少名称`);
      if (orgNames.has(name)) throw new Error(`组织名称重复：${name}`);
      orgNames.add(name);
      const daily = numOrThrow(get('dailyBudgetUsd'), '每日预算');
      const monthly = numOrThrow(get('monthlyBudgetUsd'), '每月预算');
      const rateLimit = {};
      for (const [k, label] of TENANT_RL_FIELDS) rateLimit[k] = numOrThrow(get('rateLimit.' + k), '限流 ' + label);
      orgs.push({ name, dailyBudgetUsd: daily, monthlyBudgetUsd: monthly, rateLimit });
    });
    const teams = [];
    const teamNames = new Set();
    Array.from(teamBox.querySelectorAll('.orgpage-team')).forEach((row, idx) => {
      const get = (f) => { const el = row.querySelector(`[data-orgpage-team="${f}"]`); return el ? String(el.value).trim() : ''; };
      const name = get('name');
      if (!name) throw new Error(`第 ${idx + 1} 个团队缺少名称`);
      if (teamNames.has(name)) throw new Error(`团队名称重复：${name}`);
      teamNames.add(name);
      const org = get('org');
      if (org && !orgNames.has(org)) throw new Error(`团队「${name}」引用了不存在的组织：${org}`);
      teams.push({ name, org, dailyBudgetUsd: numOrThrow(get('dailyBudgetUsd'), '每日预算'), monthlyBudgetUsd: numOrThrow(get('monthlyBudgetUsd'), '每月预算') });
    });
    const next = clone(state.config);
    next.organizations = orgs;
    next.teams = teams;
    await saveConfig(next, '组织与团队已保存');
    renderPage();
  } catch (e) {
    if (e && e.code === 'UNAUTHORIZED') { handleUnauthorized(); return; }
    if (e && (e.code === 'FORBIDDEN' || e.code === 'TIMEOUT' || e.code === 'NETWORK' || e.status)) { handleActionError(e); return; }
    toast((e && e.message) || String(e), 'error');
  }
}

// Remove links / teams click handlers: delegated actions implemented here for row removal using closest row.
Object.assign(CLICK_ACTIONS, {
  'orgpage-remove-org': (el) => { const row = el.closest('.orgpage-org'); if (row) row.remove(); },
  'orgpage-remove-team': (el) => { const row = el.closest('.orgpage-team'); if (row) row.remove(); },
});

// ===========================================================================
// 缓存失效 & 模型发现刷新
// ===========================================================================
function openCacheInvalidateModal() {
  if (!hasPerm('cache:manage')) { openLoginModal({ message: '该操作需要权限：cache:manage' }); return; }
  const models = ((state.config && state.config.models) || []).map((m) => m.name);
  const orgBound = !!(state.meta && state.meta.org);
  openModal({
    title: '失效响应缓存',
    subtitle: '按模型 / API Key / 组织组合过滤，全部留空表示失效全部缓存',
    submitText: '失效缓存',
    body: `
      <div class="form-grid">
        <div class="field">
          <label for="ci-model">模型（可选）</label>
          <input class="input mono" id="ci-model" list="ci-model-list" placeholder="全部模型" autocomplete="off">
          <datalist id="ci-model-list">${models.map((m) => `<option value="${esc(m)}"></option>`).join('')}</datalist>
        </div>
        <div class="field">
          <label for="ci-keyid">API Key ID（可选）</label>
          <input class="input mono" id="ci-keyid" placeholder="全部 Key" autocomplete="off">
        </div>
        <div class="field">
          <label for="ci-org">组织（可选）</label>
          <input class="input mono" id="ci-org" value="${orgBound ? esc(state.meta.org) : ''}" placeholder="全部组织" ${orgBound ? 'readonly' : ''} autocomplete="off">
          <p class="hint">${orgBound ? '当前账号绑定组织，只能失效本组织缓存。' : '留空表示所有组织。'}</p>
        </div>
      </div>`,
    onSubmit: async ({ form }) => {
      const body = {};
      const m = form.querySelector('#ci-model').value.trim();
      const k = form.querySelector('#ci-keyid').value.trim();
      const o = form.querySelector('#ci-org').value.trim();
      if (m) body.model = m;
      if (k) body.keyId = k;
      if (o) body.org = o;
      const res = await api('/api/cache/invalidate', { method: 'POST', body });
      closeModal(true);
      toast(`已失效 ${Number(res.removed || 0)} 条响应缓存${Number(res.semanticRemoved || 0) ? `、${Number(res.semanticRemoved || 0)} 条语义缓存` : ''}`, 'success');
      void refreshOverview();
    },
  });
}

async function discoverModelsNow() {
  try {
    const res = await api('/api/models/discover', { method: 'POST', body: {}, timeoutMs: 30000 });
    const d = res.discovery || {};
    let count = Number(d.models) || 0;
    const details = [];
    const ups = d.upstreams || {};
    if (!count) {
      for (const item of Object.values(ups)) count += Number(item && item.count) || 0;
    }
    for (const [id, item] of Object.entries(ups)) {
      if (item && item.lastError) details.push(`${id}: ${item.lastError}`);
    }
    toast(`模型发现已刷新，共发现 ${count} 个模型${details.length ? '；' + details.join('；') : ''}`, details.length ? 'info' : 'success');
    await refreshOverview();
  } catch (e) { handleActionError(e); }
}

// 处理对账报告查看与发票导出动作（补充到委托动作表）
Object.assign(CLICK_ACTIONS, {
  'billing-reconcile-view': (el) => selectReconcileReport(el.dataset.id || ''),
  'billing-invoice-export': (el) => { void exportInvoiceFile(el.dataset.format || 'json'); },
});
