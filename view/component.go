package view

import (
	"encoding/json/v2"
	"fmt"
	"html/template"
	"regexp"
	"slices"
	"strings"

	"go.laravel.com/internal/bladeval"
)

// Component is what a Blade class component embeds, so its view can read
// the attributes and slots of its tag as Attributes, Slot, and Slots:
//
//	type Alert struct {
//		view.Component
//		Type string `prop:"type"`
//	}
//
// A named slot, such as <x-slot:title>, also sets a field of type [Slot]
// with the slot's name, such as Title.
type Component struct {
	// Attributes are the tag's attributes that aren't the component's props.
	Attributes Attributes
	// Slot is the content between the component's tags.
	Slot Slot
	// Slots are the named slots, by name.
	Slots map[string]Slot
}

// A Slot is a component's content: the default slot between its tags, or
// a named slot such as <x-slot:title>. A view displays it with {{ Slot }}.
type Slot struct {
	html template.HTML
	// Attributes are the attributes of the slot's tag.
	Attributes Attributes
}

// NewSlot returns a slot of rendered HTML.
func NewSlot(html template.HTML, attributes Attributes) Slot {
	return Slot{html: template.HTML(strings.TrimSpace(string(html))), Attributes: attributes}
}

// ToHTML returns the slot's HTML.
func (s Slot) ToHTML() template.HTML {
	return s.html
}

// String returns the slot's HTML.
func (s Slot) String() string {
	return string(s.html)
}

// IsEmpty reports whether the slot has no content.
func (s Slot) IsEmpty() bool {
	return s.html == ""
}

// IsNotEmpty reports whether the slot has content.
func (s Slot) IsNotEmpty() bool {
	return !s.IsEmpty()
}

var htmlComments = regexp.MustCompile(`(?s)<!--.*?-->`)

// HasActualContent reports whether the slot has content other than HTML
// comments.
func (s Slot) HasActualContent() bool {
	return strings.TrimSpace(htmlComments.ReplaceAllString(string(s.html), "")) != ""
}

// Attributes are the HTML attributes of a component's tag, in the order the
// tag wrote them. A view writes them on an element with
// {{ Attributes }}, which escapes each value, writes a true value as the
// attribute's name, and leaves out a false or nil one.
type Attributes struct {
	pairs []bladeval.Pair
}

// NewAttributes returns the attributes in a map, a Blade array, or nil.
func NewAttributes(values any) (Attributes, error) {
	if a, ok := values.(Attributes); ok {
		return a, nil
	}
	pairs, err := bladeval.Pairs(values)
	if err != nil {
		return Attributes{}, err
	}
	var a Attributes
	for _, pair := range pairs {
		a = a.with(bladeval.KeyString(pair.Key), pair.Value)
	}

	return a, nil
}

// Pairs returns the attributes' names and values, in order.
func (a Attributes) Pairs() []bladeval.Pair {
	pairs := slices.Clone(a.pairs)
	for i, p := range pairs {
		pairs[i].Value = bladeval.Unwrap(p.Value)
	}

	return pairs
}

func (a Attributes) index(name string) int {
	return slices.IndexFunc(a.pairs, func(p bladeval.Pair) bool { return p.Key == name })
}

// with returns the attributes with name set to value, keeping its place.
func (a Attributes) with(name string, value any) Attributes {
	pairs := slices.Clone(a.pairs)
	if i := a.index(name); i >= 0 {
		pairs[i].Value = value
	} else {
		pairs = append(pairs, bladeval.Pair{Key: name, Value: value})
	}

	return Attributes{pairs: pairs}
}

// Get returns the attribute's value, or else the fallback, if given.
func (a Attributes) Get(name string, fallback ...any) any {
	if i := a.index(name); i >= 0 {
		return bladeval.Unwrap(a.pairs[i].Value)
	}
	if len(fallback) > 0 {
		return fallback[0]
	}

	return nil
}

// Has reports whether every attribute named is there.
func (a Attributes) Has(names ...string) bool {
	for _, name := range names {
		if a.index(name) < 0 {
			return false
		}
	}

	return len(names) > 0
}

// HasAny reports whether any of the attributes named is there.
func (a Attributes) HasAny(names ...string) bool {
	return slices.ContainsFunc(names, func(name string) bool { return a.index(name) >= 0 })
}

// IsEmpty reports whether there are no attributes.
func (a Attributes) IsEmpty() bool {
	return len(a.pairs) == 0
}

// IsNotEmpty reports whether there are attributes.
func (a Attributes) IsNotEmpty() bool {
	return len(a.pairs) > 0
}

func (a Attributes) filter(keep func(name string) bool) Attributes {
	var pairs []bladeval.Pair
	for _, p := range a.pairs {
		if keep(p.Key.(string)) {
			pairs = append(pairs, p)
		}
	}

	return Attributes{pairs: pairs}
}

// Only returns the attributes named.
func (a Attributes) Only(names ...any) Attributes {
	list := flatNames(names)

	return a.filter(func(name string) bool { return slices.Contains(list, name) })
}

// Except returns the attributes other than those named.
func (a Attributes) Except(names ...any) Attributes {
	list := flatNames(names)

	return a.filter(func(name string) bool { return !slices.Contains(list, name) })
}

// flatNames accepts names given one by one or as a list, as Blade's
// only(['a', 'b']) and only('a') both do.
func flatNames(names []any) []string {
	var list []string
	for _, name := range names {
		pairs, err := bladeval.Pairs(name)
		if s, ok := name.(string); ok || err != nil {
			list = append(list, s)
			continue
		}
		for _, p := range pairs {
			list = append(list, fmt.Sprint(p.Value))
		}
	}

	return list
}

// WhereStartsWith returns the attributes whose names start with prefix.
func (a Attributes) WhereStartsWith(prefix string) Attributes {
	return a.filter(func(name string) bool { return strings.HasPrefix(name, prefix) })
}

// WhereDoesntStartWith returns the attributes whose names don't start
// with prefix.
func (a Attributes) WhereDoesntStartWith(prefix string) Attributes {
	return a.filter(func(name string) bool { return !strings.HasPrefix(name, prefix) })
}

// First returns the first attribute's value, or nil.
func (a Attributes) First() any {
	if len(a.pairs) == 0 {
		return nil
	}

	return bladeval.Unwrap(a.pairs[0].Value)
}

// Prepended is a default that an attribute's given value adds to, as
// [Attributes.Prepends] returns.
type Prepended struct {
	Value any
}

// Prepends returns a default for [Attributes.Merge] that adds to the
// attribute's given value instead of being replaced by it, as Alpine's
// data-controller attributes need.
func (a Attributes) Prepends(value any) Prepended {
	return Prepended{Value: value}
}

// Merge returns the attributes over the defaults: a given class or style
// adds to the default, as does a [Prepended] default, and any other given
// attribute replaces its default.
func (a Attributes) Merge(defaults any) (Attributes, error) {
	pairs, err := bladeval.Pairs(defaults)
	if err != nil {
		return Attributes{}, err
	}
	var merged Attributes
	for _, p := range pairs {
		merged = merged.with(bladeval.KeyString(p.Key), p.Value)
	}
	for _, p := range a.pairs {
		name := p.Key.(string)
		def := merged.Get(name)
		prepended, isPrepended := def.(Prepended)
		switch {
		case isPrepended:
			merged = merged.with(name, joinValues(" ", prepended.Value, p.Value))
		case def != nil && name == "class":
			merged = merged.with(name, joinValues(" ", def, p.Value))
		case def != nil && name == "style":
			merged = merged.with(name, joinValues("; ", strings.TrimSuffix(fmt.Sprint(def), ";"), p.Value))
		default:
			merged = merged.with(name, p.Value)
		}
	}
	for i, p := range merged.pairs {
		if prepended, ok := p.Value.(Prepended); ok {
			merged.pairs[i].Value = prepended.Value
		}
	}

	return merged, nil
}

func joinValues(separator string, values ...any) string {
	var parts []string
	for _, value := range values {
		if s := strings.TrimSpace(fmt.Sprint(value)); s != "" {
			parts = append(parts, s)
		}
	}

	return strings.Join(parts, separator)
}

// Class returns the attributes with the classes merged in before the given
// class, as [Attributes.Merge] does: each class in a list, and each key of
// a map or Blade array whose value is true.
func (a Attributes) Class(classes any) (Attributes, error) {
	list, err := ClassList(classes)
	if err != nil {
		return Attributes{}, err
	}

	defaults, err := bladeval.NewArray("class", list)
	if err != nil {
		return Attributes{}, err
	}

	return a.Merge(defaults)
}

// ClassList returns the classes of a list, or of a map or Blade array
// whose keys are classes that apply when their values are true.
func ClassList(classes any) (string, error) {
	if s, ok := classes.(string); ok {
		return s, nil
	}
	pairs, err := bladeval.Pairs(classes)
	if err != nil {
		return "", err
	}
	var list []string
	for _, p := range pairs {
		if bladeval.IsPositional(p.Key) {
			list = append(list, fmt.Sprint(p.Value))
			continue
		}
		if bladeval.Truthy(p.Value) {
			list = append(list, bladeval.KeyString(p.Key))
		}
	}

	return strings.Join(list, " "), nil
}

// HTMLAttr renders the attributes. Text the view wrote is kept as it is,
// and other values are escaped for their attribute as html/template does.
func (a Attributes) HTMLAttr() template.HTMLAttr {
	var rendered []string
	for _, p := range a.pairs {
		name := p.Key.(string)
		switch value := p.Value.(type) {
		case nil:
		case bool:
			if value {
				rendered = append(rendered, template.HTMLEscapeString(name))
			}
		case bladeval.Literal:
			rendered = append(rendered, template.HTMLEscapeString(name)+`="`+template.HTMLEscapeString(string(value))+`"`)
		default:
			rendered = append(rendered, template.HTMLEscapeString(name)+`="`+template.HTMLEscapeString(attrValue(name, value))+`"`)
		}
	}

	return template.HTMLAttr(strings.Join(rendered, " "))
}

// attrValue returns value as html/template writes it in the attribute
// named name.
func attrValue(name string, value any) string {
	name = strings.TrimPrefix(strings.ToLower(name), "data-")
	switch {
	case strings.HasPrefix(name, "on"):
		js, err := json.Marshal(value)
		if err != nil {
			return "null"
		}

		return string(js)
	case isURLAttr(name):
		url := fmt.Sprint(value)
		if scheme, _, ok := strings.Cut(url, ":"); ok && !strings.Contains(scheme, "/") && !slices.Contains([]string{"http", "https", "mailto"}, strings.ToLower(scheme)) {
			return "#ZgotmplZ"
		}

		return url
	}

	return fmt.Sprint(value)
}

// isURLAttr reports whether html/template treats the attribute as a URL.
func isURLAttr(name string) bool {
	switch name {
	case "action", "archive", "background", "cite", "classid", "codebase", "data", "formaction", "href", "icon", "longdesc", "manifest", "poster", "profile", "usemap", "xmlns":
		return true
	}

	return strings.Contains(name, "src") || strings.Contains(name, "uri") || strings.Contains(name, "url")
}

// String renders the attributes.
func (a Attributes) String() string {
	return string(a.HTMLAttr())
}
