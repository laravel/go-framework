package web

import (
	"encoding/json/jsontext"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"go.laravel.com/internal/dot"
	"go.laravel.com/validation"
)

// Validate binds request body input into a new value of type T (as
// [Request.Bind] does) and validates it against the struct's rules. Validate
// reads only the request body; to read query string parameters, use
// [Request.Query]. Define rules via a Rules method using [validation.For] and
// [rule.Field]:
//
//	func (f *StorePost) Rules() validation.Rules {
//		return validation.For(f,
//			rule.Field(&f.Title, rule.Required, rule.Max(255)),
//		)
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
//	func (f *StoreMonitor) Rules(r *web.Request) (validation.Rules, error) {
//		return validation.For(f,
//			rule.Field(&f.Target,
//				rule.Required,
//				rule.When(f.Kind == "http", rule.URL),
//				rule.When(f.Kind != "http", rule.Regex(`^[A-Za-z0-9.-]+$`)),
//			),
//		), nil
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
// To validate into a struct that already holds unexported fields (such as a
// loaded model), use [Request.ValidateInto].
func (r *Request) Validate[T any]() (T, error) {
	var form T
	err := r.ValidateInto(&form)

	return form, err
}

// ValidateInto binds and validates request body input into the struct pointed
// to by dst. Use ValidateInto when the form struct carries pre-populated
// fields, such as a loaded model used by Authorize or Rules.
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
	if err := r.authorize(dst); err != nil {
		return err
	}

	return r.check(dst, true)
}

// authorize runs the form's Authorize method, if it has one.
func (r *Request) authorize(form any) error {
	if form, ok := form.(interface{ Authorize(r *Request) error }); ok {
		return form.Authorize(r)
	}

	return nil
}

// Query binds and validates the request's query string parameters into a new
// value of type T, ignoring the request body. Struct fields match query keys
// by their json tag, and input transforms such as TrimStrings apply.
//
// Query is lenient for optional fields: if an optional parameter doesn't fit
// its field type or fails a rule (such as a stale bookmark like ?page=abc or
// ?status=deleted), that top-level field stays at its zero value (or its
// starting value when using [Request.QueryInto]) instead of failing the
// request.
//
// If a field is required (via [go.laravel.com/validation/rule.Required] or a
// conditional presence rule in Rules), any failure on that field returns a
// 400 Bad Request [*Error] wrapping [*InputError]. Passed to [Fail], API
// clients receive a 400 JSON payload listing the errors, and browsers receive
// a 400 error page rather than a redirect.
//
//	filters, err := r.Query[ProductFilters]()
//	if err != nil {
//		return web.Fail(err)
//	}
//
// To supply non-zero fallback defaults (such as Page: 1), use
// [Request.QueryInto] with a pre-populated struct.
func (r *Request) Query[T any]() (T, error) {
	var params T
	err := r.QueryInto(&params)

	return params, err
}

// QueryInto binds and validates the request's query string parameters into the
// struct pointed to by dst, ignoring the request body. Pre-populated field
// values on dst serve as defaults when a query parameter is missing, blank, or
// invalid on an optional field:
//
//	filters := ProductFilters{Page: 1}
//	if err := r.QueryInto(&filters); err != nil {
//		return web.Fail(err)
//	}
//
// If dst implements Authorize(r *web.Request) error, QueryInto calls it first.
// QueryInto panics if dst is not a non-nil pointer to a struct or if a rule
// names a field that the struct does not declare.
func (r *Request) QueryInto(dst any) error {
	target := reflect.ValueOf(dst)
	if target.Kind() != reflect.Pointer || target.IsNil() || target.Elem().Kind() != reflect.Struct {
		panic(fmt.Sprintf("web: Query needs a non-nil pointer to a struct, not %T", dst))
	}

	if err := r.authorize(dst); err != nil {
		return err
	}

	query, err := r.queryData()
	if err != nil {
		return err
	}

	elem := target.Elem()
	fields := dot.Fields(elem.Type())
	defaults := snapshotFields(elem, fields)

	b := binder{failed: map[jsontext.Pointer]validation.Failure{}}
	b.decode(elem, query, "")

	v, err := r.validator(dst)
	if err != nil {
		return err
	}

	input := validation.Input{Data: query, Type: elem.Type(), Target: dst, Invalid: b.failed}
	failed, err := v.Validate(r.Context(), input)
	if err != nil {
		return err
	}
	if len(failed) == 0 {
		return nil
	}

	// Check which failing top-level fields are required in this request: drop
	// every failing top-level key and re-validate. Any field that still fails
	// cannot fall back to its default and fails the request with 400.
	failingTop := failingTopFields(failed, fields)
	stripped := maps.Clone(query)
	for name := range failingTop {
		delete(stripped, name)
	}

	stillFailed, err := v.Validate(r.Context(), validation.Input{Data: stripped, Type: elem.Type(), Target: dst})
	if err != nil {
		return err
	}
	requiredTop := failingTopFields(stillFailed, fields)

	strict := slices.DeleteFunc(failed, func(failure validation.FieldError) bool {
		return !requiredTop[topFieldName(failure.Field, fields)]
	})
	if len(strict) > 0 {
		invalid := &InputError{Fields: strict}
		return &Error{Status: http.StatusBadRequest, Message: invalid.Error(), Err: invalid}
	}

	for _, named := range fields {
		if !failingTop[named.Name] {
			continue
		}
		if field, ok := fieldAt(elem, named.Index, false); ok {
			if saved, had := defaults[named.Name]; had {
				field.Set(saved)
			} else {
				field.SetZero()
			}
		}
	}

	return nil
}

func snapshotFields(target reflect.Value, fields []dot.Field) map[string]reflect.Value {
	saved := make(map[string]reflect.Value, len(fields))
	for _, named := range fields {
		if field, ok := fieldAt(target, named.Index, false); ok {
			copyVal := reflect.New(field.Type()).Elem()
			copyVal.Set(field)
			saved[named.Name] = copyVal
		}
	}

	return saved
}

func failingTopFields(failed validation.Errors, fields []dot.Field) map[string]bool {
	names := make(map[string]bool, len(failed))
	for path := range failed.All() {
		if top := topFieldName(path, fields); top != "" {
			names[top] = true
		}
	}

	return names
}

func topFieldName(path string, fields []dot.Field) string {
	best := ""
	for _, named := range fields {
		if (path == named.Name || strings.HasPrefix(path, named.Name+".")) && len(named.Name) > len(best) {
			best = named.Name
		}
	}
	if best != "" {
		return best
	}
	name, _, _ := strings.Cut(path, ".")

	return name
}

// validator returns the validator for the form's rules. Rules that take the
// request may read the form's bound fields, so it runs after binding.
func (r *Request) validator(form any) (validation.Validator, error) {
	var v validation.Validator
	var err error
	switch form := form.(type) {
	case interface{ Rules() validation.Rules }:
		v.Rules = form.Rules()
	case interface {
		Rules(r *Request) (validation.Rules, error)
	}:
		v.Rules, err = form.Rules(r)
	}

	return v, err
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

// check binds body input into dst and, when validate is true, runs dst's
// rules, and reports every problem as one InputError. Without validate, it
// checks only that the input fits dst.
func (r *Request) check(dst any, validate bool) error {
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

	input := validation.Input{Data: in.data, Files: files, Type: target.Elem().Type(), Target: dst, Invalid: b.failed, NumberText: in.numberText}
	var failed validation.Errors
	if !validate {
		failed = input.Mismatches()
	} else {
		v, err := r.validator(dst)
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
