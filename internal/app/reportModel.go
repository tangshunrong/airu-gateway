package app

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/stats"
	"github.com/tangshunrong/airu-gateway/internal/util"
)

const (
	HistoryBucketMs   = int64(60000)
	maxSeriesPoints   = 360
	reportSessionIDRe = `^[A-Za-z0-9_-]{1,80}$`
)

var ttftHistBoundsMs = stats.TtftHistBoundsMs

func ttftHistLen() int { return len(ttftHistBoundsMs) + 1 }

type PointModel struct {
	Completed    int64   `json:"completed"`
	Success      int64   `json:"success"`
	Errors       int64   `json:"errors"`
	ClientErrors int64   `json:"clientErrors"`
	ClientAborts int64   `json:"clientAborts"`
	TokensIn     int64   `json:"tokensIn"`
	TokensOut    int64   `json:"tokensOut"`
	TtftCount    int64   `json:"ttftCount"`
	TtftSum      float64 `json:"ttftSum"`
	ActiveMax    int64   `json:"activeMax"`
}

type PointUpstream struct {
	Attempts          int64   `json:"attempts"`
	Tokens            int64   `json:"tokens"`
	Errors            int64   `json:"errors"`
	ActiveMax         int64   `json:"activeMax"`
	InflightTokensMax int64   `json:"inflightTokensMax"`
	ScoreSum          float64 `json:"scoreSum"`
	ScoreSamples      int64   `json:"scoreSamples"`
	OverloadedSamples int64   `json:"overloadedSamples"`
	CoolingSamples    int64   `json:"coolingSamples"`
	Samples           int64   `json:"samples"`
	PoolQueuedMax     int64   `json:"poolQueuedMax"`
	PoolLimitMin      int64   `json:"poolLimitMin"`
}

type PointResources struct {
	RssMbMax          float64 `json:"rssMbMax"`
	HeapUsedMbMax     float64 `json:"heapUsedMbMax"`
	EventLoopLagMsMax float64 `json:"eventLoopLagMsMax"`
}

type Point struct {
	T                       int64                    `json:"t"`
	DtMs                    int64                    `json:"dtMs"`
	Samples                 int64                    `json:"samples"`
	Active                  float64                  `json:"active"`
	ActiveMax               int64                    `json:"activeMax"`
	ActiveStreams           float64                  `json:"activeStreams"`
	ActiveStreamsMax        int64                    `json:"activeStreamsMax"`
	ActiveTokens            float64                  `json:"activeTokens"`
	ActiveTokensMax         int64                    `json:"activeTokensMax"`
	Completed               int64                    `json:"completed"`
	Success                 int64                    `json:"success"`
	Errors                  int64                    `json:"errors"`
	ClientErrors            int64                    `json:"clientErrors"`
	ClientAborts            int64                    `json:"clientAborts"`
	Retries                 int64                    `json:"retries"`
	TokensIn                int64                    `json:"tokensIn"`
	TokensOut               int64                    `json:"tokensOut"`
	TtftCount               int64                    `json:"ttftCount"`
	TtftSum                 float64                  `json:"ttftSum"`
	TtftHist                []int64                  `json:"ttftHist"`
	StatusCodes             map[string]int64         `json:"statusCodes"`
	RateLimited             int64                    `json:"rateLimited"`
	RateLimitedScopes       map[string]int64         `json:"rateLimitedScopes"`
	RateLimitActive         float64                  `json:"rateLimitActive"`
	RateLimitActiveKeys     int64                    `json:"rateLimitActiveKeys"`
	RateLimitWindowRequests float64                  `json:"rateLimitWindowRequests"`
	RateLimitWindowTokens   float64                  `json:"rateLimitWindowTokens"`
	Models                  map[string]PointModel    `json:"models"`
	Upstreams               map[string]PointUpstream `json:"upstreams"`
	Resources               PointResources           `json:"resources"`
}

func emptyPoint(t int64) Point {
	hist := make([]int64, ttftHistLen())
	return Point{
		T:                 t,
		TtftHist:          hist,
		StatusCodes:       map[string]int64{},
		RateLimitedScopes: emptyRateScopes(),
		Models:            map[string]PointModel{},
		Upstreams:         map[string]PointUpstream{},
	}
}

func normalizePointMaps(p *Point) {
	if p == nil {
		return
	}
	if len(p.TtftHist) < ttftHistLen() {
		h := make([]int64, ttftHistLen())
		copy(h, p.TtftHist)
		p.TtftHist = h
	}
	if p.StatusCodes == nil {
		p.StatusCodes = map[string]int64{}
	}
	if p.RateLimitedScopes == nil {
		p.RateLimitedScopes = emptyRateScopes()
	}
	if p.Models == nil {
		p.Models = map[string]PointModel{}
	}
	if p.Upstreams == nil {
		p.Upstreams = map[string]PointUpstream{}
	}
}

func mergePointInto(dst *Point, src *Point) {
	if dst == nil || src == nil {
		return
	}
	normalizePointMaps(dst)
	normalizePointMaps(src)
	if dst.T == 0 && src.T != 0 {
		dst.T = src.T
	}
	oldSamples := dst.Samples
	srcSamples := src.Samples
	totalSamples := oldSamples + srcSamples
	mergeAvg := func(dstV *float64, srcV float64) {
		if totalSamples > 0 {
			*dstV = (*dstV*float64(oldSamples) + srcV*float64(srcSamples)) / float64(totalSamples)
		}
	}
	mergeAvg(&dst.Active, src.Active)
	mergeAvg(&dst.ActiveStreams, src.ActiveStreams)
	mergeAvg(&dst.ActiveTokens, src.ActiveTokens)
	mergeAvg(&dst.RateLimitActive, src.RateLimitActive)
	mergeAvg(&dst.RateLimitWindowRequests, src.RateLimitWindowRequests)
	mergeAvg(&dst.RateLimitWindowTokens, src.RateLimitWindowTokens)
	dst.Samples = totalSamples
	dst.DtMs += src.DtMs
	maxInt64 := func(a, b int64) int64 {
		if a > b {
			return a
		}
		return b
	}
	dst.ActiveMax = maxInt64(dst.ActiveMax, src.ActiveMax)
	dst.ActiveStreamsMax = maxInt64(dst.ActiveStreamsMax, src.ActiveStreamsMax)
	dst.ActiveTokensMax = maxInt64(dst.ActiveTokensMax, src.ActiveTokensMax)
	dst.RateLimitActiveKeys = maxInt64(dst.RateLimitActiveKeys, src.RateLimitActiveKeys)
	dst.Completed += src.Completed
	dst.Success += src.Success
	dst.Errors += src.Errors
	dst.ClientErrors += src.ClientErrors
	dst.ClientAborts += src.ClientAborts
	dst.Retries += src.Retries
	dst.TokensIn += src.TokensIn
	dst.TokensOut += src.TokensOut
	dst.TtftCount += src.TtftCount
	dst.TtftSum += src.TtftSum
	dst.RateLimited += src.RateLimited
	for i := 0; i < ttftHistLen(); i++ {
		dst.TtftHist[i] += src.TtftHist[i]
	}
	for k, v := range src.StatusCodes {
		dst.StatusCodes[k] += v
	}
	for _, scope := range rateRejectScopes {
		dst.RateLimitedScopes[scope] += src.RateLimitedScopes[scope]
	}
	for name, m := range src.Models {
		d := dst.Models[name]
		d.Completed += m.Completed
		d.Success += m.Success
		d.Errors += m.Errors
		d.ClientErrors += m.ClientErrors
		d.ClientAborts += m.ClientAborts
		d.TokensIn += m.TokensIn
		d.TokensOut += m.TokensOut
		d.TtftCount += m.TtftCount
		d.TtftSum += m.TtftSum
		d.ActiveMax = maxInt64(d.ActiveMax, m.ActiveMax)
		dst.Models[name] = d
	}
	for id, u := range src.Upstreams {
		d := dst.Upstreams[id]
		d.Attempts += u.Attempts
		d.Tokens += u.Tokens
		d.Errors += u.Errors
		d.ScoreSum += u.ScoreSum
		d.ScoreSamples += u.ScoreSamples
		d.OverloadedSamples += u.OverloadedSamples
		d.CoolingSamples += u.CoolingSamples
		d.Samples += u.Samples
		d.ActiveMax = maxInt64(d.ActiveMax, u.ActiveMax)
		d.InflightTokensMax = maxInt64(d.InflightTokensMax, u.InflightTokensMax)
		d.PoolQueuedMax = maxInt64(d.PoolQueuedMax, u.PoolQueuedMax)
		if u.PoolLimitMin > 0 {
			if d.PoolLimitMin == 0 || u.PoolLimitMin < d.PoolLimitMin {
				d.PoolLimitMin = u.PoolLimitMin
			}
		}
		dst.Upstreams[id] = d
	}
	if src.Resources.RssMbMax > dst.Resources.RssMbMax {
		dst.Resources.RssMbMax = src.Resources.RssMbMax
	}
	if src.Resources.HeapUsedMbMax > dst.Resources.HeapUsedMbMax {
		dst.Resources.HeapUsedMbMax = src.Resources.HeapUsedMbMax
	}
	if src.Resources.EventLoopLagMsMax > dst.Resources.EventLoopLagMsMax {
		dst.Resources.EventLoopLagMsMax = src.Resources.EventLoopLagMsMax
	}
}

func aggregatePoints(points []Point) Point {
	if len(points) == 0 {
		return emptyPoint(0)
	}
	out := emptyPoint(points[0].T)
	for i := range points {
		mergePointInto(&out, &points[i])
	}
	return out
}

func downsamplePoints(points []Point, maxPoints int) []Point {
	if len(points) <= maxPoints {
		return append([]Point(nil), points...)
	}
	chunk := int(math.Ceil(float64(len(points)) / float64(maxPoints)))
	out := make([]Point, 0, maxPoints)
	for i := 0; i < len(points); i += chunk {
		end := i + chunk
		if end > len(points) {
			end = len(points)
		}
		merged := emptyPoint(points[i].T)
		merged.T = points[i].T
		for j := i; j < end; j++ {
			mergePointInto(&merged, &points[j])
		}
		out = append(out, merged)
	}
	return out
}

func percentileFromHist(hist []int64, p float64) *float64 {
	var total int64
	for _, v := range hist {
		total += v
	}
	if total <= 0 {
		return nil
	}
	target := int64(math.Ceil(p * float64(total)))
	var acc int64
	for i, v := range hist {
		acc += v
		if acc >= target {
			var bound float64
			if i < len(ttftHistBoundsMs) {
				bound = ttftHistBoundsMs[i]
			} else {
				bound = ttftHistBoundsMs[len(ttftHistBoundsMs)-1]
			}
			return &bound
		}
	}
	last := ttftHistBoundsMs[len(ttftHistBoundsMs)-1]
	return &last
}

type ReportSummary struct {
	DurationMs         int64            `json:"durationMs"`
	StartAt            int64            `json:"startAt"`
	EndAt              int64            `json:"endAt"`
	Requests           int64            `json:"requests"`
	Success            int64            `json:"success"`
	Errors             int64            `json:"errors"`
	ClientErrors       int64            `json:"clientErrors"`
	ClientAborts       int64            `json:"clientAborts"`
	Retries            int64            `json:"retries"`
	SuccessRate        *float64         `json:"successRate"`
	ErrorRate          *float64         `json:"errorRate"`
	QpsAvg             float64          `json:"qpsAvg"`
	QpsPeak            float64          `json:"qpsPeak"`
	RpmAvg             float64          `json:"rpmAvg"`
	RpmPeak            float64          `json:"rpmPeak"`
	ActiveAvg          float64          `json:"activeAvg"`
	ActivePeak         int64            `json:"activePeak"`
	ActiveStreamsAvg   float64          `json:"activeStreamsAvg"`
	ActiveStreamsPeak  int64            `json:"activeStreamsPeak"`
	ActiveTokensAvg    float64          `json:"activeTokensAvg"`
	ActiveTokensPeak   int64            `json:"activeTokensPeak"`
	TokensIn           int64            `json:"tokensIn"`
	TokensOut          int64            `json:"tokensOut"`
	TokensTotal        int64            `json:"tokensTotal"`
	TpsAvg             float64          `json:"tpsAvg"`
	TpmAvg             float64          `json:"tpmAvg"`
	TpmPeak            float64          `json:"tpmPeak"`
	TtftCount          int64            `json:"ttftCount"`
	TtftAvgMs          *float64         `json:"ttftAvgMs"`
	TtftP50Ms          *float64         `json:"ttftP50Ms"`
	TtftP95Ms          *float64         `json:"ttftP95Ms"`
	RateLimited        int64            `json:"rateLimited"`
	RateLimitRate      *float64         `json:"rateLimitRate"`
	RateLimitedByScope map[string]int64 `json:"rateLimitedByScope"`
	StatusCodes        map[string]int64 `json:"statusCodes"`
	Resources          ReportResources  `json:"resources"`
}

type ReportResources struct {
	RssMbPeak          float64 `json:"rssMbPeak"`
	HeapUsedMbPeak     float64 `json:"heapUsedMbPeak"`
	EventLoopLagMsPeak float64 `json:"eventLoopLagMsPeak"`
}

type ReportModel struct {
	Name         string   `json:"name"`
	Completed    int64    `json:"completed"`
	Success      int64    `json:"success"`
	Errors       int64    `json:"errors"`
	ClientErrors int64    `json:"clientErrors"`
	ClientAborts int64    `json:"clientAborts"`
	SuccessRate  *float64 `json:"successRate"`
	TokensIn     int64    `json:"tokensIn"`
	TokensOut    int64    `json:"tokensOut"`
	TtftAvgMs    *float64 `json:"ttftAvgMs"`
	ActivePeak   int64    `json:"activePeak"`
	SharePct     float64  `json:"sharePct"`
}

type ReportUpstream struct {
	ID                 string   `json:"id"`
	Name               string   `json:"name"`
	Attempts           int64    `json:"attempts"`
	Tokens             int64    `json:"tokens"`
	Errors             int64    `json:"errors"`
	ActivePeak         int64    `json:"activePeak"`
	InflightTokensPeak int64    `json:"inflightTokensPeak"`
	AvgScore           *float64 `json:"avgScore"`
	OverloadedPct      float64  `json:"overloadedPct"`
	CoolingPct         float64  `json:"coolingPct"`
	PoolQueuedPeak     int64    `json:"poolQueuedPeak"`
	PoolLimitMin       *int64   `json:"poolLimitMin"`
	Samples            int64    `json:"samples"`
}

type ReportSeriesPoint struct {
	T             int64    `json:"t"`
	DtMs          int64    `json:"dtMs"`
	Active        float64  `json:"active"`
	ActiveMax     int64    `json:"activeMax"`
	ActiveStreams float64  `json:"activeStreams"`
	ActiveTokens  int64    `json:"activeTokens"`
	Completed     int64    `json:"completed"`
	Success       int64    `json:"success"`
	Errors        int64    `json:"errors"`
	ClientErrors  int64    `json:"clientErrors"`
	ClientAborts  int64    `json:"clientAborts"`
	Retries       int64    `json:"retries"`
	RateLimited   int64    `json:"rateLimited"`
	TokensIn      int64    `json:"tokensIn"`
	TokensOut     int64    `json:"tokensOut"`
	TtftAvgMs     *float64 `json:"ttftAvgMs"`
	Qps           float64  `json:"qps"`
	Rpm           float64  `json:"rpm"`
	Tps           float64  `json:"tps"`
}

type ReportRecommendation struct {
	Level string `json:"level"`
	Title string `json:"title"`
	Text  string `json:"text"`
}

type Report struct {
	ID              string                 `json:"id"`
	Name            string                 `json:"name"`
	Note            string                 `json:"note"`
	Source          string                 `json:"source"`
	Status          string                 `json:"status"`
	Live            bool                   `json:"live"`
	Automatic       bool                   `json:"automatic"`
	Trigger         string                 `json:"trigger"`
	StoppedReason   string                 `json:"stoppedReason"`
	GeneratedAt     int64                  `json:"generatedAt"`
	StartAt         int64                  `json:"startAt"`
	EndAt           int64                  `json:"endAt"`
	DurationMs      int64                  `json:"durationMs"`
	Summary         ReportSummary          `json:"summary"`
	Models          []ReportModel          `json:"models"`
	Upstreams       []ReportUpstream       `json:"upstreams"`
	Series          []ReportSeriesPoint    `json:"series"`
	Recommendations []ReportRecommendation `json:"recommendations"`
}

type ReportMetaInput struct {
	ID            string
	Name          string
	Note          string
	Source        string
	Status        string
	Live          bool
	Auto          bool
	Trigger       string
	StoppedReason string
	StartAt       int64
	EndAt         int64
}

func fptrRound(v float64, digits int) *float64 {
	x := util.Round(v, digits)
	return &x
}

func buildRecommendations(s ReportSummary, upstreams []ReportUpstream) []ReportRecommendation {
	recs := []ReportRecommendation{}
	push := func(level, title, text string) {
		recs = append(recs, ReportRecommendation{Level: level, Title: title, Text: text})
	}
	type sc struct {
		code  int
		count int64
	}
	statusPairs := []sc{}
	for k, v := range s.StatusCodes {
		code, _ := strconv.Atoi(k)
		if v > 0 {
			statusPairs = append(statusPairs, sc{code, v})
		}
	}
	sort.Slice(statusPairs, func(i, j int) bool { return statusPairs[i].count > statusPairs[j].count })
	if s.Errors > 0 {
		level := "warn"
		if s.ErrorRate != nil && *s.ErrorRate >= 5 {
			level = "critical"
		}
		parts := []string{}
		for _, p := range statusPairs {
			if p.code >= 500 && len(parts) < 3 {
				parts = append(parts, fmt.Sprintf("%d×%d", p.code, p.count))
			}
		}
		top := ""
		if len(parts) > 0 {
			top = "，主要状态码：" + strings.Join(parts, "、")
		}
		er := 0.0
		if s.ErrorRate != nil {
			er = *s.ErrorRate
		}
		push(level, "上游/网关错误",
			fmt.Sprintf("记录期间共 %d 次服务端错误（错误率 %v%%）%s；请查看「实时日志」中的 [熔断]/[重试] 记录并检查上游健康状态。", s.Errors, er, top))
	}
	if s.RateLimited > 0 {
		scopes := []string{}
		type pair struct {
			k string
			v int64
		}
		list := []pair{}
		for k, v := range s.RateLimitedByScope {
			if v > 0 {
				list = append(list, pair{k, v})
			}
		}
		sort.Slice(list, func(i, j int) bool { return list[i].v > list[j].v })
		for _, it := range list {
			scopes = append(scopes, it.k)
		}
		scopeText := strings.Join(scopes, "、")
		if scopeText == "" {
			scopeText = "—"
		}
		rate := 0.0
		if s.RateLimitRate != nil {
			rate = *s.RateLimitRate
		}
		push("warn", "限流触发",
			fmt.Sprintf("记录期间共拦截 %d 次请求（占 %v%%），主要触发项：%s；如为正常业务高峰，可适当提高「调度设置 → 限流与限额」中的 RPM / TPM / 并发上限。", s.RateLimited, rate, scopeText))
	}
	if s.TtftP95Ms != nil && *s.TtftP95Ms >= 5000 {
		p50 := "—"
		if s.TtftP50Ms != nil {
			p50 = fmt.Sprintf("%.1f", *s.TtftP50Ms/1000)
		}
		avg := "—"
		if s.TtftAvgMs != nil {
			avg = fmt.Sprintf("%d", int64(math.Round(*s.TtftAvgMs)))
		}
		push("warn", "首字延迟偏高",
			fmt.Sprintf("流式首字延迟 P95 达到 %.1f 秒（P50 %s 秒，均值 %s ms）；建议检查 vLLM 排队、KV Cache 与动态连接池排队情况。", *s.TtftP95Ms/1000, p50, avg))
	} else if s.TtftAvgMs != nil && *s.TtftAvgMs >= 2000 {
		push("info", "首字延迟提示", fmt.Sprintf("流式首字延迟均值 %d ms，可结合实例负载与排队指标评估容量。", int64(math.Round(*s.TtftAvgMs))))
	}
	hot := []string{}
	for _, u := range upstreams {
		if u.OverloadedPct >= 10 || u.PoolQueuedPeak > 0 {
			extra := ""
			if u.PoolQueuedPeak > 0 {
				extra = fmt.Sprintf("，动态连接池最大排队 %d", u.PoolQueuedPeak)
			}
			hot = append(hot, fmt.Sprintf("%s（过载采样 %v%%%s）", u.Name, u.OverloadedPct, extra))
		}
	}
	if len(hot) > 0 {
		push("warn", "实例过载/排队", "实例 "+strings.Join(hot, "、")+"；高峰期可考虑扩容实例或调低单实例并发/增开副本。")
	}
	if s.SuccessRate != nil && *s.SuccessRate < 95 && s.Errors > 0 {
		push("critical", "成功率下降", fmt.Sprintf("请求成功率 %v%% 低于 95%%，请优先排查上游错误与超时。", *s.SuccessRate))
	}
	if len(recs) == 0 {
		p95 := "—"
		if s.TtftP95Ms != nil {
			p95 = fmt.Sprintf("%d ms", int64(math.Round(*s.TtftP95Ms)))
		}
		push("info", "运行平稳", fmt.Sprintf("未发现明显错误、限流或排队压力；峰值并发 %d，峰值 QPS %v，流式 TTFT P95 %s。", s.ActivePeak, s.QpsPeak, p95))
	}
	return recs
}

func buildReport(meta ReportMetaInput, pointsInput []Point, upstreamNames map[string]string, now int64) Report {
	if now == 0 {
		now = time.Now().UnixMilli()
	}
	points := append([]Point(nil), pointsInput...)
	sort.SliceStable(points, func(i, j int) bool { return points[i].T < points[j].T })
	firstT := now
	if len(points) > 0 {
		firstT = points[0].T
	}
	startAt := meta.StartAt
	if startAt == 0 {
		startAt = firstT
	}
	endAt := meta.EndAt
	if endAt == 0 {
		if len(points) > 0 {
			endAt = points[len(points)-1].T + points[len(points)-1].DtMs
			for _, p := range points {
				if p.T+p.DtMs > endAt {
					endAt = p.T + p.DtMs
				}
			}
		} else {
			endAt = startAt
		}
	}
	if endAt < startAt {
		endAt = startAt
	}
	durationMs := endAt - startAt
	if durationMs < 1 {
		durationMs = 1
	}
	durationSec := float64(durationMs) / 1000
	agg := aggregatePoints(points)

	var qpsPeak, tpmPeak float64
	for _, p := range points {
		dt := float64(p.DtMs)
		if dt < 1 {
			dt = 1
		}
		q := float64(p.Completed) / (dt / 1000)
		if q > qpsPeak {
			qpsPeak = q
		}
		t := float64(p.TokensIn+p.TokensOut) / (dt / 1000) * 60
		if t > tpmPeak {
			tpmPeak = t
		}
	}
	denom := agg.Completed - agg.ClientAborts
	var successRate, errorRate, rateLimitRate *float64
	if denom > 0 {
		successRate = fptrRound(float64(agg.Success)/float64(denom)*100, 2)
	}
	if agg.Completed > 0 {
		errorRate = fptrRound(float64(agg.Errors)/float64(agg.Completed)*100, 2)
	}
	blocked := agg.Completed + agg.RateLimited
	if blocked > 0 {
		rateLimitRate = fptrRound(float64(agg.RateLimited)/float64(blocked)*100, 2)
	}
	statusOut := map[string]int64{}
	for k, v := range agg.StatusCodes {
		if v > 0 {
			statusOut[k] = v
		}
	}
	var ttftAvg *float64
	if agg.TtftCount > 0 {
		ttftAvg = fptrRound(agg.TtftSum/float64(agg.TtftCount), 0)
	}
	totalTokens := agg.TokensIn + agg.TokensOut
	summary := ReportSummary{
		DurationMs: durationMs, StartAt: startAt, EndAt: endAt,
		Requests: agg.Completed, Success: agg.Success, Errors: agg.Errors,
		ClientErrors: agg.ClientErrors, ClientAborts: agg.ClientAborts, Retries: agg.Retries,
		SuccessRate: successRate, ErrorRate: errorRate,
		QpsAvg: util.Round(float64(agg.Completed)/durationSec, 3), QpsPeak: util.Round(qpsPeak, 3),
		RpmAvg: util.Round(float64(agg.Completed)/durationSec*60, 1), RpmPeak: util.Round(qpsPeak*60, 1),
		ActiveAvg: util.Round(agg.Active, 2), ActivePeak: agg.ActiveMax,
		ActiveStreamsAvg: util.Round(agg.ActiveStreams, 2), ActiveStreamsPeak: agg.ActiveStreamsMax,
		ActiveTokensAvg: util.Round(agg.ActiveTokens, 0), ActiveTokensPeak: agg.ActiveTokensMax,
		TokensIn: agg.TokensIn, TokensOut: agg.TokensOut, TokensTotal: totalTokens,
		TpsAvg: util.Round(float64(totalTokens)/durationSec, 1),
		TpmAvg: util.Round(float64(totalTokens)/durationSec*60, 0), TpmPeak: util.Round(tpmPeak, 0),
		TtftCount: agg.TtftCount, TtftAvgMs: ttftAvg,
		TtftP50Ms: percentileFromHist(agg.TtftHist, 0.5), TtftP95Ms: percentileFromHist(agg.TtftHist, 0.95),
		RateLimited: agg.RateLimited, RateLimitRate: rateLimitRate,
		RateLimitedByScope: cloneStringInt64Map(agg.RateLimitedScopes),
		StatusCodes:        statusOut,
		Resources: ReportResources{
			RssMbPeak:          util.Round(agg.Resources.RssMbMax, 1),
			HeapUsedMbPeak:     util.Round(agg.Resources.HeapUsedMbMax, 1),
			EventLoopLagMsPeak: util.Round(agg.Resources.EventLoopLagMsMax, 1),
		},
	}
	models := make([]ReportModel, 0, len(agg.Models))
	for name, m := range agg.Models {
		d := m.Completed - m.ClientAborts
		var sr *float64
		if d > 0 {
			sr = fptrRound(float64(m.Success)/float64(d)*100, 2)
		}
		var avg *float64
		if m.TtftCount > 0 {
			avg = fptrRound(m.TtftSum/float64(m.TtftCount), 0)
		}
		share := 0.0
		if agg.Completed > 0 {
			share = util.Round(float64(m.Completed)/float64(agg.Completed)*100, 1)
		}
		models = append(models, ReportModel{
			Name: name, Completed: m.Completed, Success: m.Success, Errors: m.Errors,
			ClientErrors: m.ClientErrors, ClientAborts: m.ClientAborts, SuccessRate: sr,
			TokensIn: m.TokensIn, TokensOut: m.TokensOut, TtftAvgMs: avg,
			ActivePeak: m.ActiveMax, SharePct: share,
		})
	}
	sort.Slice(models, func(i, j int) bool {
		if models[i].Completed != models[j].Completed {
			return models[i].Completed > models[j].Completed
		}
		return models[i].TokensIn+models[i].TokensOut > models[j].TokensIn+models[j].TokensOut
	})
	upstreams := make([]ReportUpstream, 0, len(agg.Upstreams))
	for id, u := range agg.Upstreams {
		nm := id
		if upstreamNames != nil {
			if v, ok := upstreamNames[id]; ok && v != "" {
				nm = v
			}
		}
		var avgScore *float64
		if u.ScoreSamples > 0 {
			avgScore = fptrRound(u.ScoreSum/float64(u.ScoreSamples), 4)
		}
		overPct, coolPct := 0.0, 0.0
		if u.Samples > 0 {
			overPct = util.Round(float64(u.OverloadedSamples)/float64(u.Samples)*100, 1)
			coolPct = util.Round(float64(u.CoolingSamples)/float64(u.Samples)*100, 1)
		}
		var lim *int64
		if u.PoolLimitMin > 0 {
			v := u.PoolLimitMin
			lim = &v
		}
		upstreams = append(upstreams, ReportUpstream{
			ID: id, Name: nm, Attempts: u.Attempts, Tokens: u.Tokens, Errors: u.Errors,
			ActivePeak: u.ActiveMax, InflightTokensPeak: u.InflightTokensMax,
			AvgScore: avgScore, OverloadedPct: overPct, CoolingPct: coolPct,
			PoolQueuedPeak: u.PoolQueuedMax, PoolLimitMin: lim, Samples: u.Samples,
		})
	}
	sort.SliceStable(upstreams, func(i, j int) bool {
		if upstreams[i].Attempts != upstreams[j].Attempts {
			return upstreams[i].Attempts > upstreams[j].Attempts
		}
		return upstreams[i].Name < upstreams[j].Name
	})
	seriesPoints := downsamplePoints(points, maxSeriesPoints)
	series := make([]ReportSeriesPoint, 0, len(seriesPoints))
	for _, p := range seriesPoints {
		dt := p.DtMs
		if dt < 1 {
			dt = 1
		}
		var avg *float64
		if p.TtftCount > 0 {
			avg = fptrRound(p.TtftSum/float64(p.TtftCount), 0)
		}
		series = append(series, ReportSeriesPoint{
			T: p.T, DtMs: dt, Active: util.Round(p.Active, 2), ActiveMax: p.ActiveMax,
			ActiveStreams: util.Round(p.ActiveStreams, 2), ActiveTokens: int64(math.Round(p.ActiveTokens)),
			Completed: p.Completed, Success: p.Success, Errors: p.Errors,
			ClientErrors: p.ClientErrors, ClientAborts: p.ClientAborts, Retries: p.Retries,
			RateLimited: p.RateLimited, TokensIn: p.TokensIn, TokensOut: p.TokensOut, TtftAvgMs: avg,
			Qps: util.Round(float64(p.Completed)/(float64(dt)/1000), 3),
			Rpm: util.Round(float64(p.Completed)/(float64(dt)/1000)*60, 1),
			Tps: util.Round(float64(p.TokensIn+p.TokensOut)/(float64(dt)/1000), 1),
		})
	}
	return Report{
		ID: meta.ID, Name: meta.Name, Note: meta.Note, Source: meta.Source, Status: meta.Status,
		Live: meta.Live, Automatic: meta.Auto, Trigger: meta.Trigger, StoppedReason: meta.StoppedReason,
		GeneratedAt: now, StartAt: startAt, EndAt: endAt, DurationMs: durationMs,
		Summary: summary, Models: models, Upstreams: upstreams, Series: series,
		Recommendations: buildRecommendations(summary, upstreams),
	}
}

func csvCellGo(v string) string {
	if strings.ContainsAny(v, ",\"\n\r") {
		return "\"" + strings.ReplaceAll(v, "\"", "\"\"") + "\""
	}
	return v
}

func reportToCsv(report Report) string {
	var out strings.Builder
	write := func(row ...string) {
		for i, cell := range row {
			if i > 0 {
				out.WriteByte(',')
			}
			out.WriteString(csvCellGo(cell))
		}
		out.WriteByte('\n')
	}
	s := report.Summary
	write("# Airu 运行报表")
	write("# 名称", report.Name, "来源", report.Source,
		"开始", time.UnixMilli(report.StartAt).UTC().Format(time.RFC3339),
		"结束", time.UnixMilli(report.EndAt).UTC().Format(time.RFC3339),
		"生成", time.UnixMilli(report.GeneratedAt).UTC().Format(time.RFC3339))
	if report.Note != "" {
		write("# 备注", report.Note)
	}
	write("")
	write("摘要指标", "值")
	nullNum := func(p *float64) string {
		if p == nil {
			return ""
		}
		return strconv.FormatFloat(*p, 'f', -1, 64)
	}
	rows := [][2]string{
		{"durationMs", strconv.FormatInt(s.DurationMs, 10)},
		{"requests", strconv.FormatInt(s.Requests, 10)},
		{"success", strconv.FormatInt(s.Success, 10)},
		{"errors", strconv.FormatInt(s.Errors, 10)},
		{"clientErrors", strconv.FormatInt(s.ClientErrors, 10)},
		{"clientAborts", strconv.FormatInt(s.ClientAborts, 10)},
		{"retries", strconv.FormatInt(s.Retries, 10)},
		{"successRate(%)", nullNum(s.SuccessRate)},
		{"errorRate(%)", nullNum(s.ErrorRate)},
		{"qpsAvg", strconv.FormatFloat(s.QpsAvg, 'f', -1, 64)},
		{"qpsPeak", strconv.FormatFloat(s.QpsPeak, 'f', -1, 64)},
		{"rpmAvg", strconv.FormatFloat(s.RpmAvg, 'f', -1, 64)},
		{"rpmPeak", strconv.FormatFloat(s.RpmPeak, 'f', -1, 64)},
		{"activeAvg", strconv.FormatFloat(s.ActiveAvg, 'f', -1, 64)},
		{"activePeak", strconv.FormatInt(s.ActivePeak, 10)},
		{"activeStreamsPeak", strconv.FormatInt(s.ActiveStreamsPeak, 10)},
		{"activeTokensPeak", strconv.FormatInt(s.ActiveTokensPeak, 10)},
		{"tokensIn", strconv.FormatInt(s.TokensIn, 10)},
		{"tokensOut", strconv.FormatInt(s.TokensOut, 10)},
		{"tokensTotal", strconv.FormatInt(s.TokensTotal, 10)},
		{"tpsAvg", strconv.FormatFloat(s.TpsAvg, 'f', -1, 64)},
		{"tpmAvg", strconv.FormatFloat(s.TpmAvg, 'f', -1, 64)},
		{"tpmPeak", strconv.FormatFloat(s.TpmPeak, 'f', -1, 64)},
		{"ttftCount", strconv.FormatInt(s.TtftCount, 10)},
		{"ttftAvgMs", nullNum(s.TtftAvgMs)},
		{"ttftP50Ms", nullNum(s.TtftP50Ms)},
		{"ttftP95Ms", nullNum(s.TtftP95Ms)},
		{"rateLimited", strconv.FormatInt(s.RateLimited, 10)},
		{"rateLimitRate(%)", nullNum(s.RateLimitRate)},
		{"rssMbPeak", strconv.FormatFloat(s.Resources.RssMbPeak, 'f', -1, 64)},
		{"heapUsedMbPeak", strconv.FormatFloat(s.Resources.HeapUsedMbPeak, 'f', -1, 64)},
		{"eventLoopLagMsPeak", strconv.FormatFloat(s.Resources.EventLoopLagMsPeak, 'f', -1, 64)},
	}
	for _, kv := range rows {
		write(kv[0], kv[1])
	}
	scopeKeys := make([]string, 0, len(s.RateLimitedByScope))
	for k := range s.RateLimitedByScope {
		scopeKeys = append(scopeKeys, k)
	}
	sort.Strings(scopeKeys)
	for _, k := range scopeKeys {
		write("rateLimited."+k, strconv.FormatInt(s.RateLimitedByScope[k], 10))
	}
	codeKeys := make([]string, 0, len(s.StatusCodes))
	for k := range s.StatusCodes {
		codeKeys = append(codeKeys, k)
	}
	sort.Strings(codeKeys)
	for _, k := range codeKeys {
		write("status."+k, strconv.FormatInt(s.StatusCodes[k], 10))
	}
	write("")
	write("# 时间序列")
	write("time", "dtMs", "active", "activeMax", "activeStreams", "activeTokens", "completed", "success", "errors", "clientErrors", "clientAborts", "retries", "rateLimited", "tokensIn", "tokensOut", "qps", "rpm", "tps", "ttftAvgMs")
	for _, p := range report.Series {
		write(time.UnixMilli(p.T).UTC().Format(time.RFC3339Nano), strconv.FormatInt(p.DtMs, 10),
			strconv.FormatFloat(p.Active, 'f', -1, 64), strconv.FormatInt(p.ActiveMax, 10),
			strconv.FormatFloat(p.ActiveStreams, 'f', -1, 64), strconv.FormatInt(p.ActiveTokens, 10),
			strconv.FormatInt(p.Completed, 10), strconv.FormatInt(p.Success, 10), strconv.FormatInt(p.Errors, 10),
			strconv.FormatInt(p.ClientErrors, 10), strconv.FormatInt(p.ClientAborts, 10), strconv.FormatInt(p.Retries, 10),
			strconv.FormatInt(p.RateLimited, 10), strconv.FormatInt(p.TokensIn, 10), strconv.FormatInt(p.TokensOut, 10),
			strconv.FormatFloat(p.Qps, 'f', -1, 64), strconv.FormatFloat(p.Rpm, 'f', -1, 64), strconv.FormatFloat(p.Tps, 'f', -1, 64),
			nullNum(p.TtftAvgMs))
	}
	write("")
	write("# 按模型")
	write("model", "completed", "success", "errors", "clientErrors", "clientAborts", "successRate", "tokensIn", "tokensOut", "ttftAvgMs", "activePeak", "sharePct")
	for _, m := range report.Models {
		write(m.Name, strconv.FormatInt(m.Completed, 10), strconv.FormatInt(m.Success, 10), strconv.FormatInt(m.Errors, 10),
			strconv.FormatInt(m.ClientErrors, 10), strconv.FormatInt(m.ClientAborts, 10), nullNum(m.SuccessRate),
			strconv.FormatInt(m.TokensIn, 10), strconv.FormatInt(m.TokensOut, 10), nullNum(m.TtftAvgMs),
			strconv.FormatInt(m.ActivePeak, 10), strconv.FormatFloat(m.SharePct, 'f', -1, 64))
	}
	write("")
	write("# 按上游实例")
	write("id", "name", "attempts", "tokens", "errors", "activePeak", "inflightTokensPeak", "avgScore", "overloadedPct", "coolingPct", "poolQueuedPeak", "poolLimitMin")
	for _, u := range report.Upstreams {
		lim := ""
		if u.PoolLimitMin != nil {
			lim = strconv.FormatInt(*u.PoolLimitMin, 10)
		}
		write(u.ID, u.Name, strconv.FormatInt(u.Attempts, 10), strconv.FormatInt(u.Tokens, 10), strconv.FormatInt(u.Errors, 10),
			strconv.FormatInt(u.ActivePeak, 10), strconv.FormatInt(u.InflightTokensPeak, 10), nullNum(u.AvgScore),
			strconv.FormatFloat(u.OverloadedPct, 'f', -1, 64), strconv.FormatFloat(u.CoolingPct, 'f', -1, 64),
			strconv.FormatInt(u.PoolQueuedPeak, 10), lim)
	}
	return out.String()
}

func parsePeakWindow(text string) (startMin, endMin int, ok bool) {
	s := strings.TrimSpace(text)
	parts := strings.Split(s, "-")
	if len(parts) != 2 {
		return 0, 0, false
	}
	parseHM := func(x string) (int, bool) {
		hm := strings.Split(strings.TrimSpace(x), ":")
		if len(hm) != 2 {
			return 0, false
		}
		h, err1 := strconv.Atoi(hm[0])
		m, err2 := strconv.Atoi(hm[1])
		if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
			return 0, false
		}
		return h*60 + m, true
	}
	a, ok1 := parseHM(parts[0])
	b, ok2 := parseHM(parts[1])
	if !ok1 || !ok2 || a == b {
		return 0, 0, false
	}
	return a, b, true
}

type autoWindowInfo struct {
	Window  string
	Key     string
	StartAt int64
	EndAt   int64
}

func currentPeakWindow(now int64, enabled bool, windows []string) *autoWindowInfo {
	if !enabled {
		return nil
	}
	loc := time.Local
	t := time.UnixMilli(now).In(loc)
	midnight := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc).UnixMilli()
	const dayMs = int64(86400000)
	for _, raw := range windows {
		sm, em, ok := parsePeakWindow(raw)
		if !ok {
			continue
		}
		overnight := em <= sm
		todayStart := midnight + int64(sm)*60000
		todayEnd := midnight + int64(em)*60000
		if overnight {
			todayEnd += dayMs
		}
		type span struct{ s, e int64 }
		cands := []span{{todayStart, todayEnd}, {todayStart - dayMs, todayEnd - dayMs}}
		for _, c := range cands {
			if now >= c.s && now < c.e {
				st := time.UnixMilli(c.s).In(loc)
				key := fmt.Sprintf("%04d-%02d-%02d|%s", st.Year(), st.Month(), st.Day(), strings.TrimSpace(raw))
				return &autoWindowInfo{Window: strings.TrimSpace(raw), Key: key, StartAt: c.s, EndAt: c.e}
			}
		}
	}
	return nil
}
