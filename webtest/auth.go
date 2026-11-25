package webtest

import (
	"fmt"
	"reflect"

	"go.laravel.com/session"
)

// AssertAuthenticated checks that a user is logged in to the session once
// the request the test sent has finished, such as after a login form. A
// client from laraveltest's ActingAs doesn't log its user in to the
// session, so its requests count only when the handler logs a user in.
func (res *Response) AssertAuthenticated() *Response {
	res.t.Helper()

	if id, ok := res.loggedIn(); ok && id == "" {
		res.fail("want a user logged in to the session, but none is")
	}

	return res
}

// AssertAuthenticatedAs checks that user is logged in to the session once
// the request the test sent has finished, by the ID field that package auth
// keeps in the session:
//
//	client.Post("/login", form).AssertAuthenticatedAs(&user)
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

// AssertGuest checks that no user is logged in to the session once the
// request the test sent has finished, such as after logging out or a failed
// login.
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
