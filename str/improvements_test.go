package str

import "testing"

// Test fixes for edge cases
func TestInflectSafety(t *testing.T) {
	t.Run("handles empty string", func(t *testing.T) {
		result := Plural("")
		if result != "" {
			t.Errorf("Plural(\"\") = %q, want \"\"", result)
		}
	})

	t.Run("handles whitespace only", func(t *testing.T) {
		result := Plural("   ")
		if result != "   " {
			t.Errorf("Plural(\"   \") = %q, want \"   \"", result)
		}
	})

	t.Run("handles normal case", func(t *testing.T) {
		result := Plural("post")
		if result != "posts" {
			t.Errorf("Plural(\"post\") = %q, want \"posts\"", result)
		}
	})
}

func TestSingularValidation(t *testing.T) {
	t.Run("handles empty string", func(t *testing.T) {
		result := Singular("")
		if result != "" {
			t.Errorf("Singular(\"\") = %q, want \"\"", result)
		}
	})

	t.Run("handles whitespace only", func(t *testing.T) {
		result := Singular("   ")
		if result != "   " {
			t.Errorf("Singular(\"   \") = %q, want \"   \"", result)
		}
	})

	t.Run("handles normal case", func(t *testing.T) {
		result := Singular("posts")
		if result != "post" {
			t.Errorf("Singular(\"posts\") = %q, want \"post\"", result)
		}
	})
}

// Test new utility functions
func TestTruncate(t *testing.T) {
	tests := []struct {
		input string
		n     int
		want  string
	}{
		{"Hello World", 5, "Hello"},
		{"Hello", 10, "Hello"},
		{"Hello", 0, ""},
		{"Hello", -1, "Hello"},
		{"", 5, ""},
		{"Hello 世界", 7, "Hello 世"},
		{"🎉🎊🎈", 2, "🎉🎊"},
	}

	for _, tt := range tests {
		got := Truncate(tt.input, tt.n)
		if got != tt.want {
			t.Errorf("Truncate(%q, %d) = %q, want %q", tt.input, tt.n, got, tt.want)
		}
	}
}

func TestIsEmpty(t *testing.T) {
	tests := []struct {
		input string
		want  bool
	}{
		{"", true},
		{" ", false},
		{"hello", false},
		{"  ", false},
	}

	for _, tt := range tests {
		got := IsEmpty(tt.input)
		if got != tt.want {
			t.Errorf("IsEmpty(%q) = %v, want %v", tt.input, got, tt.want)
		}
	}
}

func TestIsBlank(t *testing.T) {
	tests := []struct {
		input string
		want  bool
	}{
		{"", true},
		{" ", true},
		{"  ", true},
		{"\t", true},
		{"\n", true},
		{"hello", false},
		{" hello ", false},
	}

	for _, tt := range tests {
		got := IsBlank(tt.input)
		if got != tt.want {
			t.Errorf("IsBlank(%q) = %v, want %v", tt.input, got, tt.want)
		}
	}
}

func TestContainsIgnoreCase(t *testing.T) {
	tests := []struct {
		s      string
		substr string
		want   bool
	}{
		{"Hello World", "world", true},
		{"Hello World", "WORLD", true},
		{"Hello World", "WoRlD", true},
		{"Hello World", "hello", true},
		{"Hello World", "foo", false},
		{"", "test", false},
		{"test", "", true},
		{"", "", true},
	}

	for _, tt := range tests {
		got := ContainsIgnoreCase(tt.s, tt.substr)
		if got != tt.want {
			t.Errorf("ContainsIgnoreCase(%q, %q) = %v, want %v", tt.s, tt.substr, got, tt.want)
		}
	}
}

func TestReverse(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"Hello", "olleH"},
		{"", ""},
		{"a", "a"},
		{"ab", "ba"},
		{"Hello World", "dlroW olleH"},
		{"Hello 世界", "界世 olleH"},
		{"🎉🎊🎈", "🎈🎊🎉"},
	}

	for _, tt := range tests {
		got := Reverse(tt.input)
		if got != tt.want {
			t.Errorf("Reverse(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

// Benchmark new functions
func BenchmarkTruncate(b *testing.B) {
	s := "The quick brown fox jumps over the lazy dog"
	for i := 0; i < b.N; i++ {
		Truncate(s, 20)
	}
}

func BenchmarkIsBlank(b *testing.B) {
	for i := 0; i < b.N; i++ {
		IsBlank("   ")
	}
}

func BenchmarkContainsIgnoreCase(b *testing.B) {
	for i := 0; i < b.N; i++ {
		ContainsIgnoreCase("Hello World", "WORLD")
	}
}

func BenchmarkReverse(b *testing.B) {
	s := "Hello World"
	for i := 0; i < b.N; i++ {
		Reverse(s)
	}
}
