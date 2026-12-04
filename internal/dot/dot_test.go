package dot_test

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/google/go-cmp/cmp"

	"go.laravel.com/internal/dot"
)

func TestGetIndexesSlicesOnlyByCanonicalIndices(t *testing.T) {
	data := map[string]any{"cart": map[string]any{"items": []any{"apple", "pear"}}}

	for path, want := range map[string]any{"cart.items.0": "apple", "cart.items.1": "pear"} {
		if got, ok := dot.Get(data, path); !ok || got != want {
			t.Errorf("Get(%q) = %v, %v; want %v, true", path, got, ok, want)
		}
	}
	for _, path := range []string{"cart.items.01", "cart.items.+1", "cart.items.-0", "cart.items.2", "cart.items.-1", "cart.items. 1"} {
		if got, ok := dot.Get(data, path); ok {
			t.Errorf("Get(%q) = %v, true; want nothing, as Forget finds nothing there", path, got)
		}
	}
}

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

func TestDiamondEmbeddingDetectsDuplicateNameAndDropsAmbiguousFields(t *testing.T) {
	type SharedRole struct {
		Role string
	}
	type LeftEmbed struct {
		SharedRole
	}
	type RightEmbed struct {
		SharedRole
	}
	type PtrLeftEmbed struct {
		*SharedRole
	}
	type DeepLeft struct {
		LeftEmbed
	}
	type DeepRight struct {
		RightEmbed
	}

	type valueDiamond struct {
		LeftEmbed
		RightEmbed
		Title string `json:"title"`
	}
	type mixedPtrDiamond struct {
		PtrLeftEmbed
		RightEmbed
		Title string `json:"title"`
	}
	type deepDiamond struct {
		DeepLeft
		DeepRight
	}
	type shadowedDiamond struct {
		LeftEmbed
		RightEmbed
		Role string
	}
	type unequalDepth struct {
		SharedRole
		LeftEmbed
	}
	// Also test diamond with explicit json:"role" tag via reflect.StructOf.
	taggedShared := reflect.StructOf([]reflect.StructField{
		{Name: "Role", Type: reflect.TypeFor[string](), Tag: `json:"role"`},
	})
	taggedLeft := reflect.StructOf([]reflect.StructField{
		{Name: "Shared", Type: taggedShared, Anonymous: true},
	})
	taggedRight := reflect.StructOf([]reflect.StructField{
		{Name: "Shared", Type: taggedShared, Anonymous: true},
	})
	taggedDiamond := reflect.StructOf([]reflect.StructField{
		{Name: "Left", Type: taggedLeft, Anonymous: true},
		{Name: "Right", Type: taggedRight, Anonymous: true},
	})

	for _, tc := range []struct {
		name string
		typ  reflect.Type
		want string
	}{
		{name: "value diamond", typ: reflect.TypeFor[valueDiamond](), want: "Role"},
		{name: "mixed pointer diamond", typ: reflect.TypeFor[mixedPtrDiamond](), want: "Role"},
		{name: "deep diamond", typ: reflect.TypeFor[deepDiamond](), want: "Role"},
		{name: "tagged diamond", typ: taggedDiamond, want: "role"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dup, ok := dot.DuplicateName(tc.typ)
			if !ok || dup != tc.want {
				t.Errorf("DuplicateName(%s) = (%q, %v), want (%q, true)", tc.typ, dup, ok, tc.want)
			}
			for _, f := range dot.Fields(tc.typ) {
				if f.Name == tc.want {
					t.Errorf("Fields(%s) included ambiguous diamond field %q", tc.typ, tc.want)
				}
			}
		})
	}

	// Outer field shadowing a diamond is unambiguous.
	if dup, ok := dot.DuplicateName(reflect.TypeFor[shadowedDiamond]()); ok {
		t.Errorf("DuplicateName(shadowedDiamond) = (%q, true), want false", dup)
	}
	if fields := dot.Fields(reflect.TypeFor[shadowedDiamond]()); len(fields) != 1 || fields[0].Name != "Role" {
		t.Errorf("Fields(shadowedDiamond) = %v, want single outer Role", fields)
	}

	// Shallower SharedRole shadows deeper LeftEmbed.SharedRole unambiguously.
	if dup, ok := dot.DuplicateName(reflect.TypeFor[unequalDepth]()); ok {
		t.Errorf("DuplicateName(unequalDepth) = (%q, true), want false", dup)
	}
	if fields := dot.Fields(reflect.TypeFor[unequalDepth]()); len(fields) != 1 || fields[0].Name != "Role" {
		t.Errorf("Fields(unequalDepth) = %v, want single shallower Role", fields)
	}
}

func TestNameIgnoresUntaggedEmbeddedInterfaces(t *testing.T) {
	type Policy interface {
		Allow() bool
	}
	type sample struct {
		Policy
		fmt.Stringer `json:",omitempty"`
		Tagged       Policy       `json:"policy"`
		Named        fmt.Stringer `json:"actor"`
	}
	st := reflect.TypeFor[sample]()

	if name, ok := dot.Name(st.Field(0)); ok || name != "" {
		t.Errorf("untagged embedded interface Name = (%q, %v), want (\"\", false)", name, ok)
	}
	if name, ok := dot.Name(st.Field(1)); ok || name != "" {
		t.Errorf("omitempty-only embedded interface Name = (%q, %v), want (\"\", false)", name, ok)
	}
	if name, ok := dot.Name(st.Field(2)); !ok || name != "policy" {
		t.Errorf("tagged interface field Name = (%q, %v), want (\"policy\", true)", name, ok)
	}
	if name, ok := dot.Name(st.Field(3)); !ok || name != "actor" {
		t.Errorf("named interface field Name = (%q, %v), want (\"actor\", true)", name, ok)
	}
}
