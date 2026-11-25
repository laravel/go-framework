package workflow

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"go.laravel.com/routing"
	"go.laravel.com/urls"
	"go.laravel.com/web"
)

const (
	// RouteName is the name of the route that serves resume URLs without
	// a route of your own, at /_workflow/resume.
	RouteName  = "workflow.resume"
	resumePath = "/_workflow/resume"
	tokenParam = "workflow_token"
	valueParam = "workflow_value"
)

// A URLOption changes a resume URL, such as with [Expires].
type URLOption func(o *urlOptions)

type urlOptions struct {
	expires time.Time
	within  time.Duration
	route   string
	params  []any
}

// Expires makes a resume URL stop working after d.
func Expires(d time.Duration) URLOption {
	return func(o *urlOptions) { o.within, o.expires = d, time.Time{} }
}

// ExpiresAt makes a resume URL stop working at t.
func ExpiresAt(t time.Time) URLOption {
	return func(o *urlOptions) { o.expires, o.within = t, 0 }
}

// Through points a resume URL at the route named route, with its
// parameters as urls.Route takes them, so the route's handler answers the
// request in place of the 202 Accepted that Laravel's resume route answers
// with. The handler resumes the run with [Accept]. The route's middleware
// run first, so with the Authenticate middleware on the route, only a
// signed-in user can resume the run.
func Through(route string, params ...any) URLOption {
	return func(o *urlOptions) { o.route, o.params = route, params }
}

// ResumeURL returns a signed URL that resumes the runs waiting for token
// with value when anyone requests it with GET or POST, as [Resume] does,
// such as an "Approve" link in an email:
//
//	link, err := workflow.ResumeURL(ctx, Decision(o.ExpenseID), Approved, workflow.Expires(3*24*time.Hour))
//
// Building the URL reads and records nothing, so a step that builds it
// again on a replay changes nothing. The signature proves only that the
// application made the URL, not who opened it, so anyone with the link can
// resume the run, including an email client's link scanner. For a
// sensitive approval, use [Through] with a route behind Authenticate, or
// link to a page whose form calls Resume.
func ResumeURL[T any](ctx context.Context, token Token[T], value T, options ...URLOption) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("workflow: the value for the token `%s` couldn't be encoded: %w", token, err)
	}

	return signURL(ctx, string(token), string(encoded), options)
}

// WebhookURL returns a signed URL that resumes the runs waiting for token
// with the JSON body that a service POSTs to it, such as a scanner that
// calls back when it's done:
//
//	callback, err := workflow.WebhookURL(ctx, Scan(o.ExpenseID))
//
// A request without a body resumes the runs with null, and one whose body
// isn't JSON gets a 400 and resumes nothing. The run decodes the body as
// the token's type, and a body that doesn't decode fails the run. Anyone
// with the URL can send any body, so wait for a type that accepts what the
// service sends, or use [Through] with a handler whose [Accept] rejects
// other bodies.
func WebhookURL[T any](ctx context.Context, token Token[T], options ...URLOption) (string, error) {
	return signURL(ctx, string(token), "", options)
}

func signURL(ctx context.Context, token, value string, options []URLOption) (string, error) {
	o := urlOptions{route: RouteName}
	for _, option := range options {
		option(&o)
	}

	params := urls.Params{}
	switch {
	case len(o.params) == 1:
		given, ok := o.params[0].(urls.Params)
		if !ok {
			return "", fmt.Errorf("workflow: the parameters of the route %q are one value: give them in pairs, or as urls.Params", o.route)
		}
		for name, v := range given {
			params[name] = v
		}
	case len(o.params)%2 != 0:
		return "", fmt.Errorf("workflow: the parameters of the route %q aren't pairs of names and values", o.route)
	default:
		for i := 0; i < len(o.params); i += 2 {
			name, ok := o.params[i].(string)
			if !ok {
				return "", fmt.Errorf("workflow: the parameter names of the route %q are strings, but %v isn't", o.route, o.params[i])
			}
			params[name] = o.params[i+1]
		}
	}
	params[tokenParam] = token
	if value != "" {
		params[valueParam] = value
	}

	switch {
	case o.within > 0:
		return urls.TemporarySignedRoute(ctx, o.route, o.within, params)
	case !o.expires.IsZero():
		return urls.TemporarySignedRouteUntil(ctx, o.route, o.expires, params)
	}

	return urls.SignedRoute(ctx, o.route, params)
}

// Accepted is the value that resumed the runs of a resume URL, which
// [Accept] returns.
type Accepted[T any] struct {
	// Value is the URL's value, or the webhook's body.
	Value T `json:"value"`
	// Outcome is what the resume did: [ResumeKept] when no run was waiting,
	// such as when someone clicks a link a second time.
	Outcome Resumed `json:"outcome"`
}

// Accept resumes the runs that wait for a resume URL's token, in the
// handler of a route that the URL points at with [Through], and returns the
// value:
//
//	func Decided(r *web.Request) *web.Response {
//		resume, err := workflow.Accept[workflows.Decision](r)
//		if err != nil {
//			return web.Fail(err)
//		}
//		if resume.Outcome == workflow.ResumeKept {
//			return web.View("expenses.already-decided", nil)
//		}
//
//		return web.View("expenses.decided", map[string]any{"approved": resume.Value == workflows.Approved})
//	}
//
// Its error answers with a 403 when the signature is wrong or has expired,
// with a 405 for a HEAD request, so a link checker resumes nothing, and
// with a 400 when the URL isn't a resume URL or a webhook's body isn't JSON
// or doesn't decode as T. None of them resume anything.
func Accept[T any](r *web.Request) (Accepted[T], error) {
	var accepted Accepted[T]
	if r.Method == http.MethodHead {
		return accepted, &web.Error{Status: http.StatusMethodNotAllowed, Message: "A HEAD request doesn't resume a workflow."}
	}
	switch err := urls.Verify(r, r.URL); {
	case errors.Is(err, urls.ErrExpired):
		return accepted, &web.Error{Status: http.StatusForbidden, Message: "This link has expired.", Err: err}
	case errors.Is(err, urls.ErrInvalidSignature):
		return accepted, &web.Error{Status: http.StatusForbidden, Message: "Invalid signature.", Err: err}
	case err != nil:
		return accepted, err
	}

	// The signature covers the query as it arrived, so read it raw, before
	// any middleware changed the input.
	query, _ := url.ParseQuery(r.URL.RawQuery)
	token := query.Get(tokenParam)
	if token == "" {
		return accepted, &web.Error{Status: http.StatusBadRequest, Message: "The URL isn't a workflow resume URL."}
	}

	var value jsontext.Value
	if fixed, ok := query[valueParam]; ok && len(fixed) > 0 {
		value = jsontext.Value(fixed[0])
		if err := json.Unmarshal(value, &accepted.Value); err != nil {
			return accepted, fmt.Errorf("workflow: the value of the resume URL doesn't decode as %T: %w", accepted.Value, err)
		}
	} else {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return accepted, err
		}
		value = jsontext.Value("null")
		if len(body) > 0 {
			value = jsontext.Value(body)
			if err := value.Compact(); err != nil {
				return accepted, &web.Error{Status: http.StatusBadRequest, Message: "Invalid JSON body: " + err.Error(), Err: err}
			}
		}
		if err := json.Unmarshal(value, &accepted.Value); err != nil {
			return accepted, &web.Error{Status: http.StatusBadRequest, Message: fmt.Sprintf("The body doesn't decode as %T.", accepted.Value), Err: err}
		}
	}

	outcome, err := from(r, "workflow.Accept").resume(r, token, string(value))
	accepted.Outcome = outcome

	return accepted, err
}

// Routes registers the route that serves resume URLs without a route of
// your own, at GET and POST /_workflow/resume. The laravel package
// registers it outside the web middleware, for an application that lists
// workflows, so a service may POST to it.
func Routes(route *routing.Router) {
	route.Match([]string{http.MethodGet, http.MethodPost}, resumePath, accept).Name(RouteName)
}

func accept(r *web.Request) *web.Response {
	if _, err := Accept[jsontext.Value](r); err != nil {
		return web.Fail(err)
	}

	return web.NoContent().WithStatus(http.StatusAccepted)
}
