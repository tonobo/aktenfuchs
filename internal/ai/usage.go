package ai

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"aktenfuchs/internal/config"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

const recordTimeout = 10 * time.Second

// tokens is what one answer used.
type tokens struct {
	in, cached, out int64
	pages           int
}

// price in billionths of the currency, per token or page. Exact, since the
// providers list at most four digits per million tokens.
type price struct{ in, cached, out, page int64 }

// prices as listed on 2026-12-26, without VAT:
// https://www.hetzner.com/ai/inference-api/ (EUR) and
// https://docs.mistral.ai/models/ocr-4-1 (USD). For other models see service.price.
var prices = map[string]price{
	"zai-org/glm-5.3":          {in: 630, cached: 158, out: 2520},
	"zai-org/glm-5.3-flash":    {in: 100, cached: 25, out: 400},
	"aleph-alpha/bienenelfe-1": {in: 70, cached: 18, out: 280},
	"qwen/qwen4-35b-a3b":       {in: 55, cached: 10, out: 330},
	"baai/bge-m3":              {in: 10, cached: 10},
	"mistral-ocr-latest":       {page: 4_000_000},
	"mistral-ocr-4-1":          {page: 4_000_000},
}

func currencyOf(provider string) string {
	if provider == mistral {
		return "USD"
	}
	return "EUR"
}

func priceOf(name string) (p price, known bool) {
	p, known = prices[priceKey(name)]
	return p, known
}

// priceKey makes the spellings of a model equal.
func priceKey(name string) string {
	return strings.Replace(strings.ToLower(strings.TrimSpace(name)), "z-ai/", "zai-org/", 1)
}

// toldPrice is what the operator has entered for a model.
func (s *service) toldPrice(name string) (p config.AIPrice, told bool) {
	if p, told = s.cfg.AIPrices[name]; told {
		return p, true
	}
	for key, p := range s.cfg.AIPrices {
		if priceKey(key) == priceKey(name) {
			return p, true
		}
	}
	return p, false
}

// checkPrices finds spelling mistakes: a price that counts for nothing.
func (s *service) checkPrices(context.Context) error {
	for key := range s.cfg.AIPrices {
		if !slices.ContainsFunc([]string{s.cfg.ModelChat, s.cfg.ModelExtract, s.cfg.ModelSort, s.cfg.ModelEmbed, s.cfg.ModelOCR}, func(m string) bool { return priceKey(m) == priceKey(key) }) {
			s.log.Warn("AKTENFUCHS_AI_PRICES names a model that this installation does not use; the price counts only for own accounts of people", "model", key)
		}
	}
	return nil
}

func (p price) of(t tokens) int64 {
	return max(0, t.in-t.cached)*p.in + t.cached*p.cached + t.out*p.out + int64(t.pages)*p.page
}

// decimal writes billionths as a number.
func decimal(n int64) string {
	s := strings.TrimRight(fmt.Sprintf("%d.%09d", n/1e9, n%1e9), "0")
	return strings.TrimSuffix(s, ".")
}

// record books one answer instead of its reservation and adds it to usage. A
// problem with the books must not lose an answer that is already paid, so it is
// only logged.
func (s *service) record(ctx context.Context, c call, reservation model.ID, usage model.AIUsage, t tokens) model.AIUsage {
	if t == (tokens{}) {
		s.release(ctx, reservation)
		return usage
	}
	cost, _, priced := s.price(c.provider, c.model, c.operation, t)
	usage.TokensIn += t.in
	usage.TokensOut += t.out
	usage.Pages += t.pages
	usage.Cost = decimal(cost + nano(usage.Cost))
	actor, _ := tenancy.For(ctx)
	feature := c.feature(actor)
	provider, name := c.labels()
	s.metrics.AITokens.WithLabelValues(provider, name, feature, "in").Add(float64(t.in))
	s.metrics.AITokens.WithLabelValues(provider, name, feature, "out").Add(float64(t.out))
	s.metrics.AICachedTokens.WithLabelValues(provider, name, feature).Add(float64(t.cached))
	s.metrics.AICost.WithLabelValues(provider, name, feature, usage.Currency).Add(float64(cost) / 1e9)
	if !priced {
		s.metrics.AIUnpriced.WithLabelValues(provider, name).Inc()
	}
	if err := s.settle(ctx, c, reservation, t); err != nil {
		s.log.WarnContext(ctx, "AI usage is not recorded", "model", name, "err", err)
	}
	return usage
}

// nano reads what decimal wrote.
func nano(s string) int64 {
	whole, frac, _ := strings.Cut(s, ".")
	var n, f int64
	_, _ = fmt.Sscan(whole, &n)
	_, _ = fmt.Sscanf((frac + "000000000")[:9], "%d", &f)
	return n*1e9 + f
}
