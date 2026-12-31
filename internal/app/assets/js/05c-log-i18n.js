/* ===== web/js/log-i18n.js ===== */
/* English log translation: full-line rules with dynamic detail translation. */

const LOG_CJK_RE = /[\u4e00-\u9fff]/;

function logHasCJK(s) {
  return LOG_CJK_RE.test(String(s == null ? '' : s));
}

const I18N_LOG_DETAIL_RULES = [
  // Generic "实例「id」..." detail wrapper (used inside retry/pool messages).
  [/^实例「(.*?)」(.*)$/, (m, id, rest) => `upstream "${id}" ${translateLogDetail(rest)}`],

  // Dynamic connection pool errors.
  [/^(?:模型「(.*?)」)?(VIP|低优先级)?\s*连接池排队已满（上限 (\d+)，队列上限 (\d+)）$/, (m, model, prio, cap, lim) => {
    const mPart = model ? `model "${model}" ` : '';
    const pPart = prio === 'VIP' ? 'VIP ' : (prio === '低优先级' ? 'low-priority ' : '');
    return `${mPart}${pPart}pool queue full (limit ${cap}, queue limit ${lim})`;
  }],
  [/^连接池排队超时（(\d+)ms，上限 (\d+)）$/, 'pool queue timeout ($1ms, limit $2)'],
  [/^疑似提示词注入$/, 'suspected prompt injection'],
  [/^请求被外部策略钩子拦截$/, 'request blocked by external policy hook'],
  [/^响应被外部策略钩子拦截$/, 'response blocked by external policy hook'],
  [/^动态并发上限 (\d+) → (\d+)（请求失败\/超时）$/, 'dynamic concurrency limit $1 → $2 (request failure/timeout)'],
  [/^已不存在$/, 'no longer exists'],
  [/^客户端提前断开$/, 'client disconnected'],
  [/^网关正在停止$/, 'gateway is shutting down'],

  // Request/rate limit messages (local and distributed variants).
  [/^输入 Token 估算 (\d+) 超过单请求上限 (\d+)$/, 'estimated input tokens $1 exceed per-request limit $2'],
  [/^请求声明的 max_tokens=(\d+) 超过单请求输出上限 (\d+)$/, 'requested max_tokens=$1 exceeds per-request output limit $2'],
  [/^分布式限流后端（Redis）暂不可用，请稍后重试$/, 'distributed rate-limit backend (Redis) unavailable; try again later'],
  [/^用户并发超限：每个 key 最多 (\d+) 个在途请求（当前 (\d+)）$/, 'per-key concurrency limit exceeded: max $1 in-flight requests per key (current $2)'],
  [/^用户并发超限（分布式）：每个 key 最多 (\d+) 个在途请求$/, 'per-key concurrency limit exceeded (distributed): max $1 in-flight requests per key'],
  [/^网关总并发超限：最多 (\d+) 个在途请求（当前 (\d+)）$/, 'gateway concurrency limit exceeded: max $1 in-flight requests (current $2)'],
  [/^网关总并发超限（分布式）：最多 (\d+) 个在途请求$/, 'gateway concurrency limit exceeded (distributed): max $1 in-flight requests'],
  [/^请求频率超限：每个 key 每 (\d+) 秒最多 (\d+) 次请求（当前窗口已用 (\d+) 次）$/, 'request rate limit exceeded: max $2 requests per $1s per key ($3 used in current window)'],
  [/^请求频率超限（分布式）：每个 key 每 (\d+) 秒最多 (\d+) 次请求$/, 'request rate limit exceeded (distributed): max $2 requests per $1s per key'],
  [/^网关总请求频率超限：每 (\d+) 秒最多 (\d+) 次请求（当前窗口已用 (\d+) 次）$/, 'gateway request rate limit exceeded: max $2 requests per $1s ($3 used in current window)'],
  [/^网关总请求频率超限（分布式）：每 (\d+) 秒最多 (\d+) 次请求$/, 'gateway request rate limit exceeded (distributed): max $2 requests per $1s'],
  [/^Token 频率超限：每个 key 每 (\d+) 秒最多 (\d+) Token（当前窗口已用 (\d+)，本次输入估算 (\d+)）$/, 'token rate limit exceeded: max $2 tokens per $1s per key ($3 used in current window, estimated input $4)'],
  [/^Token 频率超限（分布式）：每个 key 每 (\d+) 秒最多 (\d+) Token$/, 'token rate limit exceeded (distributed): max $2 tokens per $1s per key'],
  [/^网关总 Token 频率超限：每 (\d+) 秒最多 (\d+) Token（当前窗口已用 (\d+)，本次输入估算 (\d+)）$/, 'gateway token rate limit exceeded: max $2 tokens per $1s ($3 used in current window, estimated input $4)'],
  [/^网关总 Token 频率超限（分布式）：每 (\d+) 秒最多 (\d+) Token$/, 'gateway token rate limit exceeded (distributed): max $2 tokens per $1s'],
  [/^每日请求限额超限：每个 key 每天最多 (\d+) 次请求（今日已用 (\d+) 次，(.+?)）$/, 'daily request quota exceeded: max $1 requests per key per day ($2 used today, $3)'],
  [/^网关每日请求限额超限：每天最多 (\d+) 次请求（今日已用 (\d+) 次，(.+?)）$/, 'gateway daily request quota exceeded: max $1 requests per day ($2 used today, $3)'],
  [/^每日请求限额超限（分布式）：每个 key 每天最多 (\d+) 次请求$/, 'daily request quota exceeded (distributed): max $1 requests per key per day'],
  [/^网关每日请求限额超限（分布式）：每天最多 (\d+) 次请求$/, 'gateway daily request quota exceeded (distributed): max $1 requests per day'],
  [/^每日 Token 限额超限：每个 key 每天最多 (\d+) Token（今日已用 (\d+)，本次输入估算 (\d+)，(.+?)）$/, 'daily token quota exceeded: max $1 tokens per key per day ($2 used today, estimated input $3, $4)'],
  [/^网关每日 Token 限额超限：每天最多 (\d+) Token（今日已用 (\d+)，本次输入估算 (\d+)，(.+?)）$/, 'gateway daily token quota exceeded: max $1 tokens per day ($2 used today, estimated input $3, $4)'],
  [/^每日 Token 限额超限（分布式）：每个 key 每天最多 (\d+) Token$/, 'daily token quota exceeded (distributed): max $1 tokens per key per day'],
  [/^网关每日 Token 限额超限（分布式）：每天最多 (\d+) Token$/, 'gateway daily token quota exceeded (distributed): max $1 tokens per day'],
  [/^每月请求限额超限：每个 key 每月最多 (\d+) 次请求（本月已用 (\d+) 次，(.+?)）$/, 'monthly request quota exceeded: max $1 requests per key per month ($2 used this month, $3)'],
  [/^网关每月请求限额超限：每月最多 (\d+) 次请求（本月已用 (\d+) 次，(.+?)）$/, 'gateway monthly request quota exceeded: max $1 requests per month ($2 used this month, $3)'],
  [/^每月请求限额超限（分布式）：每个 key 每月最多 (\d+) 次请求$/, 'monthly request quota exceeded (distributed): max $1 requests per key per month'],
  [/^网关每月请求限额超限（分布式）：每月最多 (\d+) 次请求$/, 'gateway monthly request quota exceeded (distributed): max $1 requests per month'],
  [/^每月 Token 限额超限：每个 key 每月最多 (\d+) Token（本月已用 (\d+)，本次输入估算 (\d+)，(.+?)）$/, 'monthly token quota exceeded: max $1 tokens per key per month ($2 used this month, estimated input $3, $4)'],
  [/^网关每月 Token 限额超限：每月最多 (\d+) Token（本月已用 (\d+)，本次输入估算 (\d+)，(.+?)）$/, 'gateway monthly token quota exceeded: max $1 tokens per month ($2 used this month, estimated input $3, $4)'],
  [/^每月 Token 限额超限（分布式）：每个 key 每月最多 (\d+) Token$/, 'monthly token quota exceeded (distributed): max $1 tokens per key per month'],
  [/^网关每月 Token 限额超限（分布式）：每月最多 (\d+) Token$/, 'gateway monthly token quota exceeded (distributed): max $1 tokens per month'],

  // Organization aggregate limits.
  [/^组织「(.*?)」并发已达上限 (\d+)$/, 'organization "$1" concurrency limit reached ($2)'],
  [/^组织「(.*?)」每分钟请求上限 (\d+) 已用尽$/, 'organization "$1" per-minute request limit ($2) exhausted'],
  [/^组织「(.*?)」每分钟 Token 上限 (\d+) 已用尽$/, 'organization "$1" per-minute token limit ($2) exhausted'],
  [/^组织「(.*?)」每日请求上限 (\d+) 已用尽$/, 'organization "$1" daily request limit ($2) exhausted'],
  [/^组织「(.*?)」每日 Token 上限 (\d+) 已用尽$/, 'organization "$1" daily token limit ($2) exhausted'],
  [/^组织「(.*?)」每月请求上限 (\d+) 已用尽$/, 'organization "$1" monthly request limit ($2) exhausted'],
  [/^组织「(.*?)」每月 Token 上限 (\d+) 已用尽$/, 'organization "$1" monthly token limit ($2) exhausted'],

  // Per-upstream limits.
  [/^上游实例并发已达上限 (\d+)$/, 'upstream concurrency limit reached ($1)'],
  [/^上游实例每分钟请求上限 (\d+) 已用尽$/, 'upstream per-minute request limit ($1) exhausted'],
  [/^上游实例每分钟 Token 上限 (\d+) 已用尽$/, 'upstream per-minute token limit ($1) exhausted'],

  // Budget limits.
  [/^API Key「(.*?)」累计预算已用尽（已花费 \$([\d.]+) \/ 预算 \$([\d.]+)）$/, 'API key "$1" total budget exhausted ($$$2 spent / budget $$$3)'],
  [/^API Key「(.*?)」每日预算已用尽（今日已花费 \$([\d.]+) \/ 预算 \$([\d.]+)）$/, 'API key "$1" daily budget exhausted ($$$2 spent today / budget $$$3)'],
  [/^API Key「(.*?)」每月预算已用尽（本月已花费 \$([\d.]+) \/ 预算 \$([\d.]+)）$/, 'API key "$1" monthly budget exhausted ($$$2 spent this month / budget $$$3)'],
  [/^团队「(.*?)」每日预算已用尽（今日已花费 \$([\d.]+) \/ 预算 \$([\d.]+)）$/, 'team "$1" daily budget exhausted ($$$2 spent today / budget $$$3)'],
  [/^团队「(.*?)」每月预算已用尽（本月已花费 \$([\d.]+) \/ 预算 \$([\d.]+)）$/, 'team "$1" monthly budget exhausted ($$$2 spent this month / budget $$$3)'],
  [/^组织「(.*?)」每日预算已用尽（今日已花费 \$([\d.]+) \/ 预算 \$([\d.]+)）$/, 'organization "$1" daily budget exhausted ($$$2 spent today / budget $$$3)'],
  [/^组织「(.*?)」每月预算已用尽（本月已花费 \$([\d.]+) \/ 预算 \$([\d.]+)）$/, 'organization "$1" monthly budget exhausted ($$$2 spent this month / budget $$$3)'],

  // Upstream request failures that flow into retry/failure logs.
  [/^配置未加载$/, 'configuration not loaded'],
  [/^上游 URL 无效：(.*)$/, 'invalid upstream URL: $1'],
  [/^创建上游请求失败：(.*)$/, 'failed to create upstream request: $1'],
  [/^AWS SigV4 签名失败：(.*)$/, 'AWS SigV4 signing failed: $1'],
  [/^模型请求超过超时上限$/, 'model request exceeded timeout limit'],
  [/^上游 (\d+)s 无响应$/, 'no response from upstream for $1s'],
  [/^连接上游超时（(\d+)ms）$/, 'upstream connection timed out ($1ms)'],
  [/^HTTP (\d+)（(.*?)）$/, 'HTTP $1 ($2)'],
  [/^上游失败$/, 'upstream failed'],
  [/^模型输出未通过内容安全审核$/, 'model output failed content moderation'],

  // Guardrails, hooks and moderation details.
  [/^请求疑似包含提示词注入内容，已被护栏拦截$/, 'request suspected of prompt injection; blocked by guardrail'],
  [/^请求内容命中内容安全策略，已被拦截$/, 'request content matched content safety policy; blocked'],
  [/^提示词长度超过上限 (\d+) 字符$/, 'prompt length exceeds limit of $1 characters'],
  [/^请求内容未通过内容安全审核(.*)$/, (m, cats) => {
    const c = String(cats || '').replace(/^（/, '(').replace(/）$/, ')');
    return 'request content failed content moderation' + (c ? ' ' + c : '');
  }],
  [/^内容审核服务暂不可用，请稍后重试$/, 'content moderation service unavailable; try again later'],
  [/^外部策略钩子不可用且 failureMode=closed，已拒绝请求$/, 'external policy hook unavailable and failureMode=closed; request rejected'],
  [/^前置策略钩子改写后的请求体无效或试图切换模型$/, 'request body rewritten by pre-policy hook is invalid or attempts to switch model'],
  [/^hook 响应不是有效 JSON：(.*)$/, 'hook response is not valid JSON: $1'],
  [/^hook 返回了不支持的 action：(.*)$/, 'hook returned unsupported action: $1'],
  [/^审核服务请求失败：(.*)$/, 'moderation service request failed: $1'],
  [/^审核服务返回 HTTP (\d+)：(.*)$/, 'moderation service returned HTTP $1: $2'],
  [/^审核服务响应无效：(.*)$/, 'moderation service response invalid: $1'],

  // Prometheus / direct collector transport errors.
  [/^请求超时（(\d+)ms）$/, 'request timed out ($1ms)'],
  [/^创建请求失败：(.*)$/, 'failed to create request: $1'],
  [/^响应错误：(.*)$/, 'response error: $1'],
  [/^响应过大$/, 'response too large'],
  [/^HTTP (\d+)：(.*)$/, 'HTTP $1: $2'],
  [/^Prometheus 地址无效：(.*)$/, 'invalid Prometheus address: $1'],
  [/^Prometheus 请求创建失败：(.*)$/, 'failed to create Prometheus request: $1'],
  [/^Prometheus 查询超时（(\d+)ms）$/, 'Prometheus query timed out ($1ms)'],
  [/^Prometheus 请求失败：请求已取消$/, 'Prometheus request failed: request canceled'],
  [/^Prometheus 请求失败：(.*)$/, 'Prometheus request failed: $1'],
  [/^Prometheus 响应错误：(.*)$/, 'Prometheus response error: $1'],
  [/^Prometheus 响应过大$/, 'Prometheus response too large'],
  [/^Prometheus HTTP (\d+)：(.*)$/, 'Prometheus HTTP $1: $2'],
  [/^Prometheus 返回的不是有效 JSON$/, 'Prometheus response is not valid JSON'],
  [/^Prometheus 查询失败：(.*)$/, 'Prometheus query failed: $1'],
  [/^IP 段无效：(.*)$/, 'invalid IP range: $1'],
  [/^IP 段 (.*?) 过大（最多展开 (\d+) 个地址）$/, 'IP range $1 too large (max $2 addresses)'],
  [/^IP 段无效（起止 IP 前三段需一致）：(.*)$/, 'invalid IP range (first three octets must match): $1'],
  [/^实例标识过长：(.*)$/, 'instance target too long: $1'],
  [/^实例标识包含控制字符$/, 'instance target contains control characters'],
  [/^实例标识数量不能超过 (\d+) 个$/, 'instance target count cannot exceed $1'],
  [/^NPU 卡号范围无效：(.*)$/, 'invalid accelerator chip range: $1'],
  [/^NPU 卡号范围过大：(.*)$/, 'accelerator chip range too large: $1'],
  [/^NPU 卡号过长：(.*)$/, 'accelerator chip list too long: $1'],

  // Hook / OAuth / TLS / semantic errors.
  [/^hook HTTP (\d+)$/, 'hook HTTP $1'],
  [/^构造 OAuth 令牌请求失败：(.*)$/, 'failed to build OAuth token request: $1'],
  [/^OAuth 令牌请求失败：(.*)$/, 'OAuth token request failed: $1'],
  [/^OAuth 令牌端点返回 HTTP (\d+)：(.*)$/, 'OAuth token endpoint returned HTTP $1: $2'],
  [/^OAuth 令牌响应无效（缺少 access_token）$/, 'OAuth token response invalid (missing access_token)'],
  [/^awsSigV4 配置不完整$/, 'awsSigV4 configuration incomplete'],
  [/^自定义 CA 文件不含有效 PEM 证书$/, 'custom CA file contains no valid PEM certificate'],
  [/^读取自定义 CA 失败：(.*)$/, 'failed to read custom CA: $1'],
  [/^embedding 请求失败：(.*)$/, 'embedding request failed: $1'],
  [/^embedding 服务返回 HTTP (\d+)：(.*)$/, 'embedding service returned HTTP $1: $2'],
  [/^embedding 响应无效：(.*)$/, 'embedding response invalid: $1'],
  [/^embedding 响应缺少 embedding 向量$/, 'embedding response missing embedding vector'],
  [/^rerank 请求失败：(.*)$/, 'rerank request failed: $1'],
  [/^rerank 服务返回 HTTP (\d+)：(.*)$/, 'rerank service returned HTTP $1: $2'],
  [/^rerank 响应无效：(.*)$/, 'rerank response invalid: $1'],
  [/^rerank 响应缺少 scores\/results$/, 'rerank response missing scores/results'],
  [/^未配置 semantic embedding 提供方$/, 'semantic embedding provider not configured'],
  [/^不支持的 semantic embedding mode：(.*)$/, 'unsupported semantic embedding mode: $1'],

  // Distributed Redis / auth provider errors.
  [/^redis 地址未配置$/, 'redis address not configured'],
  [/^redis Sentinel 未配置 masterName\/redisSentinelAddrs$/, 'redis Sentinel requires masterName/redisSentinelAddrs'],
  [/^distributed 需要配置 redisAddr \/ redisAddrs \/ redisSentinelAddrs$/, 'distributed requires redisAddr / redisAddrs / redisSentinelAddrs'],
  [/^不支持的 distributed\.backend：(.*)$/, 'unsupported distributed.backend: $1'],
  [/^redis float 响应无效$/, 'invalid redis float response'],
  [/^Sentinel 返回的 master 地址无效$/, 'Sentinel returned an invalid master address'],
  [/^Sentinel 返回空 master 地址$/, 'Sentinel returned an empty master address'],
  [/^没有可用的 Redis Sentinel 节点$/, 'no Redis Sentinel node available'],
  [/^Redis TLS CA 文件不含有效 PEM 证书$/, 'Redis TLS CA file contains no valid PEM certificate'],
  [/^读取 Redis TLS CA 文件失败：(.*)$/, 'failed to read Redis TLS CA file: $1'],
  [/^LDAP 用户名或密码错误$/, 'LDAP username or password incorrect'],
  [/^LDAP 用户不存在$/, 'LDAP user not found'],
  [/^LDAP URL 无效$/, 'invalid LDAP URL'],
  [/^LDAP 用户搜索匹配到多个条目，请收紧 userFilter$/, 'LDAP user search matched multiple entries; narrow userFilter'],
  [/^OAuth 令牌请求失败：(.*)$/, 'OAuth token request failed: $1'],
  [/^OAuth 令牌端点返回 HTTP (\d+)：(.*)$/, 'OAuth token endpoint returned HTTP $1: $2'],
  [/^OAuth 令牌响应无效（缺少 access_token）$/, 'OAuth token response invalid (missing access_token)'],
  [/^OIDC 登录未启用$/, 'OIDC login is not enabled'],
  [/^OIDC 用户身份无效$/, 'OIDC user identity is invalid'],
  [/^OIDC nonce 校验失败$/, 'OIDC nonce verification failed'],
  [/^OIDC Token 响应缺少 id_token$/, 'OIDC token response missing id_token'],
  [/^OIDC Discovery 缺少 authorization_endpoint\/token_endpoint$/, 'OIDC discovery missing authorization_endpoint/token_endpoint'],

  [/^端口 (\d+) 已被占用$/, 'port $1 is already in use'],
  [/^无权限监听 (.*)$/, 'permission denied listening on $1'],
  [/^监听端口 (\d+) 启动失败：(.*)$/, 'failed to start listener port $1: $2'],

  // Watchdog health issues.
  [/^事件循环延迟 ([\d.]+)ms ≥ (.+?) ms$/, 'event loop lag $1ms ≥ $2 ms'],
  [/^内存 RSS (.+?) MB 超过上限 (.+?) MB$/, 'memory RSS $1 MB exceeds limit $2 MB'],
  [/^(watchdog:\s*)?连续 (\d+) 次检测异常：(.*)$/, (m, prefix, n, rest) => `${prefix || ''}${n} consecutive anomalies: ${rest.split('；').map((x) => translateLogDetail(x)).join('; ')}`],

  // Collector details.
  [/^未在 \/metrics 中找到 vLLM 指标（running \/ waiting \/ kv cache）$/, 'no vLLM metrics found in /metrics (running / waiting / kv cache)'],
  [/^，vLLM 指标改用网关本地飞行中 Token 估算$/, '; falling back to gateway local in-flight token estimate'],
  [/^，vLLM 指标回退到普罗米修斯$/, '; falling back to Prometheus for vLLM metrics'],
  [/^开放模型：全部$/, 'models: all'],
  [/^开放模型：(.*)$/, 'models: $1'],
  [/^模型：全部$/, 'models: all'],
  [/^模型：(.*)$/, (m, list) => `models: ${String(list).replace(/、/g, ', ')}`],
];

const I18N_LOG_RULES = [
  [/^\[系统\] 主端口同时作为模型监听端口（(.*?)）$/, (m, detail) => `[System] Main port also serves as a model listener port (${translateLogDetail(detail)})`],
  [/^\[系统\] 模型监听端口已开启：http:\/\/(.*?)（(.*?)）$/, (m, addr, detail) => `[System] Model listener port opened: http://${addr} (${translateLogDetail(detail)})`],
  [/^\[系统\] 模型监听端口 (\d+) 开放范围已更新（(.*?)）$/, (m, port, detail) => `[System] Model listener port ${port} exposure updated (${translateLogDetail(detail)})`],
  [/^\[限流\] \[([^\]]*)\] 模型=(.*?) 拒绝（([^）]*)）：(.*)$/, (m, tr, model, scope, detail) => `[Rate limit] [${tr}] model=${model} rejected (${scope}): ${translateLogDetail(detail)}`],
  [/^\[组织限流\] \[([^\]]*)\] org=(.*?) 拒绝（([^）]*)）：(.*)$/, (m, tr, org, scope, detail) => `[Org rate limit] [${tr}] org=${org} rejected (${scope}): ${translateLogDetail(detail)}`],
  [/^\[上游限流\] \[([^\]]*)\] (.*)$/, (m, tr, detail) => `[Upstream rate limit] [${tr}] ${translateLogDetail(detail)}`],
  [/^\[预算\] \[([^\]]*)\] (.*)$/, (m, tr, detail) => `[Budget] [${tr}] ${translateLogDetail(detail)}`],
  [/^\[连接池\] (?:\[([^\]]*)\] )?实例「(.*?)」(.*)$/, (m, tr, id, detail) => {
    const clean = String(detail || '').replace(/^实例「[^」]*」/, '');
    return `[Pool]${tr ? ` [${tr}]` : ''} upstream "${id}" ${translateLogDetail(clean)}`;
  }],
  [/^\[重试\] \[([^\]]*)\] model=(.*?) 上游「(.*?)」调用失败（(.*?)），切换到其他实例重试（第 (\d+)\/(\d+) 次尝试失败）$/, (m, tr, model, up, detail, attempt, max) => `[Retry] [${tr}] model=${model} upstream "${up}" failed (${translateLogDetail(detail)}), trying another upstream (attempt ${attempt}/${max} failed)`],
  [/^\[失败\] \[([^\]]*)\] model=(.*?) → (.*?) 上游异常：(.*?) total=(.*?) attempts=(\d+)$/, (m, tr, model, up, detail, total, attempts) => `[Failed] [${tr}] model=${model} → ${up} upstream error: ${translateLogDetail(detail)} total=${total} attempts=${attempts}`],
  [/^\[熔断\] 实例「(.*?)」请求失败：(.*?)，进入 (\d+)ms 冷却$/, (m, name, detail, ms) => `[Circuit] upstream "${name}" request failed: ${translateLogDetail(detail)}; cooling down for ${ms}ms`],
  [/^\[护栏\] \[([^\]]*)\] model=(.*?) 拦截（([^）]*)）：(.*)$/, (m, tr, model, code, detail) => `[Guardrail] [${tr}] model=${model} blocked (${code}): ${translateLogDetail(detail)}`],
  [/^\[忙闲时\] \[([^\]]*)\] Key「(.*?)」在忙时访问仅闲时模型「(.*?)」被拒绝$/, (m, tr, key, model) => `[Schedule] [${tr}] key "${key}" denied access to off-peak-only model "${model}" during busy hours`],
  [/^\[语义缓存\] \[([^\]]*)\] embedding 失败：(.*)$/, (m, tr, detail) => `[Semantic cache] [${tr}] embedding failed: ${translateLogDetail(detail)}`],
  [/^\[语义缓存\] embedding 失败（(.*?)），跳过语义缓存$/, (m, detail) => `[Semantic cache] embedding failed (${translateLogDetail(detail)}); skipping semantic cache`],
  [/^\[报表\] (自动)?开始记录「(.*?)」((?:（.*?）)?)，最长记录 (.*)$/, (m, auto, name, trig, dur) => {
    const d = String(dur).trim().replace(/^(\d+)\s*秒$/, '$1s').replace(/^(\d+)\s*分钟$/, '$1m').replace(/^(\d+)\s*小时$/, '$1h');
    return `[Report] ${auto ? 'auto-started' : 'started'} recording "${name}"${trig || ''}, max duration ${d}`;
  }],
  [/^\[审核\] \[([^\]]*)\] model=(.*?) 审核服务调用失败（fail-open）：(.*)$/, (m, tr, model, detail) => `[Moderation] [${tr}] model=${model} moderation service failed (fail-open): ${translateLogDetail(detail)}`],
  [/^\[审核\] \[([^\]]*)\] 输出审核失败（fail-open）：(.*)$/, (m, tr, detail) => `[Moderation] [${tr}] output moderation failed (fail-open): ${translateLogDetail(detail)}`],
  [/^\[钩子\] \[([^\]]*)\] model=(.*?) 前置钩子调用失败：(.*?)（failureMode=(.*?)）$/, (m, tr, model, detail, mode) => `[Hook] [${tr}] model=${model} pre-hook call failed: ${translateLogDetail(detail)} (failureMode=${mode})`],
  [/^\[钩子\] \[([^\]]*)\] model=(.*?) 后置钩子调用失败：(.*?)（failureMode=(.*?)）$/, (m, tr, model, detail, mode) => `[Hook] [${tr}] model=${model} post-hook call failed: ${translateLogDetail(detail)} (failureMode=${mode})`],
  [/^\[对冲\] \[([^\]]*)\] 实例「(.*?)」连接池排队失败，跳过：(.*)$/, (m, tr, id, detail) => `[Hedge] [${tr}] upstream "${id}" connection pool queue failed, skipped: ${translateLogDetail(detail)}`],
  [/^\[对冲\] \[([^\]]*)\] 实例「(.*?)」(.*?)，跳过$/, (m, tr, id, detail) => `[Hedge] [${tr}] upstream "${id}" ${translateLogDetail(detail)}, skipped`],
  [/^\[看门狗\] 检测到异常（(.*?)），连续 (\d+)\/(\d+) 次$/, (m, issues, streak, threshold) => `[Watchdog] anomaly detected (${String(issues).split('；').map((x) => translateLogDetail(x)).join('; ')}), consecutive ${streak}/${threshold}`],
  [/^\[看门狗\] 连续 (\d+) 次检测异常：(.*?)，触发自愈重启$/, (m, streak, issues) => `[Watchdog] ${streak} consecutive anomalies: ${String(issues).split('；').map((x) => translateLogDetail(x)).join('; ')}; triggering self-healing restart`],
  [/^\[采集\] 实例「(.*?)」metrics 地址无效：(.*)$/, (m, name, detail) => `[Collector] upstream "${name}" invalid metrics URL: ${translateLogDetail(detail)}`],
  [/^\[采集\] 实例「(.*?)」直连 \/metrics 失败：(.*?)(，vLLM 指标改用网关本地飞行中 Token 估算|，vLLM 指标回退到普罗米修斯)?$/, (m, name, detail, fb) => {
    let suffix = '';
    if (fb) suffix = fb.includes('本地') ? '; falling back to gateway local in-flight token estimate' : '; falling back to Prometheus for vLLM metrics';
    return `[Collector] upstream "${name}" direct /metrics failed: ${translateLogDetail(detail)}${suffix}`;
  }],
  [/^\[采集\] 实例「(.*?)」vLLM 普罗指标已恢复（(\d+)ms）$/, (m, name, ms) => `[Collector] upstream "${name}" vLLM Prometheus metrics recovered (${ms}ms)`],
  [/^\[采集\] 实例「(.*?)」NPU 查询模板解析失败：(.*)$/, (m, name, detail) => `[Collector] upstream "${name}" NPU query template parse failed: ${translateLogDetail(detail)}`],
  [/^\[采集\] 实例「(.*?)」vLLM 查询解析失败：(.*)$/, (m, name, detail) => `[Collector] upstream "${name}" vLLM query parse failed: ${translateLogDetail(detail)}`],
  [/^\[采集\] 普罗数据源「(.*?)」查询失败：(.*)$/, (m, name, detail) => `[Collector] Prometheus datasource "${name}" query failed: ${translateLogDetail(detail)}`],
  [/^\[采集\] 实例「(.*?)」指标 (.*?)(（target .*?）)?\s*无数据（数据源「(.*?)」）。请检查数据源查询模板、target 或对应 exporter 是否上报该指标。$/, (m, name, metric, target, ds) => {
    const t = target ? String(target).replace(/^（/, ' (').replace(/）$/, ')') : '';
    return `[Collector] upstream "${name}" metric ${metric}${t} has no data (datasource "${ds}"). Check the datasource query template, target, or whether the exporter reports this metric.`;
  }],
  [/^\[集群\] cluster\.enabled=true 但未设置 AIRU_CLUSTER_SECRET，集群同步已禁用（请设置共享密钥后重启）$/, '[Cluster] cluster.enabled=true but AIRU_CLUSTER_SECRET is not set; cluster sync disabled (set the shared secret and restart)'],
  [/^\[安全\] 配置文件 auth 段包含明文登录密码，建议改用 AIRU_ADMIN_PASSWORD \/ AIRU_SUPER_PASSWORD 环境变量，或登录修改密码后从配置文件中移除明文密码$/, '[Security] config file auth section contains plaintext login passwords; prefer AIRU_ADMIN_PASSWORD / AIRU_SUPER_PASSWORD env vars, or sign in, change passwords and remove them from the config file'],
  [/^\[系统\] 正在停止服务（(.*?)），最多等待 (\d+)ms 让在途请求结束…$/, (m, reason, ms) => `[System] Stopping service (${translateLogDetail(reason)}), waiting up to ${ms}ms for in-flight requests to finish…`],
  [/^\[系统\] 服务已停止（(.*?)）$/, (m, reason) => `[System] Service stopped (${translateLogDetail(reason)})`],
  [/^\[系统\] 模型监听端口 (\d+) 服务异常：(.*)$/, (m, port, detail) => `[System] Model listener port ${port} failed: ${translateLogDetail(detail)}`],
  [/^\[系统\] 主监听端口服务异常：(.*)$/, (m, detail) => `[System] Main listener port failed: ${translateLogDetail(detail)}`],
  [/^\[上游\] 实例「(.*?)」TLS 配置加载失败：(.*?)（已降级为默认 TLS 传输）$/, (m, name, detail) => `[Upstream] Upstream "${name}" TLS config failed to load: ${translateLogDetail(detail)} (falling back to default TLS transport)`],
  [/^\[模型发现\] 实例 (.*?) 探测 \/v1\/models 失败：(.*)$/, (m, id, detail) => `[Discovery] upstream ${id} probe /v1/models failed: ${translateLogDetail(detail)}`],
  [/^\[路由\] \[([^\]]*)\] 模型「(.*?)」未在当前端口(.*?)开放（当前端口可用模型：(.*?)）$/, (m, tr, model, port, avail) => `[Route] [${tr}] model "${model}" is not exposed on the current port${port} (models available on this port: ${avail === '无' ? 'none' : String(avail).replace(/、/g, ', ')})`],
  [/^\[API Key\] \[([^\]]*)\] Key「(.*?)」不允许访问模型「(.*?)」$/, (m, tr, key, model) => `[API Key] [${tr}] key "${key}" is not allowed to access model "${model}"`],
  [/^\[分布式\] 初始化失败：(.*)$/, (m, detail) => `[Distributed] Initialization failed: ${translateLogDetail(detail)}`],
  [/^\[OIDC\] 初始化失败：(.*)$/, (m, detail) => `[OIDC] Initialization failed: ${translateLogDetail(detail)}`],
  [/^\[JWT\] 初始化失败：(.*)$/, (m, detail) => `[JWT] Initialization failed: ${translateLogDetail(detail)}`],
  [/^\[登录\] LDAP 认证失败（(.*?)）：(.*)$/, (m, user, detail) => `[Login] LDAP authentication failed (${user}): ${translateLogDetail(detail)}`],
  [/^\[登录\] 用户「(.*?)」登录成功（(.*?)，(.*?)）$/, (m, user, method, ip) => `[Login] User "${user}" signed in (${method === 'password' ? 'password' : method}, ${ip})`],
  [/^\[登录\] 用户「(.*?)」修改密码成功$/, (m, user) => `[Login] User "${user}" changed password`],
];

function translateLogDetail(text) {
  if (!text || !logHasCJK(text)) return text;
  const input = String(text);
  let out = input;
  for (const [re, rep] of I18N_LOG_DETAIL_RULES) {
    if (re.test(out)) {
      out = out.replace(re, rep);
      break;
    }
  }
  if (out === input) {
    try { out = translateTextValue(input); } catch (e) { out = input; }
  }
  if (logHasCJK(out)) {
    try { out = translateByPhrases(out); } catch (e) { /* ignore */ }
  }
  return out;
}

function translateLogFragment(text) {
  if (!text || (state && state.lang === 'zh')) return text;
  let out = String(text);
  if (!logHasCJK(out)) return out;
  out = translateLogDetail(out);
  if (logHasCJK(out)) out = translateLogText(out);
  return out;
}

function translateLogText(text) {
  if (!text || (state && state.lang === 'zh')) return text;
  const input = String(text);
  if (!logHasCJK(input)) return input;
  let out = input;
  for (const [re, rep] of I18N_LOG_RULES) {
    if (re.test(out)) {
      out = out.replace(re, rep);
      break;
    }
  }
  if (out === input) {
    out = out.replace(/ error=([\s\S]+)$/, (m, err) => (logHasCJK(err) ? ' error=' + translateLogDetail(err) : m));
    try { out = translateTextValue(out); } catch (e) { out = input; }
  }
  if (logHasCJK(out)) {
    try { out = translateByPhrases(out); } catch (e) { /* ignore */ }
  }
  out = out.replace(/、/g, ', ').replace(/（/g, ' (').replace(/）/g, ') ').replace(/  +/g, ' ').trim();
  return out;
}
