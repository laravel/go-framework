package passkeys_test

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/eventtest"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"

	"go.laravel.com/auth/passkeys"
	"go.laravel.com/auth/passkeys/passkeystest"
)

func TestRegisteringAndLoggingInForEachAlgorithm(t *testing.T) {
	for name, alg := range map[string]int64{"ES256": passkeystest.ES256, "EdDSA": passkeystest.EdDSA, "RS256": passkeystest.RS256} {
		t.Run(name, func(t *testing.T) {
			client := newApp(t)
			dispatched := eventtest.New(client)
			user := createUser(t, client, "taylor@laravel.com")
			authenticator := passkeystest.New(origin)
			authenticator.Algorithm = alg
			authenticator.AAGUID = [16]byte{0xfb, 0xfc, 0x30, 0x07, 0x15, 0x4e, 0x4e, 0xcc, 0x8c, 0x0b, 0x6e, 0x02, 0x05, 0x57, 0xd7, 0xbd}

			register(t, client, user, authenticator, "").AssertCreated().
				AssertJSONPath("name", "Apple Passwords").
				AssertJSONPath("authenticator", "Apple Passwords").
				AssertJSONPath("backup_eligible", true).
				AssertJSONMissingPath("public_key").
				AssertJSONMissingPath("credential_id")
			client.AssertDatabaseHas("passkeys", db.Values{"user_id": user.ID, "aaguid": "fbfc3007-154e-4ecc-8c0b-6e020557d7bd", "sign_count": 0})
			dispatched.AssertDispatched(func(e passkeys.Registered[User]) bool { return e.User.ID == user.ID })

			browser := client.NewBrowser()
			credential := loginResponse(t, browser, authenticator)
			browser.PostJSON("/passkeys/login", map[string]any{"credential": credential}).AssertOK().AssertJSONPath("email", "taylor@laravel.com")
			browser.GetJSON("/me").AssertOK().AssertJSONPath("id", float64(user.ID))
			dispatched.AssertDispatched(func(e passkeys.Verified[User]) bool { return e.User.ID == user.ID })

			list, err := passkeys.For(client.Context(), user)
			if err != nil || len(list) != 1 || list[0].LastUsedAt == nil {
				t.Fatalf("the user's passkeys are %+v, %v", list, err)
			}
		})
	}
}

func TestRegistrationOptions(t *testing.T) {
	client := newApp(t)
	user := createUser(t, client, "taylor@laravel.com")

	res := client.ActingAs(user).GetJSON("/user/passkeys/options").AssertOK().
		AssertHeader("Cache-Control", "no-store").
		AssertJSONPath("options.rp.id", "localhost").
		AssertJSONPath("options.rp.name", "Laravel").
		AssertJSONPath("options.user.id", base64.RawURLEncoding.EncodeToString([]byte("user-1"))).
		AssertJSONPath("options.user.name", "taylor@laravel.com").
		AssertJSONPath("options.user.displayName", "Taylor Otwell").
		AssertJSONPath("options.attestation", "none").
		AssertJSONPath("options.authenticatorSelection.residentKey", "required").
		AssertJSONPath("options.authenticatorSelection.userVerification", "required").
		AssertJSONPath("options.timeout", float64(300000)).
		AssertJSONCount("options.pubKeyCredParams", 3).
		AssertJSONCount("options.excludeCredentials", 0).
		AssertJSONMissingPath("challenge_id")
	if len(res.JSON[map[string]map[string]any]()["options"]["challenge"].(string)) != 43 {
		t.Fatalf("the challenge is not 32 bytes: %s", res.Body)
	}

	authenticator := passkeystest.New(origin)
	register(t, client, user, authenticator, "Laptop").AssertCreated()
	client.ActingAs(user).GetJSON("/user/passkeys/options").AssertOK().
		AssertJSONCount("options.excludeCredentials", 1).
		AssertJSONPath("options.excludeCredentials.0.id", base64.RawURLEncoding.EncodeToString(authenticator.Credentials[0].ID))

	// The browser refuses to register an authenticator twice.
	options := client.ActingAs(user).GetJSON("/user/passkeys/options").AssertOK()
	if _, err := authenticator.Register(options.Body); err != passkeystest.ErrExcluded {
		t.Fatalf("registering again returned %v", err)
	}
}

func TestLoginOptionsAllowDiscoverableCredentials(t *testing.T) {
	client := newApp(t)

	client.GetJSON("/passkeys/login/options").AssertOK().
		AssertJSONPath("options.rpId", "localhost").
		AssertJSONPath("options.userVerification", "required").
		AssertJSONCount("options.allowCredentials", 0)
}

func TestRegistrationRejections(t *testing.T) {
	tests := map[string]struct {
		change  func(a *passkeystest.Authenticator)
		corrupt func(body map[string]any)
	}{
		"wrong origin":        {change: func(a *passkeystest.Authenticator) { a.Origin = "https://evil.example" }},
		"wrong RP ID hash":    {change: func(a *passkeystest.Authenticator) { a.RPID = "evil.example" }},
		"user not present":    {change: func(a *passkeystest.Authenticator) { a.UserPresent = false }},
		"user not verified":   {change: func(a *passkeystest.Authenticator) { a.UserVerified = false }},
		"packed attestation":  {change: func(a *passkeystest.Authenticator) { a.Format = "packed" }},
		"cross-origin iframe": {change: func(a *passkeystest.Authenticator) { a.CrossOrigin = true }},
		"malformed CBOR": {corrupt: func(body map[string]any) {
			response(body)["attestationObject"] = base64.RawURLEncoding.EncodeToString([]byte{0xa3, 0x63, 0x66, 0x6d})
		}},
		"rawId differs from the attested ID": {corrupt: func(body map[string]any) {
			credential(body)["rawId"] = "AAAA"
			credential(body)["id"] = "AAAA"
		}},
		"an assertion instead of an attestation": {corrupt: func(body map[string]any) {
			delete(response(body), "attestationObject")
		}},
		"padded base64": {corrupt: func(body map[string]any) {
			response(body)["clientDataJSON"] = response(body)["clientDataJSON"].(string) + "="
		}},
		"wrong credential type": {corrupt: func(body map[string]any) { credential(body)["type"] = "password" }},
		"no credential":         {corrupt: func(body map[string]any) { delete(body, "credential") }},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			client := newApp(t)
			dispatched := eventtest.New(client)
			user := createUser(t, client, "taylor@laravel.com")
			authenticator := passkeystest.New(origin)
			if test.change != nil {
				test.change(authenticator)
			}
			acting := client.ActingAs(user)
			options := acting.GetJSON("/user/passkeys/options").AssertOK()
			res, err := authenticator.Register(options.Body)
			if err != nil {
				t.Fatal(err)
			}
			body := mutate(t, map[string]any{"credential": res}, func(body map[string]any) {
				if test.corrupt != nil {
					test.corrupt(body)
				}
			})

			acting.PostJSON("/user/passkeys", body).
				AssertUnprocessable().
				AssertError(passkeys.ErrInvalid).
				AssertInvalidMessage("credential", "This passkey couldn't be verified. Please try again.")
			client.AssertDatabaseCount("passkeys", 0)
			dispatched.AssertNotDispatched[passkeys.Registered[User]]()
		})
	}
}

func TestRegistrationChallenges(t *testing.T) {
	client := newApp(t)
	taylor := createUser(t, client, "taylor@laravel.com")
	abigail := createUser(t, client, "abigail@laravel.com")
	authenticator := passkeystest.New(origin)

	// Without options, there's no challenge to answer.
	client.ActingAs(taylor).PostJSON("/user/passkeys", map[string]any{"credential": map[string]any{"id": "AA", "rawId": "AA", "type": "public-key"}}).
		AssertUnprocessable().AssertError(passkeys.ErrExpired)

	// A challenge issued to one user can't register a passkey for another
	// user, even in the same session.
	options := client.ActingAs(taylor).GetJSON("/user/passkeys/options").AssertOK()
	res, _ := authenticator.Register(options.Body)
	client.ActingAs(abigail).PostJSON("/user/passkeys", map[string]any{"credential": res}).AssertUnprocessable().AssertError(passkeys.ErrExpired)
	// The failed attempt used up the challenge.
	client.ActingAs(taylor).PostJSON("/user/passkeys", map[string]any{"credential": res}).AssertUnprocessable().AssertError(passkeys.ErrExpired)

	// Challenges expire after the timeout.
	options = client.ActingAs(taylor).GetJSON("/user/passkeys/options").AssertOK()
	res, _ = authenticator.Register(options.Body)
	client.Travel(5*time.Minute + time.Second)
	client.ActingAs(taylor).PostJSON("/user/passkeys", map[string]any{"credential": res}).AssertUnprocessable().AssertError(passkeys.ErrExpired)
	client.AssertDatabaseCount("passkeys", 0)
}

func TestACredentialIDCanOnlyBeRegisteredOnce(t *testing.T) {
	client := newApp(t)
	taylor := createUser(t, client, "taylor@laravel.com")
	abigail := createUser(t, client, "abigail@laravel.com")
	authenticator := passkeystest.New(origin)

	options := client.ActingAs(taylor).GetJSON("/user/passkeys/options").AssertOK()
	res, _ := authenticator.Register(options.Body)
	taken := passkeys.Passkey{UserID: abigail.AuthIdentifier(), Name: "Theirs", CredentialID: res.ID, PublicKey: []byte{0xa0}, Transports: db.NewJSON([]string{})}
	if err := model.Create(client.Context(), &taken); err != nil {
		t.Fatal(err)
	}

	client.ActingAs(taylor).PostJSON("/user/passkeys", map[string]any{"credential": res}).AssertUnprocessable().AssertError(passkeys.ErrInvalid)
	client.AssertDatabaseCount("passkeys", 1)
}

func TestNamesAreLimitedTo255Characters(t *testing.T) {
	client := newApp(t)
	user := createUser(t, client, "taylor@laravel.com")

	register(t, client, user, passkeystest.New(origin), strings.Repeat("a", 256)).AssertUnprocessable().AssertInvalid("name")
	register(t, client, user, passkeystest.New(origin), strings.Repeat("é", 255)).AssertCreated()
}

func TestTransportsAreFilteredToKnownValues(t *testing.T) {
	client := newApp(t)
	user := createUser(t, client, "taylor@laravel.com")
	authenticator := passkeystest.New(origin)
	acting := client.ActingAs(user)
	options := acting.GetJSON("/user/passkeys/options").AssertOK()
	res, _ := authenticator.Register(options.Body)
	res.Transports = []string{"usb", "<script>", "usb", "internal"}

	acting.PostJSON("/user/passkeys", map[string]any{"credential": res}).AssertCreated()
	acting.GetJSON("/user/passkeys/options").AssertJSONPath("options.excludeCredentials.0.transports", []any{"usb", "internal"})
}

func TestLoginRejections(t *testing.T) {
	tests := map[string]struct {
		change  func(a *passkeystest.Authenticator, client *laraveltest.Client)
		corrupt func(body map[string]any)
		want    error
	}{
		"wrong origin":      {change: func(a *passkeystest.Authenticator, _ *laraveltest.Client) { a.Origin = "http://localhost:8080" }},
		"wrong RP ID hash":  {change: func(a *passkeystest.Authenticator, _ *laraveltest.Client) { a.RPID = "evil.example" }},
		"user not present":  {change: func(a *passkeystest.Authenticator, _ *laraveltest.Client) { a.UserPresent = false }},
		"user not verified": {change: func(a *passkeystest.Authenticator, _ *laraveltest.Client) { a.UserVerified = false }},
		"bad signature": {corrupt: func(body map[string]any) {
			signature, _ := base64.RawURLEncoding.DecodeString(response(body)["signature"].(string))
			signature[len(signature)-1] ^= 1
			response(body)["signature"] = base64.RawURLEncoding.EncodeToString(signature)
		}},
		"tampered authenticator data": {corrupt: func(body map[string]any) {
			data, _ := base64.RawURLEncoding.DecodeString(response(body)["authenticatorData"].(string))
			data[36]++
			response(body)["authenticatorData"] = base64.RawURLEncoding.EncodeToString(data)
		}},
		"another user's handle": {corrupt: func(body map[string]any) {
			response(body)["userHandle"] = base64.RawURLEncoding.EncodeToString([]byte("user-2"))
		}},
		// §7.2 step 6: a login without a username needs the user handle.
		"no user handle":   {corrupt: func(body map[string]any) { delete(response(body), "userHandle") }},
		"null user handle": {corrupt: func(body map[string]any) { response(body)["userHandle"] = nil }},
		"unknown credential": {
			corrupt: func(body map[string]any) {
				credential(body)["id"] = "c29tZW9uZS1lbHNl"
				credential(body)["rawId"] = "c29tZW9uZS1lbHNl"
			},
			want: passkeys.ErrUnknown,
		},
		"an attestation instead of an assertion": {corrupt: func(body map[string]any) {
			response(body)["attestationObject"] = "oA"
		}},
		"not JSON": {corrupt: func(body map[string]any) { body["credential"] = "not a credential" }},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			client := newApp(t)
			dispatched := eventtest.New(client)
			user := createUser(t, client, "taylor@laravel.com")
			createUser(t, client, "abigail@laravel.com")
			authenticator := passkeystest.New(origin)
			register(t, client, user, authenticator, "Laptop").AssertCreated()
			if test.change != nil {
				test.change(authenticator, client)
			}

			browser := client.NewBrowser()
			res := loginResponse(t, browser, authenticator)
			body := mutate(t, map[string]any{"credential": res}, func(body map[string]any) {
				if test.corrupt != nil {
					test.corrupt(body)
				}
			})
			want := test.want
			if want == nil {
				want = passkeys.ErrInvalid
			}

			browser.PostJSON("/passkeys/login", body).AssertUnprocessable().AssertError(want).AssertInvalid("credential")
			browser.GetJSON("/me").AssertUnauthorized()
			dispatched.AssertNotDispatched[passkeys.Verified[User]]()
		})
	}
}

func TestLoginChallengesAreUsedOnce(t *testing.T) {
	client := newApp(t)
	user := createUser(t, client, "taylor@laravel.com")
	authenticator := passkeystest.New(origin)
	register(t, client, user, authenticator, "Laptop").AssertCreated()

	browser := client.NewBrowser()
	res := loginResponse(t, browser, authenticator)
	browser.PostJSON("/passkeys/login", map[string]any{"credential": res}).AssertOK()

	// Replaying the same response, from the same browser or another one,
	// fails.
	browser.PostJSON("/passkeys/login", map[string]any{"credential": res}).AssertUnprocessable().AssertError(passkeys.ErrExpired)
	client.NewBrowser().PostJSON("/passkeys/login", map[string]any{"credential": res}).AssertUnprocessable().AssertError(passkeys.ErrExpired)

	// A response to another session's challenge fails, even when this
	// session has a challenge of its own.
	other := client.NewBrowser()
	other.GetJSON("/passkeys/login/options").AssertOK()
	stolen := loginResponse(t, client.NewBrowser(), authenticator)
	other.PostJSON("/passkeys/login", map[string]any{"credential": stolen}).AssertUnprocessable().AssertError(passkeys.ErrInvalid)

	// Challenges expire.
	late := client.NewBrowser()
	res = loginResponse(t, late, authenticator)
	client.Travel(5*time.Minute + time.Second)
	late.PostJSON("/passkeys/login", map[string]any{"credential": res}).AssertUnprocessable().AssertError(passkeys.ErrExpired)
}

func TestSignCountsAreStored(t *testing.T) {
	client := newApp(t)
	dispatched := eventtest.New(client)
	user := createUser(t, client, "taylor@laravel.com")
	authenticator := passkeystest.New(origin)
	authenticator.Counter, authenticator.BackupEligible, authenticator.BackedUp = true, false, false
	register(t, client, user, authenticator, "Security key").AssertCreated()

	for want := 1; want <= 2; want++ {
		browser := client.NewBrowser()
		browser.PostJSON("/passkeys/login", map[string]any{"credential": loginResponse(t, browser, authenticator)}).AssertOK()
		client.AssertDatabaseHas("passkeys", db.Values{"sign_count": want, "backup_eligible": false})
	}

	// A clone of the authenticator reports a counter the server has seen.
	authenticator.Credentials[0].SignCount = 1
	browser := client.NewBrowser()
	browser.PostJSON("/passkeys/login", map[string]any{"credential": loginResponse(t, browser, authenticator)}).AssertUnprocessable().AssertError(passkeys.ErrInvalid)
	browser.GetJSON("/me").AssertUnauthorized()
	client.AssertDatabaseHas("passkeys", db.Values{"sign_count": 2})
	dispatched.AssertNotDispatched[passkeys.SignCountRegressed[User]]()
}

func TestASyncedPasskeysCounterMayGoBackward(t *testing.T) {
	client := newApp(t)
	dispatched := eventtest.New(client)
	user := createUser(t, client, "taylor@laravel.com")
	authenticator := passkeystest.New(origin)
	authenticator.Counter = true
	register(t, client, user, authenticator, "Password manager").AssertCreated()
	for range 2 {
		browser := client.NewBrowser()
		browser.PostJSON("/passkeys/login", map[string]any{"credential": loginResponse(t, browser, authenticator)}).AssertOK()
	}
	client.AssertDatabaseHas("passkeys", db.Values{"sign_count": 2, "backup_eligible": true})
	dispatched.AssertNotDispatched[passkeys.SignCountRegressed[User]]()

	// Another device of the same provider reports an older counter.
	authenticator.Credentials[0].SignCount = 0
	browser := client.NewBrowser()
	browser.PostJSON("/passkeys/login", map[string]any{"credential": loginResponse(t, browser, authenticator)}).AssertOK()
	browser.GetJSON("/me").AssertOK().AssertJSONPath("id", float64(user.ID))
	client.AssertDatabaseHas("passkeys", db.Values{"sign_count": 2})
	dispatched.AssertDispatched(func(e passkeys.SignCountRegressed[User]) bool {
		return e.User.ID == user.ID && e.SignCount == 1 && e.Passkey.SignCount == 2 && e.Passkey.LastUsedAt != nil
	})
}

// activeUsers omits suspended users from the application's users, as
// docs/authentication.md suggests.
type activeUsers struct{ auth.ModelUsers[User] }

func (u activeUsers) Find(ctx context.Context, id string) (*User, error) {
	user, err := u.ModelUsers.Find(ctx, id)
	if err != nil || user == nil || user.Email == "suspended@laravel.com" {
		return nil, err
	}

	return user, nil
}

func TestLoginFindsUsersThroughTheApplicationsUsers(t *testing.T) {
	client := newApp(t, laraveltest.OptionFunc(func(_ testing.TB, options *laravel.Options) {
		options.Users = []laravel.UserProvider{laravel.Users[User](activeUsers{})}
	}))
	dispatched := eventtest.New(client)
	taylor := createUser(t, client, "taylor@laravel.com")
	abigail := createUser(t, client, "abigail@laravel.com")
	suspended, active := passkeystest.New(origin), passkeystest.New(origin)
	register(t, client, taylor, suspended, "Laptop").AssertCreated()
	register(t, client, abigail, active, "Phone").AssertCreated()
	if err := model.Update(client.Context(), taylor, db.Values{"email": "suspended@laravel.com"}); err != nil {
		t.Fatal(err)
	}

	browser := client.NewBrowser()
	browser.PostJSON("/passkeys/login", map[string]any{"credential": loginResponse(t, browser, suspended)}).
		AssertUnprocessable().AssertError(passkeys.ErrUnknown)
	browser.GetJSON("/me").AssertUnauthorized()

	options := client.GetJSON("/api/passkeys/login/options").AssertOK()
	res, _ := suspended.Login(options.Body)
	client.PostJSON("/api/passkeys/login", map[string]any{"credential": res, "challenge_id": options.JSON[map[string]any]()["challenge_id"]}).
		AssertUnprocessable().AssertError(passkeys.ErrUnknown)
	dispatched.AssertNotDispatched[passkeys.Verified[User]]()

	browser.PostJSON("/passkeys/login", map[string]any{"credential": loginResponse(t, browser, active)}).
		AssertOK().AssertJSONPath("email", "abigail@laravel.com")
}

func TestConfirmingAndRequiringConfirmation(t *testing.T) {
	client := newApp(t)
	dispatched := eventtest.New(client)
	taylor := createUser(t, client, "taylor@laravel.com")
	abigail := createUser(t, client, "abigail@laravel.com")
	mine, theirs := passkeystest.New(origin), passkeystest.New(origin)
	register(t, client, taylor, mine, "Laptop").AssertCreated()
	register(t, client, abigail, theirs, "Phone").AssertCreated()
	list, _ := passkeys.For(client.Context(), taylor)

	acting := client.ActingAs(taylor)
	acting.DeleteJSON(fmt.Sprintf("/user/passkeys/%d", list[0].ID)).AssertStatus(http.StatusLocked).AssertError(passkeys.ErrConfirmationRequired)
	acting.Get("/settings/security").AssertRedirect("/passkeys/confirm")

	options := acting.GetJSON("/passkeys/confirm/options").AssertOK().
		AssertJSONCount("options.allowCredentials", 1).
		AssertJSONPath("options.allowCredentials.0.id", base64.RawURLEncoding.EncodeToString(mine.Credentials[0].ID)).
		AssertJSONPath("options.allowCredentials.0.transports", []any{"hybrid", "internal"})

	// Another user's passkey can't confirm, even when it verifies.
	res, err := theirs.LoginWith(theirs.Credentials[0], options.Body)
	if err != nil {
		t.Fatal(err)
	}
	acting.PostJSON("/passkeys/confirm", map[string]any{"credential": res}).AssertUnprocessable().AssertError(passkeys.ErrUnknown)
	acting.Get("/settings/security").AssertRedirect("/passkeys/confirm")

	options = acting.GetJSON("/passkeys/confirm/options").AssertOK()
	res, _ = mine.Login(options.Body)
	acting.PostJSON("/passkeys/confirm", map[string]any{"credential": res}).AssertNoContent()
	dispatched.AssertDispatched(func(e passkeys.Verified[User]) bool { return e.User.ID == taylor.ID })

	acting.Get("/settings/security").AssertOK().AssertSee("Security settings")
	client.Travel(3*time.Hour + time.Second)
	acting.Get("/settings/security").AssertRedirect("/passkeys/confirm")
}

func TestAConfirmationNeedsNoUserHandle(t *testing.T) {
	client := newApp(t)
	user := createUser(t, client, "taylor@laravel.com")
	authenticator := passkeystest.New(origin)
	register(t, client, user, authenticator, "Laptop").AssertCreated()
	authenticator.Credentials[0].UserHandle = nil

	acting := client.ActingAs(user)
	options := acting.GetJSON("/passkeys/confirm/options").AssertOK()
	res, _ := authenticator.Login(options.Body)
	acting.PostJSON("/passkeys/confirm", map[string]any{"credential": res}).AssertNoContent()
}

func TestAConfirmationBelongsToTheUserWhoMadeIt(t *testing.T) {
	client := newApp(t)
	taylor := createUser(t, client, "taylor@laravel.com")
	abigail := createUser(t, client, "abigail@laravel.com")
	mine, theirs := passkeystest.New(origin), passkeystest.New(origin)
	register(t, client, taylor, mine, "Laptop").AssertCreated()
	register(t, client, abigail, theirs, "Phone").AssertCreated()

	browser := client.NewBrowser()
	browser.PostJSON("/passkeys/login", map[string]any{"credential": loginResponse(t, browser, mine)}).AssertOK()
	options := browser.GetJSON("/passkeys/confirm/options").AssertOK()
	res, _ := mine.Login(options.Body)
	browser.PostJSON("/passkeys/confirm", map[string]any{"credential": res}).AssertNoContent()
	browser.Get("/settings/security").AssertOK()

	// Abigail logs in on the same browser without Taylor logging out.
	browser.PostJSON("/passkeys/login", map[string]any{"credential": loginResponse(t, browser, theirs)}).AssertOK()
	browser.GetJSON("/me").AssertJSONPath("email", "abigail@laravel.com")
	browser.Get("/settings/security").AssertRedirect("/passkeys/confirm")
}

func TestALoginChallengeCannotConfirm(t *testing.T) {
	client := newApp(t)
	user := createUser(t, client, "taylor@laravel.com")
	authenticator := passkeystest.New(origin)
	register(t, client, user, authenticator, "Laptop").AssertCreated()

	acting := client.ActingAs(user)
	options := acting.GetJSON("/passkeys/login/options").AssertOK()
	res, _ := authenticator.Login(options.Body)
	acting.PostJSON("/passkeys/confirm", map[string]any{"credential": res}).AssertUnprocessable().AssertError(passkeys.ErrExpired)
}

func TestDeletingPasskeys(t *testing.T) {
	client := newApp(t)
	taylor := createUser(t, client, "taylor@laravel.com")
	abigail := createUser(t, client, "abigail@laravel.com")
	register(t, client, taylor, passkeystest.New(origin), "Laptop").AssertCreated()
	register(t, client, abigail, passkeystest.New(origin), "Phone").AssertCreated()
	mine, _ := passkeys.For(client.Context(), taylor)
	theirs, _ := passkeys.For(client.Context(), abigail)
	dispatched := eventtest.New(client)

	confirmed := client.ActingAs(taylor).WithContext(func(ctx context.Context) context.Context {
		return passkeys.Fake(ctx, taylor)
	})
	confirmed.PostJSON("/passkeys/confirm", map[string]any{}).AssertNoContent()

	confirmed.DeleteJSON(fmt.Sprintf("/user/passkeys/%d", theirs[0].ID)).AssertNotFound()
	confirmed.DeleteJSON(fmt.Sprintf("/user/passkeys/%d", mine[0].ID)).AssertNoContent()
	client.AssertDatabaseMissing("passkeys", db.Values{"id": mine[0].ID})
	client.AssertDatabaseHas("passkeys", db.Values{"id": theirs[0].ID})
	dispatched.AssertDispatched(func(e passkeys.Deleted[User]) bool { return e.Passkey.ID == mine[0].ID })
}

func TestListingPasskeys(t *testing.T) {
	client := newApp(t)
	user := createUser(t, client, "taylor@laravel.com")
	register(t, client, user, passkeystest.New(origin), "Laptop").AssertCreated()
	register(t, client, user, passkeystest.New(origin), "Phone").AssertCreated()

	client.ActingAs(user).GetJSON("/user/passkeys").AssertOK().
		AssertJSONCount("", 2).
		AssertJSONPath("0.name", "Laptop").
		AssertJSONPath("1.name", "Phone").
		AssertJSONPath("0.authenticator", nil).
		AssertJSONMissingPath("0.public_key")
}

func TestSessionlessClientsUseChallengeIDs(t *testing.T) {
	client := newApp(t)
	user := createUser(t, client, "taylor@laravel.com")
	authenticator := passkeystest.New(origin)
	register(t, client, user, authenticator, "Laptop").AssertCreated()

	options := client.GetJSON("/api/passkeys/login/options").AssertOK()
	id := options.JSON[map[string]any]()["challenge_id"].(string)
	if len(id) < 20 {
		t.Fatalf("the challenge ID is %q", id)
	}
	res, _ := authenticator.Login(options.Body)

	client.PostJSON("/api/passkeys/login", map[string]any{"credential": res}).AssertUnprocessable().AssertError(passkeys.ErrExpired)
	client.PostJSON("/api/passkeys/login", map[string]any{"credential": res, "challenge_id": "nope"}).AssertUnprocessable().AssertError(passkeys.ErrExpired)
	client.PostJSON("/api/passkeys/login", map[string]any{"credential": res, "challenge_id": id}).AssertOK().AssertJSONPath("email", "taylor@laravel.com")
	client.PostJSON("/api/passkeys/login", map[string]any{"credential": res, "challenge_id": id}).AssertUnprocessable().AssertError(passkeys.ErrExpired)

	options = client.GetJSON("/api/passkeys/login/options").AssertOK()
	id = options.JSON[map[string]any]()["challenge_id"].(string)
	res, _ = authenticator.Login(options.Body)
	client.Travel(5*time.Minute + time.Second)
	client.PostJSON("/api/passkeys/login", map[string]any{"credential": res, "challenge_id": id}).AssertUnprocessable().AssertError(passkeys.ErrExpired)
}

func TestFakingCeremonies(t *testing.T) {
	client := newApp(t)
	user := createUser(t, client, "taylor@laravel.com")

	client.WithContext(func(ctx context.Context) context.Context {
		return passkeys.Fake(ctx, user)
	}).PostJSON("/passkeys/login", map[string]any{}).AssertOK().AssertJSONPath("id", float64(user.ID))
	client.GetJSON("/me").AssertOK()

	failing := client.NewBrowser().WithContext(passkeys.FakeFailed)
	failing.PostJSON("/passkeys/login", map[string]any{}).AssertUnprocessable().AssertError(passkeys.ErrInvalid)

	faked := client.ActingAs(user).WithContext(func(ctx context.Context) context.Context {
		return passkeys.Fake(ctx, user)
	})
	faked.PostJSON("/user/passkeys", map[string]any{"name": "Fake"}).AssertCreated().AssertJSONPath("name", "Fake")
	client.AssertDatabaseHas("passkeys", db.Values{"name": "Fake", "user_id": user.ID})
}

func TestMisconfigurationStopsTheApplication(t *testing.T) {
	tests := map[string]struct {
		env       map[string]string
		configure func(cfg *passkeys.Config)
		want      string
	}{
		"an origin outside the RP ID": {
			env:  map[string]string{"APP_URL": "https://example.com", "PASSKEYS_ALLOWED_ORIGINS": "https://example.org"},
			want: "outside the relying party ID",
		},
		"an RP ID that isn't a registrable suffix": {
			env:  map[string]string{"APP_URL": "https://example.com", "PASSKEYS_RP_ID": "app.example.com"},
			want: "outside the relying party ID",
		},
		"an IP address": {
			env:  map[string]string{"APP_URL": "http://127.0.0.1:8000"},
			want: "must be a domain",
		},
		"an origin with a path": {
			configure: func(cfg *passkeys.Config) { cfg.AllowedOrigins = []string{"http://localhost/login"} },
			want:      "must be a scheme and host",
		},
		"a zero timeout": {
			env:  map[string]string{"PASSKEYS_TIMEOUT": "0"},
			want: "PASSKEYS_TIMEOUT",
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			env := map[string]string{"APP_URL": origin}
			for k, v := range test.env {
				env[k] = v
			}
			var configure []func(cfg *passkeys.Config)
			if test.configure != nil {
				configure = append(configure, test.configure)
			}
			_, err := laravel.New(laravel.Options{
				Env:      config.NewEnv(env),
				Packages: []laravel.Package{passkeys.New(configure...)},
			})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("got %v, want an error about %q", err, test.want)
			}
		})
	}
}

func TestSubdomainsAndNativeAppOriginsAreAllowed(t *testing.T) {
	_, err := laravel.New(laravel.Options{
		Env: config.NewEnv(map[string]string{
			"APP_URL":                  "https://app.example.com",
			"PASSKEYS_RP_ID":           "example.com",
			"PASSKEYS_ALLOWED_ORIGINS": "https://example.com,https://admin.example.com,android:apk-key-hash:abc",
		}),
		Packages: []laravel.Package{passkeys.New()},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestOriginsAreNormalized(t *testing.T) {
	for _, appURL := range []string{"http://localhost:80", "http://LOCALHOST", "http://localhost/", "HTTP://LocalHost:80/"} {
		t.Run(appURL, func(t *testing.T) {
			client := newApp(t, laraveltest.Env(map[string]string{"APP_URL": appURL}))
			user := createUser(t, client, "taylor@laravel.com")
			authenticator := passkeystest.New(origin)

			client.ActingAs(user).GetJSON("/user/passkeys/options").AssertOK().AssertJSONPath("options.rp.id", "localhost")
			register(t, client, user, authenticator, "Laptop").AssertCreated()
			browser := client.NewBrowser()
			browser.PostJSON("/passkeys/login", map[string]any{"credential": loginResponse(t, browser, authenticator)}).AssertOK()
		})
	}

	t.Run("allowed origins", func(t *testing.T) {
		client := newApp(t, laraveltest.Env(map[string]string{
			"PASSKEYS_RP_ID":           "LocalHost",
			"PASSKEYS_ALLOWED_ORIGINS": "HTTP://Admin.LOCALHOST:80/,https://localhost:8443",
		}))
		user := createUser(t, client, "taylor@laravel.com")
		for _, at := range []string{"http://admin.localhost", "https://localhost:8443"} {
			authenticator := passkeystest.New(at)
			register(t, client, user, authenticator, at).AssertCreated()
			browser := client.NewBrowser()
			browser.PostJSON("/passkeys/login", map[string]any{"credential": loginResponse(t, browser, authenticator)}).AssertOK()
		}
	})
}

func credential(body map[string]any) map[string]any {
	return body["credential"].(map[string]any)
}

func response(body map[string]any) map[string]any {
	return credential(body)["response"].(map[string]any)
}
