package auth

import (
	"context"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/laravel/go-framework/mail"
	"github.com/laravel/go-framework/urls"
	"github.com/laravel/go-framework/web"
)

// verificationLifetime is how long an email verification link works.
const verificationLifetime = time.Hour

// ErrInvalidVerificationLink is the 403 that [VerifyEmail] fails with when
// a link is intact but isn't the logged-in user's, or was sent to an
// address they no longer have. Match it with errors.Is to render a page
// that offers a new link.
var ErrInvalidVerificationLink error = &web.Error{Status: http.StatusForbidden, Message: "This verification link is invalid."}

// VerificationLink returns a signed link to the route named
// verification.verify, which works for 60 minutes. The route takes {id} and
// {hash} parameters: the user's ID, and a hash of their email address, so
// a link stops working once the address changes. An application whose
// verification.verify route lacks either parameter fails to start.
func VerificationLink[U any](r *web.Request, user *U) (string, error) {
	f := fieldsOf(user)

	return urls.TemporarySignedRoute(r, "verification.verify", verificationLifetime, "id", f.id(), "hash", emailHash(f.email()))
}

// SendVerificationLink queues a [VerificationEmail] with the user's
// [VerificationLink] to their MailAddress, unless they have verified their
// email already:
//
//	err := auth.SendVerificationLink(r, user)
//
// A worker sends the email, so the request doesn't wait for the mail
// provider. To send an email of your own, use [SendVerificationLinkWith].
func SendVerificationLink[U any, P interface {
	*U
	mail.Recipient
}](r *web.Request, user P) error {
	return SendVerificationLinkWith(r, (*U)(user), func(ctx context.Context, user *U, link string) error {
		return mail.To(P(user)).Queue(ctx, VerificationEmail{URL: link})
	})
}

// SendVerificationLinkWith is [SendVerificationLink] with an email of your
// own: it calls send with the user and their [VerificationLink], unless they
// have verified their email already:
//
//	err := auth.SendVerificationLinkWith(r, user, func(ctx context.Context, user *models.User, link string) error {
//		return mail.To(user).Send(ctx, mails.VerifyEmail{Link: link})
//	})
func SendVerificationLinkWith[U any](r *web.Request, user *U, send func(ctx context.Context, user *U, link string) error) error {
	if fieldsOf(user).emailVerified() {
		return nil
	}
	link, err := VerificationLink(r, user)
	if err != nil {
		return err
	}

	return send(r.Context(), user, link)
}

// A VerificationEmail is the email that [SendVerificationLink] sends: a
// button that opens URL, the link that verifies the address, and how long
// the link works.
type VerificationEmail struct {
	URL string
}

// Build returns the email, with the subject "Verify your email address".
func (m VerificationEmail) Build() mail.Message {
	return mail.Message{Subject: "Verify your email address", View: "auth::verify-email", Data: linkEmail{URL: m.URL, Minutes: int(verificationLifetime.Minutes())}}
}

// linkEmail is what the reset and verification emails show: the link, and
// how many minutes it works.
type linkEmail struct {
	URL     string
	Minutes int
}

// VerifyEmail verifies the logged-in user's email from the link that
// [VerificationLink] made, and returns the user. Call it in the handler of
// the route named verification.verify. A guest gets [ErrUnauthenticated].
// A link that has expired or was changed gets a 403 that wraps
// [urls.ErrExpired] or [urls.ErrInvalidSignature], and a link that is
// another user's, or for an address they no longer have, gets
// [ErrInvalidVerificationLink]. A user who verified already is returned as
// they are.
//
// The application's [Users] for U stores the verification, so it must be
// an [EmailVerifier], as ModelUsers is.
func VerifyEmail[U any](r *web.Request) (*U, error) {
	ctx := r.Context()
	g := guardOf[U](ctx)
	user := g.currentUser()
	if user == nil {
		return nil, ErrUnauthenticated
	}

	switch err := urls.Verify(r, r.URL); {
	case errors.Is(err, urls.ErrExpired):
		return nil, &web.Error{Status: http.StatusForbidden, Message: "This link has expired.", Err: err}
	case errors.Is(err, urls.ErrInvalidSignature):
		return nil, &web.Error{Status: http.StatusForbidden, Message: "Invalid signature.", Err: err}
	case err != nil:
		return nil, err
	}

	f := fieldsOf(user)
	matches := func(name, expected string) int {
		return subtle.ConstantTimeCompare([]byte(r.PathValue(name)), []byte(expected))
	}
	if matches("id", f.id())&matches("hash", emailHash(f.email())) != 1 {
		return nil, ErrInvalidVerificationLink
	}
	if f.emailVerified() {
		return user, nil
	}

	a, err := accountsOf[U](r)
	if err != nil {
		return nil, err
	}
	verifier, ok := a.users.(EmailVerifier[U])
	if !ok {
		return nil, fmt.Errorf("auth: VerifyEmail stores the verification with the application's Users, but %T has no MarkEmailAsVerified method: add one, or embed auth.ModelUsers", a.users)
	}
	if err := verifier.MarkEmailAsVerified(ctx, user); err != nil {
		return nil, err
	}
	fresh, err := a.users.Find(ctx, f.id())
	if err != nil {
		return nil, err
	}
	if fresh == nil {
		return nil, ErrUnauthenticated
	}
	g.set(fresh)

	return fresh, nil
}

func emailHash(email string) string {
	sum := sha1.Sum([]byte(email))

	return hex.EncodeToString(sum[:])
}
