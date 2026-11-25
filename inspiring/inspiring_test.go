package inspiring_test

import (
	"slices"
	"testing"

	"go.laravel.com/inspiring"
)

func TestQuoteReturnsABuiltInQuote(t *testing.T) {
	all := inspiring.Quotes()
	if len(all) == 0 {
		t.Fatal("Quotes returned no quotes")
	}

	if quote := inspiring.Quote(); !slices.Contains(all, quote) {
		t.Fatalf("Quote returned %q, which isn't in Quotes", quote)
	}
}

func TestQuotesReturnsACopy(t *testing.T) {
	first := inspiring.Quotes()
	original := first[0]
	first[0] = "changed"

	if got := inspiring.Quotes()[0]; got != original {
		t.Fatalf("mutating Quotes changed the built-in list to %q", got)
	}
}
