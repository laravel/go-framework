package web

import (
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"

	"go.laravel.com/internal/dot"
	"go.laravel.com/validation"
)

// Validate binds the request's input into the struct that dst points to, as
// [Request.Bind] does, and checks it against the struct's rules. The struct
// declares its rules with a Rules method, and may name its fields in
// messages with Labels and replace messages with Messages:
//
//	func (StorePost) Rules() validation.Rules {
//		return validation.Rules{
//			"title": {rule.Required, rule.Max(255)},
//		}
//	}
//
//	var form StorePost
//	if err := r.Validate(&form); err != nil {
//		return web.Fail(err)
//	}
//
// A struct with an Authorize method decides who may submit it. Validate
// calls it first, and returns its error without binding the input, such as
// package auth's error for a guest:
//
//	func (UpdatePassword) Authorize(r *web.Request) error {
//		return auth.Authenticated(r)
//	}
//
// Rules that depend on the request, such as on the logged-in user or a
// feature flag, come from a Rules method that takes the request. Validate
// calls it once the input is bound, so it can read the struct's fields too,
// and returns its error without validating:
//
//	func (form StoreMonitor) Rules(r *web.Request) (validation.Rules, error) {
//		target := rule.Regex(`^[A-Za-z0-9.-]+$`)
//		if form.Kind == "http" {
//			target = rule.URL
//		}
//
//		return validation.Rules{"target": {rule.Required, target}}, nil
//	}
//
// Input that fails is an [InputError]: pass it to [Fail], and a form goes
// back to its page with the errors, while a request that expects JSON gets
// a 422.
//
// A value that doesn't fit its field's type fails the rule the type stands
// for, and the field's other rules don't run: string for a string, integer
// for an integer type, or min for a negative number in an unsigned one,
// numeric for a float, boolean for a bool, array for a struct or a map,
// list for a slice, file for an upload, and invalid for a type with an
// UnmarshalText method, such as time.Time.
//
// Validate panics when a rule names a field the struct doesn't have.
func (r *Request) Validate(dst any) error {
	return r.ValidateIn("", dst)
}

// ValidateIn is [Request.Validate] for one of several forms on a page. Its
// errors go in the named bag, so each form shows only its own.
func (r *Request) ValidateIn(bag string, dst any) error {
	if form, ok := dst.(interface{ Authorize(r *Request) error }); ok {
		if err := form.Authorize(r); err != nil {
			return err
		}
	}

	return r.check(bag, dst, func() (validation.Validator, error) {
		var v validation.Validator
		switch form := dst.(type) {
		case interface{ Rules() validation.Rules }:
			v.Rules = form.Rules()
		case interface {
			Rules(r *Request) (validation.Rules, error)
		}:
			rules, err := form.Rules(r)
			if err != nil {
				return v, err
			}
			v.Rules = rules
		}

		return v, nil
	})
}

// ValidateLenient is [Request.Validate] for input that is better dropped
// than refused, such as a list page's filters from a bookmarked URL. Each
// field whose value fails its rules or doesn't fit its type is left at its
// zero value, and the rest are bound:
//
//	var filters IssueFilters
//	if err := r.ValidateLenient(&filters); err != nil {
//		return web.Fail(err)
//	}
//
// A field fails as a whole, so one bad item empties a list, and a
// [validation.Sometimes] that fails is left out. The error is only one that
// stopped validation, such as a rule's failed query, or a body that doesn't
// parse.
func (r *Request) ValidateLenient(dst any) error {
	err := r.Validate(dst)
	var invalid *InputError
	if !errors.As(err, &invalid) {
		return err
	}

	target := reflect.ValueOf(dst).Elem()
	for path := range invalid.Fields.All() {
		name, _, _ := strings.Cut(path, ".")
		if field, ok := structField(target, name); ok {
			field.SetZero()
		}
	}

	return nil
}

// structField returns the field of a struct that input names, looking
// inside embedded structs as Bind does.
func structField(target reflect.Value, name string) (reflect.Value, bool) {
	for i := range target.NumField() {
		tag, ok := dot.Name(target.Type().Field(i))
		field := target.Field(i)
		switch {
		case !ok:
		case tag == "":
			if field.Kind() == reflect.Pointer {
				if field.IsNil() {
					continue
				}
				field = field.Elem()
			}
			if inner, ok := structField(field, name); ok {
				return inner, true
			}
		case tag == name:
			return field, true
		}
	}

	return reflect.Value{}, false
}

// Invalid returns the response for input that fails a check of the
// handler's own, such as a date that can't be in the past. It answers as a
// failed validation does, with the message as the field's error:
//
//	if startsOn.Before(today) {
//		return web.Invalid("starts_on", "The arrival date can't be in the past.")
//	}
//
// For several fields, or a form's named bag, fail with an [InputError].
func Invalid(field, message string) *Response {
	return Fail(&InputError{Fields: validation.Errors{{Field: field, Messages: []string{message}}}})
}

// check binds the input into dst and runs the validator that validator
// returns once the input is bound, and reports every problem as one
// InputError. A nil validator checks only that the input fits dst.
func (r *Request) check(bag string, dst any, validator func() (validation.Validator, error)) error {
	if err := r.ParseInput(); err != nil {
		return err
	}

	target := reflect.ValueOf(dst)
	if target.Kind() != reflect.Pointer || target.IsNil() {
		panic(fmt.Sprintf("web: Bind and Validate need a non-nil pointer, not %T", dst))
	}

	in := r.state.input
	b := binder{files: in.files, failed: map[string]validation.Failure{}}
	b.decode(target.Elem(), shaped(in.data, in.files), "")

	files := make(map[string][]validation.File, len(in.files))
	for path, uploads := range in.files {
		for _, upload := range uploads {
			files[path] = append(files[path], uploadFile{upload})
		}
	}

	input := validation.Input{Data: in.data, Files: files, Type: target.Elem().Type(), Invalid: b.failed}
	var failed validation.Errors
	if validator == nil {
		failed = input.Mismatches()
	} else {
		v, err := validator()
		if err != nil {
			return err
		}
		if failed, err = v.Validate(r.Context(), input); err != nil {
			return err
		}
	}
	if len(failed) == 0 {
		return nil
	}
	if bag == "" {
		if form, ok := in.data["_form"].(string); ok {
			bag = form
		}
	}

	return &InputError{Fields: failed, Bag: bag}
}

// uploadFile is an upload as the file rules see it.
type uploadFile struct {
	upload *Upload
}

func (f uploadFile) Name() string                 { return f.upload.Name }
func (f uploadFile) Size() int64                  { return f.upload.Size }
func (f uploadFile) ContentType() string          { return f.upload.ContentType() }
func (f uploadFile) Extension() string            { return f.upload.Extension() }
func (f uploadFile) Open() (io.ReadCloser, error) { return f.upload.Open() }
