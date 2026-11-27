package laravel_test

import (
	"context"
	"io/fs"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/head"
	"go.laravel.com/head/jsonld"
	"go.laravel.com/inertia"
	"go.laravel.com/internal/testviews"
	"go.laravel.com/laraveltest"
	"go.laravel.com/pagination"
	"go.laravel.com/routing"
	"go.laravel.com/web"
	"go.laravel.com/webtest"
)

// errorViews are the test views, with a page for every error that shows
// the head alone.
func errorViews() fs.FS {
	views := fstest.MapFS{"errors/4xx.html": {Data: []byte(`<head>{{head}}</head>`)}}
	for _, name := range []string{"page.html", "app.html"} {
		data, _ := fs.ReadFile(testviews.Files, name)
		views[name] = &fstest.MapFile{Data: data}
	}

	return views
}

func headApp(t *testing.T) *webtest.Client {
	cfg := laraveltest.Config()
	cfg.App.Name = "Laravel"
	cfg.App.Debug = false

	return laraveltest.New(t, laravel.Options{
		Config: cfg,
		Head: head.Config{
			Defaults: head.Head{
				Description: "Build something great.",
				Canonical:   head.CurrentURL("page"),
				Type:        "website",
				SiteName:    "Laravel",
				TwitterCard: "summary_large_image",
			},
			Errors: func(status int) head.Head {
				return head.Head{Robots: "noindex"}
			},
		},
		Views: errorViews(),
		Middleware: func(m *laravel.Middleware, _ *config.Config) {
			m.Web.Append(inertia.Middleware{})
		},
		Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.View("/about", "page", "").WithHead(head.Head{Title: "About", Description: "Who we are."})
			route.View("/contact", "page", "Contact")
			route.Get("/posts/{post}", func(r *web.Request) *web.Response {
				head.Merge(r, head.Head{
					Title:  "Hello <World>",
					Images: []head.Image{{URL: "/images/hero.jpg", Alt: `Taylor's "sunrise"`, Width: 1200, Height: 630}},
					Meta:   map[string]string{"twitter:title": "Hello"},
				})
				return web.View("page", "")
			})

			admin := route.Prefix("/admin").WithHead(head.Head{Robots: "noindex, nofollow", TitleTemplate: "%s · Admin", Description: "Group"})
			admin.Get("/posts", func(r *web.Request) *web.Response {
				head.Merge(r, head.Head{Title: "Posts"})
				head.Merge(r, head.Head{Description: "Handler"})
				return web.View("page", "")
			}).WithHead(head.Head{Description: "Route", Title: "Route"})

			route.Get("/dashboard", func(r *web.Request) *web.Response {
				head.Merge(r, head.Head{Title: "Dashboard"})
				return inertia.Render("Dashboard", inertia.Props{"stats": inertia.Optional(func(ctx context.Context) (any, error) { return 7, nil })})
			})
			route.Get("/clash", func(*web.Request) *web.Response {
				return inertia.Render("Dashboard", inertia.Props{"head": "mine"})
			})
			route.Get("/template", func(r *web.Request) *web.Response {
				head.Merge(r, head.Head{Title: "Posts", TitleTemplate: "Posts"})
				return web.View("page", "")
			})
		}},
	}).Client
}

func TestAPagesHeadLayersItsDefaultsRoutesAndHandler(t *testing.T) {
	client := headApp(t)

	client.Get("/posts/1?utm_source=news&page=2").AssertOK().
		AssertTitle("Hello <World> · Laravel").
		AssertMeta("description", "Build something great.").
		AssertLink("canonical", "http://example.com/posts/1?page=2").
		AssertMeta("og:type", "website").
		AssertMeta("og:site_name", "Laravel").
		AssertMeta("og:title", "Hello <World> · Laravel").
		AssertMeta("og:description", "Build something great.").
		AssertMeta("og:image", "http://example.com/images/hero.jpg").
		AssertMeta("og:image:alt", `Taylor's "sunrise"`).
		AssertMeta("og:image:width", "1200").
		AssertMeta("twitter:card", "summary_large_image").
		AssertMeta("twitter:title", "Hello").
		AssertMeta("twitter:description", "Build something great.").
		AssertMeta("twitter:image", "http://example.com/images/hero.jpg").
		AssertMetaMissing("robots").
		AssertSee(`<meta property="og:title" content="Hello &lt;World&gt; · Laravel">`).
		AssertSee(`<meta property="og:image:alt" content="Taylor&#039;s &quot;sunrise&quot;">`)

	// A route's metadata, and a title the layout gives the head.
	client.Get("/about").AssertTitle("About · Laravel").AssertMeta("description", "Who we are.")
	client.Get("/contact").AssertTitle("Contact · Laravel").AssertMeta("description", "Build something great.")

	// The handler wins over the route, which wins over its group.
	client.Get("/admin/posts").AssertTitle("Posts · Admin").
		AssertMeta("description", "Handler").
		AssertMeta("robots", "noindex, nofollow")

	// An error page takes its title from the status and its metadata from
	// the errors' head, without a canonical link.
	client.Get("/nothing-here").AssertNotFound().AssertTitle("Not Found · Laravel").
		AssertMeta("robots", "noindex").
		AssertDontSee(`rel="canonical"`)

	// A title template without %s fails the render.
	client.Get("/template").AssertStatus(http.StatusInternalServerError)
}

func TestInertiaPagesCarryTheirHead(t *testing.T) {
	client := headApp(t)

	page := client.Get("/dashboard").AssertOK().AssertInertia("Dashboard").
		AssertTitle("Dashboard · Laravel").
		AssertSee(`<head><title data-inertia="title">Dashboard · Laravel</title>`)

	client.WithHeader("X-Inertia", "true").Get("/dashboard").
		AssertTitle("Dashboard · Laravel").
		AssertMeta("og:title", "Dashboard · Laravel")

	// A partial reload leaves the head out, and the client keeps the last.
	page.ReloadOnly("stats").AssertProp("stats", 7).AssertPropMissing("head")

	// A page prop can't replace the head.
	client.Get("/clash").AssertStatus(http.StatusInternalServerError)
}

type jobPosting struct {
	Title    string `json:"title"`
	Location string `json:"jobLocation,omitzero"`
}

func (jobPosting) SchemaType() string { return "JobPosting" }

func TestSchemasRenderAsJSONLD(t *testing.T) {
	schemaApp := func(schemas ...head.Schema) *webtest.Client {
		cfg := laraveltest.Config()
		cfg.App.Debug = false

		return laraveltest.New(t, laravel.Options{
			Config: cfg,
			Head:   head.Config{Defaults: head.Head{Schemas: []head.Schema{jsonld.WebSite{Name: "Laravel", URL: "https://example.com"}}}},
			Views:  errorViews(),
			Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
				route.Get("/page", func(r *web.Request) *web.Response {
					head.Merge(r, head.Head{Schemas: schemas})
					return web.View("page", "")
				})
			}},
		}).Client
	}

	product := jsonld.Product{
		Name:   "Shoes </script>",
		Brand:  &jsonld.Brand{Name: "Acme"},
		Offers: &jsonld.Offer{Price: "49.99", Currency: "USD", Availability: jsonld.InStock},
	}
	res := schemaApp(
		product,
		jsonld.Breadcrumbs{{Name: "Home", URL: "https://example.com"}, {Name: "Shop", URL: "https://example.com/shop"}},
		jsonld.Thing{"@type": "Recipe", "name": "Pancakes", "recipeYield": 4},
		jobPosting{Title: "Go developer"},
		// The same schema twice renders once.
		jobPosting{Title: "Go developer"},
	).Get("/page").AssertOK()

	res.AssertSee(`<script type="application/ld+json">{"@context":"https://schema.org","@type":"WebSite","name":"Laravel","url":"https://example.com"}</script>`).
		AssertSee(`{"@context":"https://schema.org","@type":"Product","brand":{"@type":"Brand","name":"Acme"},"name":"Shoes \u003c/script\u003e","offers":{"@type":"Offer","availability":"https://schema.org/InStock","price":"49.99","priceCurrency":"USD"}}`).
		AssertSee(`{"@context":"https://schema.org","@type":"BreadcrumbList","itemListElement":[{"@type":"ListItem","position":1,"name":"Home","item":"https://example.com"},{"@type":"ListItem","position":2,"name":"Shop","item":"https://example.com/shop"}]}`).
		AssertSee(`{"@context":"https://schema.org","@type":"Recipe","name":"Pancakes","recipeYield":4}`).
		AssertDontSee("Shoes </script>")
	if n := strings.Count(res.Body, `"@type":"JobPosting"`); n != 1 {
		t.Errorf("the job posting rendered %d times: %s", n, res.Body)
	}

	// An empty value, or an empty type, fails the render.
	for _, schema := range []head.Schema{
		jsonld.Thing{"@type": "Recipe", "ingredients": []string{"eggs", ""}},
		jsonld.Thing{"name": "Untyped"},
	} {
		schemaApp(schema).Get("/page").AssertStatus(http.StatusInternalServerError)
	}
}

func TestPaginatedHeadSetsCanonicalAndNeighborLinks(t *testing.T) {
	cfg := laraveltest.Config()
	cfg.App.Name = "Laravel"

	client := laraveltest.New(t, laravel.Options{
		Config: cfg,
		Head:   head.Config{Defaults: head.Head{Canonical: head.CurrentURL()}},
		Views:  errorViews(),
		Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.Get("/posts", func(r *web.Request) *web.Response {
				posts := pagination.New([]string{"a", "b"}, 6, r.Page(2))
				head.Merge(r, head.Paginated(posts))

				return web.View("page", "")
			})
			route.Get("/articles", func(r *web.Request) *web.Response {
				articles := pagination.NewSimple([]string{"a", "b", "c"}, r.PageNamed("p", 2))
				head.Merge(r, head.Paginated(articles))

				return web.View("page", "")
			})
			route.Get("/feed", func(r *web.Request) *web.Response {
				prev := pagination.Cursor{Values: map[string]any{"id": int64(10)}, Before: true}
				next := pagination.Cursor{Values: map[string]any{"id": int64(20)}}
				items := pagination.NewCursor([]string{"a", "b"}, r.Page(2), prev, next)
				head.Merge(r, head.Paginated(items))

				return web.View("page", "")
			})
		}},
	}).Client

	// First page has next, no prev.
	client.Get("/posts?page=1&utm_source=news").AssertOK().
		AssertLink("canonical", "http://example.com/posts?page=1").
		AssertLinkMissing("prev").
		AssertLink("next", "http://example.com/posts?page=2")

	// Middle page has both prev and next.
	client.Get("/posts?page=2&utm_source=news").AssertOK().
		AssertLink("canonical", "http://example.com/posts?page=2").
		AssertLink("prev", "http://example.com/posts?page=1").
		AssertLink("next", "http://example.com/posts?page=3")

	// Last page has prev, no next.
	client.Get("/posts?page=3").AssertOK().
		AssertLink("canonical", "http://example.com/posts?page=3").
		AssertLink("prev", "http://example.com/posts?page=2").
		AssertLinkMissing("next")

	// Custom page name is preserved in canonical and links.
	client.Get("/articles?p=2&utm_source=news").AssertOK().
		AssertLink("canonical", "http://example.com/articles?p=2").
		AssertLink("prev", "http://example.com/articles?p=1").
		AssertLink("next", "http://example.com/articles?p=3")

	// Cursor paginator preserves the cursor query parameter.
	nextCursor := pagination.Cursor{Values: map[string]any{"id": int64(20)}}.String()
	prevCursor := pagination.Cursor{Values: map[string]any{"id": int64(10)}, Before: true}.String()
	client.Get("/feed?cursor="+nextCursor+"&utm_source=news").AssertOK().
		AssertLink("canonical", "http://example.com/feed?cursor="+nextCursor).
		AssertLink("prev", "http://example.com/feed?cursor="+prevCursor).
		AssertLink("next", "http://example.com/feed?cursor="+nextCursor)
}
