package bladec

import (
	"strings"
	"testing"
)

func compileTest(t *testing.T, src string) (*Result, error) {
	t.Helper()

	return Compile(src, Options{Name: "page", View: func(name string) bool { return name != "missing" }})
}

func TestCompileErrorsNameTheLine(t *testing.T) {
	tests := []struct {
		src  string
		line int
		want string
	}{
		{"<p>\n@if(A)\n<b>", 2, "@if is never closed"},
		{"<p>\n\n@endif", 3, "@endif has no opening directive"},
		{"@for(_, b := range A)\n@endif", 2, "@endif closes @for from line 1"},
		{"<p>\n@if(A\n", 2, "@if's ( is never closed"},
		{"<div>\n  <x-alert>\n", 2, "<x-alert> is never closed"},
		{"{{ A", 1, "{{ is never closed with }}"},
		{"\n\n@while(A)", 3, "@while isn't supported"},
		{"\n@foreach($a as $b)", 2, "@for (_, order := range Orders)"},
		{"\n@php($x = 1)", 2, "@go"},
		{"\n{{ $a }}", 2, "syntax error"},
		{"@include(\"missing\")", 1, "there's no view named missing"},
		{"@if(A)\n@go(x := 1)\n@endif\n{{ x }}", 4, "x is set inside a block that ended on line 3"},
		{"@go\nx := 1\ny = \n@endgo", 3, "@go: syntax error"},
		{"@go(Title = \"x\")", 1, "the view's data can't change"},
		{"@go(x = 1)", 1, "undefined: x"},
		{"@for(i := 0; i != 3; i++)\n@endfor", 1, "the condition compares the counter"},
		{"@if(true)\n@empty\n@endif", 2, "@empty must be inside @for"},
		{"@inject(\"a b\", \"X\")", 1, "@inject takes a variable's name"},
		{"a\n@go\n  a := 1\n  b := nope\n@endgo", 4, "undefined: nope"},
		{"@go(heading := 1)\n@section(\"s\")\n{{ heading }}\n@endsection", 3, "heading is set outside this @section"},
		{"@for(i := 0; i < 3; i++)\n@go(i++)\n@endfor", 2, "i is the loop's counter"},
		{"@for(i := 0; i < 3; i++)\n@go(i += 2)\n@endfor", 2, "i is the loop's counter"},
		{"@for(_, x := range A)\n@push(\"s\")\n@break\n@endpush\n@endfor", 3, "@break must be inside a loop in the same block"},
		{"{{ ñame }}", 1, "such as Ñame"},
	}
	for _, test := range tests {
		_, err := compileTest(t, test.src)
		e, ok := err.(*Error)
		if !ok {
			t.Errorf("%q: got %v, want a compile error", test.src, err)
			continue
		}
		if e.Line != test.line || !strings.Contains(e.Message, test.want) {
			t.Errorf("%q: got line %d %q, want line %d containing %q", test.src, e.Line, e.Message, test.line, test.want)
		}
	}
}

func TestCompileKeepsTextThatIsNotBlade(t *testing.T) {
	src := "<style>@media (max-width: 600px) {}</style> mail@example.com @@if {{-- gone --}}@{{ raw }}"
	result, err := compileTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	want := `<style>@media (max-width: 600px) {}</style> mail@example.com @if {{"{{"}} raw }}`
	if result.Source != want {
		t.Errorf("got  %s\nwant %s", result.Source, want)
	}
}

func TestCompileMapsLinesBackToTheView(t *testing.T) {
	result, err := compileTest(t, "<ul>\n@for(_, item := range Items)\n<li>{{ item }}</li>\n@endfor\n</ul>")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(result.Source, "\n")
	for i, line := range lines {
		if strings.Contains(line, "<li>") && result.Lines[i] != 3 {
			t.Errorf("the <li> line maps to line %d, want 3", result.Lines[i])
		}
	}
}
