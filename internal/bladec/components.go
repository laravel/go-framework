package bladec

import (
	"slices"
	"strings"

	"go.laravel.com/internal/bladeval"
)

// componentFrame is an open component tag.
type componentFrame struct {
	name    string
	dynamic string
	view    Component
	attrs   string
	// data renders the component's slots with the variables around the tag.
	data string
	// locals and scopes are the variables and scopes around the tag, which
	// named slots capture.
	locals []string
	scopes []*scope
	slots  []slotCall
	// slot is the named slot being written, if any.
	slot *block
}

// slotCall is one of a component's slots: its define, the data the define
// renders with, and its attributes.
type slotCall struct {
	key, define, data, attrs string
}

// tagOpen compiles <x-name ...> and <x-slot ...>.
func (c *compiler) tagOpen(t token) error {
	if err := c.flushCases(); err != nil {
		return err
	}
	if t.text == "slot" || strings.HasPrefix(t.text, "slot:") {
		return c.slotOpen(t)
	}

	frame := &componentFrame{name: t.text}
	var attrs []attr
	if t.text == "dynamic-component" {
		for _, a := range t.attrs {
			if a.name == "component" {
				operand, err := c.attrValue(a)
				if err != nil {
					return err
				}
				frame.dynamic = operand
				continue
			}
			attrs = append(attrs, a)
		}
		if frame.dynamic == "" {
			return c.errorf("<x-dynamic-component> needs a component attribute")
		}
	} else {
		attrs = t.attrs
		component, ok := c.component(t.text)
		if !ok {
			return c.errorf("<x-%s>: there's no component named %s: add resources/views/components/%s.blade.html, or register a class component", t.text, t.text, strings.ReplaceAll(t.text, ".", "/"))
		}
		frame.view = component
		if missing := missingRequired(component, attrs); missing != "" {
			return c.errorf("<x-%s> needs the %s attribute", t.text, missing)
		}
	}

	var err error
	if frame.attrs, err = c.attrs(attrs); err != nil {
		return err
	}
	if t.selfClosing {
		c.renderComponent(frame)

		return nil
	}

	b := &block{kind: "component", name: "<x-" + t.text + ">", component: frame}
	frame.locals = c.visibleLocals()
	frame.scopes = slices.Clone(c.scopes)
	c.push(b)
	define := c.uniqueName("slot")
	frame.data = c.startDefine(b, define, true)
	frame.slots = append(frame.slots, slotCall{key: quote("slot"), define: define, data: frame.data, attrs: "nil"})

	return nil
}

// component returns the component a tag names: a class component, or a
// view in components/.
func (c *compiler) component(name string) (Component, bool) {
	if c.opts.Component != nil {
		if component, ok := c.opts.Component(name); ok {
			return component, true
		}
	}
	for _, view := range bladeval.ComponentViews(name) {
		if c.opts.View == nil || c.opts.View(view) {
			return Component{View: view}, true
		}
	}

	return Component{}, false
}

func missingRequired(component Component, attrs []attr) string {
	for _, required := range component.Required {
		if !slices.ContainsFunc(attrs, func(a attr) bool { return bladeval.SameName(a.name, required) }) {
			return required
		}
	}

	return ""
}

// attrs compiles a tag's attributes into the bladeArray of their values.
func (c *compiler) attrs(attrs []attr) (string, error) {
	var pairs, spreads []string
	for _, a := range attrs {
		value, err := c.attrValue(a)
		if err != nil {
			return "", err
		}
		if a.spread {
			spreads = append(spreads, value)
			continue
		}
		if !a.bound && !a.bare && !strings.Contains(a.value, "{{") {
			// The view's own text, which Attributes writes as it is.
			value = call("bladeLiteral", value)
		}
		pairs = append(pairs, quote(a.name), value)
	}
	array := "nil"
	if len(pairs) > 0 {
		array = call("bladeArray", pairs...)
	}
	if len(spreads) > 0 {
		array = call("bladeSpread", append([]string{array}, spreads...)...)
	}

	return array, nil
}

// attrValue compiles one attribute's value: its expression when bound,
// true when bare, and its text with any {{ }} echoes otherwise.
func (c *compiler) attrValue(a attr) (string, error) {
	switch {
	case a.bound || a.spread:
		return c.expr(a.value)
	case a.bare:
		return "true", nil
	}
	if !strings.Contains(a.value, "{{") {
		return quote(a.value), nil
	}
	var parts []string
	rest := a.value
	for {
		start := strings.Index(rest, "{{")
		if start < 0 {
			break
		}
		end := strings.Index(rest[start:], "}}")
		if end < 0 {
			return "", c.errorf("%s's {{ is never closed", a.name)
		}
		if start > 0 {
			parts = append(parts, quote(rest[:start]))
		}
		operand, err := c.expr(rest[start+2 : start+end])
		if err != nil {
			return "", err
		}
		parts = append(parts, operand)
		rest = rest[start+end+2:]
	}
	if rest != "" {
		parts = append(parts, quote(rest))
	}

	return call("bladeConcat", parts...), nil
}

func (c *compiler) slotOpen(t token) error {
	b := c.top()
	if b == nil || b.kind != "component" || b.component.slot != nil {
		return c.errorf("<x-%s> must be directly inside a component's tag", t.text)
	}
	frame := b.component
	name, hasName := strings.CutPrefix(t.text, "slot:")
	var attrs []attr
	for _, a := range t.attrs {
		if !hasName && a.name == "name" && !a.bound {
			name, hasName = a.value, true
			continue
		}
		attrs = append(attrs, a)
	}
	if !hasName || name == "" {
		return c.errorf("<x-slot> needs a name, as in <x-slot:title>")
	}

	// A slot's attributes are evaluated where the component's tag is.
	scopes := c.scopes
	c.scopes = frame.scopes
	attrsOperand, err := c.attrs(attrs)
	c.scopes = scopes
	if err != nil {
		return err
	}

	slot := &block{kind: "slot", name: "<x-slot:" + name + ">"}
	frame.slot = slot
	define := c.uniqueName("slot")
	slot.out = c.out
	slot.define = define
	c.out = &buffer{}
	c.action("define " + quote(define))
	c.scopes = append(c.scopes, &scope{root: "$.R", boundary: true})
	for _, local := range frame.locals {
		c.action(c.declare(local, "index $.L "+quote(local)))
	}
	frame.slots = append(frame.slots, slotCall{key: quote(bladeval.ExportName(name)), define: define, data: frame.data, attrs: attrsOperand})
	if t.selfClosing {
		return c.slotClose()
	}

	return nil
}

func (c *compiler) slotClose() error {
	b := c.top()
	if b == nil || b.kind != "component" || b.component.slot == nil {
		return c.errorf("</x-slot> has no opening <x-slot>")
	}
	c.endDefine(b.component.slot)
	b.component.slot = nil

	return nil
}

// tagClose compiles </x-name> and </x-slot>.
func (c *compiler) tagClose(t token) error {
	if t.text == "slot" || strings.HasPrefix(t.text, "slot:") {
		return c.slotClose()
	}
	b := c.top()
	if b == nil || b.kind != "component" || b.component.name != t.text {
		if b == nil {
			return c.errorf("</x-%s> has no opening tag", t.text)
		}

		return c.errorf("</x-%s> closes %s from line %d", t.text, b.name, b.line)
	}
	c.blocks = c.blocks[:len(c.blocks)-1]
	c.endDefine(b)
	c.renderComponent(b.component)

	return nil
}

// renderComponent writes the actions that render a component in place. Its
// slots render inline and are captured, so html/template escapes them with
// the page instead of separately as each first renders.
func (c *compiler) renderComponent(frame *componentFrame) {
	if frame.dynamic != "" {
		slots := "nil"
		if len(frame.slots) > 0 {
			var pairs []string
			for _, slot := range frame.slots {
				pairs = append(pairs, slot.key, call("bladeSlot", quote(slot.define), slot.data, slot.attrs))
			}
			slots = call("bladeArray", pairs...)
		}
		c.action("bladeDynamicComponent " + frame.dynamic + " " + frame.attrs + " " + slots)

		return
	}
	c.action("with bladeComponentStart " + quote(frame.name) + " " + frame.attrs)
	for _, slot := range frame.slots {
		c.out.write(captured(slot.define, slot.data), c.tok.line)
		c.action("if bladeSlotEnd . " + slot.key + " " + slot.attrs)
		c.action("end")
	}
	c.action("with bladeComponentReady .")
	c.action("template " + quote(frame.view.View) + " .")
	c.action("bladeEnd")
	c.action("end")
	c.action("end")
}
