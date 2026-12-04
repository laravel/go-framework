package bladert

import (
	"context"
	"fmt"
	"html/template"
	"reflect"
	"slices"

	"go.laravel.com/internal/bladeval"
	"go.laravel.com/internal/viewrequest"
	"go.laravel.com/view"
)

// A lazySlot is a component's slot, rendered once the component starts,
// so its content can read the component with @aware.
type lazySlot struct {
	define string
	data   any
	attrs  any
}

// A componentCall is a component whose tag is rendering: its data, which
// its slots fill before its view renders.
type componentCall struct {
	state *State
	data  any
}

// Views renders views by name, for the components and includes whose
// names a view only knows when it renders.
type Views interface {
	Has(name string) bool
	Render(ctx context.Context, name string, data any) (template.HTML, error)
}

// A Capture diverts what a view writes into a buffer, so a slot's or a
// push's content becomes a value. Captures nest.
type Capture interface {
	Start()
	End() template.HTML
}

// CloneFuncs returns the functions that need the template set a view
// renders with: render executes one of its defines, defined reports
// whether it has one, and capture collects what the set writes.
func CloneFuncs(ctx context.Context, registry *Registry, views Views, render func(name string, data any) (template.HTML, error), defined func(name string) bool, capture Capture) template.FuncMap {
	current := viewrequest.Current(ctx)
	build := func(name string, attrs, slots any) (any, error) {
		s, err := stateOf(current())
		if err != nil {
			return nil, err
		}

		return buildComponent(current(), s, registry, name, attrs, slots, render)
	}

	return template.FuncMap{
		"bladeComponentStart": func(name string, attrs any) (*componentCall, error) {
			s, err := stateOf(current())
			if err != nil {
				return nil, err
			}
			data, err := startComponent(current(), s, registry, name, attrs)

			return &componentCall{state: s, data: data}, err
		},
		"bladeCapture": func() bool {
			capture.Start()
			return false
		},
		"bladeCaptured": func() template.HTML { return capture.End() },
		"bladeSlotEnd": func(call *componentCall, name string, attrs any) (bool, error) {
			if err := fillSlot(call.data, name, capture.End(), attrs); err != nil {
				call.state.pop()
				return false, err
			}

			return false, nil
		},
		"bladeComponentReady": func(call *componentCall) any {
			return readyComponent(current(), call.state, call.data)
		},
		"bladeDynamicComponent": func(name any, attrs, slots any) (template.HTML, error) {
			tag := display(name)
			viewName, ok := componentView(registry, views, tag)
			if !ok {
				return "", fmt.Errorf("<x-dynamic-component>: there's no component named %s", tag)
			}
			data, err := build(tag, attrs, slots)
			if err != nil || data == nil {
				return "", err
			}
			html, err := views.Render(current(), viewName, data)
			if s, stateErr := stateOf(current()); stateErr == nil {
				s.pop()
			}

			return html, err
		},
		"bladeInclude": func(name any, data any) (template.HTML, error) {
			return views.Render(current(), display(name), data)
		},
		"bladeIncludeIf": func(name any, data any) (template.HTML, error) {
			if !views.Has(display(name)) {
				return "", nil
			}

			return views.Render(current(), display(name), data)
		},
		"bladeDefined": defined,
	}
}

func (s *State) push(data any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.components = append(s.components, data)
}

func (s *State) pop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.components) > 0 {
		s.components = s.components[:len(s.components)-1]
	}
}

// componentView returns the view of a component that a dynamic tag names.
func componentView(registry *Registry, views Views, name string) (string, bool) {
	if component, ok := registry.components[name]; ok {
		return component.view, true
	}
	for _, candidate := range bladeval.ComponentViews(name) {
		if views.Has(candidate) {
			return candidate, true
		}
	}

	return "", false
}

// buildComponent returns the data that a component's view renders with,
// or nil when a class component's ShouldRender is false. It pushes the
// component onto the render's components, which bladeEnd pops.
func buildComponent(ctx context.Context, s *State, registry *Registry, name string, attrs, slots any, render func(string, any) (template.HTML, error)) (any, error) {
	data, err := startComponent(ctx, s, registry, name, attrs)
	if err != nil {
		return nil, err
	}
	pairs, err := bladeval.Pairs(slots)
	if err != nil {
		s.pop()
		return nil, err
	}
	for _, p := range pairs {
		lazy := p.Value.(*lazySlot)
		html, err := render(lazy.define, lazy.data)
		if err != nil {
			s.pop()
			return nil, err
		}
		if err := fillSlot(data, bladeval.KeyString(p.Key), html, lazy.attrs); err != nil {
			s.pop()
			return nil, err
		}
	}

	return readyComponent(ctx, s, data), nil
}

// startComponent returns a component's data, before its slots, and pushes
// it onto the render's components so its slots can read it with @aware.
func startComponent(ctx context.Context, s *State, registry *Registry, name string, attrs any) (any, error) {
	bag, err := view.NewAttributes(attrs)
	if err != nil {
		return nil, fmt.Errorf("<x-%s>: %w", name, err)
	}
	if class, ok := registry.components[name]; ok {
		data, err := class.build(ctx, bag)
		if err != nil {
			return nil, fmt.Errorf("<x-%s>: %w", name, err)
		}
		s.push(data)

		return data, nil
	}
	data := map[string]any{"Attributes": bag, "Slot": view.Slot{}}
	s.push(data)

	return data, nil
}

func fillSlot(data any, name string, html template.HTML, attrs any) error {
	slotAttrs, err := view.NewAttributes(attrs)
	if err != nil {
		return err
	}
	setSlot(data, name, view.NewSlot(html, slotAttrs))

	return nil
}

// readyComponent returns the component's data once its slots are filled,
// or nil, popping it, when a class component's ShouldRender is false.
func readyComponent(ctx context.Context, s *State, data any) any {
	if should, ok := data.(interface{ ShouldRender(context.Context) bool }); ok && !should.ShouldRender(ctx) {
		s.pop()
		return nil
	}

	return data
}

func setSlot(data any, name string, slot view.Slot) {
	if m, ok := data.(map[string]any); ok {
		if name == "slot" {
			name = "Slot"
		}
		m[name] = slot

		return
	}

	v := reflect.ValueOf(data).Elem()
	base := embedded(v)
	if name == "slot" {
		base.Slot = slot

		return
	}
	if base.Slots == nil {
		base.Slots = map[string]view.Slot{}
	}
	base.Slots[name] = slot
	if f := v.FieldByName(name); f.IsValid() && f.Type() == reflect.TypeFor[view.Slot]() && f.CanSet() {
		f.Set(reflect.ValueOf(slot))
	}
}

// embedded returns the view.Component that a class component embeds.
func embedded(v reflect.Value) *view.Component {
	for i := range v.NumField() {
		if f := v.Type().Field(i); f.Anonymous && f.Type == componentType {
			return v.Field(i).Addr().Interface().(*view.Component)
		}
	}

	return nil
}

// build returns a new instance of the component with its props set from
// the tag's attributes, and the other attributes as its Attributes.
func (c *ClassComponent) build(ctx context.Context, bag view.Attributes) (any, error) {
	ptr := reflect.New(c.typ)
	v := ptr.Elem()
	set := map[string]bool{}
	var props []any
	for _, pair := range bag.Pairs() {
		name := pair.Key.(string)
		p, ok := c.prop(name)
		if !ok {
			continue
		}
		field := v.Field(p.field)
		value, err := convert(pair.Value, field.Type())
		if err != nil {
			return nil, fmt.Errorf("the %s attribute %v", name, err)
		}
		field.Set(value)
		set[p.name] = true
		props = append(props, name)
	}
	for _, p := range c.props {
		if p.required && !set[p.name] {
			return nil, fmt.Errorf("the %s attribute is required", p.name)
		}
	}
	embedded(v).Attributes = bag.Except(props...)
	if mount, ok := ptr.Interface().(interface{ Mount(context.Context) error }); ok {
		if err := mount.Mount(ctx); err != nil {
			return nil, err
		}
	}

	return ptr.Interface(), nil
}

func (c *ClassComponent) prop(name string) (prop, bool) {
	for _, p := range c.props {
		if bladeval.SameName(p.name, name) {
			return p, true
		}
	}

	return prop{}, false
}

// setProps moves an anonymous component's @props out of its attributes
// and into its data, with their defaults.
func setProps(data, props any) error {
	m, ok := data.(map[string]any)
	if !ok {
		return fmt.Errorf("@props is for anonymous components: a class component's props are its fields")
	}
	bag, _ := m["Attributes"].(view.Attributes)
	pairs, err := bladeval.Pairs(props)
	if err != nil {
		return fmt.Errorf("@props takes an array: %w", err)
	}
	var names []any
	given := bag.Pairs()
	for _, p := range pairs {
		name, fallback, hasDefault := propDefault(p)
		key := bladeval.ExportName(name)
		value, found := attribute(given, name)
		switch {
		case found:
			m[key] = value
		case hasDefault:
			m[key] = fallback
		default:
			m[key] = nil
		}
		for _, pair := range given {
			if bladeval.SameName(pair.Key.(string), name) {
				names = append(names, pair.Key)
			}
		}
	}
	m["Attributes"] = bag.Except(names...)

	return nil
}

func propDefault(p bladeval.Pair) (name string, fallback any, hasDefault bool) {
	if bladeval.IsPositional(p.Key) {
		return display(p.Value), nil, false
	}

	return bladeval.KeyString(p.Key), p.Value, true
}

func attribute(given []bladeval.Pair, name string) (any, bool) {
	for _, pair := range given {
		if bladeval.SameName(pair.Key.(string), name) {
			return pair.Value, true
		}
	}

	return nil, false
}

// aware copies the values of names from the nearest component around data
// that has them.
func aware(s *State, data, names any) error {
	m, ok := data.(map[string]any)
	if !ok {
		return fmt.Errorf("@aware is for anonymous components")
	}
	s.mu.Lock()
	ancestors := slices.Clone(s.components[:max(len(s.components)-1, 0)])
	s.mu.Unlock()
	pairs, err := bladeval.Pairs(names)
	if err != nil {
		return fmt.Errorf("@aware takes an array: %w", err)
	}
	for _, p := range pairs {
		name, fallback, hasDefault := propDefault(p)
		key := bladeval.ExportName(name)
		var value any
		for _, ancestor := range slices.Backward(ancestors) {
			if value = parentValue(ancestor, name); value != nil {
				break
			}
		}
		if value == nil && hasDefault {
			value = fallback
		}
		if _, set := m[key]; !set || m[key] == nil {
			m[key] = value
		}
	}

	return nil
}

func parentValue(parent any, name string) any {
	if parent == nil {
		return nil
	}
	if m, ok := parent.(map[string]any); ok {
		if value, ok := m[bladeval.ExportName(name)]; ok && value != nil {
			return value
		}
		if bag, ok := m["Attributes"].(view.Attributes); ok {
			value, _ := attribute(bag.Pairs(), name)
			return value
		}

		return nil
	}

	return get(parent, bladeval.ExportName(name))
}
