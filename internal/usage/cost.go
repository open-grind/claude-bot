package usage

import (
	"maps"
	"regexp"
	"slices"
	"time"
)

const (
	DefaultModel        = "claude-opus-5-5"
	perMillion          = 1_000_000
	longPromptTokens    = 100_000
	containerUSDPerHour = 0.05
	minContainerTime    = 5 * time.Minute
)

var dateSuffix = regexp.MustCompile(`-\d{8}$`)

type price struct {
	input      float64
	output     float64
	cacheWrite float64
	cacheRead  float64
}

func priceOf(model string, prompt int64) (price, bool) {
	switch dateSuffix.ReplaceAllString(model, "") {
	case "claude-opus-5-5":
		return price{input: 4, output: 20, cacheWrite: 5, cacheRead: 0.20}, true
	case "claude-fable-5-1":
		return price{input: 10, output: 50, cacheWrite: 12.5, cacheRead: 0.25}, true
	case "claude-opus-5", "claude-opus-4-8":
		return price{input: 5, output: 25, cacheWrite: 6.25, cacheRead: 0.50}, true
	case "claude-sonnet-5-5":
		return price{input: 2, output: 10, cacheWrite: 2.5, cacheRead: 0.10}, true
	case "claude-haiku-5-5":
		if prompt > longPromptTokens {
			return price{input: 0.50, output: 2.50, cacheWrite: 0.625, cacheRead: 0.05}, true
		}
		return price{input: 0.10, output: 0.50, cacheWrite: 0.125, cacheRead: 0.01}, true
	}
	fallback, _ := priceOf(DefaultModel, prompt)
	return fallback, false
}

func (p price) of(t Tokens) float64 {
	return (float64(t.Input)*p.input +
		float64(t.Output)*p.output +
		float64(t.CacheWrite)*p.cacheWrite +
		float64(t.CacheRead)*p.cacheRead) / perMillion
}

func containerCost(containers map[string]time.Duration) float64 {
	var usd float64
	for _, d := range containers {
		usd += max(d, minContainerTime).Hours() * containerUSDPerHour
	}
	return usd
}

type Cost struct {
	USD       float64
	Models    map[string]float64
	Container float64
	Unpriced  []string
}

func (r Report) Cost() Cost {
	c := Cost{Models: maps.Clone(r.costs), Container: containerCost(r.containers), Unpriced: slices.Sorted(maps.Keys(r.unpriced))}
	c.USD = c.Container
	for _, model := range slices.Sorted(maps.Keys(r.costs)) {
		c.USD += r.costs[model]
	}
	return c
}
