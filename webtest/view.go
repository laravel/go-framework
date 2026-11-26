package webtest

import (
	"reflect"
	"strconv"
	"strings"

	"github.com/google/go-cmp/cmp"
)

// AssertViewIs fails the test unless the response rendered the view named name
// (such as "posts.show"), and returns res for chaining.
func (res *Response) AssertViewIs(name string) *Response {
	res.t.Helper()

	if got, _, ok := res.view(); ok && got != name {
		res.fail("the response rendered the view %q, want %q", got, name)
	}

	return res
}

// AssertViewHas fails the test unless the view data at dot path (resolving map
// keys, exported struct fields, and slice indexes such as "Post.Title" or
// "posts.0.Title") equals want after normalizing both through JSON encoding,
// and returns res for chaining:
//
//	client.Get("/posts/1").AssertViewIs("posts.show").AssertViewHas("Title", "Hello")
func (res *Response) AssertViewHas(path string, want any) *Response {
	res.t.Helper()

	got, ok := res.viewValue(path)
	if !ok {
		return res
	}
	if diff := cmp.Diff(normalize(res.t, want), normalize(res.t, got)); diff != "" {
		res.fail("the view's data at %q differs (-want +got):\n%s", path, diff)
	}

	return res
}

// AssertViewWhere fails the test unless the view data at dot path (resolved as
// in [Response.AssertViewHas]) has concrete type T and satisfies check, and
// returns res for chaining. Pass "" to inspect the root view data value:
//
//	res.AssertViewWhere("Posts", func(posts []models.Post) bool { return len(posts) == 3 })
func (res *Response) AssertViewWhere[T any](path string, check func(T) bool) *Response {
	res.t.Helper()

	got, ok := res.viewValue(path)
	if !ok {
		return res
	}
	value, ok := got.(T)
	switch {
	case !ok:
		res.fail("the view's data at %q is a %T, not a %s", path, got, reflect.TypeFor[T]())
	case !check(value):
		res.fail("the view's data at %q is %v, which fails the check", path, got)
	}

	return res
}

// AssertViewPresent fails the test unless the view data contains a value at
// dot path (resolved as in [Response.AssertViewHas]), and returns res for
// chaining.
func (res *Response) AssertViewPresent(path string) *Response {
	res.t.Helper()

	res.viewValue(path)

	return res
}

// AssertViewMissing fails the test if the view data contains a value at dot
// path (resolved as in [Response.AssertViewHas]), and returns res for
// chaining.
func (res *Response) AssertViewMissing(path string) *Response {
	res.t.Helper()

	if _, data, ok := res.view(); ok {
		if got, found := lookup(data, path); found {
			res.fail("the view's data has %v at %q, want nothing", got, path)
		}
	}

	return res
}

// view returns the name and data of the view the response rendered.
func (res *Response) view() (string, any, bool) {
	res.t.Helper()

	if res.Request == nil {
		res.fail("the handler isn't an application, so the test can't see its view")
		return "", nil, false
	}
	name, data, ok := res.Request.RenderedView()
	if !ok {
		res.fail("the response rendered no view")
	}

	return name, data, ok
}

func (res *Response) viewValue(path string) (any, bool) {
	res.t.Helper()

	_, data, ok := res.view()
	if !ok {
		return nil, false
	}
	got, found := lookup(data, path)
	if !found {
		res.fail("the view's data has nothing at %q", path)
	}

	return got, found
}

// lookup returns the value at a dot path in data: a map's key, a struct's
// exported field, or a list's index. The path "" is data itself.
func lookup(data any, path string) (any, bool) {
	if path == "" {
		return data, true
	}

	v := reflect.ValueOf(data)
	for segment := range strings.SplitSeq(path, ".") {
		for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
			if v.IsNil() {
				return nil, false
			}
			v = v.Elem()
		}
		switch v.Kind() {
		case reflect.Map:
			if v.Type().Key().Kind() != reflect.String {
				return nil, false
			}
			v = v.MapIndex(reflect.ValueOf(segment).Convert(v.Type().Key()))
		case reflect.Struct:
			field, ok := v.Type().FieldByName(segment)
			if !ok || !field.IsExported() {
				return nil, false
			}
			var err error
			if v, err = v.FieldByIndexErr(field.Index); err != nil {
				return nil, false
			}
		case reflect.Slice, reflect.Array:
			i, err := strconv.Atoi(segment)
			if err != nil || i < 0 || i >= v.Len() {
				return nil, false
			}
			v = v.Index(i)
		default:
			return nil, false
		}
		if !v.IsValid() {
			return nil, false
		}
	}
	if !v.CanInterface() {
		return nil, false
	}

	return v.Interface(), true
}
