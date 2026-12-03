package auth

import "testing"

type rememberUser struct {
	ID            int64
	Password      string
	RememberToken *string
}

func TestRememberTokenOnlyAcceptsTheUsersToken(t *testing.T) {
	token := "the-real-remember-token"
	user := rememberUser{ID: 7, Password: "password-hash", RememberToken: &token}

	tests := []struct {
		name   string
		stored string
		sent   *remembered
		want   string
	}{
		{
			name:   "the user's token",
			stored: token,
			sent:   &remembered{ID: "7", Token: token},
			want:   token,
		},
		{
			name:   "a different token of the same length",
			stored: token,
			sent:   &remembered{ID: "7", Token: "the-real-remember-tokeN"},
			want:   "",
		},
		{
			name:   "a shorter token",
			stored: token,
			sent:   &remembered{ID: "7", Token: "the-real"},
			want:   "",
		},
		{
			name:   "another user's token",
			stored: token,
			sent:   &remembered{ID: "8", Token: token},
			want:   "",
		},
		{
			name:   "an empty token",
			stored: token,
			sent:   &remembered{ID: "7", Token: ""},
			want:   "",
		},
		{
			name:   "no token stored for the user",
			stored: "",
			sent:   &remembered{ID: "7", Token: ""},
			want:   "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u := user
			u.RememberToken = &tt.stored
			g := &guard[rememberUser]{sent: tt.sent}

			if got := g.rememberToken(&u); got != tt.want {
				t.Errorf("rememberToken() = %q, want %q", got, tt.want)
			}
		})
	}
}
