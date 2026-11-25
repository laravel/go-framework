// Package inertia renders Inertia pages: a handler returns a page component
// and its props, and Inertia's client renders them with React, Vue, or
// Svelte, with no API in between.
//
//	func Show(r *web.Request) *web.Response {
//		user, err := model.FromRoute[models.User](r, "user")
//		if err != nil {
//			return web.Fail(err)
//		}
//
//		return inertia.Render("Users/Show", inertia.Props{"user": user})
//	}
//
// Pages need the [Middleware] on their routes. The package implements the
// server side of the Inertia v3 protocol.
package inertia

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"go.laravel.com/config"
	"go.laravel.com/head"
	"go.laravel.com/session"
	"go.laravel.com/vite"
	"go.laravel.com/web"
)

// Middleware serves Inertia pages on the routes it runs on. Add it to the
// web middleware group:
//
//	m.Web.Append(inertia.Middleware{Share: share, ErrorPage: "Error"})
//
// Every field is optional.
//
// After a PUT, PATCH, or DELETE request from Inertia's client, the
// middleware turns a 302 into a 303, so the client follows the redirect with
// a GET request.
type Middleware struct {
	// RootView is the name of the view that holds a full page visit's
	// HTML, which renders a [Root]. Empty means app, the skeleton's
	// resources/views/app.html.
	RootView string
	// Share returns the props every page receives, such as the signed-in
	// user. It runs before the handler, and an error it returns fails the
	// request. A page's own prop replaces a shared prop of the same name,
	// and a page's key with dots adds to one, so a page's auth.can joins a
	// shared auth, even when auth is a Func.
	Share func(r *web.Request) (Props, error)
	// Version returns the asset version. When it changes, the client loads
	// the next page in full, to pick up the new assets. The middleware
	// answers that visit without running the handler, and the session keeps
	// its flash data for the reload. Nil means a hash of the Vite build's
	// manifest.
	Version func(r *web.Request) string
	// ErrorPage is the page component that renders error responses, such
	// as Error. It receives an exception prop that holds the status and the
	// message, along with the shared props. A request that expects JSON,
	// and a server error in debug mode, render as they do on other routes.
	// When the page itself fails, such as when a shared prop returns an
	// error, the failure is reported and the error renders as it would
	// without the page. Empty means errors render as they do on other
	// routes.
	ErrorPage string
	// EncryptHistory encrypts every page's state in the browser's history.
	EncryptHistory bool
	// RootID is the id of the element that the page mounts in, which must
	// match the id option of the client's createInertiaApp. Empty means
	// app.
	RootID string
	// AllErrors sends each field's validation messages as a list, in
	// place of its first message alone.
	AllErrors bool
	// PreserveBigIntegers sends each integer in the props and flash data
	// that JavaScript can't hold exactly, beyond 2^53-1 either way, as
	// {"$bigint": "digits"}, which the client turns into a BigInt.
	// Without it, the browser rounds such an integer, such as a large ID.
	PreserveBigIntegers bool
}

type contextKey struct{}

// state is what the middleware shares with the pages of one request.
type state struct {
	view     string
	rootID   string
	shared   Props
	version  string
	encrypt  bool
	bigInts  bool
	noSSR    bool
	viewData map[string]any
}

// from returns the state of the request's pages, and fails, naming the
// caller, on a route without the middleware.
func from(r *web.Request, caller string) (*state, error) {
	st, ok := r.Context().Value(contextKey{}).(*state)
	if !ok {
		return nil, fmt.Errorf("inertia.%s: %s %s has no Inertia: add inertia.Middleware to its route's middleware", caller, r.Method, r.URL.Path)
	}

	return st, nil
}

// mustFrom returns the state of the request's pages, for a function that
// changes them, and panics on a route without the middleware.
func mustFrom(r *web.Request, caller string) *state {
	st, err := from(r, caller)
	if err != nil {
		panic(err)
	}

	return st
}

// Handle shares the middleware's props and settings with the request's
// pages, and adapts the response to Inertia's protocol.
func (m Middleware) Handle(r *web.Request, next web.Next) *web.Response {
	visit := r.Header.Get(headerInertia) != ""
	version := m.version(r)
	if visit && r.Method == http.MethodGet && r.Header.Get(headerVersion) != version {
		return versionChanged(r, version)
	}

	shared := Props{"errors": Always(validationErrors(r, m.AllErrors))}
	if m.Share != nil {
		props, err := m.Share(r)
		if err != nil {
			return web.Fail(err)
		}
		if err := guardHead("shared", props); err != nil {
			return web.Fail(err)
		}
		maps.Copy(shared, props)
	}
	// The head resolves when the page renders, after the handler merged its
	// own. A partial reload leaves it out, and the client keeps the last.
	shared[headProp] = Func(func(ctx context.Context) (any, error) {
		return head.Tags(ctx)
	})
	st := &state{
		view:     m.RootView,
		rootID:   cmp.Or(m.RootID, "app"),
		shared:   shared,
		version:  version,
		encrypt:  m.EncryptHistory,
		bigInts:  m.PreserveBigIntegers,
		viewData: map[string]any{},
	}

	r = r.WithContext(context.WithValue(r.Context(), contextKey{}, st))
	res := next(r)
	res = m.errorPage(r, res)
	vary(res)
	if isRedirect(res.Status) && r.HasSession() && r.Session().Has(flashKey) {
		// Flash data the visitor hasn't seen yet survives another redirect.
		r.Session().Keep(flashKey)
	}

	if !visit {
		return res
	}

	if res.Status == http.StatusFound && slices.Contains([]string{http.MethodPut, http.MethodPatch, http.MethodDelete, "QUERY"}, r.Method) {
		res.Status = http.StatusSeeOther
	}
	if location := res.Header.Get("Location"); isRedirect(res.Status) && strings.Contains(location, "#") && !r.IsPrefetch() {
		redirect := web.NoContent().WithStatus(http.StatusConflict).WithHeader(headerRedirect, location)
		for _, cookie := range res.Cookies() {
			redirect.WithCookie(cookie)
		}
		return redirect
	}

	return res
}

func (m Middleware) version(r *web.Request) string {
	if m.Version != nil {
		return m.Version(r)
	}

	hash, _ := vite.From(r).ManifestHash()

	return hash
}

// versionChanged sends the client to load the page in full, which picks up
// the new assets, without running the handler. The session keeps its flash
// data for that visit.
func versionChanged(r *web.Request, version string) *web.Response {
	if r.HasSession() {
		r.Session().Reflash()
	}

	return web.NoContent().WithStatus(http.StatusConflict).
		WithHeader(headerLocation, r.FullURL()).
		WithHeader(headerVersion, version)
}

// errorPage renders an error response as the error page component.
func (m Middleware) errorPage(r *web.Request, res *web.Response) *web.Response {
	cause := res.Cause()
	switch {
	case m.ErrorPage == "", cause == nil, res.Status < 400, r.ExpectsJSON():
		return res
	case res.Status >= 500 && config.From(r).App.Debug:
		return res
	}

	// Outer middleware finish responses with a request that has no Inertia
	// state, so the page renders here.
	page := web.HTML("").WithStatus(res.Status)
	// One nested prop leaves shared props named status or message, such as
	// a flashed status, as they are.
	props := Props{"exception": map[string]any{"status": res.Status, "message": web.PublicMessage(r, cause)}}
	head.ErrorPage(r, res.Status)
	if err := render(r, page, m.ErrorPage, props); err != nil {
		r.Report(err)
		return res
	}
	for key, values := range res.Header {
		if key != "Content-Type" && key != "Content-Length" {
			page.Header[key] = values
		}
	}

	return page
}

// headProp is the prop that carries the page's head tags, which Inertia's
// client reads with its serverHead option.
const headProp = "head"

// guardHead fails for props that would replace the head prop, since
// Inertia's client adds that prop's strings to the document as markup.
func guardHead(kind string, props Props) error {
	for key := range props {
		if key == headProp || strings.HasPrefix(key, headProp+".") {
			return fmt.Errorf("inertia: the %s prop %q would replace the page's head, which Laravel sends as the prop %q: rename it", kind, key, headProp)
		}
	}

	return nil
}

func vary(res *web.Response) {
	for _, value := range res.Header.Values("Vary") {
		for name := range strings.SplitSeq(value, ",") {
			if strings.EqualFold(strings.TrimSpace(name), headerInertia) {
				return
			}
		}
	}
	res.Header.Add("Vary", headerInertia)
}

func isRedirect(status int) bool {
	return status >= 300 && status < 400
}

// validationErrors returns the errors the previous request flashed, as
// Inertia's form helpers read them: each field's first message, or all its
// messages when all is set.
func validationErrors(r *web.Request, all bool) Func {
	return func(context.Context) (any, error) {
		errors := map[string]any{}
		if !r.HasSession() {
			return errors, nil
		}

		bags := map[string]map[string]any{}
		for name, fields := range r.Session().ErrorBags() {
			bag := map[string]any{}
			for field, messages := range fields.All() {
				switch {
				case len(messages) == 0:
				case all:
					bag[field] = messages
				default:
					bag[field] = messages[0]
				}
			}
			bags[name] = bag
		}

		def, ok := bags[session.DefaultBag]
		switch requested := r.Header.Get(headerErrorBag); {
		case ok && requested != "":
			errors[requested] = def
		case ok:
			for field, message := range def {
				errors[field] = message
			}
		default:
			for name, bag := range bags {
				errors[name] = bag
			}
		}

		return errors, nil
	}
}
