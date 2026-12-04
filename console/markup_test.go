package console

import (
	"testing"

	"go.laravel.com/internal/terminal"
)

func TestMarkupStylesForEachTerminal(t *testing.T) {
	for _, test := range []struct {
		name   string
		markup string
		colors terminal.Colors
		want   string
	}{
		{"a Tailwind shade in 24-bit color", "<fg=emerald-400>Ready</>", terminal.RGB, "\x1b[38;2;0;212;146mReady\x1b[0m"},
		{"a shade on 256 colors", "<fg=emerald-400>Ready</>", terminal.Indexed, "\x1b[38;5;42mReady\x1b[0m"},
		{"a hex value on 16 colors", "<bg=#f00>!</>", terminal.ANSI, "\x1b[101m!\x1b[0m"},
		{"a name and options", "<fg=bright-blue;options=bold,underscore>x</>", terminal.RGB, "\x1b[94m\x1b[1m\x1b[4mx\x1b[0m"},
		{
			"nested tags restore the outer style", "<fg=red>a<options=bold>b</>c</>d", terminal.ANSI,
			"\x1b[31ma\x1b[0m\x1b[31m\x1b[1mb\x1b[0m\x1b[31mc\x1b[0md",
		},
		{"an unknown tag stays as text inside a style", "<fg=red><x>y</></>", terminal.ANSI, "\x1b[31m<x>y\x1b[0m\x1b[31m</>\x1b[0m"},
	} {
		if got := render(test.markup, test.colors); got != test.want {
			t.Errorf("%s: rendered %q, want %q", test.name, got, test.want)
		}
	}
}
