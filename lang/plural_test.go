package lang

import "testing"

func TestChoose(t *testing.T) {
	t.Parallel()

	tests := []struct {
		line   string
		number float64
		want   string
	}{
		{"first", 1, "first"},
		{"first", 10, "first"},
		{"first|second", 1, "first"},
		{"first|second", 10, "second"},
		{"first|second", 0, "second"},

		{"{0}  first|{1}second", 0, "first"},
		{"{1}first|{2}second", 1, "first"},
		{"{1}first|{2}second", 2, "second"},
		{"{2}first|{1}second", 2, "first"},
		{"{9}first|{10}second", 0, "second"},
		{"{9}first|{10}second", 1, "first"},
		{"{0}|{1}second", 0, ""},
		{"{0}first|{1}", 1, ""},
		{"{1.3}first|{2.3}second", .3, "second"},
		{"{1.3}first|{2.3}second", 1.3, "first"},
		{"{1.3}first|{2.3}second", 2.3, "second"},
		{"{1}first\n            line|{2}second", 1, "first\n            line"},
		{"{1}first \n            line|{2}second", 1, "first \n            line"},

		{"{0}  first|[1,9]second", 0, "first"},
		{"{0}first|[1,9]second", 1, "second"},
		{"{0}first|[1,9]second", 10, "second"},
		{"{0}first|[2,9]second", 1, "first"},
		{"[4,*]first|[1,3]second", 1, "second"},
		{"[4,*]first|[1,3]second", 100, "first"},
		{"[1,5]first|[6,10]second", 7, "second"},
		{"[*,4]first|[5,*]second", 1, "first"},
		{"[5,*]first|[*,4]second", 1, "second"},
		{"[5,*]first|[*,4]second", 0, "second"},

		{"{0}first|[1,3]second|[4,*]third", 0, "first"},
		{"{0}first|[1,3]second|[4,*]third", 1, "second"},
		{"{0}first|[1,3]second|[4,*]third", 9, "third"},

		{"[*,-1]first|{0}second|[1,*]third", -4, "first"},
		{"[*,-1] first|{0} second|[1,*] third", -4, "first"},
		{"[*,-1]first|{0}second|[1,*]third", 0, "second"},
		{"[*,-1] first|{0} second|[1,*] third", 0, "second"},
		{"[*,-1]first|{0}second|[1,*]third", 9, "third"},
		{"[-5,-1]first|{0}second|[1,*]third", -4, "first"},

		{"first|second|third", 1, "first"},
		{"first|second|third", 9, "second"},
		{"first|second|third", 0, "second"},

		{"{0}  first | { 1 } second", 0, "first"},
		{"{0}  first | { 1 } second", 1, "second"},
		{"[4,*]first | [1,3]second", 100, "first"},
		{"[4,*]first | [1,3]second", 1, "second"},

		{"[first](//example.com)|[second](//test.com)", 1, "[first](//example.com)"},
		{"[first](//example.com)|[second](//test.com)", 2, "[second](//test.com)"},
		{"{0}[first](//example.com)|{1}[second](//test.com)", 0, "[first](//example.com)"},
		{"{0}[first](//example.com)|{1}[second](//test.com)", 1, "[second](//test.com)"},
		{"{0}[first](//example.com)|[2,*][second](//test.com)", 0, "[first](//example.com)"},
		{"{0}[first](//example.com)|[2,*][second](//test.com)", 1, "[first](//example.com)"},
		{"{0}[first](//example.com)|[2,*][second](//test.com)", 10, "[second](//test.com)"},
		{"{0}[first](//example.com)|{2.3}[second](//test.com)", 0, "[first](//example.com)"},
		{"{0}[first](//example.com)|{2.3}[second](//test.com)", 1, "[first](//example.com)"},
		{"{0}[first](//example.com)|{2.3}[second](//test.com)", 2.3, "[second](//test.com)"},
	}

	for _, test := range tests {
		if got := choose(test.line, test.number, "en"); got != test.want {
			t.Errorf("choose(%q, %v, en) = %q, want %q", test.line, test.number, got, test.want)
		}
	}
}

func TestChoosePluralizesFloats(t *testing.T) {
	t.Parallel()

	if got := choose("singular|plural", 0.5, "en"); got != "plural" {
		t.Errorf("got %q, want %q", got, "plural")
	}
	if got := choose("{0} zero|{1} one|[2,*] many", 2.75, "pl"); got != "many" {
		t.Errorf("got %q, want %q", got, "many")
	}
}

func TestChooseUsesAbsoluteValueForPluralRules(t *testing.T) {
	t.Parallel()

	tests := []struct {
		line   string
		number float64
		locale string
		want   string
	}{
		{"item|items", -1, "en", "item"},
		{"item|items", -2, "en", "items"},
		{"файл|файла|файлов", -1, "ru", "файл"},
		{"файл|файла|файлов", -2, "ru", "файла"},
		{"файл|файла|файлов", -5, "ru", "файлов"},
		{"файл|файла|файлов", -21, "ru", "файл"},
		{"{-1} minus one|[*,*] other", -1, "en", "minus one"},
		{"item|items", -3, "en", "items"},
	}

	for _, test := range tests {
		if got := choose(test.line, test.number, test.locale); got != test.want {
			t.Errorf("choose(%q, %v, %s) = %q, want %q", test.line, test.number, test.locale, got, test.want)
		}
	}
}

func TestPluralIndex(t *testing.T) {
	t.Parallel()

	tests := []struct {
		locale string
		number float64
		want   int
	}{
		{"zh", 1, 0},
		{"zh", 5, 0},
		{"zh_HK", 5, 0},
		{"en", 1, 0},
		{"en", 2, 1},
		{"ru", 1, 0},
		{"ru", 2, 1},
		{"ru", 5, 2},
		{"ru", 21, 0},
		{"pl", 1, 0},
		{"pl", 3, 1},
		{"pl", 12, 2},
		{"fr", 0, 0},
		{"fr", 2, 1},
		{"ar", 0, 0},
		{"ar", 3, 3},
	}

	for _, test := range tests {
		if got := pluralIndex(test.locale, test.number); got != test.want {
			t.Errorf("pluralIndex(%q, %v) = %d, want %d", test.locale, test.number, got, test.want)
		}
	}
}
