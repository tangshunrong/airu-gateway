package app

import "github.com/tangshunrong/airu-gateway/internal/config"

// costBreakdown itemizes request cost (USD) for ledger/invoice rendering.
type costBreakdown struct {
	InputCost       float64 `json:"inputCost"`
	CachedCost      float64 `json:"cachedCost"`
	AudioInputCost  float64 `json:"audioInputCost"`
	AudioOutputCost float64 `json:"audioOutputCost"`
	ImageCost       float64 `json:"imageCost"`
	TotalCost       float64 `json:"totalCost"`
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func pricePer1M(tokens int, rate float64) float64 {
	if tokens <= 0 || rate <= 0 {
		return 0
	}
	return float64(tokens) / 1e6 * rate
}

// computeRequestCost calculates total USD cost with itemized cached/audio/image pricing.
func computeRequestCost(route *config.ModelRoute, promptTokens, completionTokens, cachedTokens, audioPromptTokens, audioCompletionTokens, images int) (float64, costBreakdown) {
	var b costBreakdown
	if route == nil {
		return 0, b
	}
	if promptTokens < 0 {
		promptTokens = 0
	}
	if completionTokens < 0 {
		completionTokens = 0
	}
	if images < 0 {
		images = 0
	}
	cached := clampInt(cachedTokens, 0, promptTokens)
	audioIn := clampInt(audioPromptTokens, 0, promptTokens-cached)
	stdIn := promptTokens - cached - audioIn
	audioOut := clampInt(audioCompletionTokens, 0, completionTokens)
	stdOut := completionTokens - audioOut

	b.InputCost = pricePer1M(stdIn, route.InputPricePer1M)
	cachedRate := route.InputPricePer1M
	if route.CachedInputPricePer1M != nil {
		cachedRate = *route.CachedInputPricePer1M
	}
	b.CachedCost = pricePer1M(cached, cachedRate)
	audioInRate := route.InputPricePer1M
	if route.AudioInputPricePer1M > 0 {
		audioInRate = route.AudioInputPricePer1M
	}
	b.AudioInputCost = pricePer1M(audioIn, audioInRate)
	b.InputCost += pricePer1M(stdOut, route.OutputPricePer1M)
	audioOutRate := route.OutputPricePer1M
	if route.AudioOutputPricePer1M > 0 {
		audioOutRate = route.AudioOutputPricePer1M
	}
	b.AudioOutputCost = pricePer1M(audioOut, audioOutRate)
	if route.ImagePrice > 0 && images > 0 {
		b.ImageCost = float64(images) * route.ImagePrice
	}
	b.TotalCost = b.InputCost + b.CachedCost + b.AudioInputCost + b.AudioOutputCost + b.ImageCost
	return b.TotalCost, b
}
