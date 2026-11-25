// Package validation checks a request's input against rules before a
// handler uses it.
//
// A form describes its input as a struct, as it would for the request's Bind
// method, and its rules with a Rules method. The keys are the fields' json
// names, and a * matches every item of a list:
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
// The handler validates and binds the input in one step:
//
//	var form StorePost
//	if err := r.Validate(&form); err != nil {
//		return web.Fail(err)
//	}
//
// The rules themselves are in the rule package.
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
	"strings"

	"go.laravel.com/internal/dot"
)

// A Rule checks one field. It returns nil when the field passes, a
// [Failure] when it doesn't, and any other error when it can't tell, such as
// when a query fails. That error stops validation and becomes the request's
// error.
//
// A rule doesn't run on a field that is missing, null, or blank, unless it
// has an Implicit method that returns true, as rule.Required does. A field
// whose implicit rule fails is not checked further.
type Rule interface {
	Validate(ctx context.Context, field Field) error
}

// Rules map each field's dot path, such as author.name or items.*.sku, to
// its rules. The rules run in order.
type Rules map[string][]Rule

// Messages replace the default messages. A key is a field's path and a
// rule's name, such as title.required or items.*.sku.distinct, or a rule's
// name alone, which applies to every field.
type Messages map[string]string

// Labels name fields in messages, in place of their paths. A key may use *
// as Rules do.
type Labels map[string]string

// A File is an uploaded file, as the file rules see it.
type File interface {
	// Name is the name the client gave the file.
	Name() string
	// Size is the file's length in bytes.
	Size() int64
	// ContentType is the type worked out from the file's bytes.
	ContentType() string
	// Extension is the extension that fits the file's bytes, without a dot.
	Extension() string
	// Open opens the file for reading, for a rule that reads it.
	Open() (io.ReadCloser, error)
}

// A Failure reports that a field doesn't pass a rule.
type Failure struct {
	// Rule names the rule, such as max. It finds the rule's default message
	// and the [Messages] that replace it.
	Rule string
	// Message is the message, with placeholders such as :attribute. Empty
	// means the rule's default message.
	Message string
	// Replace holds the values of the message's other placeholders, such as
	// "max": "255" for :max.
	Replace map[string]string
}

func (f *Failure) Error() string {
	return cmp.Or(f.Message, "the "+f.Rule+" rule failed")
}

// A FieldError holds the messages of a field that failed.
type FieldError struct {
	Field    string
	Messages []string
}

// Errors are the fields that failed, in the order the struct declares them.
// As JSON, they are an object that maps each field's path to its messages,
// in the same order.
type Errors []FieldError

// Messages returns the messages of the field at path, or nil when it passed.
func (e Errors) Messages(path string) []string {
	for _, field := range e {
		if field.Field == path {
			return field.Messages
		}
	}

	return nil
}

// Add adds a message to the field at path, after any messages it has, such
// as for a handler that collects the problems it finds:
//
//	var invalid validation.Errors
//	invalid.Add("items.0.quantity", "Only 3 are left in stock.")
//
// A field that has no messages yet goes at the end.
func (e *Errors) Add(path, message string) {
	for i := range *e {
		if (*e)[i].Field == path {
			(*e)[i].Messages = append((*e)[i].Messages, message)
			return
		}
	}

	*e = append(*e, FieldError{Field: path, Messages: []string{message}})
}

// All returns each field's path and messages, in order.
func (e Errors) All() iter.Seq2[string, []string] {
	return func(yield func(string, []string) bool) {
		for _, field := range e {
			if !yield(field.Field, field.Messages) {
				return
			}
		}
	}
}

// MarshalJSONTo writes the errors as one JSON object.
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

// Input is what a [Validator] checks.
type Input struct {
	// Data is the request's input: the query and the body, merged.
	Data map[string]any
	// Files are the request's uploads, by dot path.
	Files map[string][]File
	// Type is the struct the input binds to. Every rule's key must name one
	// of its fields. Nil allows any key.
	Type reflect.Type
	// Invalid holds the fields whose values don't fit Type, by path, with
	// the rule each fails, such as integer for text in an int field. Their
	// rules don't run.
	Invalid map[string]Failure
}

// A Validator checks input against rules.
//
// A Validator without Rules uses the Rules method of the input's Type, and
// the Type's Labels and Messages methods name its fields and replace its
// messages, as Request.Validate in package web does for a form. Labels and Messages
// set on the Validator replace the Type's.
type Validator struct {
	Rules    Rules
	Messages Messages
	Labels   Labels
}

// Validate returns the fields of in that fail their rules, in the order of
// the struct's fields, with their messages. It returns an error when a rule
// returns one that isn't a [Failure].
//
// Each struct inside in.Type that has a Rules method of its own, such as an
// Address for a shipping field or an OrderItem for each item of a list,
// checks its fields with those rules too, and its Labels and Messages
// methods apply to them. Its rules name its fields, and [Field.Other] reads
// fields of the same struct. A struct behind a pointer is checked only when
// the input sends it.
//
// Validate panics when a rule's key names no field of in.Type, such as a
// misspelled field, because the rules can never pass as written.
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
			if _, invalid := in.Invalid[found.path]; invalid || run.leftOut(found.path, place.sometimes) {
				continue
			}

			field := Field{Path: found.path, Value: found.value, Present: found.present, pattern: pattern, stars: found.stars, typ: place.typ, run: run}
			messages, err := run.check(ctx, field, run.rules[pattern])
			if err != nil {
				return nil, err
			}
			for _, message := range messages {
				// A field shows each message once, as in Laravel, even when
				// two rules or two keys give it the same one.
				if !slices.Contains(failed[found.path], message) {
					failed[found.path] = append(failed[found.path], message)
				}
			}
		}
	}

	return run.ordered(failed), nil
}

// Mismatches returns the fields of in whose values don't fit in.Type, as
// in.Invalid holds them, in the order of the struct's fields, with their
// messages. It runs no rules, as the request's Bind method does.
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
		counts:   map[string]map[string]int{},
	}
}

// mismatches returns the message of each value in in.Invalid, by path.
func (r *run) mismatches(in Input) map[string][]string {
	failed := map[string][]string{}
	for path, failure := range in.Invalid {
		failed[path] = []string{r.message(r.field(path), &failure)}
	}

	return failed
}

// run is one call to Validate.
type run struct {
	// rules are every rule the call runs, by pattern: the form's own, and
	// those of the structs inside it.
	rules    map[string][]group
	labels   Labels
	messages Messages
	data     map[string]any
	root     reflect.Type
	// counts holds each pattern's values, counted the first time a rule
	// asks whether one is repeated.
	counts map[string]map[string]int
}

// field returns the field at a path of the input.
func (r *run) field(path string) Field {
	place, _ := walk(r.root, path)
	value, present := lookup(r.data, path)

	return Field{Path: path, Value: value, Present: present, pattern: path, stars: place.stars, typ: place.typ, run: r}
}

// leftOut reports whether the input leaves out a [Sometimes] that holds
// the field at path, sometimes being the number of segments that lead to
// each.
func (r *run) leftOut(path string, sometimes []int) bool {
	segments := strings.Split(path, ".")
	for _, depth := range sometimes {
		if _, present := lookup(r.data, strings.Join(segments[:depth], ".")); !present {
			return true
		}
	}

	return false
}

// absent reports whether the input leaves out, or sends null for, a
// pointer to a struct that holds the field at path, optional being the
// number of segments that lead to each.
func (r *run) absent(path string, optional []int) bool {
	segments := strings.Split(path, ".")
	for _, depth := range optional {
		if value, _ := lookup(r.data, strings.Join(segments[:depth], ".")); value == nil {
			return true
		}
	}

	return false
}

func (r *run) check(ctx context.Context, field Field, groups []group) ([]string, error) {
	bail := slices.ContainsFunc(groups, func(g group) bool { return slices.ContainsFunc(g.rules, isBail) })

	var messages []string
	for _, g := range groups {
		if r.absent(field.Path, g.optional) {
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
	for path, files := range in.Files {
		place, _ := walk(in.Type, path)
		if len(files) > 1 || kindOfType(place.typ) == List {
			list := make([]any, len(files))
			for i, file := range files {
				list[i] = file
			}
			dot.Set(data, path, list)
		} else if len(files) == 1 {
			dot.Set(data, path, files[0])
		}
	}

	return data
}

func (r *run) ordered(failed map[string][]string) Errors {
	keys := make(map[string][]part, len(failed))
	for path := range failed {
		place, _ := walk(r.root, path)
		keys[path] = place.key
	}

	paths := slices.SortedFunc(maps.Keys(failed), func(a, b string) int {
		return cmp.Or(compareKeys(keys[a], keys[b]), strings.Compare(a, b))
	})

	fields := make(Errors, len(paths))
	for i, path := range paths {
		fields[i] = FieldError{Field: path, Messages: failed[path]}
	}

	return fields
}
