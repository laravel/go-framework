package columnmap

import (
	"errors"
	"slices"
	"testing"
)

func field(name string, index int) Field[string] {
	return Field[string]{Name: name, Exported: true, LocalIndex: index, Payload: name}
}

func TestTagsAndSkips(t *testing.T) {
	fields := []Field[string]{
		{Name: "Skip", DBTag: "-", Exported: true},
		{Name: "SkipEmbed", DBTag: "-,embed", Exported: true},
		{Name: "Relation", HasModelTag: true, Exported: true},
		{Name: "Named", DBTag: "embed", Exported: true},
		{Name: "Spaced", DBTag: "price, embed", Exported: true},
		field("PublishedAt", 4), field("UserID", 5),
	}
	got, err := Columns(fields)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, col := range got {
		names = append(names, col.Column)
	}
	if want := []string{"embed", "price", "published_at", "user_id"}; !slices.Equal(names, want) {
		t.Fatalf("got %v, want %v", names, want)
	}
}

func TestPromotionAndFlatten(t *testing.T) {
	leaf := field("Currency", 2)
	leaf.DBTag = "code"
	flatten := Field[string]{Name: "Total", DBTag: ",embed", Exported: true, Flattenable: true, LocalIndex: 1, Nested: []Field[string]{leaf}}
	promoted := Field[string]{Name: "Hidden", Anonymous: true, Promotable: true, DBTag: ",embed", LocalIndex: 3, Nested: []Field[string]{flatten}}
	named := Field[string]{Name: "Money", Anonymous: true, Exported: true, DBTag: "price,embed", Flattenable: true, LocalIndex: 4, Nested: []Field[string]{leaf}}
	got, err := Columns([]Field[string]{promoted, named, {Name: "hidden", Anonymous: true}, {Name: "Time", Anonymous: true, Exported: true}})
	if err != nil {
		t.Fatal(err)
	}
	want := []Column[string]{
		{Column: "total_code", Depth: 1, Index: []int{3, 1, 2}, Name: "Currency", Prefix: "Total", Payload: "Currency"},
		{Column: "price_code", Index: []int{4, 2}, Name: "Currency", Prefix: "Money", Payload: "Currency"},
		{Column: "time", Index: []int{0}, Name: "Time"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
	for i := range want {
		a, b := got[i], want[i]
		if a.Column != b.Column || a.Depth != b.Depth || !slices.Equal(a.Index, b.Index) ||
			a.Name != b.Name || a.Prefix != b.Prefix || a.Payload != b.Payload {
			t.Fatalf("got %#v, want %#v", got, want)
		}
	}
}

func TestShadowingAndFlattenDepth(t *testing.T) {
	deep := field("Deep", 0)
	deep.DBTag = "same"
	near := field("Near", 1)
	near.DBTag = "same"
	promote := func(name string, index int, nested ...Field[string]) Field[string] {
		return Field[string]{Name: name, Anonymous: true, Promotable: true, LocalIndex: index, Nested: nested}
	}
	flat := Field[string]{Name: "Total", DBTag: ",embed", Exported: true, Flattenable: true, LocalIndex: 2, Nested: []Field[string]{promote("Inner", 0, deep), near}}
	got, err := Columns([]Field[string]{promote("Outer", 0, promote("Inner", 0, deep), near), field("Other", 1), flat})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Payload != "Near" || got[0].Depth != 1 || got[1].Column != "other" ||
		got[2].Column != "total_same" || got[2].Depth != 0 || !slices.Equal(got[2].Index, []int{2, 1}) {
		t.Fatalf("unexpected columns: %#v", got)
	}
	first, second := field("First", 0), field("Second", 1)
	first.DBTag, second.DBTag = "equal", "equal"
	got, err = Columns([]Field[string]{first, second})
	if err != nil || len(got) != 1 || got[0].Payload != "First" {
		t.Fatalf("equal depth: %#v, %v", got, err)
	}
}

func TestFlattenErrorsAndEmpty(t *testing.T) {
	bad := field("Bad", 1)
	bad.DBTag = ",embed"
	got, err := Columns([]Field[string]{field("Before", 0), bad})
	var invalid *NotFlattenableError[string]
	if got != nil || !errors.As(err, &invalid) || invalid.Payload != "Bad" {
		t.Fatalf("got %#v, %v", got, err)
	}
	empty := Field[string]{Name: "Empty", Exported: true, Flattenable: true, DBTag: ",embed"}
	got, err = Columns([]Field[string]{empty})
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("got %#v, %v", got, err)
	}
}

func TestFlattenDepthAndStackedPrefixes(t *testing.T) {
	leaf := field("Amount", 7)
	leaf.DBTag = "value"
	inner := Field[string]{Name: "Inner", DBTag: "part,embed", Exported: true, Flattenable: true, LocalIndex: 2, Nested: []Field[string]{leaf}}
	outer := Field[string]{Name: "Nested", DBTag: "total,embed", Exported: true, Flattenable: true, LocalIndex: 1, Nested: []Field[string]{inner}}
	direct := field("Direct", 4)
	direct.DBTag = "total_part_value"
	got, err := Columns([]Field[string]{outer, direct})
	if err != nil || len(got) != 1 || got[0].Payload != "Amount" || got[0].Depth != 0 ||
		got[0].Prefix != "NestedInner" || got[0].Column != "total_part_value" || !slices.Equal(got[0].Index, []int{1, 2, 7}) {
		t.Fatalf("got %#v, %v", got, err)
	}
}

func TestShallowerReplacementKeepsSlot(t *testing.T) {
	deep := field("Deep", 1)
	deep.DBTag = "shared"
	near := field("Near", 3)
	near.DBTag = "shared"
	promoted := Field[string]{Name: "Inner", Anonymous: true, Promotable: true, LocalIndex: 2, Nested: []Field[string]{deep}}
	outer := Field[string]{Name: "Outer", Anonymous: true, Promotable: true, LocalIndex: 0, Nested: []Field[string]{promoted}}
	got, err := Columns([]Field[string]{outer, field("Other", 1), near})
	if err != nil || len(got) != 2 || got[0].Payload != "Near" || got[0].Depth != 0 ||
		!slices.Equal(got[0].Index, []int{3}) || got[1].Column != "other" {
		t.Fatalf("got %#v, %v", got, err)
	}
}

func TestFlattenDiscardsNestedDepth(t *testing.T) {
	leaf := field("Deep", 5)
	leaf.DBTag = "same"
	promoted := Field[string]{Name: "Embedded", Anonymous: true, Promotable: true, LocalIndex: 2, Nested: []Field[string]{leaf}}
	flat := Field[string]{Name: "Total", DBTag: ",embed", Exported: true, Flattenable: true, LocalIndex: 1, Nested: []Field[string]{promoted}}
	direct := field("Direct", 3)
	direct.DBTag = "total_same"
	got, err := Columns([]Field[string]{flat, direct})
	if err != nil || len(got) != 1 || got[0].Payload != "Deep" || got[0].Depth != 0 ||
		!slices.Equal(got[0].Index, []int{1, 2, 5}) {
		t.Fatalf("got %#v, %v", got, err)
	}
}

func TestColumnsUseColumnIdentityNotGoName(t *testing.T) {
	leaf := field("Amount", 0)
	flat := Field[string]{Name: "Total", DBTag: ",embed", Exported: true, Flattenable: true, Nested: []Field[string]{leaf}}
	direct := field("TotalAmount", 1)
	direct.DBTag = "other"
	got, err := Columns([]Field[string]{flat, direct})
	if err != nil || len(got) != 2 || got[0].Prefix+got[0].Name != got[1].Name ||
		got[0].Column != "total_amount" || got[1].Column != "other" {
		t.Fatalf("got %#v, %v", got, err)
	}
}
