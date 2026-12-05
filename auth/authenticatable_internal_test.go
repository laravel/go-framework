package auth

import (
	"strings"
	"testing"
)

type renamedBoth struct {
	Hash  string
	Token string
}

func (u renamedBoth) AuthPassword() string           { return u.Hash }
func (renamedBoth) AuthPasswordColumn() string       { return "hash" }
func (u renamedBoth) AuthRememberToken() string      { return u.Token }
func (u *renamedBoth) SetAuthRememberToken(t string) { u.Token = t }
func (renamedBoth) AuthRememberTokenColumn() string  { return "token" }

var _ Authenticatable = (*renamedBoth)(nil)

// passwordOnly names its password and leaves the remember token to its field.
type passwordOnly struct {
	Hash          string
	RememberToken string
}

func (u passwordOnly) AuthPassword() string     { return u.Hash }
func (passwordOnly) AuthPasswordColumn() string { return "hash" }

var _ PasswordProvider = (*passwordOnly)(nil)

type plain struct {
	Password      string
	RememberToken string
}

func TestEachProviderWorksWithoutTheOther(t *testing.T) {
	user := &passwordOnly{Hash: "hashed", RememberToken: "old"}
	f := fieldsOf(user)
	if got := f.password(); got != "hashed" {
		t.Errorf("password = %q, want the AuthPassword value", got)
	}
	f.setRememberToken("new")
	if got := f.rememberToken(); got != "new" || user.RememberToken != "new" {
		t.Errorf("remember token = %q, field = %q, want the field read and set by name", got, user.RememberToken)
	}
	if got := passwordColumn[passwordOnly](); got != "hash" {
		t.Errorf("password column = %q, want hash", got)
	}
	if got := rememberTokenColumn[passwordOnly](); got != "remember_token" {
		t.Errorf("remember token column = %q, want the default", got)
	}
}

func TestProvidersReplaceTheFieldNames(t *testing.T) {
	user := &renamedBoth{Hash: "hashed"}
	f := fieldsOf(user)
	f.setRememberToken("token")
	if f.password() != "hashed" || f.rememberToken() != "token" || user.Token != "token" {
		t.Errorf("fields = %q, %q, %q", f.password(), f.rememberToken(), user.Token)
	}
	if passwordColumn[renamedBoth]() != "hash" || rememberTokenColumn[renamedBoth]() != "token" {
		t.Error("the columns are not the ones the provider names")
	}
}

func TestTypesWithoutProvidersKeepTheNameConvention(t *testing.T) {
	user := &plain{Password: "hashed", RememberToken: "token"}
	f := fieldsOf(user)
	if f.password() != "hashed" || f.rememberToken() != "token" {
		t.Errorf("fields = %q, %q", f.password(), f.rememberToken())
	}
	if passwordColumn[plain]() != "password" || rememberTokenColumn[plain]() != "remember_token" {
		t.Error("the columns are not the defaults")
	}
	checkProviders[plain]()
	checkProviders[renamedBoth]()
	checkProviders[passwordOnly]()
}

type halfPassword struct{ Password string }

func (halfPassword) AuthPassword() string { return "" }

type wrongShape struct{ Password string }

func (wrongShape) AuthPassword() int          { return 0 }
func (wrongShape) AuthPasswordColumn() string { return "password" }

func TestProvidersThatWouldBeIgnoredPanic(t *testing.T) {
	tests := map[string]struct {
		check func()
		want  string
	}{
		"a missing method":  {checkProviders[halfPassword], "it has no AuthPasswordColumn method"},
		"a wrong signature": {checkProviders[wrongShape], "its AuthPassword method is func() int, but it must be func() string"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			defer func() {
				got, _ := recover().(string)
				if !strings.Contains(got, test.want) {
					t.Errorf("panic = %q, want it to contain %q", got, test.want)
				}
			}()
			test.check()
			t.Error("did not panic")
		})
	}
}
