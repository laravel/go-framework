package validation_test

import (
	"strconv"
	"testing"

	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
)

type benchAddress struct {
	Street string `json:"street"`
	City   string `json:"city"`
	Postal string `json:"postal"`
}

func (a *benchAddress) Rules() validation.Rules {
	return validation.For(a,
		rule.Field(&a.Street, rule.Required, rule.Max(120)),
		rule.Field(&a.City, rule.Required, rule.Max(80)),
		rule.Field(&a.Postal, rule.Required, rule.Max(16)),
	)
}

type benchLine struct {
	SKU      string  `json:"sku"`
	Quantity int     `json:"quantity"`
	Price    float64 `json:"price"`
}

func (l *benchLine) Rules() validation.Rules {
	return validation.For(l,
		rule.Field(&l.SKU, rule.Required, rule.Max(40)),
		rule.Field(&l.Quantity, rule.Required, rule.Min(1), rule.Max(99)),
		rule.Field(&l.Price, rule.Required, rule.Min(0.01)),
	)
}

type benchOrder struct {
	Customer string       `json:"customer"`
	Email    string       `json:"email"`
	Address  benchAddress `json:"address"`
	Items    []benchLine  `json:"items"`
	Tags     []string     `json:"tags"`
}

func (o *benchOrder) Rules() validation.Rules {
	return validation.For(o,
		rule.Field(&o.Customer, rule.Required, rule.Max(100)),
		rule.Field(&o.Email, rule.Required, rule.Email),
		rule.Field(&o.Tags, rule.Max(8), rule.Each(rule.String, rule.Min(2), rule.Max(30), rule.Distinct)),
	)
}

func benchOrderInput(failing bool) (*benchOrder, validation.Input) {
	order := &benchOrder{
		Customer: "Ada Lovelace",
		Email:    "ada@example.com",
		Address: benchAddress{
			Street: "12 Analytical Engine Way",
			City:   "London",
			Postal: "EC1A 1BB",
		},
		Items: []benchLine{
			{SKU: "ALG-1", Quantity: 2, Price: 19.95},
			{SKU: "ALG-2", Quantity: 1, Price: 4.50},
			{SKU: "ALG-3", Quantity: 5, Price: 12.00},
			{SKU: "ALG-4", Quantity: 3, Price: 8.25},
		},
		Tags: []string{"analytics", "computing", "history", "maths"},
	}
	email := order.Email
	secondQuantity := order.Items[1].Quantity
	thirdTag := order.Tags[2]
	if failing {
		email = "not-an-email"
		secondQuantity = 0
		thirdTag = "x"
	}

	data := map[string]any{
		"customer": order.Customer,
		"email":    email,
		"address": map[string]any{
			"street": order.Address.Street,
			"city":   order.Address.City,
			"postal": order.Address.Postal,
		},
		"items": []any{
			map[string]any{"sku": order.Items[0].SKU, "quantity": order.Items[0].Quantity, "price": order.Items[0].Price},
			map[string]any{"sku": order.Items[1].SKU, "quantity": secondQuantity, "price": order.Items[1].Price},
			map[string]any{"sku": order.Items[2].SKU, "quantity": order.Items[2].Quantity, "price": order.Items[2].Price},
			map[string]any{"sku": order.Items[3].SKU, "quantity": order.Items[3].Quantity, "price": order.Items[3].Price},
		},
		"tags": []any{order.Tags[0], order.Tags[1], thirdTag, order.Tags[3]},
	}
	if failing {
		order.Email = email
		order.Items[1].Quantity = secondQuantity
		order.Tags[2] = thirdTag
	}

	return order, validation.Input{Target: order, Data: data}
}

func BenchmarkValidateNestedOrder(b *testing.B) {
	for _, failing := range []bool{false, true} {
		name := "valid"
		if failing {
			name = "failures"
		}
		b.Run(name, func(b *testing.B) {
			_, in := benchOrderInput(failing)
			b.ReportAllocs()
			for b.Loop() {
				if _, err := (validation.Validator{}).Validate(b.Context(), in); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkValidateLargeEachFailures(b *testing.B) {
	for _, count := range []int{100, 1000, 5000} {
		b.Run("n="+strconv.Itoa(count), func(b *testing.B) {
			type bulk struct {
				Tags []int `json:"tags"`
			}
			form := bulk{Tags: make([]int, count)}
			rules := validation.For(&form,
				rule.Field(&form.Tags, rule.Each(rule.Min(1).Message(":Attribute must be at least :min.")).Label("tag #:position")),
			)
			in := validation.Input{Target: &form}
			b.ReportAllocs()
			for b.Loop() {
				failed, err := (validation.Validator{Rules: rules}).Validate(b.Context(), in)
				if err != nil {
					b.Fatal(err)
				}
				if len(failed) != count {
					b.Fatalf("got %d failed fields, want %d", len(failed), count)
				}
			}
		})
	}
}

func BenchmarkForRules(b *testing.B) {
	order := &benchOrder{}
	b.ReportAllocs()
	for b.Loop() {
		_ = order.Rules()
	}
}
