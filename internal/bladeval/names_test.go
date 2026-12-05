package bladeval

import "testing"

func TestSameNameMatchesNormalizeName(t *testing.T) {
	names := []string{"user-id", "userId", "user_id", "UserID", "user", "users", "-", "", "ñame", "Ñame", "data-ñ", "data_Ñ"}
	for _, a := range names {
		for _, b := range names {
			if got, want := SameName(a, b), NormalizeName(a) == NormalizeName(b); got != want {
				t.Errorf("SameName(%q, %q) = %v, want %v", a, b, got, want)
			}
		}
	}
	if allocs := testing.AllocsPerRun(100, func() { SameName("user-id", "UserId") }); allocs != 0 {
		t.Errorf("SameName allocates %v times", allocs)
	}
}
