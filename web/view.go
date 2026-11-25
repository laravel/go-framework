package web

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"go.laravel.com/head"
	"go.laravel.com/internal/reload"
	"go.laravel.com/internal/viewrequest"
	"go.laravel.com/session"
)

// Views renders the application's views by name, such as posts.show for
// resources/views/posts/show.html.
type Views interface {
	// Has reports whether there's a view named name.
	Has(name string) bool
	// Render renders the view named name with data. Given fragments, it
	// renders only the view's {{define}} blocks of those names.
	Render(ctx context.Context, w io.Writer, name string, data any, fragments ...string) error
}

// View returns a response that renders the view named name, the file
// resources/views/<name>.html, with data:
//
//	return web.View("posts.create", tags)
//
// The view renders right after the handler returns, before the middleware
// around the route sees the response, with the request's context, so
// Laravel's view functions, such as csrfField and old, can read the request.
// A view that fails to render makes the response a 500.
func View(name string, data any) *Response {
	res := HTML("")
	res.view = &viewRender{name: name, data: data}
	return res.Then(func(r *Request, res *Response) error {
		ctx := r.viewContext()
		if invalid := res.view.errors; invalid != nil {
			ctx = viewrequest.WithErrors(ctx, cmp.Or(invalid.Bag, session.DefaultBag), invalid.Fields)
		}
		rendered := &renderedView{ctx: ctx, views: r.state.kernel.views(), name: res.view.name, data: res.view.data, fragments: res.view.fragments}
		// A test renders the view again after the session has dropped its
		// flash data, so it renders with the session as it is now.
		if r.state.captured != nil && r.HasSession() {
			current := r.Session()
			rendered.session = session.New(current.ID(), current.Encode())
		}
		r.state.view = rendered

		var err error
		res.Body, err = rendered.render(res.view.name, res.view.data)

		return err
	})
}

// Fragment makes a view response render only the view's {{define}} blocks
// with the given names, such as the form a page swaps in place after a
// failed submission. A name that the view doesn't define renders nothing.
// Fragment does nothing to a response that isn't a view.
func (res *Response) Fragment(names ...string) *Response {
	if res.view != nil {
		res.view.fragments = append(res.view.fragments, names...)
	}

	return res
}

// WithErrors makes a view response show a form's validation errors in
// place of the ones the session flashed, for a page that swaps the form in
// place after a failed submission rather than redirecting back:
//
//	if err := r.Validate(&form); err != nil {
//		invalid, ok := errors.AsType[*web.InputError](err)
//		if !ok {
//			return web.Fail(err)
//		}
//		return web.View("posts.create", form).Fragment("form").WithErrors(invalid).
//			WithStatus(http.StatusUnprocessableEntity)
//	}
//
// A view's error and errors read them for the form's bag. WithErrors does
// nothing to a response that isn't a view.
func (res *Response) WithErrors(invalid *InputError) *Response {
	if res.view != nil {
		res.view.errors = invalid
	}

	return res
}

// viewRender is what a view response renders.
type viewRender struct {
	name      string
	data      any
	fragments []string
	errors    *InputError
}

// renderedView is how a request rendered its view: with the context the
// handler and its middleware gave the request, and the fragments asked for.
type renderedView struct {
	ctx       context.Context
	views     Views
	name      string
	data      any
	fragments []string
	// session is a copy of the session when the view rendered, kept for
	// requests that a test captured.
	session *session.Session
}

func (v *renderedView) render(name string, data any) ([]byte, error) {
	var html bytes.Buffer
	err := v.views.Render(v.ctx, &html, name, data, v.fragments...)

	return html.Bytes(), err
}

// ErrNoView means the request rendered no view.
var ErrNoView = errors.New("web: the request rendered no view")

// Rerender renders the view named name with data the way the request's
// view rendered: with the context the handler and its middleware gave the
// request, and only the same fragments. It works after the response is
// sent, so a test can render the view it expects and compare, as webtest's
// AssertRenders does. It returns [ErrNoView] when the request rendered no
// view.
func (r *Request) Rerender(name string, data any) ([]byte, error) {
	if r.state.view == nil {
		return nil, ErrNoView
	}
	view := *r.state.view
	view.ctx = context.WithoutCancel(view.ctx)
	if view.session != nil {
		st := *r.state
		st.session = view.session
		view.ctx = viewrequest.With(view.ctx, &Request{Request: r.Request, state: &st})
	}

	return view.render(name, data)
}

// RenderedView returns the name of the view the request rendered and the
// data the handler gave it, so a test can check them, as webtest's
// AssertViewIs does. ok is false when the request rendered no view.
func (r *Request) RenderedView() (name string, data any, ok bool) {
	if r.state.view == nil {
		return "", nil, false
	}

	return r.state.view.name, r.state.view.data, true
}

// A Partial is a view to render as a piece of a page, such as the data of
// a server-sent [Event].
type Partial struct {
	// View is the view's name, such as posts.row.
	View string
	// Data is what the view renders.
	Data any
}

// renderView renders a view with the request's helpers and returns its
// HTML.
func (r *Request) renderView(name string, data any) ([]byte, error) {
	var html bytes.Buffer
	if err := r.state.kernel.views().Render(r.viewContext(), &html, name, data); err != nil {
		return nil, err
	}

	return html.Bytes(), nil
}

// viewContext returns the request's context, carrying the request for the
// helpers in package view.
func (r *Request) viewContext() context.Context {
	return viewrequest.With(r.Context(), r)
}

// An ErrorPage is what an application's error view shows: the status, its
// title, such as "Not Found", and the message for the visitor, which is
// "Server Error" for a failure outside debug mode.
type ErrorPage struct {
	Status  int
	Title   string
	Message string
}

// errorView renders the application's view for an error status, or
// returns nil when it has none for the status or the view fails. The view
// for a 404 is errors.404, and errors.4xx and errors.5xx stand in for the
// statuses without a view of their own.
func (k *Kernel) errorView(r *Request, status int, message string) *Response {
	views := k.views()
	name := fmt.Sprintf("errors.%d", status)
	if !views.Has(name) {
		name = fmt.Sprintf("errors.%dxx", status/100)
		if !views.Has(name) {
			return nil
		}
	}

	head.ErrorPage(r, status)
	res := View(name, ErrorPage{Status: status, Title: statusText(status), Message: message})
	if err := res.finish(r); err != nil {
		k.logger().ErrorContext(r.Context(), "the error view failed, so the built-in page was shown", "status", status, "error", err)
		return nil
	}

	return res.WithStatus(status)
}

// views returns the application's views, or none for a kernel without.
func (k *Kernel) views() Views {
	if k.Views == nil {
		return noViews{}
	}

	return k.Views
}

// noViews are the views of a kernel that has none.
type noViews struct{}

func (noViews) Has(string) bool { return false }

func (noViews) Render(_ context.Context, _ io.Writer, name string, _ any, _ ...string) error {
	return fmt.Errorf("web: there's no view named %s, because the kernel has no views: set its Views", name)
}

// isReloadStream reports whether r asks for the stream that reloads pages
// during development, which debug mode serves.
func (k *Kernel) isReloadStream(r *Request) bool {
	return k.config().App.Debug && r.Method == http.MethodGet && r.URL.Path == reload.Path
}

// reloadStream sends the application's version when the page connects,
// and again whenever a view changes, until the page leaves or the server
// stops. A page rendered at another version reloads.
func (k *Kernel) reloadStream(r *Request) *Response {
	return Events(func(yield func(Event) bool) {
		for version := range reload.Versions(r, k.config().App.BasePath) {
			if !yield(Event{Name: "version", Data: version}) {
				return
			}
		}
	})
}
