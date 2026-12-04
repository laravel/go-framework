package rule_test

import (
	"context"
	"testing"

	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
)

type sizeBenchItem struct {
	SKU            string `json:"sku"`
	Quantity       int64  `json:"quantity"`
	UnitPriceCents int64  `json:"unit_price_cents"`
}

func (i *sizeBenchItem) Rules() validation.Rules {
	return validation.For(i,
		rule.Field(&i.SKU, rule.Required, rule.Min(2), rule.Max(40)),
		rule.Field(&i.Quantity, rule.Min(1), rule.Max(1000)),
		rule.Field(&i.UnitPriceCents, rule.Min(1), rule.Max(10000000)),
	)
}

func BenchmarkSizeRulesConstruct(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		_ = rule.Min(1)
		_ = rule.Max(255)
		_ = rule.Between(1, 1000)
		_ = rule.Size(10)
	}
}

func BenchmarkSizeRulesValidateInt(b *testing.B) {
	ctx := context.Background()
	item := sizeBenchItem{
		SKU:            "WIDGET-01",
		Quantity:       5,
		UnitPriceCents: 1999,
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := validation.Validate(ctx, &item); err != nil {
			b.Fatal(err)
		}
	}
}
