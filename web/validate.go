package web

import (
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"

	"go.laravel.com/internal/dot"
	"go.laravel.com/validation"
)

// Validate binds request input into the struct pointed to by dst (as
// [Request.Bind] does) and validates it against the struct's rules. Define
// rules via a Rules method, optional field display names via Labels, and
// custom error messages via Messages:
//
//	func (StorePost) Rules() validation.Rules {
//		return validation.Rules{
//			"title": {rule.Required, rule.Max(255)},
//		}
//	}
//
//	form, err := r.Validate[StorePost]()
//	if err != nil {
//		return web.Fail(err)
//	}
//
// If the struct implements Authorize(r *web.Request) error, Validate calls it
// first and returns any authorization error without binding input:
//
//	func (UpdatePassword) Authorize(r *web.Request) error {
//		return auth.Authenticated(r)
//	}
//
// If rules depend on the request or bound fields (such as the signed-in user
// or a feature flag), implement Rules(r *web.Request) (validation.Rules, error).
// Validate calls it after binding input and returns its error without running
// validation:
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
// Validation failures return an [*InputError]. Passed to [Fail], browser forms
// redirect back with flashed errors and old input, while JSON requests receive
// a 422 Unprocessable Entity response.
//
// Values that do not fit their target field type fail the corresponding type
// rule and skip remaining rules on that field: string, integer (or min for
// negative values in unsigned types), numeric for floats, boolean, array for
// structs and maps, list for slices, file for uploads, and invalid for
// [encoding.TextUnmarshaler] types such as [time.Time]. A null item in a
// list or map of values, such as a null in []int64, fails the required rule,
// because rules skip null and the item would otherwise hold a zero no rule
// checked, and so does a null sent for a [validation.Sometimes] of a value,
// such as a Sometimes[int]. Declare pointers, such as []*int64 or
// Sometimes[*int], to accept null.
//
// An upload shares its path with no other input. Text at an upload's path
// or on the way to it, such as avatar=x beside an avatar upload, and uploads
// beneath another upload, such as photos[0] beside photos, fail the type
// rule of the field there, since the rules would check the uploads and the
// field would hold something else. A field for one upload, such as a
// *Upload, fails the file rule when the request sends several to its path,
// as avatar and avatar[] both do.
//
// Validate binds and validates request input into a new value of type T.
// To validate into a struct that already holds unexported fields (such as a
// loaded model), use [Request.ValidateInto].
func (r *Request) Validate[T any]() (T, error) {
	var form T
	err := r.ValidateInto(&form)

	return form, err
}

// ValidateInto binds and validates request input into the struct pointed to by
// dst. Use ValidateInto when the form struct carries pre-populated fields, such
// as a loaded model used by Authorize or Rules.
//
// ValidateInto panics if dst is not a non-nil pointer or if a rule names a
// field that the struct does not declare.
func (r *Request) ValidateInto(dst any) error {
	return r.ValidateInInto("", dst)
}

// ValidateIn works like [Request.Validate] and stores validation errors under
// the named error bag so multiple forms on one page display their own errors
// independently. Input errors the request reports later without a bag of
// their own, such as a failed auth.Attempt or [Invalid], go in the same
// bag.
func (r *Request) ValidateIn[T any](bag string) (T, error) {
	var form T
	err := r.ValidateInInto(bag, &form)

	return form, err
}

// ValidateInInto works like [Request.ValidateInto] and stores validation
// errors under the named error bag.
func (r *Request) ValidateInInto(bag string, dst any) error {
	r.state.bag = bag
	if form, ok := dst.(interface{ Authorize(r *Request) error }); ok {
		if err := form.Authorize(r); err != nil {
			return err
		}
	}

	return r.check(dst, func() (validation.Validator, error) {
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

// ValidateLenient binds and validates request input into a new value of type T
// like [Request.Validate], resetting any invalid top-level field to its zero
// value instead of returning an [*InputError]. Use it for optional input such
// as list filters from a bookmarked URL:
//
//	filters, err := r.ValidateLenient[IssueFilters]()
//	if err != nil {
//		return web.Fail(err)
//	}
//
// A failing top-level field is zeroed as a whole (so one invalid element
// clears a slice, and a failing [validation.Sometimes] field is omitted).
// ValidateLenient returns only non-validation errors, such as a malformed body
// or a database error from a validation rule.
func (r *Request) ValidateLenient[T any]() (T, error) {
	var form T
	err := r.ValidateLenientInto(&form)

	return form, err
}

// ValidateLenientInto works like [Request.ValidateLenient], binding into the
// struct pointed to by dst.
func (r *Request) ValidateLenientInto(dst any) error {
	err := r.ValidateInto(dst)
	var invalid *InputError
	if !errors.As(err, &invalid) {
		return err
	}

	target := reflect.ValueOf(dst).Elem()
	fields := dot.Fields(target.Type())
	for path := range invalid.Fields.All() {
		name, _, _ := strings.Cut(path, ".")
		for _, named := range fields {
			if named.Name != name {
				continue
			}
			if field, ok := fieldAt(target, named.Index, false); ok {
				field.SetZero()
			}
		}
	}

	return nil
}

// Invalid returns a failed [*Response] attaching message as a validation error
// on field, matching the response produced by a failed [Request.Validate]:
//
//	if startsOn.Before(today) {
//		return web.Invalid("starts_on", "The arrival date can't be in the past.")
//	}
//
// To report errors on multiple fields or in a named error bag, call [Fail]
// with an [*InputError].
func Invalid(field, message string) *Response {
	return Fail(&InputError{Fields: validation.Errors{{Field: field, Messages: []string{message}}}})
}

// InvalidErrors returns a failed [*Response] attaching fields as validation
// errors, matching the response produced by a failed [Request.Validate]:
//
//	var invalid validation.Errors
//	invalid.Add("starts_on", "The arrival date can't be in the past.")
//	if len(invalid) > 0 {
//		return web.InvalidErrors(invalid)
//	}
func InvalidErrors(fields validation.Errors) *Response {
	return Fail(&InputError{Fields: fields})
}

// check binds the input into dst and runs the validator that validator
// returns once the input is bound, and reports every problem as one
// InputError. A nil validator checks only that the input fits dst.
func (r *Request) check(dst any, validator func() (validation.Validator, error)) error {
	if err := r.ParseInput(); err != nil {
		return err
	}

	target := reflect.ValueOf(dst)
	if target.Kind() != reflect.Pointer || target.IsNil() {
		panic(fmt.Sprintf("web: Bind and Validate need a non-nil pointer, not %T", dst))
	}

	in := r.state.input
	data, mixed := shaped(in.data, in.files)
	b := binder{files: in.files, mixed: mixed, failed: map[jsontext.Pointer]validation.Failure{}, numberText: in.numberText}
	b.decode(target.Elem(), data, "")

	files := make(map[jsontext.Pointer][]validation.File, len(in.files))
	for path, uploads := range in.files {
		for _, upload := range uploads {
			files[path] = append(files[path], uploadFile{upload})
		}
	}

	input := validation.Input{Data: in.data, Files: files, Type: target.Elem().Type(), Invalid: b.failed, NumberText: in.numberText}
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

	return &InputError{Fields: failed, Bag: r.errorBag()}
}

// errorBag returns the bag that the request's input errors go in when they
// don't name one: the bag its last ValidateIn chose, or else the form's
// _form input.
func (r *Request) errorBag() string {
	if r.state.bag != "" {
		return r.state.bag
	}
	form, _ := r.data()["_form"].(string)

	return form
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
