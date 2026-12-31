/* ===== web/js/dashboard.js ===== */
/* 运行看板：英雄指标、KPI、实例负载卡片、模型路由、数据源与守护状态、迷你实时日志 */

function dashboardHtml() {
  return `<h1 class="sr-only">运行看板</h1><div id="dash-root">${dashboardInnerHtml()}</div>`;
}

function renderDashboardLive() {
  if (state.tab !== 'dashboard') return;
  const root = byId('dash-root');
  if (!root) return;
  const sx = window.scrollX || 0;
  const sy = window.scrollY || 0;
  root.innerHTML = dashboardInnerHtml();
  if ((window.scrollX || 0) !== sx || (window.scrollY || 0) !== sy) {
    try { window.scrollTo(sx, sy); } catch (e) { /* ignore */ }
  }
  scrollMiniConsole();
}

function dashboardInnerHtml() {
  const ov = state.overview;
  const offline = state.overviewError
    ? `<div class="offline-banner">${icon('i-alert', 'sm')}<span>与网关的连接暂时中断，正在自动重试… 当前展示的是最近一次成功获取的数据。</span></div>`
    : '';
  if (!ov) {
    return `${offline}
      <div class="banner">${icon('i-refresh')}<div>正在连接网关并获取运行数据…</div></div>
      <div class="top-grid">
        <div class="skeleton" style="height:196px"></div>
        <div class="kpi-grid">${Array.from({ length: 6 }).map(() => '<div class="skeleton" style="height:92px"></div>').join('')}</div>
      </div>`;
  }
  const hasConfig = (ov.upstreams && ov.upstreams.length > 0) || (ov.models && ov.models.length > 0) || (ov.datasources && ov.datasources.length > 0);
  if (!hasConfig) return offline + dashboardOnboardingHtml(ov);
  const th = ov.scheduler.thresholds;
  const upMap = new Map((ov.upstreams || []).map((u) => [u.id, u]));

  const nodeCards = (ov.upstreams || []).length > 0
    ? (ov.upstreams || []).map((u) => nodeCardHtml(u, ov)).join('')
    : `<div class="empty" style="grid-column:1/-1"><div class="empty-title">还没有服务实例</div><div class="empty-desc">在「服务实例」中添加 vLLM / OpenAI 兼容推理实例的 URL，并关联加速卡指标。</div><div class="empty-actions"><button type="button" class="btn btn-primary" data-action="goto-tab" data-tab="upstreams">${icon('i-plus')}添加服务实例</button></div></div>`;

  return `${offline}
    <div class="top-grid">
      ${dashboardHeroHtml(ov)}
      <div class="kpi-grid">${dashboardKpisHtml(ov)}</div>
    </div>

    <div class="section-head">
      <h2 class="section-title">实例负载 <span class="muted">负载分越低越优先；括号内为归一化后的加权分项</span></h2>
      <span class="section-note">长上下文（≥ ${fmtInt(ov.scheduler.longContextThreshold)} Token）优先路由到 KV Cache 最低的实例${ov.scheduler.longContextThreshold === 0 ? '（当前已关闭）' : ''}</span>
    </div>
    <div class="node-grid">${nodeCards}</div>

    <div class="section-head">
      <h2 class="section-title">模型路由</h2>
      <button type="button" class="btn btn-sm" data-action="goto-tab" data-tab="models">${icon('i-route', 'sm')}管理模型路由</button>
    </div>
    <div class="panel">${modelTableHtml(ov, upMap)}</div>

    <div class="section-head">
      <h2 class="section-title">监控与守护</h2>
      <div class="page-actions">
        <span class="section-note">调度只读内存中的最新指标，普罗或 vLLM 监控异常不会阻塞转发</span>
        ${hasPerm('cache:manage') ? `<button type="button" class="btn btn-sm" data-action="cache-invalidate-open">${icon('i-trash', 'sm')}失效缓存</button>` : ''}
      </div>
    </div>
    <div class="panel-grid">
      ${datasourcesPanelHtml(ov)}
      ${watchdogPanelHtml(ov)}
    </div>

    ${miniConsoleHtml()}`;
}

function dashboardOnboardingHtml(ov) {
  const steps = [
    { n: 1, icon: 'i-database', title: '配置普罗米修斯数据源', desc: '填写 Prometheus 地址、认证方式与加速卡 / vLLM 查询模板（支持 Host 头、域名→IP 映射与 TLS 配置）。', tab: 'datasources', btn: '去配置数据源' },
    { n: 2, icon: 'i-server', title: '添加服务实例并关联 NPU', desc: '为每个推理实例填写 URL（如 http://10.x.x.x:8000），再关联加速卡数据源、实例标识 target 与卡号；vLLM 指标默认直连 /metrics 并由普罗兜底。', tab: 'upstreams', btn: '去添加服务实例' },
    { n: 3, icon: 'i-route', title: '创建模型路由', desc: '把模型名映射到一个或多个实例：一个 URL 可服务多个模型，一个模型也可分流到多个 URL。保存后立即热生效。', tab: 'models', btn: '去创建模型路由' },
  ];
  return `
    <div class="banner">${icon('i-info')}<div>网关已就绪，但还没有模型路由。按下面 3 步完成接入（配置保存在 <code>${esc((state.meta && state.meta.configPath) || 'config.json')}</code> 并实时热生效）；也可以参考 <code>configs/airu.example.json</code>。</div></div>
    <div class="kpi-grid" style="grid-template-columns:repeat(auto-fit,minmax(250px,1fr))">
      ${steps.map((s) => `
        <div class="card card-pad" style="display:flex;flex-direction:column;gap:8px">
          <div style="display:flex;align-items:center;gap:8px"><span class="pill info">${icon(s.icon, 'sm')}第 ${s.n} 步</span></div>
          <div style="font-size:15px;font-weight:700">${esc(s.title)}</div>
          <div class="muted" style="font-size:13px;line-height:1.65;flex:1">${esc(s.desc)}</div>
          <div><button type="button" class="btn btn-primary btn-sm" data-action="goto-tab" data-tab="${s.tab}">${esc(s.btn)}${icon('i-route', 'sm')}</button></div>
        </div>`).join('')}
    </div>
    <div class="section-head"><h2 class="section-title">网关状态</h2></div>
    <div class="panel-grid">${datasourcesPanelHtml(ov)}${watchdogPanelHtml(ov)}</div>`;
}

function dashboardHeroHtml(ov) {
  const t = ov.totals;
  const concPoints = state.concHistory.slice();
  const spark = sparkSvg('conc', concPoints, {
    w: 560, h: 44, fluid: true, min: 0, label: '并发请求',
    format: (p) => (state.lang === 'zh'
      ? `<div>并发请求：<b>${fmtInt(p.v)}</b></div>`
      : `<div>In-flight requests: <b>${fmtInt(p.v)}</b></div>`),
  });
  const wdCount = ov.models.length;
  return `
    <section class="hero-card" aria-label="当前并发">
      <div class="hero-label">网关并发</div>
      <div class="hero-value-row">
        <span class="hero-value">${fmtInt(t.activeRequests)}</span>
        <span class="hero-unit">个在途请求</span>
      </div>
      <div class="hero-sub">
        <span>流式连接 <b>${fmtInt(t.activeStreams)}</b></span>
        <span>飞行中 Token <b>${fmtCompact(t.activeTokens)}</b></span>
      </div>
      <div class="hero-spark" aria-hidden="true">${spark}</div>
      <div class="hero-foot">
        <span class="pill outline">${icon('i-clock', 'sm')}运行 ${esc(fmtUptime(ov.uptimeSec))}</span>
        <span class="pill outline">${esc(wdCount)} 个模型 · ${esc(ov.upstreams.length)} 个实例</span>
        <button type="button" class="pill ${ov.report && ov.report.recording ? 'critical' : 'outline'}" data-action="goto-tab" data-tab="reports">${icon('i-activity', 'sm')}${ov.report && ov.report.recording ? '高峰记录中 · 查看报表' : '高峰报表'}</button>
        <span class="pill outline mono">PID ${esc(ov.pid)}</span>
      </div>
    </section>`;
}

function dashboardKpisHtml(ov) {
  const t = ov.totals;
  const wd = ov.watchdog || {};
  const sup = wd.supervisor;
  const wdOk = !!wd.ok && !(ov.health.issues || []).length;
  const wdSub = wd.mode === 'supervised' && sup
    ? uiT(`内置看门狗守护 · 累计重启 ${fmtInt(sup.restarts || 0)} 次`)
    : uiT(wd.mode === 'supervised' ? '内置看门狗守护中' : '单进程模式 · 由进程内看门狗监控');
  const wdIssue = (ov.health.issues && ov.health.issues.length)
    ? `<span style="color:var(--critical-ink)">${esc(ov.health.issues[0])}</span>`
    : wdSub;
  const tiles = [
    {
      icon: 'i-activity', label: '近 1 分钟吞吐',
      value: fmtNum(t.qps1m, 2), unit: 'req/s',
      sub: uiT(`近 60 秒完成 ${fmtInt(t.requests1m)} 次`),
    },
    {
      icon: 'i-zap', label: '流式平均首字延迟',
      value: t.avgTtftMs1m != null ? fmtMs(t.avgTtftMs1m) : '—', unit: '',
      sub: uiT(`P95 ${fmtMs(t.ttftP95Ms)} · 仅统计流式成功请求`),
    },
    {
      icon: 'i-check', label: '请求成功率',
      value: t.successRate != null ? fmtNum(t.successRate, 1) : '—', unit: t.successRate != null ? '%' : '',
      sub: uiT(`成功 ${fmtInt(t.success)} · 失败 ${fmtInt(t.errors)} · 中断 ${fmtInt(t.clientAborts)}`),
    },
    {
      icon: 'i-route', label: '累计完成请求',
      value: fmtInt(t.completed), unit: '次',
      sub: uiT(`重试 ${fmtInt(t.retries)} 次 · 累计上游尝试 ${fmtInt(t.attempts)} 次`),
    },
    {
      icon: 'i-activity', label: '网关资源',
      value: fmtNum(ov.health.rssMb, 0), unit: 'MB RSS',
      sub: uiT(`堆 ${fmtNum(ov.health.heapUsedMb, 0)} MB · 事件循环延迟 ${fmtNum(ov.health.eventLoopLagMs, 1)} ms`),
    },
    {
      icon: wdOk ? 'i-shield' : 'i-alert', label: '看门狗',
      value: wdOk ? '正常' : '告警', unit: '',
      sub: wdIssue,
      tone: wdOk ? '' : 'critical',
    },
  ];
  const rl = ov.rateLimit || {};
  const rlt = rl.totals || {};
  const limited = Number(rlt.rejected) || 0;
  const scopePairs = Object.entries(rlt.rejectedByScope || {}).filter(([, v]) => Number(v) > 0)
    .sort((a, b) => Number(b[1]) - Number(a[1]));
  const scopeLabel = { rpmKey: 'key RPM', rpmGlobal: '全局 RPM', tpmKey: 'key TPM', tpmGlobal: '全局 TPM', concurrencyKey: 'key 并发', concurrencyGlobal: '全局并发', promptTokens: '输入上限', outputTokens: '输出上限', dailyRequestsKey: 'key 日请求', dailyRequestsGlobal: '全局日请求', dailyTokensKey: 'key 日Token', dailyTokensGlobal: '全局日Token', monthlyRequestsKey: 'key 月请求', monthlyRequestsGlobal: '全局月请求', monthlyTokensKey: 'key 月Token', monthlyTokensGlobal: '全局月Token' };
  const rv = ov.vip || {};
  const rlp = ov.lowPriorityIps || {};
  const mainLimitText = !rl.enabled
    ? uiT('限流功能未启用')
    : (scopePairs.length
      ? uiT(`主要：${scopePairs.slice(0, 2).map(([k, v]) => `${uiT(scopeLabel[k] || k)} ${fmtInt(v)}`).join(' · ')}`)
      : uiT(`在途 ${fmtInt(rl.activeRequests)} · 活跃 key ${fmtInt(rl.activeKeys)} · 窗口请求 ${fmtInt(rl.windowRequests)}`));
  const vipNote = rv.enabled ? ` · ${esc(uiT(`VIP 放行 ${fmtInt(rlt.vipBypassed || rv.matched || 0)}`))}` : '';
  const lowNote = (rlp.enabled && Number(rlp.matched) > 0) ? ` · ${esc(uiT(`低优先级IP ${fmtInt(rlp.matched)}`))}` : '';
  const limitSub = esc(mainLimitText) + vipNote + lowNote;
  tiles.push({
    icon: 'i-shield', label: '限流 / 限额拦截',
    value: fmtInt(limited), unit: '次',
    sub: limitSub,
    tone: limited > 0 ? 'warn' : '',
  });
  const rp = ov.report || {};
  const reportSub = rp.recording && rp.active
    ? uiT(`「${rp.active.name}」已记录 ${fmtClockSpan(rp.active.elapsedMs || 0)} · 点击查看报表`)
    : uiT(`已保存 ${fmtInt(rp.sessions || 0)} 份 · 历史保留 ${fmtInt(rp.historyHours || 24)} 小时 · 点击进入报表`);
  tiles.push({
    icon: 'i-activity', label: '高峰记录',
    value: rp.recording ? '记录中' : '空闲', unit: '',
    sub: esc(reportSub),
    tone: rp.recording ? 'warn' : '',
    action: 'goto-tab', tab: 'reports',
  });
  return tiles.map((x) => `
    <div class="kpi-tile" ${x.action ? `data-action="${esc(x.action)}" data-tab="${esc(x.tab || '')}" style="cursor:pointer" title="点击打开高峰报表"` : ''}>
      <div class="kpi-label">${icon(x.icon, 'sm')}${esc(x.label)}</div>
      <div class="kpi-value" ${x.tone === 'critical' ? 'style="color:var(--critical-ink)"' : (x.tone === 'warn' ? 'style="color:var(--warning-ink)"' : '')}>${esc(x.value)}${x.unit ? `<span class="unit">${esc(x.unit)}</span>` : ''}</div>
      <div class="kpi-sub">${x.sub}</div>
    </div>`).join('');
}

function meterHtml({ label, metric, threshold, warnAt, unit = '%', decimals = 1, max = 100, title = '' }) {
  const has = metric && metric.value != null && Number.isFinite(Number(metric.value));
  if (!has) {
    return `<div class="meter-row"><span class="meter-name">${esc(uiT(label))}</span><div class="meter"><div class="meter-empty"></div></div><span class="meter-val stale" title="${esc(uiT(title || '暂无数据'))}">—</span></div>`;
  }
  const v = Number(metric.value);
  const fresh = !!metric.fresh;
  let tone = 'ok';
  if (fresh) {
    if (v >= threshold) tone = 'danger';
    else if (v >= warnAt) tone = 'warn';
  }
  const pct = clamp((v / max) * 100, 0, 100);
  const markPct = clamp((threshold / max) * 100, 0, 100);
  const sep = state.lang === 'zh' ? '：' : ': ';
  const staleNote = fresh ? '' : ' · ' + uiT('数据已过期，调度时按缺失处理');
  const tip = `${uiT(title || label)}${sep}${fmtNum(v, decimals)}${unit}${staleNote}${sep}${uiT('过载阈值')} ${fmtNum(threshold, 0)}${unit}`;
  return `<div class="meter-row">
    <span class="meter-name">${esc(uiT(label))}</span>
    <div class="meter ${fresh ? `is-${tone}` : 'is-stale'}" title="${esc(tip)}">
      <div class="meter-track"><div class="meter-fill ${tone}" style="width:${pct.toFixed(1)}%"></div></div>
      <span class="meter-mark" style="left:${markPct.toFixed(1)}%"></span>
    </div>
    <span class="meter-val ${fresh ? '' : 'stale'}" title="${esc(fresh ? '' : uiT('数据已过期，调度时按缺失处理'))}">${esc(fmtNum(v, decimals))}${esc(unit)}</span>
  </div>`;
}

function nodeCardHtml(u, ov) {
  const meta = STATUS_META[u.status] || STATUS_META.local;
  const th = ov.scheduler.thresholds;
  const hist = state.history.get(u.id) || [];
  const spark = sparkSvg(`score:${u.id}`, hist.map((p) => ({ ...p, v: p.score })), {
    w: 126, h: 44, label: `实例 ${u.name} 负载分`,
    format: (p) => (state.lang === 'zh'
      ? `<div>负载分：<b>${fmtScore(p.v)}</b></div>` +
        `<div class="muted">KV Cache：${p.kv != null ? fmtPct(p.kv) : '—'}</div>` +
        `<div class="muted">在途 ${fmtInt(p.requests)} 请求 · ${fmtCompact(p.tokens)} Token</div>`
      : `<div>Load score: <b>${fmtScore(p.v)}</b></div>` +
        `<div class="muted">KV Cache: ${p.kv != null ? fmtPct(p.kv) : '—'}</div>` +
        `<div class="muted">In-flight ${fmtInt(p.requests)} requests · ${fmtCompact(p.tokens)} tokens</div>`),
  });

  const alerts = [];
  if (u.status === 'disabled') {
    alerts.push({ tone: 'info', icon: 'i-info', text: uiT('实例已停用，不参与调度。') });
  } else {
    if (u.cooling) {
      const lastErr = u.lastError ? translateLogFragment(u.lastError) : uiT('上游请求失败');
      alerts.push({ tone: 'critical', icon: 'i-x', text: uiT(`故障冷却中（剩余 ${(u.cooldownRemainingMs / 1000).toFixed(1)} 秒）：${lastErr}`) });
    }
    if (u.overloaded) {
      const labels = (u.overloadLabels || []).map((x) => uiT(x)).join(' / ') || uiT('指标超阈值');
      alerts.push({ tone: 'critical', icon: 'i-alert', text: uiT(`过载保护：${labels}。新请求优先绕开，全部实例过载时仍按最低分兜底。`) });
    }
    if (u.status === 'degraded') {
      const errText = u.telemetry && u.telemetry.directError ? ` (${translateLogFragment(u.telemetry.directError.slice(0, 110))})` : '';
      alerts.push({ tone: 'warn', icon: 'i-alert', text: uiT(`监控数据不可用，已降级为本地飞行中 Token 估算${errText}`) });
    }
    if (u.status === 'local') {
      alerts.push({ tone: 'info', icon: 'i-info', text: uiT('未配置监控数据，按本地飞行中 Token 估算负载。') });
    }
    if (u.status === 'ok' && u.monitor.npuEnabled && !(u.metrics.npuUtil.fresh || u.metrics.npuHbm.fresh || u.metrics.npuTemp.fresh)) {
      alerts.push({ tone: 'warn', icon: 'i-alert', text: uiT('NPU 指标暂未取到数据，请检查数据源、instance 标识 target 或查询模板。') });
    }
  }

  const m = u.metrics;
  let meters = meterHtml({ label: 'KV Cache', metric: m.kvCache, threshold: th.kvCache, warnAt: th.kvCache * 0.75, unit: '%', decimals: 1, title: 'vLLM KV Cache 占用率' });
  if (m.prefixCacheHit && m.prefixCacheHit.value != null) {
    meters += meterHtml({ label: '前缀缓存命中', metric: m.prefixCacheHit, threshold: 100, warnAt: 100, unit: '%', decimals: 1, title: 'vLLM 前缀缓存命中率（越高越好，命中率低会增加调度惩罚分）' });
  }
  if (u.monitor.npuEnabled) {
    meters += meterHtml({ label: 'NPU 利用率', metric: m.npuUtil, threshold: th.npuUtil, warnAt: th.npuUtil * 0.8, unit: '%', decimals: 1, title: 'NPU 算力利用率' });
    meters += meterHtml({ label: 'HBM 显存', metric: m.npuHbm, threshold: th.npuHbm, warnAt: th.npuHbm * 0.8, unit: '%', decimals: 1, title: 'NPU HBM 显存占用率' });
    meters += meterHtml({ label: 'NPU 温度', metric: m.npuTemp, threshold: th.npuTemp, warnAt: ov.scheduler.tempWarn, unit: '℃', decimals: 0, max: 110, title: 'NPU 芯片温度（满量程 110℃）' });
  } else {
    meters += `<div class="hint" style="padding-top:1px">未关联 NPU 数据源，可在「服务实例 → 编辑」中设置 NPU 监控关联。</div>`;
  }

  const vs = u.monitor.vllmMode === 'off'
    ? { cls: 'local', text: 'vLLM 指标已关' }
    : (u.telemetry.vllmSource === 'direct'
      ? { cls: 'direct', text: 'vLLM 直连' }
      : (u.telemetry.vllmSource === 'prom' ? { cls: 'prom', text: 'vLLM 普罗' } : { cls: 'local', text: 'vLLM 本地估算' }));
  let sourceTags = `<span class="source-tag ${vs.cls}" title="${esc(uiT('vLLM 引擎指标来源'))}">${esc(uiT(vs.text))}</span>`;
  if (u.monitor.npuEnabled) {
    const npuOk = u.telemetry.npuSource === 'prom';
    sourceTags += `<span class="source-tag ${npuOk ? 'prom' : 'local'}" title="${esc(uiT('NPU 硬件指标来源'))}">${esc(uiT(npuOk ? 'NPU 普罗' : 'NPU 无数据'))}</span>`;
  }
  const ages = Object.values(m).filter((x) => x && x.fresh && x.ageMs != null).map((x) => x.ageMs);
  const updated = ages.length ? uiT(`更新于 ${fmtAge(Math.min(...ages))}前`) : uiT('暂无有效监控数据');

  const running = m.running && m.running.fresh ? m.running.value : null;
  const waiting = m.waiting && m.waiting.fresh ? m.waiting.value : null;
  const modelChips = (u.models && u.models.length)
    ? u.models.map((name) => `<span class="chip mono">${esc(name)}</span>`).join('')
    : `<span class="chip">${esc(uiT('未被模型引用'))}</span>`;

  const fs = (ov.scheduler && ov.scheduler.fullScale) || {};
  const bd = u.breakdown || {};
  const zhUI = state.lang === 'zh';
  const waitVal = u.effective && u.effective.waiting != null ? fmtNum(u.effective.waiting, 0) : '—';
  const runVal = u.effective && u.effective.running != null ? fmtNum(u.effective.running, 0) : '—';
  const waitingFull = fs.waiting != null ? fs.waiting : 4;
  const runningFull = fs.running != null ? fs.running : 32;
  const bdParts = zhUI ? [
    `KV ${fmtNum(bd.kvCache, 3)}`,
    `排队 ${fmtNum(bd.waiting, 3)}（waiting=${waitVal}，满值 ${waitingFull}）`,
    `运行中 ${fmtNum(bd.running, 3)}（running=${runVal}，满值 ${runningFull}）`,
    `NPU ${fmtNum(bd.npuUtil, 3)}`,
    `HBM ${fmtNum(bd.npuHbm, 3)}`,
    `温度 ${fmtNum(bd.npuTemp, 3)}`,
    `在途Token ${fmtNum(bd.inflight, 3)}`,
    `连接池排队 ${fmtNum(bd.queue, 3)}`,
    `前缀缓存 ${fmtNum(bd.prefixCache, 3)}`,
  ].join(' · ') : [
    `KV ${fmtNum(bd.kvCache, 3)}`,
    `queue ${fmtNum(bd.waiting, 3)} (waiting=${waitVal}, full ${waitingFull})`,
    `running ${fmtNum(bd.running, 3)} (running=${runVal}, full ${runningFull})`,
    `NPU ${fmtNum(bd.npuUtil, 3)}`,
    `HBM ${fmtNum(bd.npuHbm, 3)}`,
    `temp ${fmtNum(bd.npuTemp, 3)}`,
    `in-flight tokens ${fmtNum(bd.inflight, 3)}`,
    `pool queue ${fmtNum(bd.queue, 3)}`,
    `prefix cache ${fmtNum(bd.prefixCache, 3)}`,
  ].join(' · ');
  const scoreTitle = `${u.modelNote ? `${u.modelNote}\n` : ''}${zhUI ? '分项（除以实例权重前）：' : 'Components (before dividing by upstream weight): '}${bdParts}`;
  return `
    <article class="node-card is-${esc(u.status)}" aria-label="实例 ${esc(u.name)}">
      <div class="node-head">
        <div class="node-id">
          <div class="node-name">${esc(u.name)}</div>
          <div class="node-url" title="${esc(u.baseUrl)}">${esc(u.baseUrl)}</div>
          <div class="node-models">${modelChips}</div>
        </div>
        <span class="pill ${meta.tone}">${icon(statusIcon(u.status), 'sm')}${esc(u.statusText || meta.label)}</span>
      </div>
      <div class="node-score-row">
        <div class="score-block">
          <span class="score-label">负载分</span>
          <span class="score-value" title="${esc(scoreTitle)}">${u.score != null ? esc(fmtScore(u.score)) : '—'}</span>
          <span class="score-note">权重 ×${esc(fmtNum(u.weight, 1))}</span>
        </div>
        ${spark}
      </div>
      ${alerts.length ? `<div class="node-alerts">${alerts.map((a) => `<div class="alert-line ${a.tone}">${icon(a.icon, 'sm')}<span>${esc(a.text)}</span></div>`).join('')}</div>` : ''}
      <div class="meters">${meters}</div>
      <div class="node-stats">
        <div class="ns-item"><div class="ns-label">vLLM 运行中 / 排队</div><div class="ns-value">${running != null ? esc(fmtInt(running)) : '—'} <small>/ ${waiting != null ? esc(fmtInt(waiting)) : '—'}</small></div></div>
        <div class="ns-item"><div class="ns-label">网关在途请求 / Token</div><div class="ns-value">${esc(fmtInt(u.inflightRequests))} <small>/ ${esc(fmtCompact(u.inflightTokens))}</small></div></div>
        ${u.pool && u.pool.enabled ? `<div class="ns-item" title="${esc(uiT(`动态并发：活跃 ${u.pool.active} / 当前上限 ${u.pool.limit}（自适应 ${u.pool.adaptiveLimit}，负载健康上限 ${u.pool.healthCap}，范围 ${u.pool.min}~${u.pool.max}），排队 ${u.pool.queued}；过载 ${u.pool.overloaded ? '是' : '否'}，冷却 ${u.pool.cooling ? '是' : '否'}，压力 ${u.pool.pressure}`))}"><div class="ns-label">动态并发（活跃 / 上限）</div><div class="ns-value">${esc(fmtInt(u.pool.active))} <small>/ ${esc(fmtInt(u.pool.limit))}${u.pool.queued ? ` · 排队 ${esc(fmtInt(u.pool.queued))}` : ''}</small></div></div>` : ''}
        <div class="ns-item"><div class="ns-label">累计调度 / 失败</div><div class="ns-value">${esc(fmtInt(u.counters.attempts))} <small>/ ${esc(fmtInt(u.counters.errors))}</small></div></div>
        <div class="ns-item"><div class="ns-label">流式平均首字</div><div class="ns-value">${esc(fmtMs(u.counters.avgTtftMs))}</div></div>
      </div>
      <div class="node-foot">${sourceTags}<span style="margin-left:auto">${esc(updated)}</span></div>
    </article>`;
}

function modelTableHtml(ov, upMap) {
  const models = ov.models || [];
  if (!models.length) {
    return `<div class="empty"><div class="empty-title">还没有模型路由</div><div class="empty-desc">模型路由决定客户端请求的 model 名称会被转发到哪些服务实例 URL。</div><div class="empty-actions"><button type="button" class="btn btn-primary btn-sm" data-action="goto-tab" data-tab="models">${icon('i-plus', 'sm')}创建模型路由</button></div></div>`;
  }
  const rows = models.map((m) => {
    const routes = (m.upstreams || []).map((id) => {
      const u = upMap.get(id);
      if (!u) return `<span class="chip mono">${esc(shortId(id))}</span>`;
      const tone = statusTone(u.status);
      return `<span class="route-item" title="${esc(u.name)} · ${esc(u.baseUrl)}"><span class="dot tone-${tone}"></span><span class="chip ${u.enabled ? '' : 'tag-disabled'}">${esc(u.name)}</span></span>`;
    }).join('');
    return `<tr>
      <td><div class="cell-main mono">${esc(m.name)}${m.enabled ? '' : ' <span class="pill neutral" style="margin-left:4px">已停用</span>'}</div>${m.upstreamModel ? `<div class="cell-sub">上游模型名：${esc(m.upstreamModel)}</div>` : ''}${(m.upstreamModels && Object.keys(m.upstreamModels).length) ? `<div class="cell-sub">按实例模型名：${esc(Object.entries(m.upstreamModels).map(([k, v]) => `${k} → ${v}`).join(', '))}</div>` : ''}${m.note ? `<div class="cell-sub">${esc(m.note)}</div>` : ''}</td>
      <td><div class="route-list"><div style="display:flex;gap:6px;flex-wrap:wrap">${routes || '<span class="faint">未配置候选实例</span>'}</div></div></td>
      <td class="num">${esc(fmtInt(m.activeRequests))}</td>
      <td class="num">${esc(fmtInt(m.requests1m))}</td>
      <td class="num">${esc(fmtMs(m.avgTtftMs1m))}</td>
      <td class="num">${esc(fmtInt(m.completed))}</td>
    </tr>`;
  }).join('');
  return `<div class="table-wrap"><table class="table">
    <thead><tr><th>模型</th><th>候选服务实例（按负载自动分流）</th><th class="num">当前并发</th><th class="num">近 1 分钟</th><th class="num">平均首字</th><th class="num">累计完成</th></tr></thead>
    <tbody>${rows}</tbody>
  </table></div>`;
}

function datasourcesPanelHtml(ov) {
  const list = ov.datasources || [];
  let inner;
  if (!list.length) {
    inner = `<div class="empty" style="padding:20px 14px"><div class="empty-desc">尚未配置普罗米修斯数据源。NPU 指标与 vLLM 兜底指标都从这里读取。</div><div class="empty-actions"><button type="button" class="btn btn-sm btn-primary" data-action="goto-tab" data-tab="datasources">${icon('i-plus', 'sm')}添加数据源</button></div></div>`;
  } else {
    inner = `<div class="src-list">${list.map((ds) => {
      const tone = ds.healthy === null ? 'neutral' : (ds.healthy ? 'good' : 'critical');
      const meta = ds.healthy === null
        ? { icon: 'i-clock', text: '等待采集' }
        : (ds.healthy ? { icon: 'i-check', text: '正常' } : { icon: 'i-alert', text: '异常' });
      const parts = [];
      if (ds.lastOkAt) parts.push(esc(uiT(`最近成功 ${fmtAge(ov.now - ds.lastOkAt)}前`)));
      if (ds.lastLatencyMs != null) parts.push(esc(uiT(`延迟 ${Math.round(ds.lastLatencyMs)} ms`)));
      parts.push(esc(uiT(`查询 ${fmtInt(ds.totalQueries)} · 失败 ${fmtInt(ds.failedQueries)}`)));
      const authText = uiT(ds.auth === 'basic' ? 'Basic 认证' : (ds.auth === 'bearer' ? 'Bearer 认证' : '无认证'));
      return `<div class="src-row">
        <span class="src-dot-wrap"><span class="pill ${tone}" style="padding:2px 7px">${icon(meta.icon, 'sm')}${esc(meta.text)}</span></span>
        <div class="src-main">
          <div class="src-name">${esc(ds.name)} <span class="chip">${esc(authText)}</span></div>
          <div class="src-url">${esc(ds.url)}</div>
          <div class="src-meta">${parts.map((p) => `<span>${p}</span>`).join('')}</div>
          ${ds.lastError ? `<div class="src-err">${icon('i-alert', 'sm')} ${esc(translateLogFragment(ds.lastError))}</div>` : ''}
          ${!ds.lastError && ds.lastWarning ? `<div class="src-err" style="color:var(--warning-ink)">${icon('i-info', 'sm')} ${esc(translateLogFragment(ds.lastWarning))}</div>` : ''}
        </div>
      </div>`;
    }).join('')}</div>`;
  }
  return `<section class="panel">
    <div class="panel-head">
      <h3 class="panel-title">${icon('i-database', 'sm')}普罗米修斯数据源</h3>
      <button type="button" class="btn btn-sm" data-action="goto-tab" data-tab="datasources">管理数据源</button>
    </div>
    ${inner}
  </section>`;
}

function watchdogPanelHtml(ov) {
  const wd = ov.watchdog || {};
  const sup = wd.supervisor;
  const wdOk = !!wd.ok && !(ov.health.issues || []).length;
  const modeText = uiT(wd.mode === 'supervised' ? '内置 --daemon 守护进程 + 工作进程' : '单进程（建议使用 --daemon / systemd）');
  const fsS = (ov.scheduler && ov.scheduler.fullScale) || {};
  const wfs = fsS.waiting != null ? fsS.waiting : 4;
  const rfs = fsS.running != null ? fsS.running : 32;
  const sw = ov.scheduler.weights;
  const formula = state.lang === 'zh'
    ? `Score_i = (${fmtNum(sw.kvCache, 1)}·KV + ${fmtNum(sw.waiting, 1)}·min(排队/${wfs},1) + ${fmtNum(sw.running, 1)}·min(运行中/${rfs},1) + ${fmtNum(sw.npuUtil, 1)}·NPU + ${fmtNum(sw.npuHbm, 1)}·HBM + ${fmtNum(sw.npuTemp, 1)}·温度 + ${fmtNum(sw.inflight, 1)}·在途Token/容量) ÷ 实例权重`
    : `Score_i = (${fmtNum(sw.kvCache, 1)}·KV + ${fmtNum(sw.waiting, 1)}·min(queue/${wfs},1) + ${fmtNum(sw.running, 1)}·min(running/${rfs},1) + ${fmtNum(sw.npuUtil, 1)}·NPU + ${fmtNum(sw.npuHbm, 1)}·HBM + ${fmtNum(sw.npuTemp, 1)}·temp + ${fmtNum(sw.inflight, 1)}·in-flight tokens/capacity) ÷ upstream weight`;
  const supInfo = sup ? ` <span class="muted">· ${esc(uiT('守护 PID'))} <span class="mono">${esc(sup.supervisorPid)}</span> · ${esc(uiT(`累计重启 ${fmtInt(sup.restarts || 0)} 次`))}</span>` : '';
  const lines = [
    ['看门狗状态', `<span class="pill ${wdOk ? 'good' : 'critical'}" style="padding:2px 7px">${icon(wdOk ? 'i-shield' : 'i-alert', 'sm')}${wdOk ? '正常' : '告警'}</span>`],
    ['运行模式', esc(modeText)],
    ['工作进程 PID', `<span class="mono">${esc(ov.pid)}</span>${supInfo}`],
    ['事件循环延迟', `${esc(fmtNum(ov.health.eventLoopLagMs, 1))} ms <span class="muted">/ 告警线 ${esc(fmtInt(wd.eventLoopLagWarnMs))} ms</span>`],
    ['进程内存 RSS', `${esc(fmtNum(ov.health.rssMb, 0))} MB <span class="muted">/ 上限 ${wd.maxRssMb > 0 ? `${esc(fmtInt(wd.maxRssMb))} MB` : '不限'}</span>`],
    ['长上下文阈值', `${esc(fmtInt(ov.scheduler.longContextThreshold))} Token${ov.scheduler.longContextThreshold === 0 ? '（已关闭）' : ''} · 在途容量 ${esc(fmtInt(ov.scheduler.inflightTokenCapacity))} Token`],
    ['失败重试', `最多 ${esc(ov.scheduler.maxAttempts)} 次尝试 · 状态码 ${esc((ov.scheduler.retryOnStatuses || []).join(', '))} · 冷却 ${esc(fmtInt(ov.scheduler.failureCooldownMs))} ms`],
  ];
  return `<section class="panel">
    <div class="panel-head">
      <h3 class="panel-title">${icon('i-shield', 'sm')}调度引擎与看门狗</h3>
      <button type="button" class="btn btn-sm" data-action="goto-tab" data-tab="settings">调整参数</button>
    </div>
    <div style="margin-bottom:8px">
      ${lines.map(([k, v]) => `<div class="kv-line"><span class="kv-key">${esc(k)}</span><span class="kv-val">${v}</span></div>`).join('')}
    </div>
    <div class="subhead">${icon('i-activity', 'sm')}负载分公式（分数越低越优先）</div>
    <pre class="formula">${esc(formula)}</pre>
  </section>`;
}

function miniConsoleHtml() {
  return `<div class="section-head">
      <h2 class="section-title">${icon('i-terminal', 'sm')}实时日志 <span class="muted">最近 8 条，自动滚动</span></h2>
      <button type="button" class="btn btn-sm" data-action="goto-tab" data-tab="logs">${icon('i-terminal', 'sm')}查看全部日志</button>
    </div>
    <div class="console">
      <div class="console-head">
        <div class="console-title">${icon('i-terminal', 'sm')}请求路由与运行日志</div>
        <div class="console-tools">${sseIndicatorHtml()}<button type="button" class="console-btn" data-action="goto-tab" data-tab="logs">筛选与暂停</button></div>
      </div>
      <div class="console-body mini" id="mini-console-body" role="log" aria-live="off">${miniLogsInnerHtml()}</div>
    </div>`;
}

function miniLogsInnerHtml() {
  const recent = state.logs.slice(-8);
  if (!recent.length) {
    return '<div class="console-empty">暂无日志。发起一次 <span class="mono">/v1/chat/completions</span> 请求后，这里会实时显示路由决策、首字延迟与状态码。</div>';
  }
  return recent.map(logLineHtml).join('');
}

function updateMiniConsole() {
  const el = byId('mini-console-body');
  if (!el) return;
  el.innerHTML = miniLogsInnerHtml();
  el.scrollTop = el.scrollHeight;
}

function scrollMiniConsole() {
  const el = byId('mini-console-body');
  if (el) el.scrollTop = el.scrollHeight;
}


