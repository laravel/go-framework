package webtest

import (
	"fmt"
	"reflect"

	"go.laravel.com/session"
)

// AssertAuthenticated fails the test unless a user is signed in to the session
// after the initial request finishes (for example, after submitting a login
// form), and returns res for chaining. Because laraveltest's ActingAs does not
// write to the session, its requests pass only if the handler signs a user in.
func (res *Response) AssertAuthenticated() *Response {
	res.t.Helper()

	if id, ok := res.loggedIn(); ok && id == "" {
		res.fail("want a user logged in to the session, but none is")
	}

	return res
}

// AssertAuthenticatedAs fails the test unless user is signed in to the session
// after the initial request finishes, comparing user's ID field against the
// user ID stored in the session, and returns res for chaining:
//
//	client.Post("/login", form).AssertAuthenticatedAs(&user)
//
// It fails the test immediately if type U has no exported ID field.
func (res *Response) AssertAuthenticatedAs[U any](user *U) *Response {
	res.t.Helper()

	field := reflect.ValueOf(user).Elem().FieldByName("ID")
	if !field.IsValid() {
		res.t.Fatalf("webtest: AssertAuthenticatedAs reads the user's ID field, but %s has none", reflect.TypeFor[U]())
	}
	want := fmt.Sprint(field.Interface())
	switch id, ok := res.loggedIn(); {
	case !ok:
	case id == "":
		res.fail("want the user with ID %s logged in to the session, but no user is", want)
	case id != want:
		res.fail("want the user with ID %s logged in to the session, but the user with ID %s is", want, id)
	}

	return res
}

// AssertGuest fails the test if any user is signed in to the session after the
// initial request finishes (for example, after logging out or a failed login),
// and returns res for chaining.
func (res *Response) AssertGuest() *Response {
	res.t.Helper()

	if id, ok := res.loggedIn(); ok && id != "" {
		res.fail("want no user logged in to the session, but the user with ID %s is", id)
	}

	return res
}

// loggedIn returns the ID of the user logged in to the session, or "" for
// a guest. ok is false when the request had no session.
func (res *Response) loggedIn() (id string, ok bool) {
	res.t.Helper()

	if !res.hasSession() {
		return "", false
	}
	id, _ = res.sent().Request.Session().Value[string](session.UserIDKey)

	return id, true
}
