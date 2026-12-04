// Package blade registers what an application's Blade views use: class
// components, custom directives, and the values that @inject and exposed
// names give views. Blade views are the .blade.html and .blade.txt files under
// resources/views, which Laravel compiles to html/template and renders like
// any other view.
//
// Pass the extensions to the Blade option in bootstrap/app.go:
//
//	Blade: []blade.Extension{
//		blade.Component[components.Alert]("alert"),
//		blade.Directive("money", func(args *blade.Args) (string, error) {
//			return "{{money " + args.Expr(0) + "}}", args.Err()
//		}),
//		blade.If("disk", func(ctx context.Context, name string) bool {
//			return config.From(ctx).Filesystems.Default == name
//		}),
//	},
package blade

import (
	"bytes"
	"context"
	"fmt"
	"html/template"
	"reflect"

	"go.laravel.com/internal/bladec"
	"go.laravel.com/internal/bladert"
	"go.laravel.com/internal/scope"
	"go.laravel.com/web"
)

// An Extension adds to what Blade views can use.
type Extension interface {
	apply(r *bladert.Registry)
}

type extension func(r *bladert.Registry)

func (e extension) apply(r *bladert.Registry) { e(r) }

// Registry returns the registry of the extensions, for the framework.
func Registry(extensions ...Extension) *bladert.Registry {
	r := bladert.NewRegistry()
	for _, e := range extensions {
		e.apply(r)
	}

	return r
}

// Component registers the struct type T as a class component, which a tag
// such as <x-alert> renders. T embeds view.Component, and its exported
// fields are props that the tag's attributes set: a field named AlertType
// takes alert-type, or the name in its tag, as in `prop:"type"`, and
// `prop:"type,required"` fails the view when the tag doesn't set it.
//
// A component may have these methods on its pointer:
//
//   - Mount(ctx context.Context) error runs after the props are set, so it
//     can read services.
//   - ShouldRender(ctx context.Context) bool skips the component when false.
//   - View() string names the view, which is components.<name> otherwise.
//   - Template() string writes the Blade view inline.
//
// Its view reads the props and methods by name, as Type and IsError(), and
// the tag's other attributes and slots as Attributes and Slot.
func Component[T any](name string) Extension {
	return extension(func(r *bladert.Registry) {
		r.AddComponent(name, reflect.TypeFor[T]())
	})
}

// Args are a custom directive's arguments, as the view wrote them.
type Args struct {
	raw     string
	parts   []string
	compile func(expr string) (string, error)
	err     error
}

// Raw returns the arguments as the view wrote them.
func (a *Args) Raw() string {
	return a.raw
}

// Len returns the number of arguments.
func (a *Args) Len() int {
	return len(a.parts)
}

// Expr returns argument i compiled into a template operand, which the
// directive's template source may pass to a function. A mistake in the
// argument is kept for [Args.Err].
func (a *Args) Expr(i int) string {
	if i >= len(a.parts) {
		a.setErr(fmt.Errorf("the directive needs at least %d arguments", i+1))
		return `""`
	}
	operand, err := a.compile(a.parts[i])
	a.setErr(err)

	return operand
}

// Exprs returns every argument compiled into a template operand.
func (a *Args) Exprs() []string {
	operands := make([]string, len(a.parts))
	for i := range a.parts {
		operands[i] = a.Expr(i)
	}

	return operands
}

// Err returns the first mistake that compiling an argument found.
func (a *Args) Err() error {
	return a.err
}

func (a *Args) setErr(err error) {
	if a.err == nil {
		a.err = err
	}
}

// Directive registers a custom directive, such as @money(order.Total()). compile
// returns the html/template source that the directive stands for, which may
// call the functions views have, such as those in ViewFuncs:
//
//	blade.Directive("money", func(args *blade.Args) (string, error) {
//		return "{{money " + args.Expr(0) + "}}", args.Err()
//	})
//
// The source is parsed with the view, so html/template escapes the values
// it writes as it does any other. Views compile in parallel, so compile may
// run for several views at once.
func Directive(name string, compile func(args *Args) (string, error)) Extension {
	return extension(func(r *bladert.Registry) {
		r.AddDirective(name, func(raw string, expr func(string) (string, error)) (string, error) {
			args := &Args{raw: raw, parts: bladec.SplitArgs(raw), compile: expr}
			source, err := compile(args)
			if err == nil {
				err = args.err
			}

			return source, err
		})
	})
}

// If registers a custom if directive: @name(args) renders its content when
// condition returns true, and @elsename, @unlessname, and @endname work as
// @elseif, @unless, and @endif do. condition is a function returning a
// bool, whose first parameter may be the render's context.Context:
//
//	blade.If("disk", func(ctx context.Context, name string) bool {
//		return config.From(ctx).Filesystems.Default == name
//	})
func If(name string, condition any) Extension {
	return extension(func(r *bladert.Registry) {
		r.AddIf(name, condition)
	})
}

// Stringable registers how {{ }} displays a type you don't own, as a
// function of one value returning a string. Types with a String method
// display with it already.
//
//	blade.Stringable(func(m money.Money) string { return m.Format("en_GB") })
func Stringable(format any) Extension {
	return extension(func(r *bladert.Registry) {
		r.AddStringable(format)
	})
}

// Precompile registers a function that changes every Blade view's source
// before it compiles. Views compile in parallel, so change may run for
// several views at once.
func Precompile(change func(source string) string) Extension {
	return extension(func(r *bladert.Registry) {
		r.AddPrecompiler(change)
	})
}

// Expose gives every view values and functions under a name, which a
// view reads as Name.Member, as Go code reads a package:
//
//	blade.Expose("OrderStatus", map[string]any{"Shipped": enums.Shipped})
//
//	@if (order.Status == OrderStatus.Shipped) … @endif
//
// A function member is called as Name.Member(args), and may take the
// render's context.Context first.
func Expose(name string, members map[string]any) Extension {
	return extension(func(r *bladert.Registry) {
		r.AddExposed(name, members)
	})
}

// Inject registers a value that @inject("variable", "name") gives views.
// Without it, @inject resolves a field of your services, such as Metrics,
// a package's services by type name, or config, db, or storage.
func Inject(name string, resolve func(ctx context.Context) any) Extension {
	return extension(func(r *bladert.Registry) {
		r.AddInject(name, resolve)
	})
}

// Render renders a Blade template written as a string with data, with the
// application's views, components, and directives. Each source compiles
// once and stays compiled until the views reload, so pass sources from a
// fixed set rather than building them from data.
func Render(ctx context.Context, source string, data any) (template.HTML, error) {
	views, ok := scope.Find[interface{ Views() web.Views }](ctx)
	if !ok {
		return "", fmt.Errorf("blade.Render needs the application's context")
	}
	renderer, ok := views.Views().(interface {
		RenderString(ctx context.Context, w *bytes.Buffer, source string, data any) error
	})
	if !ok {
		return "", fmt.Errorf("blade.Render needs the application's views")
	}
	var html bytes.Buffer
	err := renderer.RenderString(ctx, &html, source, data)

	return template.HTML(html.String()), err
}
