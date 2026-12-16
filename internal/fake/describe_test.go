package fake_test

import (
	"strings"
	"testing"

	"go.laravel.com/internal/fake"
)

func TestDescribeCutsLongListsAndLinesShort(t *testing.T) {
	got := fake.Describe(12, func(i int) string {
		if i == 0 {
			return "a\n" + strings.Repeat("é", 400)
		}
		return "item"
	})

	want := `  a\n` + strings.Repeat("é", 297) + "..." + strings.Repeat("\n  item", 9) + "\n  ... and 2 more"
	if got != want {
		t.Errorf("Describe = %q, want %q", got, want)
	}
}

func TestValue(t *testing.T) {
	type user struct {
		Email    string
		Password string `json:"-"`
	}
	type event struct{ User *user }
	type private struct{ id int }
	type callback struct{ Run func() }

	for _, test := range []struct {
		value any
		want  string
	}{
		{event{User: &user{Email: "a@example.com", Password: "secret"}}, `fake_test.event {"User":{"Email":"a@example.com"}}`},
		{private{id: 7}, `fake_test.private {id:7}`},
		{callback{}, `fake_test.callback {Run:<nil>}`},
	} {
		if got := fake.Value(test.value); got != test.want {
			t.Errorf("Value = %q, want %q", got, test.want)
		}
	}
}
