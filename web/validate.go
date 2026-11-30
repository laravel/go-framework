package web

import (
	"encoding"
	"encoding/json/jsontext"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"time"

	"go.laravel.com/date"
	"go.laravel.com/internal/dot"
	"go.laravel.com/numeric"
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
// structs and maps, list for slices and arrays, file for uploads, and invalid
// for [encoding.TextUnmarshaler] types such as [time.Time]. A null item in a
// list or map of value types, such as a null in []int64 or []Address, fails the
// required rule, because rules skip null and the item would otherwise hold a
// zero value no rule checked, and so does a null sent for a
// [validation.Sometimes] of a value type, such as a Sometimes[int] or
// Sometimes[Address]. Declare pointers, such as []*int64 or Sometimes[*int], to
// accept null.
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
// ValidateInto panics if dst is not a non-nil pointer to a struct or if a rule
// names a field that the struct does not declare.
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
	target := reflect.ValueOf(dst)
	if target.Kind() != reflect.Pointer || target.IsNil() || target.Elem().Kind() != reflect.Struct {
		panic(fmt.Sprintf("web: Validate needs a non-nil pointer to a struct, not %T", dst))
	}
	dot.CheckSometimes(target.Elem().Type())
	checkBindSchema(target.Elem().Type())

	r.state.bag = bag
	if err := r.authorize(dst); err != nil {
		return err
	}

	return r.check(dst, true)
}

var (
	authorizeType     = reflect.TypeFor[interface{ Authorize(r *Request) error }]()
	textMarshalerType = reflect.TypeFor[encoding.TextMarshaler]()
)

// authorize validates Authorize method placement/signatures across dst's struct
// schema and runs Authorize on the root form and any anonymous embedded
// structs or interfaces. Nested non-embedded structs defining Authorize panic
// so authorization checks are never silently skipped.
func (r *Request) authorize(dst any) error {
	rv := reflect.ValueOf(dst)
	if rv.Kind() != reflect.Pointer || rv.IsNil() || rv.Elem().Kind() != reflect.Struct {
		if form, ok := dst.(interface{ Authorize(r *Request) error }); ok {
			return form.Authorize(r)
		}
		return nil
	}

	elem := rv.Elem()
	checkAuthorizeSchema(elem.Type(), true, map[authSeenKey]bool{})

	return r.authorizeStruct(elem, map[uintptr]bool{})
}

type authSeenKey struct {
	typ            reflect.Type
	allowAuthorize bool
}

func (r *Request) authorizeStruct(elem reflect.Value, seen map[uintptr]bool) error {
	t := elem.Type()
	if definesOwnMethod(t, "Authorize") {
		if err := structPtr(elem).(interface{ Authorize(r *Request) error }).Authorize(r); err != nil {
			return err
		}
	}

	for i := range t.NumField() {
		f := t.Field(i)
		if f.Anonymous && f.IsExported() && f.Type.Kind() == reflect.Interface {
			if f.Type.Implements(authorizeType) {
				ev := elem.Field(i)
				if ev.IsNil() {
					panic(fmt.Sprintf("web: embedded interface %s on %s defines Authorize, which cannot run on a nil interface; initialize it before ValidateInto", f.Type, t))
				}
				if err := ev.Interface().(interface{ Authorize(r *Request) error }).Authorize(r); err != nil {
					return err
				}
			}
			continue
		}
		if !isExportedEmbed(f) {
			continue
		}
		ev := elem.Field(i)
		var trackedPtr uintptr
		if ev.Kind() == reflect.Pointer {
			if ev.IsNil() {
				if structOrEmbedHasAuthorize(f.Type.Elem(), map[reflect.Type]bool{}) {
					panic(fmt.Sprintf("web: embedded pointer struct *%s on %s defines Authorize, which cannot run on a nil pointer; embed %s by value or initialize it before ValidateInto", f.Type.Elem(), t, f.Type.Elem()))
				}
				continue
			}
			ptr := ev.Pointer()
			if seen[ptr] {
				continue
			}
			seen[ptr] = true
			trackedPtr = ptr
			ev = ev.Elem()
		}
		err := r.authorizeStruct(ev, seen)
		if trackedPtr != 0 {
			delete(seen, trackedPtr)
		}
		if err != nil {
			return err
		}
	}

	return nil
}

func checkAuthorizeSchema(t reflect.Type, allowAuthorize bool, seen map[authSeenKey]bool) {
	for t != nil {
		if t.Kind() == reflect.Pointer {
			t = t.Elem()
			continue
		}
		if dot.Sometimes(t) {
			t = t.Field(0).Type
			continue
		}
		break
	}
	if t == nil {
		return
	}

	switch t.Kind() {
	case reflect.Slice, reflect.Array:
		checkAuthorizeSchema(t.Elem(), false, seen)
	case reflect.Map:
		if t.Key().Kind() == reflect.String {
			checkAuthorizeSchema(t.Elem(), false, seen)
		}
	case reflect.Struct:
		key := authSeenKey{typ: t, allowAuthorize: allowAuthorize}
		if seen[key] {
			return
		}
		seen[key] = true

		if dup, ok := dot.DuplicateName(t); ok {
			panic(fmt.Sprintf("web: struct %s has multiple fields with JSON name %q; rename one or tag it json:\"-\"", t, dup))
		}

		ptrType := reflect.PointerTo(t)
		if method, ok := ptrType.MethodByName("Authorize"); ok {
			own := definesOwnMethod(t, "Authorize")
			if own || !embeddedHasAuthorize(t, map[reflect.Type]bool{}) {
				if !ptrType.Implements(authorizeType) {
					panic(fmt.Sprintf("web: the Authorize method of %s has signature %s, so Laravel would ignore it: declare it as func (*%s) Authorize(*web.Request) error", t, method.Type, t))
				}
				if !allowAuthorize {
					panic(fmt.Sprintf("web: nested struct %s defines Authorize, which only runs on the top-level form; call it from the root form's Authorize method or extract a struct without Authorize", t))
				}
			}
		}

		for i := range t.NumField() {
			f := t.Field(i)
			if isExportedEmbed(f) {
				checkAuthorizeSchema(f.Type, allowAuthorize, seen)
				continue
			}
			if !f.Anonymous {
				continue
			}
			et := f.Type
			if et.Kind() == reflect.Pointer {
				et = et.Elem()
			}
			if !f.IsExported() {
				switch {
				case et.Kind() == reflect.Struct && structOrEmbedHasAuthorize(et, map[reflect.Type]bool{}):
					panic(fmt.Sprintf("web: unexported embedded struct %s on %s defines Authorize, which Laravel cannot invoke; export %s or call it from %s's own Authorize method", et, t, et, t))
				case f.Type.Kind() == reflect.Interface:
					if _, ok := f.Type.MethodByName("Authorize"); ok {
						panic(fmt.Sprintf("web: unexported embedded interface %s on %s defines Authorize, which Laravel cannot invoke; export %s or call it from %s's own Authorize method", f.Type, t, f.Type, t))
					}
				case et.Kind() != reflect.Struct:
					if _, ok := reflect.PointerTo(et).MethodByName("Authorize"); ok {
						panic(fmt.Sprintf("web: unexported embedded type %s on %s defines Authorize, which Laravel cannot invoke; call it from %s's own Authorize method", et, t, t))
					}
				}
				continue
			}
			if f.Type.Kind() == reflect.Interface {
				if method, ok := f.Type.MethodByName("Authorize"); ok {
					if !f.Type.Implements(authorizeType) {
						panic(fmt.Sprintf("web: the Authorize method of %s has signature %s, so Laravel would ignore it: declare it as Authorize(*web.Request) error", f.Type, method.Type))
					}
					if !allowAuthorize {
						panic(fmt.Sprintf("web: nested struct %s embeds %s which defines Authorize, and Authorize only runs on the top-level form; call it from the root form's Authorize method or extract a struct without Authorize", t, f.Type))
					}
				}
				continue
			}
			if et.Kind() != reflect.Struct {
				if _, ok := reflect.PointerTo(et).MethodByName("Authorize"); ok {
					panic(fmt.Sprintf("web: embedded non-struct type %s on %s defines Authorize, which Laravel cannot invoke; embed a struct or call it from %s's own Authorize method", et, t, t))
				}
			}
		}
		for _, field := range dot.Fields(t) {
			checkAuthorizeSchema(field.Type, false, seen)
		}
	}
}

func isExportedEmbed(f reflect.StructField) bool {
	if !f.Anonymous || !f.IsExported() {
		return false
	}
	tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
	if tag != "" && tag != "-" {
		return false
	}
	et := f.Type
	if et.Kind() == reflect.Pointer {
		et = et.Elem()
	}

	return et.Kind() == reflect.Struct
}

func structOrEmbedHasAuthorize(t reflect.Type, seen map[reflect.Type]bool) bool {
	if seen[t] {
		return false
	}
	seen[t] = true
	if _, ok := reflect.PointerTo(t).MethodByName("Authorize"); ok {
		return true
	}
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.Anonymous {
			continue
		}
		et := f.Type
		if et.Kind() == reflect.Pointer {
			et = et.Elem()
		}
		if et.Kind() == reflect.Interface {
			if _, ok := et.MethodByName("Authorize"); ok {
				return true
			}
			continue
		}
		if et.Kind() == reflect.Struct {
			if structOrEmbedHasAuthorize(et, seen) {
				return true
			}
			continue
		}
		if _, ok := reflect.PointerTo(et).MethodByName("Authorize"); ok {
			return true
		}
	}

	return false
}

func structPtr(v reflect.Value) any {
	if v.CanAddr() {
		return v.Addr().Interface()
	}
	cp := reflect.New(v.Type())
	cp.Elem().Set(v)

	return cp.Interface()
}

func definesOwnMethod(t reflect.Type, name string) bool {
	if m, ok := t.MethodByName(name); ok && !isAutogenerated(m) {
		return true
	}
	if m, ok := reflect.PointerTo(t).MethodByName(name); ok && !isAutogenerated(m) {
		return true
	}

	return false
}

func isAutogenerated(m reflect.Method) bool {
	fn := runtime.FuncForPC(m.Func.Pointer())
	if fn == nil {
		return false
	}
	file, _ := fn.FileLine(m.Func.Pointer())

	return file == "<autogenerated>"
}

func embeddedHasAuthorize(t reflect.Type, seen map[reflect.Type]bool) bool {
	if seen[t] {
		return false
	}
	seen[t] = true
	if definesOwnMethod(t, "Authorize") {
		return true
	}
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Anonymous && f.IsExported() && f.Type.Kind() == reflect.Interface {
			if _, ok := f.Type.MethodByName("Authorize"); ok {
				return true
			}
			continue
		}
		if !isExportedEmbed(f) {
			continue
		}
		et := f.Type
		if et.Kind() == reflect.Pointer {
			et = et.Elem()
		}
		if embeddedHasAuthorize(et, seen) {
			return true
		}
	}

	return false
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
	dot.CheckSometimes(target.Elem().Type())
	checkBindSchema(target.Elem().Type())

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

	b := binder{failed: map[jsontext.Pointer]validation.Failure{}, preserveDefaults: true}
	b.decode(elem, query, "")

	failed, defaultFailures, err := r.validateQuery(dst, elem.Type(), query, queryDefaults(fields, query, defaults), b.failed)
	if err != nil {
		return err
	}
	if len(failed) == 0 {
		return nil
	}

	// Drop failing top-level query parameters, restore their defaults on dst,
	// and re-validate until the remaining state either passes or reaches a
	// fixed point. Re-running rules on the restored dst ensures rule.When and
	// cross-field checks (such as LTE, AfterOrEqual, and Different) evaluate
	// against the final values, including defaults held by omitted fields.
	firstSeen := map[string][]validation.FieldError{}
	recordFirstErrors(firstSeen, failed, fields)

	stripped := maps.Clone(query)
	dropped := map[string]bool{}
	current := failed
	currentDefaults := defaultFailures

	for {
		newlyDropped := false
		for name := range failingTopFields(current, fields) {
			if _, present := stripped[name]; present {
				delete(stripped, name)
				dropped[name] = true
				newlyDropped = true
			}
		}

		// When a rule on an omitted default-bearing field fails against a
		// submitted sibling field via Field.Other, drop that submitted sibling.
		if !newlyDropped && len(currentDefaults) > 0 {
			for _, fe := range current {
				others, isDefault := currentDefaults[fe.Field]
				if !isDefault {
					continue
				}
				for _, otherPath := range others {
					top := topFieldName(otherPath, fields)
					if _, present := stripped[top]; present {
						if _, recorded := firstSeen[top]; !recorded {
							firstSeen[top] = []validation.FieldError{fe}
						}
						delete(stripped, top)
						dropped[top] = true
						newlyDropped = true
					}
				}
			}
		}

		// When a default-backed rule fails without a tracked Field.Other
		// culprit (such as a conditional rule.When triggered by another
		// submitted parameter), drop remaining submitted parameters so dst
		// never returns an invalid combination.
		if !newlyDropped && len(currentDefaults) > 0 && len(stripped) > 0 {
			var trigger validation.FieldError
			hasDefaultErr := false
			for _, fe := range current {
				if _, isDefault := currentDefaults[fe.Field]; isDefault {
					trigger = fe
					hasDefaultErr = true
					break
				}
			}
			if hasDefaultErr {
				for name := range stripped {
					if _, recorded := firstSeen[name]; !recorded {
						firstSeen[name] = []validation.FieldError{trigger}
					}
					delete(stripped, name)
					dropped[name] = true
					newlyDropped = true
				}
			}
		}

		if !newlyDropped {
			break
		}

		restoreFields(elem, fields, defaults, dropped)
		current, currentDefaults, err = r.validateQuery(dst, elem.Type(), stripped, queryDefaults(fields, stripped, defaults), nil)
		if err != nil {
			return err
		}
		if len(current) == 0 {
			return nil
		}
		recordFirstErrors(firstSeen, current, fields)
	}

	var strict validation.Errors
	seenTop := map[string]bool{}
	for _, fe := range current {
		top := topFieldName(fe.Field, fields)
		if seenTop[top] {
			continue
		}
		seenTop[top] = true
		chosen := firstSeen[top]
		if len(chosen) == 0 {
			chosen = []validation.FieldError{fe}
		}
		for _, item := range chosen {
			for _, msg := range item.Messages {
				if !slices.Contains(strict.Messages(item.Field), msg) {
					strict.Add(item.Field, msg)
				}
			}
		}
	}

	invalid := &InputError{Fields: strict}

	return &Error{Status: http.StatusBadRequest, Message: invalid.Error(), Err: invalid}
}

type queryRuleResolver struct {
	requestRuleResolver
	defaultFailures map[string][]string
}

func (qr *queryRuleResolver) RecordDefaultFailure(field string, others []string) {
	if qr.defaultFailures == nil {
		qr.defaultFailures = map[string][]string{}
	}
	existing := qr.defaultFailures[field]
	for _, other := range others {
		if !slices.Contains(existing, other) {
			existing = append(existing, other)
		}
	}
	qr.defaultFailures[field] = existing
}

func (r *Request) validateQuery(dst any, typ reflect.Type, data, defaults map[string]any, invalid map[jsontext.Pointer]validation.Failure) (validation.Errors, map[string][]string, error) {
	if defaults == nil {
		defaults = map[string]any{}
	}
	resolver := &queryRuleResolver{requestRuleResolver: requestRuleResolver{r}}
	failed, err := validation.Validator{}.Validate(r.Context(), validation.Input{
		Data:         data,
		Defaults:     defaults,
		Type:         typ,
		Target:       dst,
		Invalid:      invalid,
		RuleResolver: resolver,
	})

	return failed, resolver.defaultFailures, err
}

func queryDefaults(fields []dot.Field, active map[string]any, defaults map[string]reflect.Value) map[string]any {
	var out map[string]any
	for _, named := range fields {
		saved, ok := defaults[named.Name]
		if !ok {
			continue
		}
		if val, present := active[named.Name]; present && (val != nil || dot.Sometimes(named.Type)) {
			if activeMap, isMap := val.(map[string]any); isMap {
				if nested := nestedQueryDefaults(saved, activeMap); len(nested) > 0 {
					if out == nil {
						out = map[string]any{}
					}
					out[named.Name] = nested
				}
			}
			continue
		}
		raw, hasDefault := defaultInputValue(saved)
		if !hasDefault {
			continue
		}
		if out == nil {
			out = map[string]any{}
		}
		out[named.Name] = raw
	}

	return out
}

func nestedQueryDefaults(saved reflect.Value, active map[string]any) map[string]any {
	v := saved
	for {
		if !v.IsValid() {
			return nil
		}
		if dot.Sometimes(v.Type()) {
			if !v.Field(1).Bool() {
				return nil
			}
			v = v.Field(0)
			continue
		}
		if v.Kind() == reflect.Pointer {
			if v.IsNil() {
				return nil
			}
			v = v.Elem()
			continue
		}
		break
	}
	if !isPlainStruct(v.Type()) {
		return nil
	}

	var out map[string]any
	for _, named := range dot.Fields(v.Type()) {
		fv, ok := fieldAt(v, named.Index, false)
		if !ok {
			continue
		}
		if val, present := active[named.Name]; present && (val != nil || dot.Sometimes(named.Type)) {
			if activeMap, isMap := val.(map[string]any); isMap {
				if nested := nestedQueryDefaults(fv, activeMap); len(nested) > 0 {
					if out == nil {
						out = map[string]any{}
					}
					out[named.Name] = nested
				}
			}
			continue
		}
		raw, hasDefault := defaultInputValue(fv)
		if !hasDefault {
			continue
		}
		if out == nil {
			out = map[string]any{}
		}
		out[named.Name] = raw
	}

	return out
}

func defaultInputValue(v reflect.Value) (any, bool) {
	if !v.IsValid() {
		return nil, false
	}
	if dot.Sometimes(v.Type()) {
		if !v.Field(1).Bool() {
			return nil, false
		}
		return encodeDefaultValue(v.Field(0))
	}
	if v.IsZero() {
		return nil, false
	}

	return encodeDefaultValue(v)
}

func encodeDefaultValue(v reflect.Value) (any, bool) {
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return nil, false
		}
		v = v.Elem()
	}

	if v.CanInterface() {
		switch val := v.Interface().(type) {
		case time.Time:
			return val.Format(time.RFC3339Nano), true
		case date.Date:
			return val.String(), true
		case numeric.Decimal:
			return val.String(), true
		}
		if tm, ok := v.Interface().(encoding.TextMarshaler); ok {
			if text, err := tm.MarshalText(); err == nil {
				return string(text), true
			}
		} else if v.CanAddr() && v.Addr().CanInterface() {
			if tm, ok := v.Addr().Interface().(encoding.TextMarshaler); ok {
				if text, err := tm.MarshalText(); err == nil {
					return string(text), true
				}
			}
		} else if reflect.PointerTo(v.Type()).Implements(textMarshalerType) {
			cp := reflect.New(v.Type())
			cp.Elem().Set(v)
			if text, err := cp.Interface().(encoding.TextMarshaler).MarshalText(); err == nil {
				return string(text), true
			}
		}
	}

	switch v.Kind() {
	case reflect.Bool:
		return v.Bool(), true
	case reflect.String:
		return v.String(), true
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int(), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return v.Uint(), true
	case reflect.Float32:
		return float32(v.Float()), true
	case reflect.Float64:
		return v.Float(), true
	case reflect.Slice, reflect.Array:
		if v.Len() == 0 {
			return nil, false
		}
		items := make([]any, v.Len())
		for i := range v.Len() {
			if item, ok := encodeDefaultValue(v.Index(i)); ok {
				items[i] = item
			}
		}
		return items, true
	case reflect.Map:
		if v.Type().Key().Kind() != reflect.String || v.Len() == 0 {
			return nil, false
		}
		m := make(map[string]any, v.Len())
		iter := v.MapRange()
		for iter.Next() {
			if item, ok := encodeDefaultValue(iter.Value()); ok {
				m[iter.Key().String()] = item
			}
		}
		if len(m) == 0 {
			return nil, false
		}
		return m, true
	case reflect.Struct:
		m := map[string]any{}
		for _, field := range dot.Fields(v.Type()) {
			if fv, ok := fieldAt(v, field.Index, false); ok {
				if item, has := defaultInputValue(fv); has {
					m[field.Name] = item
				}
			}
		}
		if len(m) == 0 {
			return nil, false
		}
		return m, true
	}

	return nil, false
}

func recordFirstErrors(firstSeen map[string][]validation.FieldError, failed validation.Errors, fields []dot.Field) {
	added := map[string]bool{}
	for _, fe := range failed {
		top := topFieldName(fe.Field, fields)
		if _, exists := firstSeen[top]; exists && !added[top] {
			continue
		}
		added[top] = true
		firstSeen[top] = append(firstSeen[top], fe)
	}
}

func restoreFields(elem reflect.Value, fields []dot.Field, defaults map[string]reflect.Value, dropped map[string]bool) {
	for _, named := range fields {
		if !dropped[named.Name] {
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
}

type cloneKey struct {
	ptr uintptr
	typ reflect.Type
}

func snapshotFields(target reflect.Value, fields []dot.Field) map[string]reflect.Value {
	saved := make(map[string]reflect.Value, len(fields))
	seen := map[cloneKey]reflect.Value{}
	for _, named := range fields {
		if field, ok := fieldAt(target, named.Index, false); ok {
			saved[named.Name] = cloneDefault(field, seen)
		}
	}

	return saved
}

func cloneDefault(v reflect.Value, seen map[cloneKey]reflect.Value) reflect.Value {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return reflect.Zero(v.Type())
		}
		if v.Type() == fileType {
			return v
		}
		key := cloneKey{ptr: v.Pointer(), typ: v.Type()}
		if existing, ok := seen[key]; ok {
			return existing
		}
		cp := reflect.New(v.Type().Elem())
		seen[key] = cp
		cp.Elem().Set(cloneDefault(v.Elem(), seen))
		return cp
	case reflect.Struct:
		cp := reflect.New(v.Type()).Elem()
		cp.Set(v)
		if dot.Sometimes(v.Type()) {
			if v.Field(1).Bool() {
				cp.Field(0).Set(cloneDefault(v.Field(0), seen))
			}
			return cp
		}
		if !isPlainStruct(v.Type()) {
			return cp
		}
		t := v.Type()
		for i := range t.NumField() {
			if !t.Field(i).IsExported() {
				continue
			}
			cp.Field(i).Set(cloneDefault(v.Field(i), seen))
		}
		return cp
	case reflect.Slice:
		if v.IsNil() {
			return reflect.Zero(v.Type())
		}
		cp := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for i := range v.Len() {
			cp.Index(i).Set(cloneDefault(v.Index(i), seen))
		}
		return cp
	case reflect.Array:
		cp := reflect.New(v.Type()).Elem()
		for i := range v.Len() {
			cp.Index(i).Set(cloneDefault(v.Index(i), seen))
		}
		return cp
	case reflect.Map:
		if v.IsNil() {
			return reflect.Zero(v.Type())
		}
		cp := reflect.MakeMapWithSize(v.Type(), v.Len())
		iter := v.MapRange()
		for iter.Next() {
			cp.SetMapIndex(iter.Key(), cloneDefault(iter.Value(), seen))
		}
		return cp
	default:
		cp := reflect.New(v.Type()).Elem()
		cp.Set(v)
		return cp
	}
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

// requestRuleResolver invokes Rules(*Request) (validation.Rules, error) on
// root, embedded, and nested form structs.
type requestRuleResolver struct {
	r *Request
}

var requestRulesType = reflect.TypeFor[interface {
	Rules(r *Request) (validation.Rules, error)
}]()

func (rr requestRuleResolver) SupportsRules(t reflect.Type) bool {
	return t.Implements(requestRulesType)
}

func (rr requestRuleResolver) ResolveRules(target any) (validation.Rules, error) {
	return target.(interface {
		Rules(r *Request) (validation.Rules, error)
	}).Rules(rr.r)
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
	if validate && target.Elem().Kind() != reflect.Struct {
		panic(fmt.Sprintf("web: Validate needs a non-nil pointer to a struct, not %T", dst))
	}
	dot.CheckSometimes(target.Elem().Type())
	checkBindSchema(target.Elem().Type())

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

	input := validation.Input{
		Data:         in.data,
		Files:        files,
		Type:         target.Elem().Type(),
		Target:       dst,
		Invalid:      b.failed,
		NumberText:   in.numberText,
		RuleResolver: requestRuleResolver{r},
	}
	var failed validation.Errors
	if !validate {
		failed = input.Mismatches()
	} else {
		var err error
		if failed, err = (validation.Validator{}).Validate(r.Context(), input); err != nil {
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
