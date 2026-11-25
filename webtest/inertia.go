package webtest

import (
	"encoding/json/v2"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/google/go-cmp/cmp"

	"go.laravel.com/config"
	"go.laravel.com/internal/dot"
)

// An inertiaPage is the page object an Inertia response carries.
type inertiaPage struct {
	Component     string              `json:"component"`
	Props         map[string]any      `json:"props"`
	URL           string              `json:"url"`
	Version       string              `json:"version"`
	DeferredProps map[string][]string `json:"deferredProps"`
	Flash         map[string]any      `json:"flash"`
}

// pageScript matches the script element that holds a full visit's page. As
// the Inertia client does, it finds the element by its data-page attribute,
// whatever the element's other attributes and their order.
var pageScript = regexp.MustCompile(`(?is)<script\s(?:[^>]*\s)?data-page(?:[\s=][^>]*)?>(.*?)</script>`)

// page returns the Inertia page the response carries: the JSON body of an
// Inertia visit, or the page in a full visit's HTML.
func (res *Response) page() (*inertiaPage, bool) {
	res.t.Helper()

	body := res.Body
	if res.Header.Get("X-Inertia") == "" {
		match := pageScript.FindStringSubmatch(body)
		if match == nil {
			res.fail("the response isn't an Inertia page")
			return nil, false
		}
		body = match[1]
	}

	var page inertiaPage
	if err := json.Unmarshal([]byte(body), &page); err != nil {
		res.fail("the response's Inertia page isn't valid JSON: %v", err)
		return nil, false
	}

	return &page, true
}

// pageExtensions are the extensions of the page components that Inertia's
// clients render.
var pageExtensions = []string{".tsx", ".jsx", ".ts", ".js", ".vue", ".svelte"}

// AssertInertia checks that the response is an Inertia page of the
// component, such as Users/Show. When the application has a
// resources/js/pages directory, it also checks that the component has a
// file there, such as Users/Show.tsx, so a misspelled name fails the test.
func (res *Response) AssertInertia(component string) *Response {
	res.t.Helper()

	page, ok := res.page()
	if !ok {
		return res
	}
	if page.Component != component {
		res.fail("the Inertia page is %q, want %q", page.Component, component)
		return res
	}

	if res.Request == nil {
		return res
	}
	pages := filepath.Join(config.From(res.Request).App.BasePath, "resources", "js", "pages")
	if info, err := os.Stat(pages); err != nil || !info.IsDir() {
		return res
	}
	if !slices.ContainsFunc(pageExtensions, func(extension string) bool {
		info, err := os.Stat(filepath.Join(pages, filepath.FromSlash(component)+extension))
		return err == nil && !info.IsDir()
	}) {
		res.fail("the Inertia page %q has no file in %s, such as %s.tsx", component, pages, component)
	}

	return res
}

// AssertProp checks the Inertia page's prop at a dot path, such as
// user.name. want may be any value that encodes to JSON.
func (res *Response) AssertProp(path string, want any) *Response {
	res.t.Helper()

	if page, ok := res.page(); ok {
		res.assertAt("prop", page.Props, path, want)
	}

	return res
}

// AssertInertiaMatches checks the Inertia page's props with the assertions
// of a [JSON], as [Response.AssertJSONMatches] checks a JSON body:
//
//	client.Get("/users").AssertInertia("Users/Index").AssertInertiaMatches(func(props *webtest.JSON) {
//		props.Count("users", 3).
//			First("users", func(user *webtest.JSON) { user.Equals("name", "Taylor").Missing("password").Etc() })
//	})
//
// The function may leave props unchecked, such as the errors prop and the
// props every page shares, but each function given to [JSON.Scope],
// [JSON.First], or [JSON.Each] must check every key of its value, or call
// [JSON.Etc].
func (res *Response) AssertInertiaMatches(assert func(props *JSON)) *Response {
	res.t.Helper()

	if page, ok := res.page(); ok {
		res.matches(map[string]any(page.Props), "the Inertia page's props", assert, true)
	}

	return res
}

// AssertFlash checks the data that [inertia.Flash] flashed to the Inertia
// page, at a dot path, such as toast. want may be any value that encodes to
// JSON.
func (res *Response) AssertFlash(path string, want any) *Response {
	res.t.Helper()

	if page, ok := res.page(); ok {
		res.assertAt("flash data", page.Flash, path, want)
	}

	return res
}

// AssertFlashMissing checks that the Inertia page has no flash data at a
// dot path, such as a toast that only a successful save flashes.
func (res *Response) AssertFlashMissing(path string) *Response {
	res.t.Helper()

	if page, ok := res.page(); ok {
		if got, found := dot.Get(page.Flash, path); found {
			res.fail("the Inertia page flashed %v at %q, want nothing", got, path)
		}
	}

	return res
}

// assertAt checks the value at a dot path in the page's props or flash
// data.
func (res *Response) assertAt(kind string, values map[string]any, path string, want any) {
	res.t.Helper()

	got, found := dot.Get(values, path)
	if !found {
		res.fail("the Inertia page has no %s %q, only %v", kind, path, values)
		return
	}
	if diff := cmp.Diff(normalize(res.t, want), got); diff != "" {
		res.fail("Inertia %s %q differs (-want +got):\n%s", kind, path, diff)
	}
}

// Prop decodes the Inertia page's prop at a dot path into the value that dst
// points to, as [Response.JSON] decodes the body, for a test that goes on to
// use the prop, such as a link to follow. It stops the test when the page has
// no such prop or the prop doesn't decode into dst.
func (res *Response) Prop(path string, dst any) {
	res.t.Helper()

	if page, ok := res.page(); ok {
		res.decodeAt("prop", page.Props, path, dst)
	} else {
		res.t.FailNow()
	}
}

// Flash decodes the data that [inertia.Flash] flashed to the Inertia page,
// at a dot path, into the value that dst points to, as [Response.Prop]
// decodes a prop. Use it for a value the test goes on to use, such as an
// API token that the page shows once:
//
//	var token string
//	client.Post("/profile/token", nil).Flash("token", &token)
//
// It stops the test when the page has no such flash data or it doesn't
// decode into dst.
func (res *Response) Flash(path string, dst any) {
	res.t.Helper()

	if page, ok := res.page(); ok {
		res.decodeAt("flash data", page.Flash, path, dst)
	} else {
		res.t.FailNow()
	}
}

// decodeAt decodes the value at a dot path in the page's props or flash
// data into dst, and stops the test when there's none or it doesn't fit.
func (res *Response) decodeAt(kind string, values map[string]any, path string, dst any) {
	res.t.Helper()

	value, found := dot.Get(values, path)
	if !found {
		res.fail("the Inertia page has no %s %q; it has %v", kind, path, values)
		res.t.FailNow()
	}

	encoded, err := json.Marshal(value)
	if err == nil {
		err = json.Unmarshal(encoded, dst)
	}
	if err != nil {
		res.fail("Inertia %s %q doesn't decode into %T: %v", kind, path, dst, err)
		res.t.FailNow()
	}
}

// AssertPropMissing checks that the Inertia page has no prop at a dot path,
// as for a deferred prop on the first visit.
func (res *Response) AssertPropMissing(path string) *Response {
	res.t.Helper()

	if page, ok := res.page(); ok {
		if got, found := dot.Get(page.Props, path); found {
			res.fail("the Inertia page has %v at %q, want nothing", got, path)
		}
	}

	return res
}

// AssertDeferred checks that the Inertia page loads each prop after it
// renders, as [inertia.Defer] makes it.
func (res *Response) AssertDeferred(props ...string) *Response {
	res.t.Helper()

	page, ok := res.page()
	if !ok {
		return res
	}

	var deferred, missing []string
	for _, group := range page.DeferredProps {
		deferred = append(deferred, group...)
	}
	for _, prop := range props {
		if !slices.Contains(deferred, prop) {
			missing = append(missing, prop)
		}
	}
	if len(missing) > 0 {
		res.fail("the Inertia page doesn't defer %q; it defers %v", missing, page.DeferredProps)
	}

	return res
}

// AssertDeferredIn checks that the Inertia page loads each prop after it
// renders, in the group that [inertia.Defer] named, as the client loads
// each group in a request of its own:
//
//	client.Get("/dashboard").AssertDeferredIn("sidebar", "teams", "projects")
func (res *Response) AssertDeferredIn(group string, props ...string) *Response {
	res.t.Helper()

	page, ok := res.page()
	if !ok {
		return res
	}
	var missing []string
	for _, prop := range props {
		if !slices.Contains(page.DeferredProps[group], prop) {
			missing = append(missing, prop)
		}
	}
	if len(missing) > 0 {
		res.fail("the Inertia page doesn't defer %q in the group %q; it defers %v", missing, group, page.DeferredProps)
	}

	return res
}

// ReloadOnly sends the partial reload that asks the response's Inertia
// page for some of its props, as the client does to load deferred props or
// to refresh a list:
//
//	client.Get("/users/1").AssertDeferred("activity").
//		ReloadOnly("activity").AssertProp("activity.0.title", "Signed in")
func (res *Response) ReloadOnly(props ...string) *Response {
	res.t.Helper()

	return res.reload("X-Inertia-Partial-Data", props)
}

// ReloadExcept sends the partial reload that asks the response's Inertia
// page for every prop but some.
func (res *Response) ReloadExcept(props ...string) *Response {
	res.t.Helper()

	return res.reload("X-Inertia-Partial-Except", props)
}

// Reload visits the response's Inertia page again, as the client does
// when it reloads the whole page, and returns the new page's response:
//
//	client.Get("/dashboard").AssertProp("visits", 1).Reload().AssertProp("visits", 2)
func (res *Response) Reload() *Response {
	res.t.Helper()

	return res.reload("", nil)
}

// LoadDeferredProps sends the partial reload that loads every prop the
// response's Inertia page defers, as the client does after the page first
// renders:
//
//	client.Get("/dashboard").AssertPropMissing("stats").
//		LoadDeferredProps().AssertProp("stats.visits", 42)
func (res *Response) LoadDeferredProps() *Response {
	res.t.Helper()

	page, ok := res.page()
	if !ok {
		res.t.FailNow()
	}

	return res.LoadDeferredGroups(slices.Sorted(maps.Keys(page.DeferredProps))...)
}

// LoadDeferredGroups sends the partial reload that loads the props of the
// named deferred groups, as the client does for each group:
//
//	client.Get("/dashboard").LoadDeferredGroups("sidebar").AssertProp("teams.0.name", "Laravel")
//
// A group the page doesn't defer fails the test.
func (res *Response) LoadDeferredGroups(groups ...string) *Response {
	res.t.Helper()

	page, ok := res.page()
	if !ok {
		res.t.FailNow()
	}

	var props []string
	for _, group := range groups {
		deferred, ok := page.DeferredProps[group]
		if !ok {
			res.fail("the Inertia page defers no group named %q; it defers %v", group, page.DeferredProps)
			res.t.FailNow()
		}
		props = append(props, deferred...)
	}

	return res.reload("X-Inertia-Partial-Data", props)
}

// reload visits the response's Inertia page again. With a header and
// props, it's the partial reload that asks for the props by that header.
func (res *Response) reload(header string, props []string) *Response {
	res.t.Helper()

	page, ok := res.page()
	if !ok {
		res.t.FailNow()
	}

	request := httptest.NewRequest(http.MethodGet, page.URL, nil)
	request.Header.Set("X-Inertia", "true")
	request.Header.Set("X-Inertia-Version", page.Version)
	if header != "" && len(props) > 0 {
		request.Header.Set("X-Inertia-Partial-Component", page.Component)
		request.Header.Set(header, strings.Join(props, ","))
	}

	return res.client.Do(request)
}
