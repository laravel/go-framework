package dot_test

import (
	"testing"

	"github.com/google/go-cmp/cmp"

	"go.laravel.com/internal/dot"
)

func TestForgetHandlesNestedMapsAndConcreteSliceIndices(t *testing.T) {
	data := map[string]any{
		"cards": []any{
			map[string]any{"number": "4111", "brand": "visa"},
			map[string]any{"number": "5500", "brand": "mc"},
		},
		"tokens": []any{"secret-0", "secret-1", "keep-2"},
		"literal": map[string]any{
			"*":    "drop-star",
			"keep": "stay",
		},
	}

	dot.Forget(data, "cards.0.number")
	dot.Forget(data, "tokens.0")
	dot.Forget(data, "tokens.1")
	dot.Forget(data, "literal.*")

	want := map[string]any{
		"cards": []any{
			map[string]any{"brand": "visa"},
			map[string]any{"number": "5500", "brand": "mc"},
		},
		"tokens": []any{nil, nil, "keep-2"},
		"literal": map[string]any{
			"keep": "stay",
		},
	}
	if diff := cmp.Diff(want, data); diff != "" {
		t.Errorf("Forget result differs (-want +got):\n%s", diff)
	}
}

func TestForgetPatternHandlesWildcardsAcrossSlicesAndMaps(t *testing.T) {
	data := map[string]any{
		"cards": []any{
			map[string]any{"number": "4111", "brand": "visa"},
			map[string]any{"number": "5500", "brand": "mc"},
		},
		"sparse": map[string]any{
			"0": map[string]any{"cvv": "111", "label": "primary"},
			"2": map[string]any{"cvv": "222", "label": "backup"},
		},
		"codes": []any{"a", "b"},
		"orders": []any{
			map[string]any{
				"items": []any{
					map[string]any{"secret": "s1", "name": "book"},
					map[string]any{"secret": "s2", "name": "pen"},
				},
			},
		},
	}

	dot.ForgetPattern(data, "cards.*.number")
	dot.ForgetPattern(data, "sparse.*.cvv")
	dot.ForgetPattern(data, "codes.*")
	dot.ForgetPattern(data, "orders.*.items.*.secret")

	want := map[string]any{
		"cards": []any{
			map[string]any{"brand": "visa"},
			map[string]any{"brand": "mc"},
		},
		"sparse": map[string]any{
			"0": map[string]any{"label": "primary"},
			"2": map[string]any{"label": "backup"},
		},
		"codes": []any{},
		"orders": []any{
			map[string]any{
				"items": []any{
					map[string]any{"name": "book"},
					map[string]any{"name": "pen"},
				},
			},
		},
	}
	if diff := cmp.Diff(want, data); diff != "" {
		t.Errorf("ForgetPattern result differs (-want +got):\n%s", diff)
	}
}
