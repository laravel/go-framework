package laravel_test

import (
	"context"
	"net/url"
	"testing"
	"testing/fstest"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/blade"
	"go.laravel.com/config"
	"go.laravel.com/internal/testviews"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

type bladeServices struct {
	Greeter *greeter
}

type greeter struct{ greeting string }

func (g *greeter) Greet(ctx context.Context, name string) string { return g.greeting + ", " + name }

func bladeApp() laravel.Options {
	views := fstest.MapFS{
		"form.blade.html": {Data: []byte(`<form method="POST" action="/posts">@csrf @method("PUT")
<input name="title" value="{{ old("title", "Draft") }}">
@error("title")<p class="error">{{ message }}</p>@enderror
@if (errors.Any())<b>{{ errors.Count() }} errors</b>@endif
</form>`)},
		"home.blade.html": {Data: []byte(`@auth<p>Hi {{ user().Name }}</p>@endauth
@guest<a href="/login">Log in</a>@endguest
@session("status")<div>{{ value }}</div>@endsession
@env("testing")<i>testing</i>@endenv
@inject("greeter", "Greeter")
{{ greeter.Greet("Taylor") }}
{{ config().App.Name }}`)},
	}

	return laravel.Options{
		Config:   laraveltest.Config(),
		Views:    views,
		Services: func(*config.Env, *laravel.App) any { return &bladeServices{Greeter: &greeter{"Hello"}} },
		Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.View("/form", "form", nil)
			route.Post("/posts", func(r *web.Request) *web.Response {
				if _, err := r.Validate[titled](); err != nil {
					return web.Fail(err)
				}
				return web.NoContent()
			})
			route.View("/home", "home", nil).Middleware(auth.Session[testviews.Member]{})
			route.Post("/status", func(r *web.Request) *web.Response {
				return web.Redirect("/home").With("status", "Saved!")
			})
			route.Get("/inline", func(r *web.Request) *web.Response {
				html, err := blade.Render(r, "<b>{{ upper(Name) }}</b>", map[string]any{"Name": "go"})
				if err != nil {
					return web.Fail(err)
				}
				return web.HTML(string(html))
			})
		}},
	}
}

func TestBladeViewsReadTheRequest(t *testing.T) {
	client := laraveltest.New(t, bladeApp()).WithoutRedirects().WithHeader("Referer", "http://localhost/form")

	client.Get("/form").AssertOK().
		AssertSee(`name="_token"`).
		AssertSee(`<input type="hidden" name="_method" value="PUT">`).
		AssertSee(`value="Draft"`).
		AssertDontSee(`class="error"`)

	client.Post("/posts", url.Values{"title": {"<b>"}}).AssertRedirect("/form")
	client.Get("/form").AssertOK().
		AssertSee(`value="&lt;b&gt;"`).
		AssertSee(`<p class="error">The title field must be at least 5 characters.</p>`).
		AssertSee(`<b>1 errors</b>`)
}

func TestBladeViewsKnowTheUserSessionAndServices(t *testing.T) {
	client := laraveltest.New(t, bladeApp())

	client.Get("/home").AssertOK().
		AssertSee(`<a href="/login">Log in</a>`).
		AssertDontSee("Hi ").
		AssertSee("<i>testing</i>").
		AssertSee("Hello, Taylor")
	client.ActingAs(&testviews.Member{ID: 1, Name: "Taylor"}).Get("/home").AssertOK().
		AssertSee("<p>Hi Taylor</p>").
		AssertDontSee("Log in")

	client.WithoutRedirects().Post("/status", nil).AssertRedirect("/home")
	client.Get("/home").AssertSee("<div>Saved!</div>")
}

func TestBladeRendersInlineTemplates(t *testing.T) {
	laraveltest.New(t, bladeApp()).Get("/inline").AssertOK().AssertSee("<b>GO</b>")
}

type bladePackage struct{}

func (bladePackage) Register(app *laravel.Registrar) error {
	app.Blade(blade.Directive("shout", func(args *blade.Args) (string, error) {
		return "{{upper " + args.Expr(0) + "}}", args.Err()
	}))
	app.Views("billing", fstest.MapFS{"invoice.blade.html": {Data: []byte(`@shout("paid")`)}})

	return nil
}

func TestPackagesRegisterBladeDirectives(t *testing.T) {
	options := bladeApp()
	options.Packages = []laravel.Package{bladePackage{}}
	options.Routes.Web = func(route *routing.Router, _ *config.Config) { route.View("/invoice", "billing::invoice", nil) }

	laraveltest.New(t, options).Get("/invoice").AssertOK().AssertSee("PAID")
}
