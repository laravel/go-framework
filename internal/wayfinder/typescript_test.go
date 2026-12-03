package wayfinder

import "testing"

// The expected values come from running PHP Wayfinder's TypeScript class.
func TestSafeMethodMatchesPHPWayfinder(t *testing.T) {
	tests := []struct{ name, suffix, want string }{
		{"delete", "Method", "deleteMethod"},
		{"default", "Param", "defaultParam"},
		{"404", "Method", "method404"},
		{"2fa", "Method", "method2fa"},
		{"", "Method", ""},
		{"ça", "Method", "ça"},
		{"invalid#js@name", "Method", "invalid_js_name"},
		{"my-package::store", "Method", "myPackageStore"},
		{"snake_case-x", "Method", "snakeCaseX"},
		{"ação", "Method", "ação"},
		{"a-ßb", "Method", "aSsb"},
		{"x-ﬁ", "Method", "xFi"},
		{"İ-x", "Method", "i̇X"},
		{"$ok", "Method", "$ok"},
		{"StudlyCase", "Param", "StudlyCase"},
	}
	for _, test := range tests {
		if got := SafeMethod(test.name, test.suffix); got != test.want {
			t.Errorf("SafeMethod(%q, %q) = %q, want %q", test.name, test.suffix, got, test.want)
		}
	}
}

func TestXXH128MatchesPHP(t *testing.T) {
	if got, want := xxh128("/posts"), "88da506a8a73ca0fbbd688049b7198ad"; got != want {
		t.Errorf("xxh128(/posts) = %s, want %s", got, want)
	}
}
