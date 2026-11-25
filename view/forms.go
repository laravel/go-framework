package view

import (
	"cmp"
	"context"
	"html/template"
	"reflect"

	"go.laravel.com/internal/viewrequest"
	"go.laravel.com/session"
	"go.laravel.com/validation"
)

// csrfToken returns the session's CSRF token. It's empty on a route without
// a session.
func csrfToken(ctx context.Context) string {
	r := request(ctx)
	if !r.HasSession() {
		return ""
	}

	return r.Session().Token()
}

// csrfField renders the hidden _token field that a form posting to the
// application needs, or nothing on a route without a session.
func csrfField(ctx context.Context) template.HTML {
	token := csrfToken(ctx)
	if token == "" {
		return ""
	}

	return template.HTML(`<input type="hidden" name="_token" value="` + template.HTMLEscapeString(token) + `" autocomplete="off">`)
}

// methodField renders the hidden _method field that makes a form's POST
// act as another method, such as PUT or DELETE.
func methodField(method string) template.HTML {
	return template.HTML(`<input type="hidden" name="_method" value="` + template.HTMLEscapeString(method) + `">`)
}

// old returns the value the user submitted for a field before a failed
// validation, or else the fallback. A field the user emptied stays empty.
func old(ctx context.Context, field string, fallback ...any) string {
	if value, ok := oldInput(ctx, field); ok {
		return display(value)
	}
	if len(fallback) > 0 {
		return display(fallback[0])
	}

	return ""
}

// chosen reports whether value is the field's old input, or else current.
func chosen(ctx context.Context, field string, value, current any) bool {
	choice, ok := oldInput(ctx, field)
	if !ok {
		if checked, isBool := current.(bool); isBool {
			return checked
		}
		choice = current
	}

	want := display(value)
	if items := reflect.ValueOf(choice); items.Kind() == reflect.Slice && items.Type().Elem().Kind() != reflect.Uint8 {
		for i := range items.Len() {
			if display(items.Index(i).Interface()) == want {
				return true
			}
		}

		return false
	}

	return display(choice) == want
}

// oldInput returns the field's old input, and whether the previous request
// flashed the field.
func oldInput(ctx context.Context, field string) (any, bool) {
	r := request(ctx)
	if !r.HasSession() {
		return nil, false
	}

	return r.Session().OldInput(field)
}

// firstError returns a field's first validation error, or "".
func firstError(ctx context.Context, field string, bag ...string) string {
	if messages := fieldErrors(ctx, bag...).Messages(field); len(messages) > 0 {
		return messages[0]
	}

	return ""
}

// fieldErrors returns every field's validation errors, from the default
// bag or the one named, in the order the form declares its fields.
func fieldErrors(ctx context.Context, bag ...string) validation.Errors {
	r := request(ctx)
	name := session.DefaultBag
	if len(bag) > 0 {
		name = cmp.Or(bag[0], session.DefaultBag)
	}

	if fields, ok := viewrequest.Errors(ctx, name); ok {
		return fields
	}
	if !r.HasSession() {
		return nil
	}

	return r.Session().Errors(name)
}
