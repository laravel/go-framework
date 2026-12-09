package telemetry

import "testing"

func TestRedactQuery(t *testing.T) {
	cases := []struct {
		query     string
		sensitive []string
		want      string
	}{
		{"q=shoes&page=2&debug", nil, "q=REDACTED&page=REDACTED&debug"},
		{"q=shoes&token=abc&token=def", []string{"token"}, "q=shoes&token=REDACTED&token=REDACTED"},
		{"%73ig=abc&Sig=def&%zz=ghi", []string{"sig", "%zz"}, "%73ig=REDACTED&Sig=def&%zz=REDACTED"},
		{"email=taylor%40laravel.com&=x", []string{"signature"}, "email=taylor%40laravel.com&=x"},
	}
	for _, c := range cases {
		if got := RedactQuery(c.query, c.sensitive); got != c.want {
			t.Errorf("RedactQuery(%q, %q) = %q, want %q", c.query, c.sensitive, got, c.want)
		}
	}
}
