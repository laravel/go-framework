// Package bladert is the runtime of compiled Blade views: the functions
// they call, and the components, directives, and names that the
// application registers.
package bladert

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strings"

	"go.laravel.com/internal/bladec"
	"go.laravel.com/internal/bladeval"
	"go.laravel.com/view"
)

// A Registry is what an application and its packages register for Blade.
type Registry struct {
	components   map[string]*ClassComponent
	directives   map[string]bladec.Directive
	ifs          map[string]reflect.Value
	stringables  map[reflect.Type]reflect.Value
	precompilers []func(string) string
	exposed      map[string]map[string]any
	injects      map[string]func(ctx context.Context) any
	problems     []error
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{
		components:  map[string]*ClassComponent{},
		directives:  map[string]bladec.Directive{},
		ifs:         map[string]reflect.Value{},
		stringables: map[reflect.Type]reflect.Value{},
		exposed:     map[string]map[string]any{},
		injects:     map[string]func(ctx context.Context) any{},
	}
}

// Err returns the problems that registering found.
func (r *Registry) Err() error {
	return errors.Join(r.problems...)
}

func (r *Registry) problem(format string, args ...any) {
	r.problems = append(r.problems, fmt.Errorf("blade: "+format, args...))
}

// A ClassComponent is a Go struct that renders a component's tag.
type ClassComponent struct {
	name     string
	typ      reflect.Type
	view     string
	template string
	props    []prop
}

// A prop is a field of a class component that an attribute sets.
type prop struct {
	name     string
	field    int
	required bool
}

var componentType = reflect.TypeFor[view.Component]()

// AddComponent registers the struct type t as the class component name.
func (r *Registry) AddComponent(name string, t reflect.Type) {
	if t.Kind() != reflect.Struct {
		r.problem("the component %s must be a struct, not %s", name, t)
		return
	}
	if !embeds(t) {
		r.problem("the component %s's struct %s must embed view.Component", name, t)
		return
	}
	component := &ClassComponent{name: name, typ: t, view: "components." + name}
	zero := reflect.New(t).Interface()
	if v, ok := zero.(interface{ View() string }); ok {
		component.view = v.View()
	}
	if v, ok := zero.(interface{ Template() string }); ok {
		component.template = v.Template()
		component.view = "__blade.components." + name
	}
	for i := range t.NumField() {
		field := t.Field(i)
		if !field.IsExported() || field.Anonymous || field.Type == reflect.TypeFor[view.Slot]() {
			continue
		}
		tag, _ := field.Tag.Lookup("prop")
		if tag == "-" {
			continue
		}
		p := prop{name: kebab(field.Name), field: i}
		tagName, options, _ := strings.Cut(tag, ",")
		if tagName != "" {
			p.name = tagName
		}
		p.required = options == "required"
		component.props = append(component.props, p)
	}
	r.components[name] = component
}

func embeds(t reflect.Type) bool {
	for i := range t.NumField() {
		if f := t.Field(i); f.Anonymous && f.Type == componentType {
			return true
		}
	}

	return false
}

func kebab(name string) string {
	return strings.ToLower(strings.Join(bladeval.SplitWords(name), "-"))
}

// AddDirective registers a custom directive.
func (r *Registry) AddDirective(name string, compile bladec.Directive) {
	r.directives[name] = compile
}

// AddIf registers a custom if directive, a function returning a bool,
// whose first parameter may be the render's context.
func (r *Registry) AddIf(name string, fn any) {
	v := reflect.ValueOf(fn)
	if v.Kind() != reflect.Func || v.Type().NumOut() == 0 || v.Type().Out(0).Kind() != reflect.Bool {
		r.problem("the if directive %s must be a function returning a bool", name)
		return
	}
	r.ifs[name] = v
}

// AddStringable registers how echoes display a type, as a function of one
// parameter returning a string.
func (r *Registry) AddStringable(fn any) {
	v := reflect.ValueOf(fn)
	if v.Kind() != reflect.Func || v.Type().NumIn() != 1 || v.Type().NumOut() != 1 || v.Type().Out(0).Kind() != reflect.String {
		r.problem("Stringable takes a function of one value that returns a string, not %T", fn)
		return
	}
	r.stringables[v.Type().In(0)] = v
}

// AddPrecompiler registers a function that changes every Blade view's
// source before it compiles.
func (r *Registry) AddPrecompiler(fn func(string) string) {
	r.precompilers = append(r.precompilers, fn)
}

// AddExposed registers values and functions that every view reads as
// Name.Member.
func (r *Registry) AddExposed(name string, members map[string]any) {
	r.exposed[name] = maps.Clone(members)
}

// AddInject registers a value that @inject gives views.
func (r *Registry) AddInject(name string, resolve func(ctx context.Context) any) {
	r.injects[name] = resolve
}

// Precompile runs the precompilers over a view's source.
func (r *Registry) Precompile(src string) string {
	for _, fn := range r.precompilers {
		src = fn(src)
	}

	return src
}

// Templates returns the views of the class components that write their
// templates inline, by view name.
func (r *Registry) Templates() map[string]string {
	templates := map[string]string{}
	for _, component := range r.components {
		if component.template != "" {
			templates[component.view] = component.template
		}
	}

	return templates
}

// Options returns the options that compile a view named name.
func (r *Registry) Options(name string, viewExists, funcExists func(string) bool) bladec.Options {
	return bladec.Options{
		Name: name,
		Func: funcExists,
		View: viewExists,
		Component: func(tag string) (bladec.Component, bool) {
			component, ok := r.components[tag]
			if !ok {
				return bladec.Component{}, false
			}
			var required []string
			for _, p := range component.props {
				if p.required {
					required = append(required, p.name)
				}
			}

			return bladec.Component{View: component.view, Class: true, Required: required}, true
		},
		Directive: func(name string) (bladec.Directive, bool) {
			d, ok := r.directives[name]
			return d, ok
		},
		If: func(name string) bool {
			_, ok := r.ifs[name]
			return ok
		},
		Exposed: func(class, member string) (bool, bool) {
			members, ok := r.exposed[class]
			_, has := members[member]

			return ok, has
		},
	}
}
