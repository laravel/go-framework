// Package validation validates incoming request data against declarative rules
// before a handler uses it.
//
// Define a form struct with json tags and a Rules method that maps each
// field's dot path to the rules it must satisfy. Use a * segment to validate
// every element of a slice or map:
//
//	type StorePost struct {
//		Title string   `json:"title"`
//		Tags  []string `json:"tags"`
//	}
//
//	func (StorePost) Rules() validation.Rules {
//		return validation.Rules{
//			"title":  {rule.Required, rule.Max(255)},
//			"tags.*": {rule.Distinct},
//		}
//	}
//
// Validate and bind the request in a handler in one step:
//
//	var form StorePost
//	if err := r.Validate(&form); err != nil {
//		return web.Fail(err)
//	}
//
// Built-in rules live in the rule subpackage. Call [Validator.Validate]
// directly when validating input outside an HTTP request, or implement [Rule]
// for custom checks.
package validation

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"go.laravel.com/internal/dot"
)

// Rule validates a single [Field]. Validate returns nil when the field passes,
// a [*Failure] when it fails validation, or any other error when validation
// cannot complete (such as a failed database query). Non-Failure errors abort
// validation and propagate to the caller.
//
// Rules are skipped for missing, null, or blank fields unless the rule also
// implements an Implicit() bool method that returns true. When an implicit
// rule fails, no further rules run on that field.
type Rule interface {
	Validate(ctx context.Context, field Field) error
}

// Rules maps each field's dot-separated path, such as "author.name" or
// "items.*.sku", to the slice of [Rule] values evaluated in order for that
// field.
type Rules map[string][]Rule

// Messages overrides default validation error messages. Keys can target a
// specific field and rule, such as "title.required" or "items.*.sku.distinct",
// or a rule name alone (such as "required") to apply to every field.
type Messages map[string]string

// Labels maps field paths to human-readable names used in validation messages
// in place of the raw field path. Keys may contain * wildcards, just like
// [Rules], and a label may use :index and :position for the list item that
// holds the field, as in "invites.*": "invite #:position".
type Labels map[string]string

// File represents an uploaded file inspected by file validation rules.
type File interface {
	// Name returns the original filename sent by the client.
	Name() string
	// Size returns the file size in bytes.
	Size() int64
	// ContentType returns the MIME type detected from the file contents.
	ContentType() string
	// Extension returns the file extension inferred from the file contents,
	// without a leading dot.
	Extension() string
	// Open opens the uploaded file for reading.
	Open() (io.ReadCloser, error)
}

// Failure reports that a [Field] did not satisfy a [Rule].
type Failure struct {
	// Rule names the failed rule, such as "max", used to look up the default
	// message and any override in [Messages].
	Rule string
	// Message is an explicit message template supporting placeholders such as
	// :attribute. Leave it empty to use the default message for Rule.
	Message string
	// Replace supplies values for additional message placeholders, such as
	// "max": "255" for :max.
	Replace map[string]string
}

// Error returns f.Message if set, or a fallback description naming f.Rule.
func (f *Failure) Error() string {
	return cmp.Or(f.Message, "the "+f.Rule+" rule failed")
}

// FieldError holds the validation error messages for a single failed field.
type FieldError struct {
	Field    string
	Messages []string
}

// Errors lists all fields that failed validation, ordered to match the target
// struct's field declaration order. It marshals to JSON as an object mapping
// each field path to its slice of messages in that same order.
type Errors []FieldError

// Messages returns the error messages for the field at path, or nil if that
// field has no errors.
func (e Errors) Messages(path string) []string {
	for _, field := range e {
		if field.Field == path {
			return field.Messages
		}
	}

	return nil
}

// Add appends message to the errors for path, creating a new [FieldError] at
// the end if path has no errors yet:
//
//	var invalid validation.Errors
//	invalid.Add("items.0.quantity", "Only 3 are left in stock.")
func (e *Errors) Add(path, message string) {
	for i := range *e {
		if (*e)[i].Field == path {
			(*e)[i].Messages = append((*e)[i].Messages, message)
			return
		}
	}

	*e = append(*e, FieldError{Field: path, Messages: []string{message}})
}

// All yields each failed field's path and error messages in order.
func (e Errors) All() iter.Seq2[string, []string] {
	return func(yield func(string, []string) bool) {
		for _, field := range e {
			if !yield(field.Field, field.Messages) {
				return
			}
		}
	}
}

// MarshalJSONTo encodes e as a JSON object mapping each field path to its
// slice of error messages, preserving field order.
func (e Errors) MarshalJSONTo(enc *jsontext.Encoder) error {
	if err := enc.WriteToken(jsontext.BeginObject); err != nil {
		return err
	}
	for _, field := range e {
		if err := enc.WriteToken(jsontext.String(field.Field)); err != nil {
			return err
		}
		if err := json.MarshalEncode(enc, field.Messages); err != nil {
			return err
		}
	}

	return enc.WriteToken(jsontext.EndObject)
}

// Input holds the parsed request data, uploaded files, target struct type, and
// binding mismatches checked by a [Validator].
type Input struct {
	// Data holds the merged query and body parameters.
	Data map[string]any
	// Files holds uploaded files keyed by JSON Pointer (RFC 6901), such as
	// "/attachment" or "/items/0/file".
	Files map[jsontext.Pointer][]File
	// Type is the struct type the input binds to. When non-nil, every rule key
	// must refer to a field of Type. When nil, any rule key is accepted.
	Type reflect.Type
	// Invalid holds fields whose raw values could not bind to Type (such as
	// non-numeric text for an int field), keyed by JSON Pointer and mapped to
	// the [Failure] to report. Rules are skipped for fields present in Invalid.
	Invalid map[jsontext.Pointer]Failure
	// NumberText holds original JSON number tokens keyed by JSON Pointer when
	// Data's numeric values lose their spelling or precision.
	NumberText map[jsontext.Pointer]string
}

// Validator checks an [Input] against a set of rules, custom messages, and
// field labels.
//
// When Rules is nil and Input.Type implements Rules() Rules, Validator uses
// the struct's Rules, Labels, and Messages methods automatically. Labels and
// Messages set directly on Validator override those defined on Input.Type.
type Validator struct {
	Rules    Rules
	Messages Messages
	Labels   Labels
}

// Validate checks in against v's rules and returns any failing fields as
// [Errors], ordered to match the struct fields in in.Type. If a rule returns
// an error that is not a [*Failure], Validate stops and returns that error.
//
// Nested structs inside in.Type that define their own Rules method (such as an
// Address field or an OrderItem slice element) are validated automatically,
// with their own Labels and Messages applied. Inside a nested struct's Rules,
// keys and [Field.Other] paths are relative to that nested struct. Pointer
// fields to nested structs are validated only when the input includes them.
//
// Validate panics if a rule key does not match any field of in.Type, or if a
// struct defines a Rules, Labels, or Messages method with a wrong map return
// type.
func (v Validator) Validate(ctx context.Context, in Input) (Errors, error) {
	run := newRun(in)
	own := v.Rules
	if in.Type != nil {
		form := reflect.New(in.Type).Interface()
		if form, ok := form.(interface{ Rules() Rules }); ok && own == nil {
			own = form.Rules()
		}
		if form, ok := form.(interface{ Labels() Labels }); ok {
			maps.Copy(run.labels, form.Labels())
		}
		if form, ok := form.(interface{ Messages() Messages }); ok {
			maps.Copy(run.messages, form.Messages())
		}
	}
	for pattern, rules := range own {
		run.rules[pattern] = []group{{rules: rules}}
	}
	if in.Type != nil {
		run.gather(in.Type, "", nil, false, map[reflect.Type]int{})
	}
	maps.Copy(run.labels, v.Labels)
	maps.Copy(run.messages, v.Messages)

	failed := run.mismatches(in)

	for _, pattern := range slices.Sorted(maps.Keys(run.rules)) {
		place, ok := walk(in.Type, pattern)
		if !ok {
			panic(fmt.Sprintf("validation: the rules name %q, which isn't a field of %s: rule keys are the fields' json names", pattern, in.Type))
		}

		for _, found := range expand(run.data, pattern) {
			if _, invalid := in.Invalid[found.pointer]; invalid || run.leftOut(found.segments, place.sometimes) {
				continue
			}

			field := Field{
				Path:     found.path,
				Value:    found.value,
				Present:  found.present,
				segments: found.segments,
				pointer:  found.pointer,
				pattern:  pattern,
				stars:    found.stars,
				typ:      place.typ,
				run:      run,
			}
			messages, err := run.check(ctx, field, run.rules[pattern])
			if err != nil {
				return nil, err
			}
			for _, message := range messages {
				// A field shows each message once, as in Laravel, even when
				// two rules or two keys give it the same one.
				if !slices.Contains(failed[found.pointer], message) {
					failed[found.pointer] = append(failed[found.pointer], message)
				}
			}
		}
	}

	return run.ordered(failed), nil
}

// Mismatches returns [Errors] for every entry in in.Invalid, ordered to match
// the struct fields in in.Type, without running any validation rules.
func (in Input) Mismatches() Errors {
	run := newRun(in)

	return run.ordered(run.mismatches(in))
}

// newRun returns a run over in with no rules yet.
func newRun(in Input) *run {
	return &run{
		rules:    map[string][]group{},
		labels:   Labels{},
		messages: Messages{},
		data:     withFiles(in),
		root:     in.Type,
		counts:   map[repeatKey]map[string]int{},
		numbers:  in.NumberText,
	}
}

// mismatches returns the message of each value in in.Invalid, by pointer.
func (r *run) mismatches(in Input) map[jsontext.Pointer][]string {
	failed := map[jsontext.Pointer][]string{}
	for ptr, failure := range in.Invalid {
		failed[ptr] = []string{r.message(r.field(ptr), &failure)}
	}

	return failed
}

type repeatKey struct {
	base    jsontext.Pointer
	pattern string
}

// run is one call to Validate.
type run struct {
	// rules are every rule the call runs, by pattern: the form's own, and
	// those of the structs inside it.
	rules       map[string][]group
	labels      Labels
	messages    Messages
	labelKeys   []string
	messageKeys []string
	data        map[string]any
	root        reflect.Type
	// counts holds each pattern's values, counted the first time a rule
	// asks whether one is repeated.
	counts  map[repeatKey]map[string]int
	numbers map[jsontext.Pointer]string
}

func (r *run) sortedMessageKeys() []string {
	if r.messageKeys == nil && len(r.messages) > 0 {
		r.messageKeys = slices.Sorted(maps.Keys(r.messages))
	}

	return r.messageKeys
}

func (r *run) sortedLabelKeys() []string {
	if r.labelKeys == nil && len(r.labels) > 0 {
		r.labelKeys = slices.Sorted(maps.Keys(r.labels))
	}

	return r.labelKeys
}

// field returns the field at ptr in the input.
func (r *run) field(ptr jsontext.Pointer) Field {
	segments := segmentsOf(ptr)
	place, _ := walkSegments(r.root, segments)
	value, present := lookupSegments(r.data, segments)
	path := strings.Join(segments, ".")

	return Field{
		Path:     path,
		Value:    value,
		Present:  present,
		segments: segments,
		pointer:  ptr,
		pattern:  path,
		stars:    place.stars,
		typ:      place.typ,
		run:      r,
	}
}

// leftOut reports whether the input leaves out a [Sometimes] that holds
// the field at segments, sometimes being the number of segments that lead to
// each.
func (r *run) leftOut(segments []string, sometimes []int) bool {
	for _, depth := range sometimes {
		if _, present := lookupSegments(r.data, segments[:depth]); !present {
			return true
		}
	}

	return false
}

// absent reports whether the input leaves out, or sends null for, a
// pointer to a struct that holds the field at segments, optional being the
// number of segments that lead to each.
func (r *run) absent(segments []string, optional []int) bool {
	for _, depth := range optional {
		if value, _ := lookupSegments(r.data, segments[:depth]); value == nil {
			return true
		}
	}

	return false
}

func (r *run) check(ctx context.Context, field Field, groups []group) ([]string, error) {
	bail := slices.ContainsFunc(groups, func(g group) bool { return slices.ContainsFunc(g.rules, isBail) })

	var messages []string
	for _, g := range groups {
		if r.absent(field.pathSegments(), g.optional) {
			continue
		}
		field.scope = g.scope

		for _, rule := range g.rules {
			if isBail(rule) {
				continue
			}

			implicit := isImplicit(rule)
			if !implicit && isBlank(field.Value) {
				continue
			}

			err := rule.Validate(ctx, field)
			if err == nil {
				continue
			}
			var failure *Failure
			if !errors.As(err, &failure) {
				return nil, fmt.Errorf("validation: %s: %w", field.Path, err)
			}

			messages = append(messages, r.message(field, failure))
			if bail || implicit {
				return messages, nil
			}
		}
	}

	return messages, nil
}

func isImplicit(rule Rule) bool {
	implicit, ok := rule.(interface{ Implicit() bool })

	return ok && implicit.Implicit()
}

func isBail(rule Rule) bool {
	bail, ok := rule.(interface{ Bail() bool })

	return ok && bail.Bail()
}

func isBlank(value any) bool {
	text, ok := value.(string)

	return value == nil || ok && strings.TrimSpace(text) == ""
}

// withFiles returns the input with each upload at its path, so rules see
// files as they see other values.
func withFiles(in Input) map[string]any {
	if len(in.Files) == 0 {
		if in.Data == nil {
			return map[string]any{}
		}
		return in.Data
	}

	data := dot.Clone(in.Data)
	for _, ptr := range slices.Sorted(maps.Keys(in.Files)) {
		files := in.Files[ptr]
		if len(files) == 0 {
			continue
		}
		segments := segmentsOf(ptr)
		place, _ := walkSegments(in.Type, segments)
		var value any = files[0]
		if len(files) > 1 || kindOfType(place.typ) == List {
			list := make([]any, len(files))
			for i, file := range files {
				list[i] = file
			}
			value = list
		}
		data = setAt(data, segments, value).(map[string]any)
	}

	return data
}

// setAt stores value at segments in node without discarding sibling fields or
// elements of existing slices. When a slice receives an out-of-bounds or
// non-numeric key, it becomes a map carrying its existing indexed items.
func setAt(node any, segments []string, value any) any {
	if len(segments) == 0 {
		return value
	}

	key, rest := segments[0], segments[1:]
	if list, ok := node.([]any); ok {
		if index, err := strconv.Atoi(key); err == nil && index >= 0 && index < len(list) && strconv.Itoa(index) == key {
			list[index] = setAt(list[index], rest, value)
			return list
		}
		fields := make(map[string]any, len(list)+1)
		for i, item := range list {
			fields[strconv.Itoa(i)] = item
		}
		fields[key] = setAt(nil, rest, value)
		return fields
	}

	fields, ok := node.(map[string]any)
	if !ok {
		fields = map[string]any{}
	}
	fields[key] = setAt(fields[key], rest, value)

	return fields
}

func (r *run) ordered(failed map[jsontext.Pointer][]string) Errors {
	keys := make(map[jsontext.Pointer][]part, len(failed))
	for ptr := range failed {
		place, _ := walkSegments(r.root, segmentsOf(ptr))
		keys[ptr] = place.key
	}

	ptrs := slices.SortedFunc(maps.Keys(failed), func(a, b jsontext.Pointer) int {
		return cmp.Or(compareKeys(keys[a], keys[b]), strings.Compare(string(a), string(b)))
	})

	fields := make(Errors, 0, len(ptrs))
	index := make(map[string]int, len(ptrs))
	for _, ptr := range ptrs {
		path := strings.Join(segmentsOf(ptr), ".")
		at, exists := index[path]
		if !exists {
			index[path] = len(fields)
			fields = append(fields, FieldError{Field: path, Messages: slices.Clone(failed[ptr])})
			continue
		}
		for _, message := range failed[ptr] {
			if !slices.Contains(fields[at].Messages, message) {
				fields[at].Messages = append(fields[at].Messages, message)
			}
		}
	}

	return fields
}
