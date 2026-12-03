package validation

import (
	"fmt"
	"reflect"
	"strings"
	"sync"

	"go.laravel.com/internal/dot"
)

// A schemaIssue is one reason a struct schema cannot be validated. resolver is
// non-nil when a [RuleResolver] may make the schema acceptable; otherwise the
// issue always panics.
type schemaIssue struct {
	resolver reflect.Type
	message  string
}

// schemaPlan is the validation-relevant shape of a struct type. It is built
// once per type and set of schema flags, so each request replays the recorded
// issues instead of walking the whole type graph again.
type schemaPlan struct {
	issues []schemaIssue
}

type schemaKey struct {
	typ            reflect.Type
	skipOwnRules   bool
	allowSometimes bool
	nested         bool
}

var schemaPlans sync.Map // map[schemaKey]*schemaPlan

func schemaPlanFor(t reflect.Type, skipOwnRules, allowSometimes, nested bool) *schemaPlan {
	key := schemaKey{typ: t, skipOwnRules: skipOwnRules, allowSometimes: allowSometimes, nested: nested}
	if plan, ok := schemaPlans.Load(key); ok {
		return plan.(*schemaPlan)
	}

	builder := &schemaBuilder{seen: map[reflect.Type]bool{}}
	builder.walk(t, skipOwnRules, allowSometimes, nested)
	plan := &schemaPlan{issues: builder.issues}
	actual, _ := schemaPlans.LoadOrStore(key, plan)

	return actual.(*schemaPlan)
}

// check panics with the first issue that resolver cannot satisfy, preserving
// the order in which the schema was originally checked.
func (p *schemaPlan) check(resolver RuleResolver) {
	for _, issue := range p.issues {
		if issue.resolver != nil && resolver != nil && resolver.SupportsRules(issue.resolver) {
			continue
		}
		panic(issue.message)
	}
}

type schemaBuilder struct {
	issues []schemaIssue
	seen   map[reflect.Type]bool
}

func (b *schemaBuilder) add(resolver reflect.Type, message string) {
	b.issues = append(b.issues, schemaIssue{resolver: resolver, message: message})
}

// walk mirrors the validator's schema checks but records each would-be panic
// instead of raising it, so the resulting plan can be replayed cheaply.
func (b *schemaBuilder) walk(t reflect.Type, skipOwnRules bool, allowSometimes bool, nested bool) {
	if t == nil {
		return
	}
	if dot.Sometimes(t) {
		if !allowSometimes {
			b.add(nil, fmt.Sprintf("validation: %s can only be used as a direct struct field", t))
			return
		}
		b.walk(t.Field(0).Type, false, false, true)
		return
	}
	if t.Kind() == reflect.Pointer {
		b.walk(t.Elem(), skipOwnRules, false, nested)
		return
	}

	switch t.Kind() {
	case reflect.Slice, reflect.Array:
		b.walk(t.Elem(), false, false, true)
	case reflect.Map:
		if t.Key().Kind() == reflect.String {
			b.walk(t.Elem(), false, false, true)
		}
	case reflect.Struct:
		if nested && !isPlainStruct(t) {
			if structOrEmbedHasMethod(t, "Rules", map[reflect.Type]bool{}) {
				b.add(nil, fmt.Sprintf("validation: nested struct %s implements encoding.TextUnmarshaler and defines Rules; TextUnmarshaler types bind as scalar text, so validate the enclosing field instead", t))
			}
			return
		}
		if !skipOwnRules {
			b.checkMethods(t)
		}
		if b.seen[t] {
			return
		}
		b.seen[t] = true

		if dup, ok := dot.DuplicateName(t); ok {
			b.add(nil, fmt.Sprintf("validation: struct %s has multiple fields with JSON name %q; rename one or tag it json:\"-\"", t, dup))
		}

		b.checkAnonymousEmbeds(t)
		for _, ef := range directEmbeds(t) {
			b.walk(ef.Type, false, false, true)
		}
		for _, field := range dot.Fields(t) {
			if strings.Contains(field.Name, ".") || field.Name == "*" {
				b.add(nil, fmt.Sprintf("validation: JSON name %q in %s.%s contains validation path syntax; use a JSON name without dots or a literal *", field.Name, t, field.Name))
			}
			b.walk(field.Type, false, true, true)
		}
	}
}

// checkMethods records an issue when struct t defines a Rules method that
// Validate cannot call and the resolver cannot supply rules for.
func (b *schemaBuilder) checkMethods(t reflect.Type) {
	ptrType := reflect.PointerTo(t)
	method, ok := ptrType.MethodByName("Rules")
	if !ok {
		return
	}
	if !definesOwnMethod(t, "Rules") {
		// Promoted methods from exported embedded structs are checked on the
		// embedded struct itself.
		if embeddedHasMethod(t, "Rules", map[reflect.Type]bool{}) {
			return
		}
	}
	if ptrType.Implements(rulesType) {
		return
	}
	if method.Type.NumIn() == 1 && method.Type.NumOut() == 1 {
		out := method.Type.Out(0)
		b.add(ptrType, fmt.Sprintf("validation: the Rules method of %s returns %s, so Laravel would ignore it: declare it as func (*%s) Rules() validation.Rules", t, out, t))
		return
	}

	b.add(ptrType, fmt.Sprintf("validation: the Rules method of %s has signature %s, which cannot be called here: declare it as func (*%s) Rules() validation.Rules or validate through web.Request when using Rules(*web.Request) (validation.Rules, error)", t, method.Type, t))
}

// checkAnonymousEmbeds records issues for anonymous embedded fields whose
// Rules method Validate would otherwise skip.
func (b *schemaBuilder) checkAnonymousEmbeds(t reflect.Type) {
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.Anonymous {
			continue
		}
		et := f.Type
		if et.Kind() == reflect.Pointer {
			et = et.Elem()
		}

		if !f.IsExported() {
			switch {
			case et.Kind() == reflect.Struct && structOrEmbedHasMethod(et, "Rules", map[reflect.Type]bool{}):
				b.add(nil, fmt.Sprintf("validation: unexported embedded struct %s on %s defines Rules, which Laravel cannot invoke; export %s or call it from %s's own Rules method", et, t, et, t))
			case f.Type.Kind() == reflect.Interface:
				if _, ok := f.Type.MethodByName("Rules"); ok {
					b.add(nil, fmt.Sprintf("validation: unexported embedded interface %s on %s defines Rules, which Laravel cannot invoke; export %s or define Rules on %s", f.Type, t, f.Type, t))
				}
			case et.Kind() != reflect.Struct && typeHasMethod(et, "Rules"):
				b.add(nil, fmt.Sprintf("validation: unexported embedded type %s on %s defines Rules, which Laravel cannot invoke; define Rules on %s instead", et, t, t))
			}
			continue
		}

		if f.Type.Kind() == reflect.Interface {
			b.checkInterfaceRules(f.Type)
			continue
		}

		tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if et.Kind() == reflect.Struct {
			if tag == "-" && structOrEmbedHasMethod(et, "Rules", map[reflect.Type]bool{}) {
				b.add(nil, fmt.Sprintf("validation: embedded struct %s on %s is tagged json:\"-\" and defines Rules, so Laravel would ignore its rules; remove the json:\"-\" tag or define Rules on %s", et, t, t))
			}
			continue
		}
		if typeHasMethod(et, "Rules") {
			b.add(nil, fmt.Sprintf("validation: embedded non-struct type %s on %s defines Rules, which Laravel cannot invoke; embed a struct or define Rules on %s", et, t, t))
		}
	}
}

func (b *schemaBuilder) checkInterfaceRules(iface reflect.Type) {
	method, ok := iface.MethodByName("Rules")
	if !ok {
		return
	}
	if iface.Implements(rulesType) {
		return
	}
	if method.Type.NumIn() == 0 && method.Type.NumOut() == 1 {
		out := method.Type.Out(0)
		b.add(iface, fmt.Sprintf("validation: the Rules method of %s returns %s, so Laravel would ignore it: declare it as Rules() validation.Rules", iface, out))
		return
	}

	b.add(iface, fmt.Sprintf("validation: the Rules method of %s has signature %s, which cannot be called here: declare it as Rules() validation.Rules or validate through web.Request when using Rules(*web.Request) (validation.Rules, error)", iface, method.Type))
}
