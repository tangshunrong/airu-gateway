/* ===== web/js/reports.js ===== */
/* 高峰运行报表：开始/停止记录、历史区间补生成报告、报告查看与导出（独立 HTML / CSV / JSON / 打印） */

const REPORT_SCOPE_LABELS = {
  rpmKey: '每 key RPM', rpmGlobal: '全局 RPM',
  tpmKey: '每 key TPM', tpmGlobal: '全局 TPM',
  concurrencyKey: '每 key 并发', concurrencyGlobal: '全局并发',
  promptTokens: '单请求输入 Token 上限', outputTokens: '单请求输出 Token 上限',
  dailyRequestsKey: '每 key 每日请求限额', dailyRequestsGlobal: '全局每日请求限额',
  dailyTokensKey: '每 key 每日 Token 限额', dailyTokensGlobal: '全局每日 Token 限额',
  monthlyRequestsKey: '每 key 每月请求限额', monthlyRequestsGlobal: '全局每月请求限额',
  monthlyTokensKey: '每 key 每月 Token 限额', monthlyTokensGlobal: '全局每月 Token 限额',
};

function padLocalDate(ts) {
  const d = new Date(ts);
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}T${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
}
function fmtClockSpan(ms) {
  const sec = Math.max(0, Math.floor(Number(ms) / 1000) || 0);
  const h = Math.floor(sec / 3600), m = Math.floor((sec % 3600) / 60), s = sec % 60;
  if (h > 0) return `${h} 小时 ${m} 分 ${s} 秒`;
  if (m > 0) return `${m} 分 ${s} 秒`;
  return `${s} 秒`;
}
function fmtShortTime(ts, withSeconds = false) {
  const d = new Date(Number(ts) || 0);
  if (withSeconds) return `${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}`;
  return `${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
}
function reportRangeSelection() {
  const now = Date.now();
  const range = state.reportRange || '1h';
  if (range === 'custom') {
    if (!state.reportFromInput) state.reportFromInput = padLocalDate(now - 3600000);
    if (!state.reportToInput) state.reportToInput = padLocalDate(now);
    const from = new Date(state.reportFromInput).getTime();
    const to = new Date(state.reportToInput).getTime();
    return { from, to, label: '自定义区间' };
  }
  const hours = range === '6h' ? 6 : (range === '24h' ? 24 : 1);
  return { from: now - hours * 3600000, to: now, label: `最近 ${hours} 小时` };
}

function reportsPageHtml() {
  return `<div id="reports-root">${reportsInnerHtml()}</div>`;
}

function reportHeadHtml() {
  return `
    <div class="page-head">
      <div>
        <h1 class="page-title">高峰运行报表</h1>
        <p class="page-desc">高峰期记录网关运行数据并生成报告。记录在服务端进行并落盘到 dataDir/reports/，关闭/刷新页面或进程重启都不会丢失；后台还会持续保留最近若干小时的分钟级历史，即使忘记点「开始记录」，也能按历史区间补生成报告。</p>
      </div>
      <div class="page-actions">
        <button type="button" class="btn" data-action="report-refresh">${icon('i-refresh')}刷新状态</button>
      </div>
    </div>`;
}

function reportsInnerHtml() {
  const st = state.reportStatus;
  const cfg = Object.assign({ sampleIntervalMs: 5000, historyHours: 24, maxSessions: 20, maxSessionHours: 12, enabled: true, autoPeakEnabled: false, autoPeakWindows: [] }, (st && st.config) || {});
  const head = reportHeadHtml();
  if (!st) {
    return `${head}${state.reportError ? `<div class="banner error">${icon('i-alert')}<div>加载报表状态失败：${esc(state.reportError)}</div></div>` : `<div class="banner">${icon('i-refresh')}<div>正在加载报表记录状态…</div></div>`}`;
  }
  const rec = st.recording;
  const sessions = st.sessions || [];
  const hist = st.history || {};
  const auto = st.autoPeak || {};
  const autoDesc = auto.enabled && (auto.windows || []).length
    ? `<span class="pill info">${icon('i-clock', 'sm')}自动高峰时段：${esc((auto.windows || []).join('、'))}${auto.active ? `（记录中：${esc(auto.active.window)}）` : ''}</span>`
    : '<span class="pill outline">未启用自动高峰时段</span>';
  const recCard = rec
    ? `<section class="card card-pad report-control" id="report-recording-card">
        <div class="settings-card-head">
          <h2 class="settings-card-title">${icon('i-activity', 'sm')}正在记录</h2>
          <span class="pill critical"><span class="dot pulse"></span>记录中${rec.auto ? ' · 自动' : ''}</span>
        </div>
        <div class="report-recording-banner">
          <div class="report-rec-main">
            <div class="report-rec-name">${esc(rec.name)}</div>
            ${rec.note ? `<div class="muted">${esc(rec.note)}</div>` : ''}
            <div class="report-rec-meta">
              <span>开始 <b>${esc(fmtDateTime(rec.startAt))}</b></span>
              <span>已记录 <b data-report-elapsed="${rec.startAt}">${esc(fmtClockSpan(Date.now() - rec.startAt))}</b></span>
              <span>采样点 <b>${fmtInt(rec.sampleCount)}</b></span>
              <span>自动停止 <b>${rec.autoStopAt ? esc(fmtDateTime(rec.autoStopAt)) : '—'}</b></span>
            </div>
          </div>
          <div class="report-rec-actions">
            <button type="button" class="btn" data-action="report-view" data-id="${esc(rec.id)}">${icon('i-activity', 'sm')}查看实时报告</button>
            ${hasPerm('reports:manage') ? `<button type="button" class="btn btn-danger" data-action="report-stop">${icon('i-stop', 'sm')}停止并生成报告</button>` : '<span class="faint">访客只读</span>'}
          </div>
        </div>
        <p class="hint" style="margin-top:10px">采样间隔 ${fmtNum(cfg.sampleIntervalMs / 1000, 0)} 秒；达到「单次最长记录时长」${fmtNum(cfg.maxSessionHours, 0)} 小时或自动高峰时段结束时将自动停止并生成报告。记录期间关闭页面不会中断。</p>
      </section>`
    : `<section class="card card-pad report-control" id="report-recording-card">
        <div class="settings-card-head">
          <h2 class="settings-card-title">${icon('i-activity', 'sm')}开始记录高峰运行数据</h2>
          <span class="pill outline">空闲</span>
        </div>
        ${!cfg.enabled ? `<div class="banner warn">${icon('i-alert', 'sm')}<div>报表记录功能已在配置中关闭（<code class="inline-code">report.enabled=false</code>），可在「调度设置 → 高峰报表记录」中开启。</div></div>` : ''}
        ${hasPerm('reports:manage') ? `<div class="form-grid cols-3">
          <div class="field">
            <label for="report-name">记录名称</label>
            <input class="input" id="report-name" maxlength="80" placeholder="默认：高峰记录 MM-DD HH:mm" autocomplete="off">
          </div>
          <div class="field">
            <label for="report-note">备注（可选）</label>
            <input class="input" id="report-note" maxlength="300" placeholder="如 晚高峰 / 大促压测 / 版本对比" autocomplete="off">
          </div>
          <div class="field">
            <label for="report-duration">自动停止（分钟，0 = 手动停止）</label>
            <div class="unit-input"><input class="input" id="report-duration" type="number" min="0" max="${Math.round(cfg.maxSessionHours * 60)}" step="1" value="0"><span class="unit">分钟</span></div>
          </div>
        </div>
        <div class="report-start-row">
          <button type="button" class="btn btn-primary" data-action="report-start" ${!cfg.enabled ? 'disabled' : ''}>${icon('i-play', 'sm')}开始记录</button>
          <span class="muted">同一时间只保留一个进行中的记录；最长记录 ${fmtNum(cfg.maxSessionHours, 0)} 小时后自动停止；记录保存在服务端并持久化。</span>
        </div>` : '<div class="banner">当前为访客只读模式，登录管理员后可开始/停止记录；历史报告仍可查看与导出。</div>'}
        <p class="hint" style="margin-top:8px">${icon('i-info', 'sm')} 后台同时持续保留最近 ${fmtNum(cfg.historyHours, 0)} 小时的分钟级历史数据（${autoDesc}）；高峰结束后也可以直接在下方按“历史区间”补生成报告，无需提前点击开始。</p>
      </section>`;

  const range = state.reportRange || '1h';
  const sel = reportRangeSelection();
  const customHtml = range === 'custom'
    ? `<div class="form-grid" style="margin-top:10px">
        <div class="field"><label for="report-from">开始时间</label><input class="input mono" id="report-from" type="datetime-local" value="${esc(state.reportFromInput || padLocalDate(sel.from))}"></div>
        <div class="field"><label for="report-to">结束时间</label><input class="input mono" id="report-to" type="datetime-local" value="${esc(state.reportToInput || padLocalDate(sel.to))}"></div>
      </div>` : '';
  const histCard = `<section class="card card-pad report-history" id="report-history-card">
      <div class="settings-card-head">
        <h2 class="settings-card-title">${icon('i-download', 'sm')}从历史数据补生成报告</h2>
        <span class="pill outline">分钟级保留 ${fmtNum(hist.hours != null ? hist.hours : cfg.historyHours, 0)} 小时${hist.bucketCount ? ` · 当前 ${fmtInt(hist.bucketCount)} 个分钟桶` : ''}</span>
      </div>
      <div class="report-range-tabs" role="group" aria-label="历史时间范围">
        ${[['1h', '最近 1 小时'], ['6h', '最近 6 小时'], ['24h', '最近 24 小时'], ['custom', '自定义区间']].map(([v, label]) => `<button type="button" class="btn btn-sm ${range === v ? 'btn-primary' : ''}" data-action="report-range-set" data-range="${v}">${esc(label)}</button>`).join('')}
      </div>
      ${customHtml}
      <div class="form-grid cols-3" style="margin-top:10px">
        <div class="field span-2"><label for="report-history-name">报告名称（可选）</label><input class="input" id="report-history-name" maxlength="80" placeholder="默认：历史区间运行报告" autocomplete="off"></div>
        <div class="field" style="justify-content:flex-end"><span class="field-label">&nbsp;</span>${hasPerm('reports:manage') ? `<button type="button" class="btn btn-primary" data-action="report-history">${icon('i-activity', 'sm')}生成历史报告</button>` : '<span class="faint">访客只读</span>'}</div>
      </div>
      <p class="hint" style="margin-top:8px">历史数据由后台每 ${fmtNum(cfg.sampleIntervalMs / 1000, 0)} 秒采样并合并为 1 分钟桶，保留 ${fmtNum(hist.hours != null ? hist.hours : cfg.historyHours, 0)} 小时；所选区间内有采样数据即可生成。${hist.from ? `当前可用历史：${esc(fmtDateTime(hist.from))} ~ ${esc(fmtDateTime(hist.to || Date.now()))}` : '当前还没有历史采样数据（网关刚启动，约 1 分钟后出现）。'}</p>
    </section>`;

  const rows = sessions.map((s) => {
    const live = !!s.live || s.status === 'recording';
    const start = s.startAt;
    const end = s.endAt || (live ? Date.now() : start);
    return `<tr>
      <td><div class="cell-main">${esc(s.name)} ${live ? '<span class="pill critical" style="vertical-align:middle"><span class="dot pulse"></span>记录中</span>' : ''}${s.auto ? ' <span class="pill info">自动</span>' : ''}</div>${s.note ? `<div class="cell-sub">${esc(s.note)}</div>` : ''}</td>
      <td><div class="cell-main mono">${esc(fmtDateTime(start))}</div><div class="cell-sub mono">${esc(live ? '进行中' : fmtDateTime(s.endAt))}</div></td>
      <td class="num">${esc(fmtClockSpan(Math.max(0, end - start)))}</td>
      <td class="num">${fmtInt(s.sampleCount || 0)}</td>
      <td class="num"><span class="chip ${live ? 'warn' : ''}">${live ? 'recording' : 'completed'}</span></td>
      <td><div class="table-actions">
        <button type="button" class="btn btn-sm" data-action="report-view" data-id="${esc(s.id)}">查看报告</button>
        ${hasPerm('reports:manage') ? `<button type="button" class="btn btn-sm btn-danger" data-action="report-delete" data-id="${esc(s.id)}" ${live ? 'disabled title="请先停止记录"' : ''}>${icon('i-trash', 'sm')}删除</button>` : ''}
      </div></td>
    </tr>`;
  }).join('');

  const sessionsCard = `<section class="card card-pad report-sessions" id="report-sessions-card">
      <div class="settings-card-head">
        <h2 class="settings-card-title">${icon('i-activity', 'sm')}已保存的高峰记录</h2>
        <span class="pill outline">${sessions.length} / ${fmtInt(cfg.maxSessions)} 份</span>
      </div>
      ${sessions.length === 0
        ? `<div class="empty"><div class="empty-title">还没有高峰记录</div><div class="empty-desc">点击上方「开始记录」记录一段高峰运行数据；或者启用自动高峰时段，由网关在指定时段自动开始/停止记录。</div></div>`
        : `<div class="table-wrap"><table class="table"><thead><tr>
            <th>名称</th><th>时间范围</th><th class="num">时长</th><th class="num">采样点</th><th class="num">状态</th><th>操作</th>
          </tr></thead><tbody>${rows}</tbody></table></div>`}
      <p class="hint" style="margin-top:8px">报告只包含聚合运行指标（请求量、并发、Token、TTFT、错误/限流、模型与实例统计），不记录任何提示词或响应内容；会话 key 仅以哈希形式参与限流计数。</p>
    </section>`;

  return `${head}
    ${state.reportError ? `<div class="banner error">${icon('i-alert')}<div>${esc(state.reportError)}</div></div>` : ''}
    <div class="report-grid">
      ${recCard}
      ${histCard}
      ${sessionsCard}
    </div>`;
}

function bindReportsPage() {
  if (state.reportTimer) { clearInterval(state.reportTimer); state.reportTimer = null; }
  if (!state.reportStatus) {
    refreshReports(false);
  } else {
    updateReportElapsed();
    refreshReports(false);
  }
  state.reportTimer = setInterval(() => {
    if (state.tab !== 'reports') return;
    updateReportElapsed();
    if (!state.reportLoading && Date.now() - state.reportStatusAt >= 3000) refreshReports(false);
  }, 1000);
}

function updateReportElapsed() {
  document.querySelectorAll('[data-report-elapsed]').forEach((el) => {
    const start = Number(el.dataset.reportElapsed);
    if (Number.isFinite(start) && start > 0) el.textContent = fmtClockSpan(Date.now() - start);
  });
}

async function refreshReports(forceRender = false) {
  if (state.reportLoading) return;
  state.reportLoading = true;
  try {
    const st = await api('/api/reports/status', { timeoutMs: 6000 });
    state.reportStatus = st;
    state.reportStatusAt = Date.now();
    state.reportError = '';
    const sig = JSON.stringify({
      rec: st.recording ? { id: st.recording.id, status: st.recording.status, name: st.recording.name } : null,
      sessions: (st.sessions || []).map((s) => [s.id, s.status, s.endAt, s.auto]),
      auto: st.autoPeak && st.autoPeak.active ? st.autoPeak.active.key : '',
      enabled: st.config && st.config.enabled,
    });
    if (state.tab === 'reports' && (forceRender || sig !== state.reportSig || !byId('reports-root') || !byId('reports-root').innerHTML.trim())) {
      state.reportSig = sig;
      const root = byId('reports-root');
      if (root) root.innerHTML = reportsInnerHtml();
      updateReportElapsed();
    }
  } catch (e) {
    state.reportError = (e && e.message) || String(e);
    if (state.tab === 'reports' && !state.reportStatus) {
      const root = byId('reports-root');
      if (root) root.innerHTML = reportsInnerHtml();
    }
  } finally {
    state.reportLoading = false;
  }
}

async function startReportRecording() {
  const nameEl = byId('report-name');
  const noteEl = byId('report-note');
  const durEl = byId('report-duration');
  const name = nameEl ? nameEl.value.trim() : '';
  const note = noteEl ? noteEl.value.trim() : '';
  const durationMin = durEl ? Number(durEl.value) : 0;
  if (durEl && durEl.value.trim() !== '' && (!Number.isFinite(durationMin) || durationMin < 0)) {
    toast('自动停止分钟数必须是不小于 0 的数字', 'error');
    return;
  }
  try {
    const res = await api('/api/reports/recordings/start', { method: 'POST', body: { name, note, durationMin: durationMin > 0 ? durationMin : 0 } });
    state.reportStatus = res.status;
    state.reportStatusAt = Date.now();
    state.reportSig = '';
    toast(`已开始记录「${res.recording.name}」`, 'success');
    const root = byId('reports-root');
    if (root && state.tab === 'reports') root.innerHTML = reportsInnerHtml();
  } catch (e) { handleActionError(e); }
}

async function stopReportRecording() {
  const rec = state.reportStatus && state.reportStatus.recording;
  try {
    const res = await api('/api/reports/recordings/stop', { method: 'POST', body: rec ? { id: rec.id } : {} });
    state.reportStatus = res.status;
    state.reportStatusAt = Date.now();
    state.reportSig = '';
    const root = byId('reports-root');
    if (root && state.tab === 'reports') root.innerHTML = reportsInnerHtml();
    toast('记录已停止，报告已生成', 'success');
    openReportModal(res.report);
  } catch (e) { handleActionError(e); }
}

function setReportRangePreset(range) {
  if (!['1h', '6h', '24h', 'custom'].includes(range)) return;
  if (range === 'custom') {
    const now = Date.now();
    if (!state.reportFromInput) state.reportFromInput = padLocalDate(now - 3600000);
    if (!state.reportToInput) state.reportToInput = padLocalDate(now);
  }
  state.reportRange = range;
  const root = byId('reports-root');
  if (root) root.innerHTML = reportsInnerHtml();
  updateReportElapsed();
}

async function generateHistoryReport() {
  if (state.reportRange === 'custom') {
    const fEl = byId('report-from'); const tEl = byId('report-to');
    if (fEl) state.reportFromInput = fEl.value;
    if (tEl) state.reportToInput = tEl.value;
  }
  const sel = reportRangeSelection();
  if (!Number.isFinite(sel.from) || !Number.isFinite(sel.to) || sel.to <= sel.from) {
    toast('时间范围无效：结束时间必须晚于开始时间', 'error');
    return;
  }
  const nameEl = byId('report-history-name');
  const name = nameEl ? nameEl.value.trim() : '';
  try {
    toast('正在生成历史报告…', 'info');
    const res = await api('/api/reports/history', { method: 'POST', body: { from: sel.from, to: sel.to, name }, timeoutMs: 20000 });
    openReportModal(res.report);
  } catch (e) { handleActionError(e); }
}

async function viewReportSession(id) {
  if (!id) return;
  try {
    const res = await api(`/api/reports/sessions/${encodeURIComponent(id)}`, { timeoutMs: 20000 });
    openReportModal(res.report);
  } catch (e) { handleActionError(e); }
}

async function deleteReportSession(id) {
  if (!id) return;
  const ok = await confirmDialog('删除高峰记录', `确定删除该记录及其报告数据吗？删除后不可恢复。`, { confirmText: '删除记录' });
  if (!ok) return;
  try {
    await api(`/api/reports/sessions/${encodeURIComponent(id)}`, { method: 'DELETE' });
    toast('记录已删除', 'success');
    state.reportSig = '';
    await refreshReports(true);
  } catch (e) { handleActionError(e); }
}

function openReportModal(report) {
  if (!report) return;
  state.reportView = report;
  openModal({
    title: report.name || '运行报告',
    subtitle: `${fmtDateTime(report.startAt)} ~ ${fmtDateTime(report.endAt)} · ${report.source === 'history' ? '历史区间补生成' : (report.automatic ? '自动高峰记录' : '高峰记录')} · 生成于 ${fmtDateTime(report.generatedAt)}`,
    size: 'modal-report',
    hideSubmit: true,
    cancelText: '关闭',
    body: `<div class="report-toolbar">
        <button type="button" class="btn btn-sm btn-primary" data-action="report-print">${icon('i-terminal', 'sm')}打印 / 存为 PDF</button>
        <button type="button" class="btn btn-sm" data-action="report-export-html">${icon('i-download', 'sm')}导出独立 HTML</button>
        <button type="button" class="btn btn-sm" data-action="report-export-csv">${icon('i-download', 'sm')}导出 CSV</button>
        <button type="button" class="btn btn-sm" data-action="report-export-json">${icon('i-download', 'sm')}导出 JSON</button>
      </div>
      <div id="report-viewer" class="report-viewer">${renderReportHtml(report)}</div>`,
  });
}

// ---------------------------------------------------------------------------
// 报告渲染（页面内与独立 HTML 共用）
// ---------------------------------------------------------------------------

function reportKpiHtml(label, value, unit, sub, tone = '') {
  return `<div class="report-kpi ${tone ? `is-${tone}` : ''}">
    <div class="report-kpi-label">${esc(label)}</div>
    <div class="report-kpi-value">${esc(value)}${unit ? `<span class="unit">${esc(unit)}</span>` : ''}</div>
    <div class="report-kpi-sub">${sub}</div>
  </div>`;
}

function reportChartSvg(series, { keys, title, height = 148, unit = '', digits = 1 }) {
  const pts = Array.isArray(series) ? series : [];
  const w = 620, h = height, padL = 46, padR = 14, padT = 14, padB = 24;
  if (pts.length === 0) return `<div class="report-chart"><div class="report-chart-title">${esc(title)}</div><div class="report-chart-empty">暂无数据</div></div>`;
  const values = [];
  for (const p of pts) for (const k of keys) values.push(Number(k.get(p)) || 0);
  let yMax = Math.max(...values, 0);
  if (!Number.isFinite(yMax) || yMax <= 0) yMax = 1;
  const niceMax = (() => {
    const pow = Math.pow(10, Math.floor(Math.log10(yMax)));
    const n = yMax / pow;
    const f = n <= 1 ? 1 : n <= 2 ? 2 : n <= 5 ? 5 : 10;
    return f * pow;
  })();
  const plotW = w - padL - padR, plotH = h - padT - padB;
  const x = (i) => pts.length === 1 ? padL + plotW / 2 : padL + (i * plotW) / (pts.length - 1);
  const y = (v) => padT + plotH * (1 - clamp(v / niceMax, 0, 1));
  const gridLines = [0, 0.25, 0.5, 0.75, 1].map((r) => {
    const yy = padT + plotH * (1 - r);
    const val = niceMax * r;
    const txt = Math.abs(val) >= 1000 ? fmtCompact(val) : Number(val).toFixed(val < 10 && val % 1 !== 0 ? 1 : 0);
    return `<line class="rc-grid" x1="${padL}" y1="${yy.toFixed(1)}" x2="${w - padR}" y2="${yy.toFixed(1)}"/><text class="rc-axis" x="${padL - 6}" y="${(yy + 3).toFixed(1)}" text-anchor="end">${esc(txt)}</text>`;
  }).join('');
  const tickIdx = pts.length <= 6 ? pts.map((_, i) => i) : [0, Math.floor((pts.length - 1) / 3), Math.floor(2 * (pts.length - 1) / 3), pts.length - 1];
  const withSec = (Number(pts[pts.length - 1].t) - Number(pts[0].t)) < 10 * 60000;
  const xLabels = Array.from(new Set(tickIdx)).map((i) => `<text class="rc-axis" x="${x(i).toFixed(1)}" y="${h - 7}" text-anchor="${i === 0 ? 'start' : (i === pts.length - 1 ? 'end' : 'middle')}">${esc(fmtShortTime(pts[i].t, withSec))}</text>`).join('');
  const seriesSvg = keys.map((k) => {
    const vals = pts.map((p) => Number(k.get(p)) || 0);
    const coords = vals.map((v, i) => [x(i), y(v)]);
    const line = coords.map(([px, py], i) => `${i === 0 ? 'M' : 'L'}${px.toFixed(1)},${py.toFixed(1)}`).join(' ');
    const area = keys.length === 1 && coords.length > 0
      ? `<path class="rc-area" style="fill:${k.color}" opacity="0.10" d="${line} L${coords[coords.length - 1][0].toFixed(1)},${(padT + plotH).toFixed(1)} L${coords[0][0].toFixed(1)},${(padT + plotH).toFixed(1)} Z"/>`
      : '';
    const dots = coords.length <= 24 ? coords.map(([px, py], i) => `<circle cx="${px.toFixed(1)}" cy="${py.toFixed(1)}" r="2.2" fill="${k.color}"><title>${esc(fmtDateTime(pts[i].t))} · ${esc(k.label)}：${esc(Number(vals[i]).toFixed(digits))}${esc(unit)}</title></circle>`).join('') : '';
    return `${area}<path class="rc-line" style="stroke:${k.color}" d="${line}" fill="none" vector-effect="non-scaling-stroke"/>${dots}`;
  }).join('');
  const legend = keys.length > 1
    ? `<div class="report-chart-legend">${keys.map((k) => `<span><i style="background:${k.color}"></i>${esc(k.label)}</span>`).join('')}</div>`
    : '';
  return `<div class="report-chart">
    <div class="report-chart-head"><div class="report-chart-title">${esc(title)}</div>${legend}</div>
    <svg class="report-chart-svg" viewBox="0 0 ${w} ${h}" role="img" aria-label="${esc(title)}" preserveAspectRatio="xMidYMid meet">
      ${gridLines}
      <line class="rc-axis-line" x1="${padL}" y1="${padT + plotH}" x2="${w - padR}" y2="${padT + plotH}"/>
      ${seriesSvg}
      ${xLabels}
    </svg>
  </div>`;
}

function renderReportHtml(report) {
  const s = report.summary || {};
  const res = s.resources || {};
  const series = Array.isArray(report.series) ? report.series : [];
  const statusCodes = Object.entries(s.statusCodes || {}).filter(([, v]) => Number(v) > 0).sort((a, b) => Number(a[0]) - Number(b[0]));
  const scopes = Object.entries(s.rateLimitedByScope || {}).filter(([, v]) => Number(v) > 0).sort((a, b) => b[1] - a[1]);
  const statusChips = statusCodes.length
    ? statusCodes.map(([code, v]) => `<span class="chip ${Number(code) >= 500 ? 'danger' : (Number(code) >= 400 ? 'warn' : 'accent')}">${esc(code)} × ${fmtInt(v)}</span>`).join('')
    : '<span class="muted">无</span>';
  const limitChips = scopes.length
    ? scopes.map(([k, v]) => `<span class="chip warn">${esc(REPORT_SCOPE_LABELS[k] || k)} × ${fmtInt(v)}</span>`).join('')
    : '<span class="muted">记录期间未触发限流/限额拦截</span>';

  const kpis = [
    reportKpiHtml('请求总数', fmtInt(s.requests), '次', `成功 <b>${fmtInt(s.success)}</b> · 错误 <b>${fmtInt(s.errors)}</b> · 客户端错误 ${fmtInt(s.clientErrors)} · 中断 ${fmtInt(s.clientAborts)} · 重试 ${fmtInt(s.retries)}`),
    reportKpiHtml('请求成功率', s.successRate != null ? fmtNum(s.successRate, 2) : '—', s.successRate != null ? '%' : '', `错误率 <b>${s.errorRate != null ? fmtNum(s.errorRate, 2) : '—'}%</b> · 限流拦截 ${fmtInt(s.rateLimited)} 次${s.rateLimitRate != null ? `（占 ${fmtNum(s.rateLimitRate, 2)}%）` : ''}`, s.successRate != null && s.successRate < 95 ? 'critical' : ''),
    reportKpiHtml('平均 / 峰值 QPS', fmtNum(s.qpsAvg, 2), 'req/s', `峰值 <b>${fmtNum(s.qpsPeak, 2)}</b> req/s · 均值 RPM ${fmtNum(s.rpmAvg, 1)} · 峰值 RPM ${fmtNum(s.rpmPeak, 1)}`),
    reportKpiHtml('峰值并发请求', fmtInt(s.activePeak), '个', `平均 <b>${fmtNum(s.activeAvg, 1)}</b> · 流式峰值 ${fmtInt(s.activeStreamsPeak)} · 飞行中 Token 峰值 ${fmtCompact(s.activeTokensPeak)}`),
    reportKpiHtml('Token 吞吐', fmtNum(s.tpsAvg, 1), 'tok/s', `输入 <b>${fmtCompact(s.tokensIn)}</b> · 输出 <b>${fmtCompact(s.tokensOut)}</b> · TPM 均值 ${fmtNum(s.tpmAvg, 0)} / 峰值 ${fmtNum(s.tpmPeak, 0)}`),
    reportKpiHtml('流式首字延迟 P95', s.ttftP95Ms != null ? fmtMs(s.ttftP95Ms) : '—', '', `P50 <b>${s.ttftP50Ms != null ? fmtMs(s.ttftP50Ms) : '—'}</b> · 平均 <b>${s.ttftAvgMs != null ? fmtMs(s.ttftAvgMs) : '—'}</b> · 样本 ${fmtInt(s.ttftCount)}`, s.ttftP95Ms != null && s.ttftP95Ms >= 5000 ? 'warn' : ''),
    reportKpiHtml('限流 / 限额拦截', fmtInt(s.rateLimited), '次', scopes.length ? scopes.slice(0, 3).map(([k, v]) => `${esc(REPORT_SCOPE_LABELS[k] || k)} ${fmtInt(v)}`).join(' · ') : '未触发', s.rateLimited > 0 ? 'warn' : ''),
    reportKpiHtml('网关资源峰值', fmtNum(res.rssMbPeak, 1), 'MB RSS', `堆 <b>${fmtNum(res.heapUsedMbPeak, 1)}</b> MB · 调度/事件循环延迟峰值 <b>${fmtNum(res.eventLoopLagMsPeak, 1)}</b> ms`),
  ].join('');

  const recs = (report.recommendations || []).map((r) => `<div class="report-rec-item is-${esc(r.level || 'info')}">
      <span class="report-rec-tag">${r.level === 'critical' ? '严重' : (r.level === 'warn' ? '关注' : '提示')}</span>
      <div><b>${esc(r.title || '')}</b>：${esc(r.text || '')}</div>
    </div>`).join('') || '<div class="report-rec-item is-info"><span class="report-rec-tag">提示</span><div>运行平稳，未发现异常。</div></div>';

  const charts = [
    reportChartSvg(series, { title: `吞吐 QPS（峰值 ${fmtNum(s.qpsPeak, 2)} / 均值 ${fmtNum(s.qpsAvg, 2)} req/s）`, unit: ' req/s', keys: [{ label: 'QPS', color: '#257de0', get: (p) => p.qps }] }),
    reportChartSvg(series, { title: `并发请求（峰值 ${fmtInt(s.activePeak)} 个）`, unit: ' 个', digits: 1, keys: [{ label: '平均并发', color: '#257de0', get: (p) => p.active }] }),
    reportChartSvg(series, { title: `平均首字延迟（TTFT，P95 ${s.ttftP95Ms != null ? fmtMs(s.ttftP95Ms) : '—'}）`, unit: ' ms', digits: 0, keys: [{ label: '平均 TTFT', color: '#257de0', get: (p) => p.ttftAvgMs != null ? p.ttftAvgMs : 0 }] }),
    reportChartSvg(series, { title: `Token 吞吐（均值 ${fmtNum(s.tpsAvg, 1)} tok/s）`, unit: ' tok/s', digits: 1, keys: [{ label: 'TPS', color: '#257de0', get: (p) => p.tps }] }),
    reportChartSvg(series, { title: `错误与限流拦截（错误 ${fmtInt(s.errors)} / 限流 ${fmtInt(s.rateLimited)}）`, unit: ' 次', digits: 0, keys: [{ label: '服务端错误', color: '#dc3c3d', get: (p) => p.errors }, { label: '限流拦截', color: '#f18a59', get: (p) => p.rateLimited }] }),
  ].join('');

  const modelRows = (report.models || []).map((m) => `<tr>
      <td><span class="cell-main mono">${esc(m.name)}</span></td>
      <td class="num">${fmtInt(m.completed)}</td>
      <td class="num">${fmtInt(m.success)}</td>
      <td class="num">${fmtInt(m.errors)}</td>
      <td class="num">${m.successRate != null ? `${fmtNum(m.successRate, 2)}%` : '—'}</td>
      <td class="num">${fmtCompact(m.tokensIn)} / ${fmtCompact(m.tokensOut)}</td>
      <td class="num">${m.ttftAvgMs != null ? fmtMs(m.ttftAvgMs) : '—'}</td>
      <td class="num">${fmtInt(m.activePeak)}</td>
      <td class="num">${fmtNum(m.sharePct, 1)}%</td>
    </tr>`).join('') || '<tr><td colspan="9" class="muted" style="text-align:center;padding:16px">记录期间没有模型请求</td></tr>';

  const upRows = (report.upstreams || []).map((u) => `<tr>
      <td><span class="cell-main">${esc(u.name)}</span><div class="cell-sub mono">${esc(u.id)}</div></td>
      <td class="num">${fmtInt(u.attempts)}</td>
      <td class="num">${fmtInt(u.errors)}</td>
      <td class="num">${fmtCompact(u.tokens)}</td>
      <td class="num">${fmtInt(u.activePeak)}</td>
      <td class="num">${u.avgScore != null ? fmtScore(u.avgScore) : '—'}</td>
      <td class="num">${fmtNum(u.overloadedPct || 0, 1)}%</td>
      <td class="num">${fmtNum(u.coolingPct || 0, 1)}%</td>
      <td class="num">${fmtInt(u.poolQueuedPeak || 0)}</td>
      <td class="num">${u.poolLimitMin != null ? fmtInt(u.poolLimitMin) : '—'}</td>
    </tr>`).join('') || '<tr><td colspan="10" class="muted" style="text-align:center;padding:16px">记录期间没有上游实例数据</td></tr>';

  return `<div class="report-body">
    <div class="report-head">
      <div>
        <div class="report-title">${esc(report.name || '运行报告')}</div>
        <div class="report-meta">
          <span>时段：<b>${esc(fmtDateTime(report.startAt))} ~ ${esc(fmtDateTime(report.endAt))}</b>（${esc(fmtClockSpan(report.durationMs))}）</span>
          <span>来源：<b>${report.source === 'history' ? '历史区间补生成' : (report.automatic ? '自动高峰记录' : '高峰记录')}</b></span>
          <span>生成时间：<b>${esc(fmtDateTime(report.generatedAt))}</b></span>
        </div>
        ${report.note ? `<div class="report-note">备注：${esc(report.note)}</div>` : ''}
      </div>
      ${report.live ? '<span class="pill critical"><span class="dot pulse"></span>实时预览（仍在记录中）</span>' : ''}
    </div>
    <div class="report-kpis">${kpis}</div>
    <div class="report-section">
      <div class="report-section-title">结论与建议</div>
      <div class="report-recs">${recs}</div>
    </div>
    <div class="report-section">
      <div class="report-section-title">分时趋势</div>
      <div class="report-charts">${charts}</div>
    </div>
    <div class="report-section">
      <div class="report-section-title">状态码与限流明细</div>
      <div class="report-chips"><span class="report-chip-label">HTTP 状态码</span>${statusChips}</div>
      <div class="report-chips" style="margin-top:8px"><span class="report-chip-label">限流/限额触发项</span>${limitChips}</div>
    </div>
    <div class="report-section">
      <div class="report-section-title">按模型</div>
      <div class="table-wrap"><table class="table report-table">
        <thead><tr><th>模型</th><th class="num">完成</th><th class="num">成功</th><th class="num">错误</th><th class="num">成功率</th><th class="num">Token 入/出</th><th class="num">平均 TTFT</th><th class="num">峰值并发</th><th class="num">请求占比</th></tr></thead>
        <tbody>${modelRows}</tbody>
      </table></div>
    </div>
    <div class="report-section">
      <div class="report-section-title">按上游实例</div>
      <div class="table-wrap"><table class="table report-table">
        <thead><tr><th>实例</th><th class="num">尝试</th><th class="num">错误</th><th class="num">Prompt Token</th><th class="num">峰值并发</th><th class="num">平均负载分</th><th class="num">过载采样</th><th class="num">冷却采样</th><th class="num">动态池最大排队</th><th class="num">动态池最小上限</th></tr></thead>
        <tbody>${upRows}</tbody>
      </table></div>
    </div>
    <div class="report-foot">本报告由网关自动聚合生成，仅包含运行指标，不包含任何请求/响应文本内容。</div>
  </div>`;
}

function reportStandaloneCss() {
  return `
:root{color-scheme:light;--ink:#191919;--ink2:#5f6368;--ink3:#8b9099;--border:#e4e6ea;--surface:#fff;--surface2:#f8f9fb;--accent:#257de0;--accent-ink:#1757ac;--good-ink:#006c10;--warn-ink:#7a5200;--critical-ink:#b42527;--good-soft:rgba(10,172,35,.12);--warn-soft:rgba(251,179,21,.2);--critical-soft:rgba(220,60,61,.12);--neutral-soft:rgba(11,11,11,.06)}
*{box-sizing:border-box}body{margin:0;background:#f3f5f8;color:var(--ink);font-family:system-ui,-apple-system,"Segoe UI","PingFang SC","Microsoft YaHei",sans-serif;line-height:1.55}
.report-page{max-width:1100px;margin:0 auto;padding:28px 22px 44px}
.report-body{background:var(--surface);border:1px solid var(--border);border-radius:14px;padding:22px 24px 18px;box-shadow:0 2px 10px rgba(16,24,40,.05)}
.report-head{display:flex;justify-content:space-between;gap:12px;align-items:flex-start;flex-wrap:wrap;margin-bottom:16px}
.report-title{font-size:22px;font-weight:800;letter-spacing:-.01em}.report-meta{display:flex;flex-wrap:wrap;gap:6px 18px;color:var(--ink2);font-size:12.5px;margin-top:6px}.report-meta b{color:var(--ink)}
.report-note{margin-top:6px;color:var(--ink2);font-size:12.5px}
.report-kpis{display:grid;grid-template-columns:repeat(4,minmax(0,1fr));gap:10px;margin-bottom:16px}
.report-kpi{border:1px solid var(--border);border-radius:10px;padding:11px 12px;background:var(--surface2);min-width:0}
.report-kpi.is-warn{background:#fff9ec;border-color:#f3d99b}.report-kpi.is-critical{background:#fff3f3;border-color:#f1c4c4}
.report-kpi-label{font-size:12px;color:var(--ink2);font-weight:600}.report-kpi-value{font-size:22px;font-weight:800;margin:3px 0 2px;font-variant-numeric:tabular-nums}.report-kpi-value .unit{font-size:12px;font-weight:600;color:var(--ink2);margin-left:4px}
.report-kpi-sub{font-size:11.5px;color:var(--ink2);line-height:1.5}
.report-section{margin-top:16px}.report-section-title{font-size:14px;font-weight:700;margin:0 0 8px;padding-left:8px;border-left:3px solid var(--accent)}
.report-recs{display:flex;flex-direction:column;gap:6px}.report-rec-item{display:flex;gap:8px;align-items:flex-start;font-size:12.5px;padding:8px 10px;border-radius:8px;background:var(--surface2);border:1px solid var(--border)}
.report-rec-item.is-warn{background:#fff9ec;border-color:#f3d99b}.report-rec-item.is-critical{background:#fff3f3;border-color:#f1c4c4}
.report-rec-tag{flex:none;font-size:11px;font-weight:700;padding:1px 6px;border-radius:5px;background:var(--neutral-soft);color:var(--ink2)}.is-warn .report-rec-tag{background:var(--warn-soft);color:var(--warn-ink)}.is-critical .report-rec-tag{background:var(--critical-soft);color:var(--critical-ink)}
.report-charts{display:grid;grid-template-columns:1fr 1fr;gap:10px}
.report-chart{border:1px solid var(--border);border-radius:10px;padding:9px 10px 6px;background:var(--surface);min-width:0}
.report-chart-head{display:flex;justify-content:space-between;gap:8px;align-items:center;flex-wrap:wrap}.report-chart-title{font-size:12.5px;font-weight:700;margin-bottom:4px}
.report-chart-legend{display:flex;gap:10px;font-size:11px;color:var(--ink2)}.report-chart-legend i{display:inline-block;width:8px;height:8px;border-radius:2px;margin-right:4px}
.report-chart-svg{width:100%;height:auto;display:block}.report-chart-empty{color:var(--ink3);font-size:12px;padding:36px 0;text-align:center}
.rc-grid{stroke:#e9ebef;stroke-width:1}.rc-axis-line{stroke:#c9cdd4;stroke-width:1}.rc-axis{font-size:10px;fill:#7b818c}.rc-line{stroke-width:2;stroke-linejoin:round;stroke-linecap:round}
.report-chips{display:flex;flex-wrap:wrap;align-items:center;gap:6px}.report-chip-label{font-size:12px;color:var(--ink2);font-weight:600;margin-right:4px}
.chip{display:inline-flex;align-items:center;padding:1px 7px;border-radius:5px;background:var(--neutral-soft);color:var(--ink2);font-size:11.5px;font-weight:600}.chip.accent{background:#eaf3fd;color:var(--accent-ink)}.chip.warn{background:var(--warn-soft);color:var(--warn-ink)}.chip.danger{background:var(--critical-soft);color:var(--critical-ink)}
.table-wrap{overflow-x:auto}table.table{width:100%;border-collapse:collapse;font-size:12.5px}.table th{text-align:left;font-size:11.5px;color:var(--ink2);padding:6px 8px;border-bottom:1px solid var(--border);white-space:nowrap}.table td{padding:7px 8px;border-bottom:1px solid var(--border);vertical-align:top}.table tr:last-child td{border-bottom:0}.table td.num,.table th.num{text-align:right;font-variant-numeric:tabular-nums;white-space:nowrap}.cell-main{font-weight:600}.cell-sub{font-size:11px;color:var(--ink2)}
.report-foot{margin-top:18px;padding-top:10px;border-top:1px solid var(--border);font-size:11.5px;color:var(--ink3)}
.muted{color:var(--ink2)}.pill{display:inline-flex;align-items:center;gap:4px;padding:2px 8px;border-radius:999px;font-size:12px;font-weight:600}.pill.critical{background:var(--critical-soft);color:var(--critical-ink)}.dot{width:6px;height:6px;border-radius:50%;background:currentColor;display:inline-block}
@media (max-width:860px){.report-kpis{grid-template-columns:repeat(2,minmax(0,1fr))}.report-charts{grid-template-columns:1fr}}
@media print{body{background:#fff}.report-page{padding:0;max-width:none}.report-body{border:0;box-shadow:none;padding:0}.report-section{break-inside:avoid}.report-chart{break-inside:avoid}}
`;
}

function buildStandaloneReportHtml(report) {
  return `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>${esc(report.name || '网关运行报表')} · Airu</title>
<style>${reportStandaloneCss()}</style>
</head>
<body><main class="report-page">${renderReportHtml(report)}</main></body>
</html>`;
}

function reportToCsvClient(report) {
  const cell = (v) => {
    const s = v == null ? '' : String(v);
    return /[",\n\r]/.test(s) ? `"${s.replace(/"/g, '""')}"` : s;
  };
  const row = (arr) => arr.map(cell).join(',');
  const lines = [];
  const s = report.summary || {};
  lines.push(row(['# Airu 运行报表']));
  lines.push(row(['# 名称', report.name, '来源', report.source, '开始', new Date(report.startAt).toISOString(), '结束', new Date(report.endAt).toISOString(), '生成', new Date(report.generatedAt).toISOString()]));
  if (report.note) lines.push(row(['# 备注', report.note]));
  lines.push('');
  lines.push(row(['摘要指标', '值']));
  const sums = [
    ['durationMs', s.durationMs], ['requests', s.requests], ['success', s.success], ['errors', s.errors],
    ['clientErrors', s.clientErrors], ['clientAborts', s.clientAborts], ['retries', s.retries],
    ['successRate(%)', s.successRate], ['errorRate(%)', s.errorRate], ['qpsAvg', s.qpsAvg], ['qpsPeak', s.qpsPeak],
    ['rpmAvg', s.rpmAvg], ['rpmPeak', s.rpmPeak], ['activeAvg', s.activeAvg], ['activePeak', s.activePeak],
    ['activeStreamsPeak', s.activeStreamsPeak], ['activeTokensPeak', s.activeTokensPeak],
    ['tokensIn', s.tokensIn], ['tokensOut', s.tokensOut], ['tokensTotal', s.tokensTotal],
    ['tpsAvg', s.tpsAvg], ['tpmAvg', s.tpmAvg], ['tpmPeak', s.tpmPeak],
    ['ttftCount', s.ttftCount], ['ttftAvgMs', s.ttftAvgMs], ['ttftP50Ms', s.ttftP50Ms], ['ttftP95Ms', s.ttftP95Ms],
    ['rateLimited', s.rateLimited], ['rateLimitRate(%)', s.rateLimitRate],
    ['rssMbPeak', s.resources && s.resources.rssMbPeak], ['heapUsedMbPeak', s.resources && s.resources.heapUsedMbPeak],
    ['eventLoopLagMsPeak', s.resources && s.resources.eventLoopLagMsPeak],
  ];
  for (const [k, v] of sums) lines.push(row([k, v != null ? v : '']));
  for (const [k, v] of Object.entries(s.rateLimitedByScope || {})) lines.push(row([`rateLimited.${k}`, v]));
  for (const [k, v] of Object.entries(s.statusCodes || {})) lines.push(row([`status.${k}`, v]));
  lines.push('');
  lines.push(row(['# 时间序列']));
  lines.push(row(['time', 'dtMs', 'active', 'activeMax', 'activeStreams', 'activeTokens', 'completed', 'success', 'errors', 'clientErrors', 'clientAborts', 'retries', 'rateLimited', 'tokensIn', 'tokensOut', 'qps', 'rpm', 'tps', 'ttftAvgMs']));
  for (const p of report.series || []) {
    lines.push(row([new Date(p.t).toISOString(), p.dtMs, p.active, p.activeMax, p.activeStreams, p.activeTokens, p.completed, p.success, p.errors, p.clientErrors, p.clientAborts, p.retries, p.rateLimited, p.tokensIn, p.tokensOut, p.qps, p.rpm, p.tps, p.ttftAvgMs != null ? p.ttftAvgMs : '']));
  }
  lines.push('');
  lines.push(row(['# 按模型']));
  lines.push(row(['model', 'completed', 'success', 'errors', 'clientErrors', 'clientAborts', 'successRate', 'tokensIn', 'tokensOut', 'ttftAvgMs', 'activePeak', 'sharePct']));
  for (const m of report.models || []) lines.push(row([m.name, m.completed, m.success, m.errors, m.clientErrors, m.clientAborts, m.successRate != null ? m.successRate : '', m.tokensIn, m.tokensOut, m.ttftAvgMs != null ? m.ttftAvgMs : '', m.activePeak, m.sharePct]));
  lines.push('');
  lines.push(row(['# 按上游实例']));
  lines.push(row(['id', 'name', 'attempts', 'tokens', 'errors', 'activePeak', 'inflightTokensPeak', 'avgScore', 'overloadedPct', 'coolingPct', 'poolQueuedPeak', 'poolLimitMin']));
  for (const u of report.upstreams || []) lines.push(row([u.id, u.name, u.attempts, u.tokens, u.errors, u.activePeak, u.inflightTokensPeak, u.avgScore != null ? u.avgScore : '', u.overloadedPct, u.coolingPct, u.poolQueuedPeak, u.poolLimitMin != null ? u.poolLimitMin : '']));
  return `${lines.join('\n')}\n`;
}

function downloadReportBlob(filename, content, mime) {
  try {
    const blob = new Blob([content], { type: mime });
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = filename;
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 1500);
  } catch (e) {
    toast(`导出失败：${(e && e.message) || e}`, 'error');
  }
}

function exportCurrentReport(format) {
  const report = state.reportView;
  if (!report) { toast('没有可导出的报告', 'error'); return; }
  const base = String(report.name || 'gateway-report').replace(/[\\/:*?"<>|\s]+/g, '_').slice(0, 80) || 'gateway-report';
  if (format === 'html') {
    downloadReportBlob(`${base}.html`, buildStandaloneReportHtml(report), 'text/html;charset=utf-8');
    toast('已导出独立 HTML 报告（可直接打开或打印为 PDF）', 'success');
  } else if (format === 'csv') {
    downloadReportBlob(`${base}.csv`, `\uFEFF${reportToCsvClient(report)}`, 'text/csv;charset=utf-8');
    toast('已导出 CSV 报告', 'success');
  } else {
    downloadReportBlob(`${base}.json`, `${JSON.stringify(report, null, 2)}\n`, 'application/json;charset=utf-8');
    toast('已导出 JSON 报告', 'success');
  }
}

function printCurrentReport() {
  const report = state.reportView;
  if (!report) return;
  try {
    const w = window.open('', '_blank');
    if (!w) { toast('浏览器拦截了新窗口，请允许弹窗后重试或改用「导出独立 HTML」', 'error'); return; }
    w.document.open();
    w.document.write(buildStandaloneReportHtml(report));
    w.document.close();
    setTimeout(() => { try { w.focus(); w.print(); } catch { /* ignore */ } }, 300);
  } catch (e) {
    toast(`打开打印窗口失败：${(e && e.message) || e}`, 'error');
  }
}


