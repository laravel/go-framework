package laravel_test

import (
	"strings"
	"testing"
	"testing/fstest"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/inertia"
	"go.laravel.com/lang"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

func TestAMiddlewareTranslatesARequestIntoItsLocale(t *testing.T) {
	setLocale := web.MiddlewareFunc(func(r *web.Request, next web.Next) *web.Response {
		return next(r.WithContext(lang.WithLocale(r, r.URL.Query().Get("locale"))))
	})
	client := laraveltest.New(t, laravel.Options{
		Lang: fstest.MapFS{
			"en/messages.json":    {Data: []byte(`{"welcome": "Welcome, :name", "items": ":count item|:count items"}`)},
			"pt_BR/messages.json": {Data: []byte(`{"welcome": "Bem-vindo, :name"}`)},
		},
		Views: fstest.MapFS{"welcome.html": {Data: []byte(`<html lang="{{locale}}"><h1>{{__ "messages.welcome" "name" .}}</h1><p>{{transChoice "messages.items" 3}}</p></html>`)}},
		Middleware: func(m *laravel.Middleware, _ *config.Config) {
			m.Web.Append(setLocale)
		},
		Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.View("/", "welcome", "<Taylor>")
			route.Get("/greeting", func(r *web.Request) *web.Response {
				return web.Text(lang.Get(r, "messages.welcome", "name", "Taylor"))
			})
		}},
	})

	client.Get("/").AssertOK().AssertSeeHTML(`<html lang="en"><h1>Welcome, &lt;Taylor&gt;</h1><p>3 items</p></html>`)
	client.Get("/?locale=pt_BR").AssertOK().AssertSeeHTML(`<html lang="pt-BR"><h1>Bem-vindo, &lt;Taylor&gt;</h1><p>3 items</p></html>`)
	client.Get("/greeting?locale=pt_BR").AssertOK().AssertSee("Bem-vindo, Taylor")
}

func TestInertiaPagesAreTranslatedIntoTheRequestsLocale(t *testing.T) {
	setLocale := web.MiddlewareFunc(func(r *web.Request, next web.Next) *web.Response {
		return next(r.WithContext(lang.WithLocale(r, r.URL.Query().Get("locale"))))
	})
	share := func(r *web.Request) (inertia.Props, error) {
		return inertia.Props{"nav": map[string]string{"home": lang.Get(r, "messages.nav.home")}}, nil
	}
	client := laraveltest.New(t, laravel.Options{
		Lang: fstest.MapFS{
			"en/messages.json":    {Data: []byte(`{"nav": {"home": "Home"}, "welcome": "Welcome, :name"}`)},
			"pt_BR/messages.json": {Data: []byte(`{"nav": {"home": "Início"}, "welcome": "Bem-vindo, :name"}`)},
		},
		Views: fstest.MapFS{"app.html": {Data: []byte(`<html lang="{{locale}}"><title>{{__ "messages.nav.home"}}</title>{{.Body}}</html>`)}},
		Middleware: func(m *laravel.Middleware, _ *config.Config) {
			m.Web.Append(setLocale, inertia.Middleware{Share: share})
		},
		Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.Get("/", func(r *web.Request) *web.Response {
				return inertia.Render("Welcome", inertia.Props{"greeting": lang.Get(r, "messages.welcome", "name", "Taylor")})
			})
		}},
	})

	client.Get("/").AssertSee(`<html lang="en"><title>Home</title>`).
		AssertInertia("Welcome").AssertProp("nav.home", "Home").AssertProp("greeting", "Welcome, Taylor")
	client.Get("/?locale=pt_BR").AssertSee(`<html lang="pt-BR"><title>Início</title>`).
		AssertInertia("Welcome").AssertProp("nav.home", "Início").AssertProp("greeting", "Bem-vindo, Taylor")
	// An Inertia visit gets the page as JSON, translated the same way.
	client.WithHeader("X-Inertia", "true").WithHeader("X-Requested-With", "XMLHttpRequest").Get("/?locale=pt_BR").
		AssertInertia("Welcome").AssertProp("nav.home", "Início")
}

func TestNewReportsTranslationFilesItCantRead(t *testing.T) {
	_, err := laravel.New(laravel.Options{
		Config: laraveltest.Config(),
		Lang:   fstest.MapFS{"es/messages.json": {Data: []byte(`{"count": 1}`)}},
	})
	if want := "lang: es/messages.json sets count to 1, which isn't a string"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("New returned %v, want an error that contains %q", err, want)
	}
}
