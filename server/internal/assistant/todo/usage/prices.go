package usage

import (
	"math"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modelname"
	"github.com/nwverse/persona/server/internal/proto"
)

type tier struct {
	model string
	fast  bool
}

type price struct {
	source assistantwire.TodoUsagePriceSource
	rate   assistantwire.TodoUsageRate
}

type book struct {
	table  assistantwire.TodoUsagePriceTable
	lookup func(string) *proto.ModelPrice
	known  map[tier]price
}

func rateOf(p *proto.ModelPrice) assistantwire.TodoUsageRate {
	if p == nil {
		return assistantwire.TodoUsageRate{}
	}
	return assistantwire.TodoUsageRate{
		Input: &p.Input, Output: &p.Output, CacheRead: p.CacheRead, CacheWrite: p.CacheWrite, CacheWrite1h: p.CacheWrite1h,
	}
}

func validPrices(in assistantwire.TodoUsagePrices) bool {
	valid := func(r assistantwire.TodoUsageRate) bool {
		if r.Input == nil || r.Output == nil || r.CacheRead == nil || r.CacheWrite == nil {
			return false
		}
		for _, v := range []*float64{r.Input, r.Output, r.CacheRead, r.CacheWrite, r.CacheWrite1h} {
			if v != nil && (*v < 0 || *v > 1e6 || math.IsNaN(*v)) {
				return false
			}
		}
		return true
	}
	if in.Default != nil && !valid(*in.Default) {
		return false
	}
	for model, r := range in.Models {
		if model == "" || strings.TrimSpace(model) != model || !valid(r) {
			return false
		}
	}
	return true
}

// One lookup per model and speed per read. Never substitute a standard price for Fast mode or another
// model's rate for an individual missing cache tier.
func (b book) price(t tier) price {
	if p, ok := b.known[t]; ok {
		return p
	}
	p := price{source: assistantwire.TodoUsagePriceSourceUnpriced}
	if !t.fast && t.model != "" {
		if r, ok := b.table.Prices.Models[t.model]; ok {
			p = price{assistantwire.TodoUsagePriceSourceOverride, r}
		} else if ref := b.lookup(modelname.Bare(t.model)); ref != nil {
			p = price{assistantwire.TodoUsagePriceSourceReference, rateOf(ref)}
		}
	}
	b.known[t] = p
	return p
}

func (p price) estimate(r proto.TokenUsage) (float64, assistantwire.TodoUsagePriceSource) {
	hour := p.rate.CacheWrite1h
	if hour == nil {
		hour = p.rate.CacheWrite
	}
	var sum float64
	for _, pair := range [...]struct {
		tokens int64
		rate   *float64
	}{
		{r.Input, p.rate.Input}, {r.Output, p.rate.Output}, {r.CacheRead, p.rate.CacheRead},
		{r.CacheWrite - r.CacheWrite1h, p.rate.CacheWrite}, {r.CacheWrite1h, hour},
	} {
		if pair.tokens == 0 {
			continue
		}
		if pair.rate == nil {
			return 0, assistantwire.TodoUsagePriceSourceUnpriced
		}
		sum += float64(pair.tokens) * *pair.rate
	}
	return sum / 1e6, p.source
}

// Keep the amount absent after an unpriced request, regardless of whether it came first or last.
// Priced models keep their own amounts in the breakdown.
func add(dst *assistantwire.TodoUsageTotal, r proto.TokenUsage, usd float64, source assistantwire.TodoUsagePriceSource) {
	if dst.Requests == 0 {
		dst.Usd = new(float64)
	}
	dst.Requests++
	dst.Input += r.Input
	dst.Output += r.Output
	dst.CacheRead += r.CacheRead
	dst.CacheWrite += r.CacheWrite
	dst.CacheWrite1h += r.CacheWrite1h
	dst.Total += r.Input + r.Output + r.CacheRead + r.CacheWrite
	if source == assistantwire.TodoUsagePriceSourceUnpriced {
		dst.Usd = nil
	} else if dst.Usd != nil {
		*dst.Usd += usd
	}
}
