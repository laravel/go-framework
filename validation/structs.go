package validation

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"go.laravel.com/internal/dot"
)

// A group is the rules that one struct's Rules method gives a pattern.
type group struct {
	// scope is the pattern of the struct whose rules these are, such as
	// items.*, or "" for the form's own.
	scope string
	// optional holds the number of segments that lead to each pointer to
	// a struct on the way to scope, so the rules don't run when the input
	// leaves one out or sends null.
	optional []int
	rules    []Rule
}

var rulesType = reflect.TypeFor[interface{ Rules() Rules }]()

// gather adds the rules of the structs inside t, which input fills at
// prefix, to the run. The form at the top keeps its own rules, labels, and
// messages, which Validate adds, so only the structs below it are gathered.
// seen counts the structs on the way to prefix.
func (r *run) gather(t reflect.Type, prefix string, optional []int, embedded bool, seen map[reflect.Type]int) {
	depth := 0
	if prefix != "" {
		depth = strings.Count(prefix, ".") + 1
	}
	for {
		if t.Kind() == reflect.Pointer {
			t = t.Elem()
			if prefix != "" && !embedded && t.Kind() == reflect.Struct {
				optional = append(slices.Clip(optional), depth)
			}
			continue
		}
		if dot.Sometimes(t) {
			t = t.Field(0).Type
			continue
		}
		break
	}

	switch t.Kind() {
	case reflect.Slice, reflect.Array:
		r.gather(t.Elem(), join(prefix, "*"), optional, false, seen)
	case reflect.Map:
		if t.Key().Kind() == reflect.String {
			r.gather(t.Elem(), join(prefix, "*"), optional, false, seen)
		}
	case reflect.Struct:
		// A struct inside itself, as a tree's node holds its children, is
		// followed only as deep as the input sends it.
		if seen[t] > 0 && (embedded || !r.sends(prefix)) {
			return
		}
		seen[t]++
		defer func() { seen[t]-- }()
		checkMethods(t)

		if prefix != "" && !embedded && reflect.PointerTo(t).Implements(rulesType) {
			r.add(t, prefix, optional)
		}
		for i := range t.NumField() {
			field := t.Field(i)
			if name, ok := dot.Name(field); ok {
				r.gather(field.Type, join(prefix, name), optional, name == "", seen)
			}
		}
	}
}

var (
	labelsType   = reflect.TypeFor[Labels]()
	messagesType = reflect.TypeFor[Messages]()
	rulesOfType  = reflect.TypeFor[Rules]()
)

// checkMethods panics when the struct t has a Rules, Labels, or Messages
// method that returns the wrong kind of map, such as a plain
// map[string]string, because Validate would ignore it without a word.
// Methods that take arguments or return something else, such as a model's
// relationship, are none of Validate's business.
func checkMethods(t reflect.Type) {
	for name, want := range map[string]reflect.Type{"Rules": rulesOfType, "Labels": labelsType, "Messages": messagesType} {
		method, ok := reflect.PointerTo(t).MethodByName(name)
		if !ok || method.Type.NumIn() != 1 || method.Type.NumOut() != 1 {
			continue
		}
		if out := method.Type.Out(0); out.Kind() == reflect.Map && out != want {
			panic(fmt.Sprintf("validation: the %s method of %s returns %s, so Laravel would ignore it: declare it as func (%s) %s() validation.%s", name, t, out, t, name, name))
		}
	}
}

// add adds the rules, labels, and messages of the struct t, which input
// fills at prefix.
func (r *run) add(t reflect.Type, prefix string, optional []int) {
	form := reflect.New(t).Interface()
	rules := form.(interface{ Rules() Rules }).Rules()
	for key, list := range rules {
		if _, ok := walk(t, key); !ok {
			panic(fmt.Sprintf("validation: the rules of %s name %q, which isn't a field of it: rule keys are the fields' json names", t, key))
		}
		pattern := prefix + "." + key
		r.rules[pattern] = append(r.rules[pattern], group{scope: prefix, optional: optional, rules: list})
	}
	if form, ok := form.(interface{ Labels() Labels }); ok {
		for key, label := range form.Labels() {
			if _, exists := r.labels[prefix+"."+key]; !exists {
				r.labels[prefix+"."+key] = label
			}
		}
	}
	if form, ok := form.(interface{ Messages() Messages }); ok {
		messages := form.Messages()
		for key, message := range messages {
			if strings.Contains(key, ".") {
				if _, exists := r.messages[prefix+"."+key]; !exists {
					r.messages[prefix+"."+key] = message
				}
			}
		}
		for key, message := range messages {
			if strings.Contains(key, ".") {
				continue
			}
			// A rule's name alone applies to every field of the struct
			// that a message for the field and rule doesn't replace.
			for field := range rules {
				if _, exists := r.messages[prefix+"."+field+"."+key]; !exists {
					r.messages[prefix+"."+field+"."+key] = message
				}
			}
		}
	}
}

// sends reports whether the input holds a value other than null at the
// fields that pattern names.
func (r *run) sends(pattern string) bool {
	return slices.ContainsFunc(expand(r.data, pattern), func(found match) bool { return found.value != nil })
}
