// Package bladec compiles Blade views into html/template source, which the
// view set parses and renders like any other view.
package bladec

import (
	"errors"
	"fmt"
	"go/ast"
	gotoken "go/token"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Options are what compiling one view needs to know about the application.
type Options struct {
	// Name is the view's name, such as users.index or inspire::quote.
	Name string
	// Func reports whether views may call a function named name.
	Func func(name string) bool
	// View reports whether a view named name exists.
	View func(name string) bool
	// Component returns the component that a tag such as <x-alert> names.
	Component func(name string) (Component, bool)
	// Directive returns a custom directive's compiler.
	Directive func(name string) (Directive, bool)
	// If reports whether name is a custom if directive, such as @disk.
	If func(name string) bool
	// Exposed reports whether name is exposed with blade.Expose, and
	// whether it has the member.
	Exposed func(name, member string) (exists, hasMember bool)
}

// A Component is what a component tag renders.
type Component struct {
	// View is the component's view.
	View string
	// Class components are Go structs; the others are anonymous.
	Class bool
	// Required are the attributes that a class component's tag must have.
	Required []string
}

// A Directive compiles a custom directive's arguments into template source.
// compile compiles one Go expression into a template operand.
type Directive func(args string, compile func(expr string) (string, error)) (string, error)

// A Result is a compiled view.
type Result struct {
	// Source is the view's html/template source.
	Source string
	// Lines are the view's line for each line of Source, so an error in
	// Source names the line of the view that the developer wrote.
	Lines []int
}

// An Error is a mistake in a Blade view.
type Error struct {
	Line    int
	Message string
}

func (e *Error) Error() string {
	return fmt.Sprintf("line %d: %s", e.Line, e.Message)
}

// Compile compiles a Blade view into html/template source.
func Compile(src string, options Options) (*Result, error) {
	tokens, err := lex(src)
	if err != nil {
		return nil, err
	}
	c := &compiler{opts: options, tokens: tokens, main: &buffer{}}
	c.out = c.main
	c.scopes = []*scope{{root: "$", boundary: true}}
	if err := c.run(); err != nil {
		return nil, err
	}

	result := &Result{}
	var source strings.Builder
	for _, b := range append([]*buffer{c.main}, c.defs...) {
		source.WriteString(b.String())
		result.Lines = append(result.Lines, b.lines...)
	}
	result.Source = source.String()

	return result, nil
}

// SplitArgs splits a directive's arguments at their top-level commas.
func SplitArgs(args string) []string {
	var parts []string
	depth, start := 0, 0
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case '\'', '"', '`':
			if end, err := scanString(args, i); err == nil {
				i = end - 1
			}
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, strings.TrimSpace(args[start:i]))
				start = i + 1
			}
		}
	}
	if rest := strings.TrimSpace(args[start:]); rest != "" || len(parts) > 0 {
		parts = append(parts, rest)
	}

	return parts
}

// A buffer is compiled source and the view's line for each of its lines.
type buffer struct {
	strings.Builder
	lines []int
}

func (b *buffer) write(s string, line int) {
	if len(b.lines) == 0 {
		b.lines = append(b.lines, line)
	}
	for n := range strings.Count(s, "\n") {
		b.lines = append(b.lines, line+n+1)
	}
	b.WriteString(s)
}

// A scope is the variables that a part of the view declares.
type scope struct {
	locals  map[string]bool
	expired map[string]int
	// root is the operand of the view's data.
	root string
	// boundary scopes start a define, which sees no variables but those
	// it declares.
	boundary bool
	// counter is the variable of a counting @for, which the body can't change.
	counter string
}

// A block is a directive or tag that the view hasn't closed yet.
type block struct {
	kind string
	name string
	line int
	// out is the buffer to return to when a define ends.
	out *buffer
	// define is the name of the define the block writes.
	define string
	// end is what the block writes when it closes.
	end       string
	component *componentFrame
	sw        *switchFrame
	section   *sectionFrame
}

type compiler struct {
	opts    Options
	tokens  []token
	tok     token
	main    *buffer
	out     *buffer
	defs    []*buffer
	scopes  []*scope
	blocks  []*block
	count   int
	extends string
	data    string
	// injects are the file's top-level @inject variables, which each of
	// its sections declares again, since a section is its own template.
	injects [][2]string
}

func (c *compiler) errorf(format string, args ...any) error {
	return &Error{Line: c.tok.line, Message: fmt.Sprintf(format, args...)}
}

func (c *compiler) run() error {
	extends := slices.ContainsFunc(c.tokens, func(t token) bool { return t.kind == tokDirective && t.text == "extends" })
	for _, t := range c.tokens {
		c.tok = t
		var err error
		switch t.kind {
		case tokText:
			if extends && len(c.blocks) == 0 && strings.TrimSpace(t.text) == "" {
				continue
			}
			err = c.text(t.text)
		case tokEcho, tokRawEcho:
			err = c.echo(t)
		case tokDirective:
			var raw bool
			raw, err = c.directive(t)
			if err == nil && t.newline && !raw {
				// The newline isn't output, as Blade drops it, but the
				// comment keeps the compiled lines in step with the view's.
				c.out.write("{{/*\n*/}}", t.line)
			}
		case tokTagOpen:
			err = c.tagOpen(t)
		case tokTagClose:
			err = c.tagClose(t)
		}
		if err != nil {
			if _, ok := err.(*Error); ok {
				return err
			}

			return c.errorf("%v", err)
		}
	}
	if len(c.blocks) > 0 {
		b := c.blocks[len(c.blocks)-1]
		c.tok.line = b.line

		return c.errorf("%s is never closed", b.name)
	}
	if c.extends != "" {
		c.out = c.main
		c.action("template " + quote(c.extends) + " " + c.data)
	}

	return nil
}

// action writes a template action.
func (c *compiler) action(s string) {
	c.out.write("{{"+s+"}}", c.tok.line)
}

// text writes text, escaping the template delimiters it has.
func (c *compiler) text(s string) error {
	if sw := c.currentSwitch(); sw != nil && !sw.open {
		if strings.TrimSpace(s) == "" {
			return nil
		}
		if err := c.flushCases(); err != nil {
			return err
		}
	}
	line := c.tok.line
	for i, part := range strings.SplitAfter(s, "\n") {
		c.out.write(strings.ReplaceAll(part, "{{", `{{"{{"}}`), line+i)
	}

	return nil
}

func (c *compiler) echo(t token) error {
	if err := c.flushCases(); err != nil {
		return err
	}
	if t.text == "" {
		return c.errorf("{{ }} has no expression")
	}
	operand, err := c.expr(t.text)
	if err != nil {
		return err
	}
	fn := "bladeEcho"
	if t.kind == tokRawEcho {
		fn = "bladeRaw"
	}
	c.action(fn + " " + operand)

	return nil
}

// expr compiles a Go expression in the current scope.
func (c *compiler) expr(src string) (string, error) {
	operand, err := compileExpr(src, c)
	if err != nil {
		return "", fmt.Errorf("%s: %w", strings.TrimSpace(src), err)
	}

	return operand, nil
}

// args compiles a directive's comma-separated arguments.
func (c *compiler) args(src string) ([]string, error) {
	nodes, err := parseArgs(src)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", strings.TrimSpace(src), err)
	}
	operands, err := (&emitter{scope: c}).emitAll(nodes)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", strings.TrimSpace(src), err)
	}

	return operands, nil
}

// --- scopes and variables ---

func (c *compiler) scope() *scope {
	return c.scopes[len(c.scopes)-1]
}

func (c *compiler) root() string {
	return c.scope().root
}

func (c *compiler) pushScope() {
	c.scopes = append(c.scopes, &scope{root: c.root()})
}

func (c *compiler) popScope() {
	closed := c.scope()
	c.scopes = c.scopes[:len(c.scopes)-1]
	parent := c.scope()
	if closed.boundary {
		return
	}
	for name := range closed.locals {
		if parent.expired == nil {
			parent.expired = map[string]int{}
		}
		parent.expired[name] = c.tok.line
	}
}

// declare declares the variable name in the current scope, and returns the
// action that sets it to value.
func (c *compiler) declare(name, value string) string {
	s := c.scope()
	if s.locals == nil {
		s.locals = map[string]bool{}
	}
	s.locals[name] = true

	return "$" + name + " := " + value
}

// visible reports whether the view set a variable named name here.
func (c *compiler) visible(name string) bool {
	for i := len(c.scopes) - 1; i >= 0; i-- {
		if c.scopes[i].locals[name] {
			return true
		}
		if c.scopes[i].boundary {
			return false
		}
	}

	return false
}

// visibleLocals returns the template variables declared here, for a define
// that captures them.
func (c *compiler) visibleLocals() []string {
	names := map[string]bool{}
	for i := len(c.scopes) - 1; i >= 0; i-- {
		maps.Copy(names, c.scopes[i].locals)
		if c.scopes[i].boundary {
			break
		}
	}

	return slices.Sorted(maps.Keys(names))
}

// changeable returns an error if the body of a counting @for would change
// its counter, which bladeFor counts on its own.
func (c *compiler) changeable(name string) error {
	for _, s := range slices.Backward(c.scopes) {
		if s.locals[name] {
			if s.counter == name {
				return fmt.Errorf("%s is the loop's counter: the @for clause steps it, so set another variable", name)
			}

			return nil
		}
		if s.boundary {
			return nil
		}
	}

	return nil
}

// outside returns the kind of define that hides name, a variable that the
// view set outside it, or "".
func (c *compiler) outside(name string) string {
	hidden := false
	for _, s := range slices.Backward(c.scopes) {
		if hidden && s.locals[name] {
			for _, b := range slices.Backward(c.blocks) {
				if b.define != "" {
					return b.kind
				}
			}
		}
		hidden = hidden || s.boundary
	}

	return ""
}

func (c *compiler) local(name string) bool {
	return c.visible(name)
}

// ident returns the operand of a name: a variable the view set, a value
// that Blade gives every view, or a field of the view's data, which has an
// exported name.
func (c *compiler) ident(name string) (string, error) {
	if c.visible(name) {
		return "$" + name, nil
	}
	for i := len(c.scopes) - 1; i >= 0; i-- {
		if line, ok := c.scopes[i].expired[name]; ok {
			return "", fmt.Errorf("%s is set inside a block that ended on line %d, so it isn't set here: set it before the block", name, line)
		}
		if c.scopes[i].boundary {
			break
		}
	}
	if kind := c.outside(name); kind != "" {
		return "", fmt.Errorf("%s is set outside this @%s, which sees only the view's data and @inject: set it inside the @%s", name, kind, kind)
	}
	switch name {
	case "errors":
		return "(bladeErrors (errors))", nil
	case "ctx":
		return "(bladeCtx)", nil
	case "_":
		return "", fmt.Errorf("cannot use _ as a value")
	}
	if exists, _ := c.exposed(name, ""); exists {
		return "", fmt.Errorf("%s is exposed with blade.Expose: read its members, as in %s.Name", name, name)
	}
	if isExported(name) {
		return c.root() + "." + name, nil
	}
	if c.hasFunc(name) {
		return "", fmt.Errorf("%s is a function: call it, as in %s()", name, name)
	}

	return "", fmt.Errorf("undefined: %s: the view's data has exported names, such as %s, and @go, @for, and @inject set variables", name, withFirst(name, unicode.ToUpper))
}

func (c *compiler) exposed(name, member string) (bool, bool) {
	if c.opts.Exposed == nil {
		return false, false
	}

	return c.opts.Exposed(name, member)
}

func (c *compiler) hasFunc(name string) bool {
	return c.opts.Func != nil && c.opts.Func(name)
}

// --- defines ---

func (c *compiler) uniqueName(kind string) string {
	c.count++

	return fmt.Sprintf("__blade.%s.%s%d", c.opts.Name, kind, c.count)
}

// startDefine starts writing a define, and returns the data to render it
// with. A define that captures sees the variables declared where it
// starts, as a slot or a push does.
func (c *compiler) startDefine(b *block, name string, capture bool) string {
	b.out = c.out
	b.define = name
	data := c.root()
	locals := []string(nil)
	if capture {
		locals = c.visibleLocals()
		pairs := []string{c.root()}
		for _, local := range locals {
			pairs = append(pairs, quote(local), "$"+local)
		}
		data = call("bladeScope", pairs...)
	}
	c.out = &buffer{}
	c.action("define " + quote(name))
	root := "$"
	if capture {
		root = "$.R"
	}
	c.scopes = append(c.scopes, &scope{root: root, boundary: true})
	if !capture {
		for _, inject := range c.injects {
			c.action(c.declare(inject[0], inject[1]))
		}
	}
	for _, local := range locals {
		c.action(c.declare(local, "index $.L "+quote(local)))
	}

	return data
}

func (c *compiler) endDefine(b *block) {
	c.action("end")
	c.scopes = c.scopes[:len(c.scopes)-1]
	c.defs = append(c.defs, c.out)
	c.out = b.out
}

// --- blocks ---

func (c *compiler) push(b *block) {
	b.line = c.tok.line
	if b.name == "" {
		b.name = "@" + b.kind
	}
	c.blocks = append(c.blocks, b)
}

func (c *compiler) top() *block {
	if len(c.blocks) == 0 {
		return nil
	}

	return c.blocks[len(c.blocks)-1]
}

// pop closes the innermost block, which must be one of kinds.
func (c *compiler) pop(directive string, kinds ...string) (*block, error) {
	b := c.top()
	if b == nil || !slices.Contains(kinds, b.kind) {
		if b == nil {
			return nil, c.errorf("@%s has no opening directive", directive)
		}

		return nil, c.errorf("@%s closes %s from line %d, which needs its own closing directive", directive, b.name, b.line)
	}
	c.blocks = c.blocks[:len(c.blocks)-1]

	return b, nil
}

// open starts a block that writes a template control structure.
func (c *compiler) open(kind, action string) {
	c.action(action)
	c.push(&block{kind: kind, end: "end"})
	c.pushScope()
}

// close ends a control structure block.
func (c *compiler) close(directive string, kinds ...string) error {
	b, err := c.pop(directive, kinds...)
	if err != nil {
		return err
	}
	c.popScope()
	c.action(b.end)

	return nil
}

// orElse starts a control structure's else branch.
func (c *compiler) orElse(directive, action string, kinds ...string) error {
	b := c.top()
	if b == nil || !slices.Contains(kinds, b.kind) {
		return c.errorf("@%s must be inside %s", directive, describe(kinds))
	}
	c.popScope()
	c.action(action)
	c.pushScope()

	return nil
}

func describe(kinds []string) string {
	names := make([]string, len(kinds))
	for i, kind := range kinds {
		names[i] = "@" + kind
	}

	return strings.Join(names, " or ")
}

var ifKinds = []string{"if", "unless", "auth", "guest", "can", "cannot", "canany", "env", "production", "error", "session", "hasSection", "sectionMissing", "custom"}

// --- directives ---

// directive compiles a directive, and reports whether it wasn't one and
// so stayed as text.
func (c *compiler) directive(t token) (bool, error) {
	if t.text != "case" && t.text != "default" && !(t.text == "break" && !t.hasArgs) && t.text != "endswitch" {
		if err := c.flushCases(); err != nil {
			return false, err
		}
	}
	if handle, ok := directives[t.text]; ok {
		return false, handle(c, t)
	}
	if c.opts.Directive != nil {
		if custom, ok := c.opts.Directive(t.text); ok {
			return false, c.custom(t, custom)
		}
	}
	if handled, err := c.customIf(t); handled {
		return false, err
	}
	if replacement, ok := unsupported[t.text]; ok {
		return false, c.errorf("@%s isn't supported in Blade for Go: %s", t.text, replacement)
	}

	// Not a directive, such as a CSS @media rule: keep it as the view wrote it.
	raw := t.raw
	if t.newline {
		raw += "\n"
	}

	return true, c.text(raw)
}

var unsupported = map[string]string{
	"foreach":         "write a Go range clause, as in @for (_, order := range Orders)",
	"forelse":         "write @for with @empty, as in @for (_, order := range Orders) … @empty … @endfor",
	"endforeach":      "close @for with @endfor",
	"while":           "loop with @for over a list, or build the list in Go",
	"php":             "write Go statements in @go … @endgo",
	"endphp":          "write Go statements in @go … @endgo",
	"use":             "exposed names are in scope in every view, as in OrderStatus.Shipped",
	"isset":           "compare with nil, as in @if (order != nil)",
	"endisset":        "compare with nil, as in @if (order != nil)",
	"endempty":        "check the length, as in @if (len(Orders) == 0)",
	"lang":            "Laravel for Go has no translations yet",
	"choice":          "Laravel for Go has no translations yet",
	"component":       "write the component as a tag, such as <x-alert>",
	"slot":            "write the slot as a tag, such as <x-slot:title>",
	"unset":           "variables end with the block that sets them",
	"livewire":        "Livewire is a PHP library",
	"livewireStyles":  "Livewire is a PHP library",
	"livewireScripts": "Livewire is a PHP library",
}

func (c *compiler) custom(t token, compile Directive) error {
	source, err := compile(t.args, c.expr)
	if err != nil {
		return c.errorf("@%s: %v", t.text, err)
	}
	c.out.write(source, t.line)

	return nil
}

// customIf compiles the directives of a blade.If, such as @disk, @elsedisk,
// @unlessdisk, and @enddisk.
func (c *compiler) customIf(t token) (bool, error) {
	if c.opts.If == nil {
		return false, nil
	}
	is := func(prefix string) (string, bool) {
		name, ok := strings.CutPrefix(t.text, prefix)

		return name, ok && name != "" && c.opts.If(name)
	}
	if c.opts.If(t.text) {
		cond, err := c.ifCall(t.text, t.args)
		if err != nil {
			return true, err
		}
		c.open("custom", "if "+cond)
		c.top().name = "@" + t.text

		return true, nil
	}
	if name, ok := is("else"); ok {
		cond, err := c.ifCall(name, t.args)
		if err != nil {
			return true, err
		}

		return true, c.orElse(t.text, "else if "+cond, ifKinds...)
	}
	if name, ok := is("unless"); ok {
		cond, err := c.ifCall(name, t.args)
		if err != nil {
			return true, err
		}
		c.open("custom", "if not "+cond)
		c.top().name = "@" + t.text

		return true, nil
	}
	if _, ok := is("end"); ok {
		return true, c.close(t.text, "custom")
	}

	return false, nil
}

func (c *compiler) ifCall(name, args string) (string, error) {
	operands, err := c.args(args)
	if err != nil {
		return "", err
	}

	return call("bladeIf", append([]string{quote(name)}, operands...)...), nil
}

type handler func(c *compiler, t token) error

var directives map[string]handler

func init() {
	directives = map[string]handler{
		"if":     condition("if", "if %s"),
		"unless": condition("unless", "if not %s"),
		"elseif": func(c *compiler, t token) error {
			cond, err := c.cond(t)
			if err != nil {
				return err
			}

			return c.orElse("elseif", "else if "+cond, ifKinds...)
		},
		"else": func(c *compiler, t token) error {
			return c.orElse("else", "else", ifKinds...)
		},
		"empty": func(c *compiler, t token) error {
			if t.hasArgs {
				return c.errorf("@empty is the content of a @for with nothing to loop over: to check a value, write @if (len(Orders) == 0)")
			}
			return c.orElse("empty", "else", "for")
		},
		"auth":       guard("auth", "if auth"),
		"guest":      guard("guest", "if guest"),
		"elseauth":   func(c *compiler, t token) error { return c.orElse("elseauth", "else if auth", ifKinds...) },
		"elseguest":  func(c *compiler, t token) error { return c.orElse("elseguest", "else if guest", ifKinds...) },
		"can":        ability("can", "if can %s"),
		"cannot":     ability("cannot", "if cannot %s"),
		"canany":     canany,
		"elsecan":    elseAbility("elsecan", "else if can %s"),
		"elsecannot": elseAbility("elsecannot", "else if cannot %s"),
		"env": func(c *compiler, t token) error {
			operands, err := c.flatArgs(t.args)
			if err != nil {
				return err
			}
			c.open("env", "if "+call("bladeEnv", operands...))

			return nil
		},
		"production": func(c *compiler, t token) error {
			c.open("production", "if "+call("bladeEnv", quote("production")))

			return nil
		},
		"error":   errorDirective,
		"session": sessionDirective,
		"hasSection": func(c *compiler, t token) error {
			name, err := c.literalArg(t)
			if err != nil {
				return err
			}
			c.open("hasSection", "if "+call("bladeDefined", quote(name+"@has")))

			return nil
		},
		"sectionMissing": func(c *compiler, t token) error {
			name, err := c.literalArg(t)
			if err != nil {
				return err
			}
			c.open("sectionMissing", "if not "+call("bladeDefined", quote(name+"@has")))

			return nil
		},

		"endif":         ender("endif", "if", "hasSection", "sectionMissing"),
		"endunless":     ender("endunless", "unless"),
		"endauth":       ender("endauth", "auth"),
		"endguest":      ender("endguest", "guest"),
		"endcan":        ender("endcan", "can"),
		"endcannot":     ender("endcannot", "cannot"),
		"endcanany":     ender("endcanany", "canany"),
		"endenv":        ender("endenv", "env"),
		"endproduction": ender("endproduction", "production"),
		"enderror":      ender("enderror", "error"),
		"endsession":    ender("endsession", "session"),

		"for":       forDirective,
		"endfor":    ender("endfor", "for"),
		"break":     loopControl("break"),
		"continue":  loopControl("continue"),
		"switch":    switchDirective,
		"case":      caseDirective,
		"default":   defaultDirective,
		"endswitch": endSwitch,

		"go":     goDirective,
		"inject": inject,

		"csrf": func(c *compiler, t token) error { c.action("csrfField"); return nil },
		"method": func(c *compiler, t token) error {
			operand, err := c.single(t)
			if err != nil {
				return err
			}
			c.action("methodField " + operand)

			return nil
		},
		"vite": func(c *compiler, t token) error {
			operands, err := c.flatArgs(t.args)
			if err != nil {
				return err
			}
			c.action(strings.TrimSuffix(strings.TrimPrefix(call("vite", operands...), "("), ")"))

			return nil
		},
		"viteReactRefresh": func(c *compiler, t token) error { c.action("viteReactRefresh"); return nil },
		"json":             valueDirective("bladeJS"),
		"js":               valueDirective("bladeJS"),
		"dump":             valueDirective("dump"),
		"class":            valueDirective("bladeClass"),
		"style":            valueDirective("bladeStyle"),
		"checked":          attribute("checked"),
		"selected":         attribute("selected"),
		"disabled":         attribute("disabled"),
		"readonly":         attribute("readonly"),
		"required":         attribute("required"),

		"extends":        extends,
		"section":        section,
		"endsection":     endSection("endsection"),
		"stop":           endSection("stop"),
		"show":           endSection("show"),
		"append":         endSection("append"),
		"overwrite":      endSection("overwrite"),
		"yield":          yield,
		"parent":         parent,
		"include":        include,
		"includeIf":      includeIf,
		"includeWhen":    includeWhen(false),
		"includeUnless":  includeWhen(true),
		"includeFirst":   includeFirst,
		"each":           each,
		"fragment":       fragment,
		"endfragment":    endDefineBlock("endfragment", "fragment"),
		"push":           pushDirective("push", "bladePush", false),
		"prepend":        pushDirective("prepend", "bladePrepend", false),
		"pushOnce":       pushDirective("pushOnce", "bladePush", true),
		"prependOnce":    pushDirective("prependOnce", "bladePrepend", true),
		"pushIf":         pushIf,
		"endpush":        endDefineBlock("endpush", "push"),
		"endprepend":     endDefineBlock("endprepend", "prepend"),
		"endPushOnce":    endDefineBlock("endPushOnce", "pushOnce"),
		"endpushOnce":    endDefineBlock("endpushOnce", "pushOnce"),
		"endPrependOnce": endDefineBlock("endPrependOnce", "prependOnce"),
		"endPushIf":      endDefineBlock("endPushIf", "pushIf"),
		"endpushIf":      endDefineBlock("endpushIf", "pushIf"),
		"stack":          stack,
		"once":           once,
		"endonce":        ender("endonce", "once"),
		"props":          props("bladeProps"),
		"aware":          props("bladeAware"),
	}
}

// cond returns the directive's one argument as a condition, which is false
// for a zero value, an empty list or map, and an empty slot.
func (c *compiler) cond(t token) (string, error) {
	operand, err := c.single(t)

	return truth(operand), err
}

func (c *compiler) single(t token) (string, error) {
	operands, err := c.args(t.args)
	if err != nil {
		return "", err
	}
	if len(operands) != 1 {
		return "", c.errorf("@%s takes one value", t.text)
	}

	return operands[0], nil
}

// flatArgs compiles arguments, spreading a slice literal into its items,
// as @vite([]string{"a.css", "b.js"}) and @env("local", "staging") take.
func (c *compiler) flatArgs(src string) ([]string, error) {
	nodes, err := parseArgs(src)
	if err != nil {
		return nil, err
	}
	var flat []ast.Expr
	for _, n := range nodes {
		if lit, ok := n.(*ast.CompositeLit); ok {
			if _, isSlice := lit.Type.(*ast.ArrayType); isSlice {
				flat = append(flat, lit.Elts...)
				continue
			}
		}
		flat = append(flat, n)
	}

	return (&emitter{scope: c}).emitAll(flat)
}

// literalArg returns a directive's single string argument.
func (c *compiler) literalArg(t token) (string, error) {
	names, err := c.literalArgs(t)
	if err != nil {
		return "", err
	}
	if len(names) != 1 {
		return "", c.errorf("@%s takes one name", t.text)
	}

	return names[0], nil
}

func (c *compiler) literalArgs(t token) ([]string, error) {
	nodes, err := parseArgs(t.args)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(nodes))
	for i, n := range nodes {
		value, ok := stringLiteral(n)
		if !ok {
			return nil, c.errorf("@%s takes a quoted name, not %s", t.text, strings.TrimSpace(t.args))
		}
		names[i] = value
	}

	return names, nil
}

func condition(kind, format string) handler {
	return func(c *compiler, t token) error {
		cond, err := c.cond(t)
		if err != nil {
			return err
		}
		c.open(kind, fmt.Sprintf(format, cond))

		return nil
	}
}

func ender(directive string, kinds ...string) handler {
	return func(c *compiler, t token) error {
		return c.close(directive, kinds...)
	}
}

func guard(kind, action string) handler {
	return func(c *compiler, t token) error {
		if strings.TrimSpace(t.args) != "" {
			return c.errorf("@%s doesn't take a guard in Blade for Go: views check the request's guard", kind)
		}
		c.open(kind, action)

		return nil
	}
}

func (c *compiler) ability(t token) (string, error) {
	nodes, err := parseArgs(t.args)
	if err != nil {
		return "", err
	}
	if len(nodes) != 1 {
		return "", c.errorf("@%s takes one ability, such as @%s(updatePost(post)): Laravel for Go checks abilities that policies return, not names", t.text, t.text)
	}
	if _, ok := stringLiteral(nodes[0]); ok {
		return "", c.errorf("@%s takes an ability, such as @%s(updatePost(post)), not a name: add the policy to ViewFuncs", t.text, t.text)
	}

	return (&emitter{scope: c}).emit(nodes[0])
}

func ability(kind, format string) handler {
	return func(c *compiler, t token) error {
		a, err := c.ability(t)
		if err != nil {
			return err
		}
		c.open(kind, fmt.Sprintf(format, a))

		return nil
	}
}

func elseAbility(directive, format string) handler {
	return func(c *compiler, t token) error {
		a, err := c.ability(t)
		if err != nil {
			return err
		}

		return c.orElse(directive, fmt.Sprintf(format, a), ifKinds...)
	}
}

func canany(c *compiler, t token) error {
	operands, err := c.flatArgs(t.args)
	if err != nil {
		return err
	}
	checks := make([]string, len(operands))
	for i, operand := range operands {
		checks[i] = call("can", operand)
	}
	cond := checks[0]
	if len(checks) > 1 {
		cond = call("or", checks...)
	}
	c.open("canany", "if "+cond)

	return nil
}

func errorDirective(c *compiler, t token) error {
	operands, err := c.args(t.args)
	if err != nil {
		return err
	}
	if len(operands) == 0 || len(operands) > 2 {
		return c.errorf("@error takes a field, and optionally a bag")
	}
	c.action("with $message := " + strings.Trim(call("error", operands...), "()"))
	c.push(&block{kind: "error", end: "end"})
	c.pushScope()
	c.scope().locals = map[string]bool{"message": true}

	return nil
}

func sessionDirective(c *compiler, t token) error {
	operand, err := c.single(t)
	if err != nil {
		return err
	}
	c.action("with $value := session " + operand)
	c.push(&block{kind: "session", end: "end"})
	c.pushScope()
	c.scope().locals = map[string]bool{"value": true}

	return nil
}

func valueDirective(fn string) handler {
	return func(c *compiler, t token) error {
		operand, err := c.single(t)
		if err != nil {
			return err
		}
		c.action(fn + " " + operand)

		return nil
	}
}

func attribute(name string) handler {
	return func(c *compiler, t token) error {
		cond := "true"
		if t.hasArgs {
			var err error
			if cond, err = c.cond(t); err != nil {
				return err
			}
		}
		c.action("if " + cond)
		c.out.write(name, t.line)
		c.action("end")

		return nil
	}
}

// --- loops ---

// forDirective compiles a Go for clause: a range over a value, or a
// counter, as in @for (i := 0; i < 3; i++).
func forDirective(c *compiler, t token) error {
	statements, _, err := parseStatements("for " + t.args + " {}")
	if err != nil || len(statements) != 1 {
		return c.errorf("@for takes a Go for clause, as in @for (_, order := range Orders)")
	}
	switch loop := statements[0].(type) {
	case *ast.RangeStmt:
		return c.rangeLoop(loop)
	case *ast.ForStmt:
		return c.counterLoop(loop)
	}

	return c.errorf("@for takes a Go for clause, as in @for (_, order := range Orders)")
}

func (c *compiler) rangeLoop(loop *ast.RangeStmt) error {
	if loop.Key != nil && loop.Tok != gotoken.DEFINE {
		return c.errorf("@for's range clause declares its variables with :=")
	}
	items, err := (&emitter{scope: c}).emit(loop.X)
	if err != nil {
		return c.errorf("@for: %v", err)
	}
	parent := "nil"
	if c.visible("loop") {
		parent = "$loop"
	}
	c.action("range $loop := bladeLoop " + items + " " + parent)
	c.push(&block{kind: "for", end: "end"})
	c.pushScope()
	c.scope().locals = map[string]bool{"loop": true}
	for i, target := range []ast.Expr{loop.Key, loop.Value} {
		if target == nil {
			continue
		}
		id, ok := target.(*ast.Ident)
		if !ok {
			return c.errorf("@for's range clause sets variables, not %T", target)
		}
		if id.Name == "_" {
			continue
		}
		c.action(c.declare(id.Name, []string{"$loop.Key", "$loop.Value"}[i]))
	}

	return nil
}

// counterLoop compiles @for (i := start; i < end; i++), where the
// condition compares the counter and the post statement steps it.
func (c *compiler) counterLoop(loop *ast.ForStmt) error {
	usage := "@for's counter is written i := start; i < end; i++"
	start, ok := loop.Init.(*ast.AssignStmt)
	if !ok || start.Tok != gotoken.DEFINE || len(start.Lhs) != 1 || len(start.Rhs) != 1 {
		return c.errorf("%s", usage)
	}
	counter, ok := start.Lhs[0].(*ast.Ident)
	if !ok {
		return c.errorf("%s", usage)
	}
	bound, ok := loop.Cond.(*ast.BinaryExpr)
	if !ok || !isIdent(bound.X, counter.Name) || !slices.Contains([]gotoken.Token{gotoken.LSS, gotoken.LEQ, gotoken.GTR, gotoken.GEQ}, bound.Op) {
		return c.errorf("%s: the condition compares the counter", usage)
	}
	emitter := &emitter{scope: c}
	by := "1"
	switch step := loop.Post.(type) {
	case *ast.IncDecStmt:
		if !isIdent(step.X, counter.Name) {
			return c.errorf("%s: the last part steps the counter", usage)
		}
		if step.Tok == gotoken.DEC {
			by = "-1"
		}
	case *ast.AssignStmt:
		if len(step.Lhs) != 1 || !isIdent(step.Lhs[0], counter.Name) || step.Tok != gotoken.ADD_ASSIGN && step.Tok != gotoken.SUB_ASSIGN {
			return c.errorf("%s: the last part steps the counter", usage)
		}
		operand, err := emitter.emit(step.Rhs[0])
		if err != nil {
			return c.errorf("@for: %v", err)
		}
		by = operand
		if step.Tok == gotoken.SUB_ASSIGN {
			by = call("bladeNeg", operand)
		}
	default:
		return c.errorf("%s: the last part steps the counter", usage)
	}
	from, err := emitter.emit(start.Rhs[0])
	if err != nil {
		return c.errorf("@for: %v", err)
	}
	to, err := emitter.emit(bound.Y)
	if err != nil {
		return c.errorf("@for: %v", err)
	}
	c.action("range $" + counter.Name + " := " + strings.Trim(call("bladeFor", from, to, by, quote(bound.Op.String())), "()"))
	c.push(&block{kind: "for", end: "end"})
	c.pushScope()
	c.scope().locals = map[string]bool{counter.Name: true}
	c.scope().counter = counter.Name

	return nil
}

func isIdent(n ast.Expr, name string) bool {
	id, ok := n.(*ast.Ident)

	return ok && id.Name == name
}

// inLoop reports whether the current define is inside a @for.
func (c *compiler) inLoop() bool {
	for _, b := range slices.Backward(c.blocks) {
		if b.kind == "for" {
			return true
		}
		if b.define != "" {
			return false
		}
	}

	return false
}

func loopControl(action string) handler {
	return func(c *compiler, t token) error {
		if action == "break" && !t.hasArgs {
			if sw := c.currentSwitch(); sw != nil {
				sw.open = false

				return nil
			}
		}
		if !c.inLoop() {
			return c.errorf("@%s must be inside a loop in the same block: a @push, @section, or slot inside a loop renders apart from it", action)
		}
		if !t.hasArgs {
			c.action(action)

			return nil
		}
		cond, err := c.cond(t)
		if err != nil {
			return err
		}
		c.action("if " + cond)
		c.action(action)
		c.action("end")

		return nil
	}
}

// --- switch ---

type switchFrame struct {
	subject string
	// pending are the cases waiting for their content.
	pending []string
	def     bool
	// open reports whether a case's content is being written.
	open    bool
	started bool
}

func (c *compiler) currentSwitch() *switchFrame {
	if b := c.top(); b != nil && b.kind == "switch" {
		return b.sw
	}

	return nil
}

func switchDirective(c *compiler, t token) error {
	subject, err := c.single(t)
	if err != nil {
		return err
	}
	c.count++
	name := fmt.Sprintf("__switch%d", c.count)
	c.action(c.declare(name, subject))
	c.push(&block{kind: "switch", sw: &switchFrame{subject: "$" + name}})

	return nil
}

func caseDirective(c *compiler, t token) error {
	sw := c.currentSwitch()
	if sw == nil {
		return c.errorf("@case must be inside @switch")
	}
	values, err := c.args(t.args)
	if err != nil {
		return err
	}
	if len(values) == 0 {
		return c.errorf("@case takes one or more values")
	}
	// A case without @break ends where the next case starts.
	sw.open = false
	for _, value := range values {
		sw.pending = append(sw.pending, call("bladeEq", sw.subject, value))
	}

	return nil
}

func defaultDirective(c *compiler, t token) error {
	sw := c.currentSwitch()
	if sw == nil {
		return c.errorf("@default must be inside @switch")
	}
	sw.def = true
	sw.open = false

	return nil
}

// flushCases writes the pending cases of a switch once their content
// starts.
func (c *compiler) flushCases() error {
	sw := c.currentSwitch()
	if sw == nil || sw.open {
		return nil
	}
	if !sw.def && len(sw.pending) == 0 {
		return c.errorf("@switch's content must start with @case")
	}
	if sw.started {
		c.popScope()
	}
	prefix := "if "
	if sw.started {
		prefix = "else if "
	}
	switch {
	case sw.def:
		if sw.started {
			c.action("else")
		} else {
			c.action("if true")
		}
	case len(sw.pending) == 1:
		c.action(prefix + sw.pending[0])
	default:
		c.action(prefix + call("or", sw.pending...))
	}
	c.pushScope()
	sw.pending = nil
	sw.started = true
	sw.open = true

	return nil
}

func endSwitch(c *compiler, t token) error {
	b, err := c.pop("endswitch", "switch")
	if err != nil {
		return err
	}
	if b.sw.started {
		c.popScope()
		c.action("end")
	}

	return nil
}

// --- @go and @inject ---

// goDirective compiles Go statements that set variables and call
// functions, written as @go(statement) or @go … @endgo.
func goDirective(c *compiler, t token) error {
	statements, lines, err := parseStatements(t.args)
	if err != nil {
		var syntax *stmtError
		if errors.As(err, &syntax) {
			// An error at the end of the block is on its last statement.
			lines := strings.Split(strings.TrimRight(t.args, " \t\r\n"), "\n")
			line := min(syntax.line, len(lines))

			return &Error{Line: t.line + line - 1, Message: "@go: " + syntax.message}
		}

		return c.errorf("@go: %v", err)
	}
	for i, statement := range statements {
		if err := c.statement(statement); err != nil {
			return &Error{Line: t.line + lines[i] - 1, Message: fmt.Sprintf("@go: %v", err)}
		}
	}

	return nil
}

// assignOps are the functions of the assignment operators, such as +=.
var assignOps = map[gotoken.Token]string{
	gotoken.ADD_ASSIGN: "bladeAdd", gotoken.SUB_ASSIGN: "bladeSub", gotoken.MUL_ASSIGN: "bladeMul",
	gotoken.QUO_ASSIGN: "bladeDiv", gotoken.REM_ASSIGN: "bladeMod",
}

func (c *compiler) statement(statement ast.Stmt) error {
	emitter := &emitter{scope: c}
	switch s := statement.(type) {
	case *ast.AssignStmt:
		if len(s.Lhs) != len(s.Rhs) {
			return fmt.Errorf("assign one value to each variable")
		}
		values, err := emitter.emitAll(s.Rhs)
		if err != nil {
			return err
		}
		if len(values) > 1 {
			// Go evaluates every value before it assigns any, as a swap needs.
			for i, value := range values {
				values[i] = "$" + c.uniqueVar()
				c.action(values[i] + " := " + value)
			}
		}
		for i, lhs := range s.Lhs {
			if err := c.assign(lhs, s.Tok, values[i]); err != nil {
				return err
			}
		}
	case *ast.IncDecStmt:
		fn := map[gotoken.Token]string{gotoken.INC: "bladeAdd", gotoken.DEC: "bladeSub"}[s.Tok]
		id, ok := s.X.(*ast.Ident)
		if !ok || !c.visible(id.Name) {
			return fmt.Errorf("%s needs a variable the view set", s.Tok)
		}
		if err := c.changeable(id.Name); err != nil {
			return err
		}
		c.action("$" + id.Name + " = " + call(fn, "$"+id.Name, "1"))
	case *ast.ExprStmt:
		if _, ok := s.X.(*ast.CallExpr); !ok {
			return fmt.Errorf("a value on its own does nothing: set a variable, or call a function")
		}
		operand, err := emitter.emit(s.X)
		if err != nil {
			return err
		}
		c.action("$_ := " + operand)
	case *ast.DeclStmt:
		decl, ok := s.Decl.(*ast.GenDecl)
		if !ok || decl.Tok != gotoken.VAR {
			return fmt.Errorf("views declare variables, not types or constants")
		}
		for _, spec := range decl.Specs {
			v := spec.(*ast.ValueSpec)
			if len(v.Values) != len(v.Names) {
				return fmt.Errorf("give each variable a value, as in var total = 0")
			}
			for i, name := range v.Names {
				value, err := emitter.emit(v.Values[i])
				if err != nil {
					return err
				}
				c.action(c.declare(name.Name, value))
			}
		}
	case *ast.EmptyStmt:
	default:
		return fmt.Errorf("@go sets variables and calls functions: write @if, @for, and @switch for the rest")
	}

	return nil
}

// assign sets the variable lhs to value with the assignment operator op.
func (c *compiler) assign(lhs ast.Expr, op gotoken.Token, value string) error {
	id, ok := lhs.(*ast.Ident)
	if !ok {
		return fmt.Errorf("views set variables, not fields or items: build the value in Go")
	}
	name := id.Name
	if err := c.changeable(name); op != gotoken.DEFINE && err != nil {
		return err
	}
	switch {
	case name == "_":
		c.action("$_ := " + value)
	case op == gotoken.DEFINE:
		c.action(c.declare(name, value))
	case !c.visible(name):
		if isExported(name) {
			return fmt.Errorf("the view's data can't change: set a variable, as in %s := …", withFirst(name, unicode.ToLower))
		}

		return fmt.Errorf("undefined: %s: declare it with :=", name)
	case op == gotoken.ASSIGN:
		c.action("$" + name + " = " + value)
	default:
		fn, ok := assignOps[op]
		if !ok {
			return fmt.Errorf("the %s operator isn't supported in Blade views", op)
		}
		c.action("$" + name + " = " + call(fn, "$"+name, value))
	}

	return nil
}

// withFirst returns name with its first letter changed by change.
func withFirst(name string, change func(rune) rune) string {
	r, size := utf8.DecodeRuneInString(name)

	return string(change(r)) + name[size:]
}

func (c *compiler) uniqueVar() string {
	c.count++

	return fmt.Sprintf("__go%d", c.count)
}

func inject(c *compiler, t token) error {
	names, err := c.literalArgs(t)
	if err != nil {
		return err
	}
	if len(names) != 2 || !gotoken.IsIdentifier(names[0]) {
		return c.errorf("@inject takes a variable's name and a service's name, as in @inject(\"metrics\", \"Metrics\")")
	}
	name, value := names[0], "bladeInject "+quote(names[1])
	if len(c.scopes) == 1 {
		c.injects = append(c.injects, [2]string{name, value})
	}
	c.action(c.declare(name, value))

	return nil
}
