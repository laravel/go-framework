// Package head manages the tags rendered inside a page's <head> element,
// including the title, meta description, canonical link, robots directives,
// Open Graph tags, Twitter cards, and JSON-LD structured data. Because
// crawlers read only the initial HTML response, Laravel renders these tags on
// the server for both views and Inertia pages.
//
// Each page's head is built in layers. The application [Config] sets defaults,
// routes and route groups add their own metadata, and handlers call [Merge] to
// supply request-specific values:
//
//	func Show(r *web.Request) *web.Response {
//		post, err := model.FromRoute[models.Post](r, "post")
//		if err != nil {
//			return web.Fail(err)
//		}
//
//		head.Merge(r, head.Head{Title: post.Title, Description: post.Excerpt})
//
//		return web.View(views.PostsShow(post))
//	}
//
// Layouts render the accumulated tags through the head template helper
// ({{head}}), and Inertia root views receive them through the page's Head
// field. Call [Render] or [Tags] directly when building a custom response.
package head

import (
	"context"
	"maps"
	"slices"
	"sync"
)

// Head holds metadata for a page's <head> element at any layer: application
// defaults, route or group metadata, handler overrides, or error pages. Any
// field left at its zero value preserves the value from lower layers.
type Head struct {
	// Title is the page's <title>. It is formatted with TitleTemplate, such as
	// "About · Laravel", except in Config.Defaults where it renders verbatim
	// and replaces the application name on pages that set no title.
	Title string
	// TitleTemplate formats non-default titles, where %s stands for Title, such
	// as "%s | Laravel News". It must contain %s exactly once. The highest layer
	// with a non-empty template wins, defaulting to "%s · " followed by the
	// application name. Set "%s" to render titles without a suffix.
	TitleTemplate string
	// Description sets <meta name="description">. Open Graph and Twitter
	// descriptions fall back to it when not overridden.
	Description string
	// Canonical sets the page's canonical <link>, created with [CurrentURL] or
	// [CanonicalURL].
	Canonical *Canonical
	// Robots sets <meta name="robots">, such as "noindex, nofollow".
	Robots string
	// Type sets og:type, such as "website" or "article".
	Type string
	// SiteName sets og:site_name.
	SiteName string
	// Images sets the Open Graph images. A non-empty slice replaces images from
	// lower layers, and Twitter falls back to the first image.
	Images []Image
	// TwitterCard sets twitter:card, such as "summary" or "summary_large_image".
	// When set, Twitter title, description, and image tags fall back to the
	// corresponding Open Graph values.
	TwitterCard string
	// Meta holds additional <meta> tags keyed by tag name, such as "og:locale",
	// "article:author", or "twitter:site". Open Graph names render with a
	// property attribute and all other names render with a name attribute. An
	// entry overrides any tag generated from a struct field with the same name.
	Meta map[string]string
	// Links holds additional <link> tags, such as alternate language pages or
	// pagination links. A higher layer's link with the same Rel and Hreflang
	// replaces the lower layer's entry.
	Links []Link
	// Schemas holds JSON-LD structured data items, each rendered as a
	// <script type="application/ld+json"> element. Higher layers append to lower
	// layers, and identical encoded documents render only once.
	Schemas []Schema
}

// Schema represents JSON-LD structured data for a schema.org type. It must
// marshal as a JSON object of properties, and [Render] adds "@context" and
// "@type". The jsonld subpackage provides common types, or you can implement
// SchemaType on your own struct:
//
//	type JobPosting struct {
//		Title string `json:"title"`
//	}
//
//	func (JobPosting) SchemaType() string { return "JobPosting" }
//
// A schema with an empty @type or a null or empty value at any depth causes
// [Render] and [Tags] to return an error naming the offending field path, so
// omit unset fields with the omitzero JSON tag option.
type Schema interface {
	SchemaType() string
}

// Image describes an Open Graph image tag. Relative paths such as
// "/images/hero.jpg" are resolved to full URLs against [Page.Root].
type Image struct {
	// URL is the image's absolute URL or application-relative path.
	URL string
	// Alt is the accessible description rendered in og:image:alt and
	// twitter:image:alt.
	Alt string
	// Width is the image width in pixels, rendered when both Width and Height
	// are positive.
	Width int
	// Height is the image height in pixels, rendered when both Width and Height
	// are positive.
	Height int
}

// Link describes a <link> element. Relative paths in Href are resolved to full
// URLs against [Page.Root].
type Link struct {
	// Rel is the link relation, such as "alternate", "prev", or "next".
	Rel string
	// Href is the target URL or application-relative path.
	Href string
	// Hreflang is the language code of the linked page, such as "fr".
	Hreflang string
}

// Canonical describes a page's canonical <link> element, constructed with
// [CurrentURL] or [CanonicalURL].
type Canonical struct {
	url  string
	keep []string
}

// CurrentURL returns a [Canonical] pointing to the current request URL without
// its query string, preserving only the query parameters listed in keep (such
// as "page" for paginated listings). For example, /posts?utm_source=news
// resolves to /posts.
func CurrentURL(keep ...string) *Canonical {
	return &Canonical{keep: keep}
}

// CanonicalURL returns a [Canonical] pointing to an explicit URL or an
// application-relative path such as "/posts/1".
func CanonicalURL(url string) *Canonical {
	return &Canonical{url: url}
}

// Paginator supplies the neighboring page URLs for [Paginated]. Every
// paginator in package pagination implements it.
type Paginator interface {
	PreviousPageURL() string
	NextPageURL() string
}

// Paginated returns a [Head] with the paginator's canonical query parameter
// and any prev and next pagination links:
//
//	head.Merge(r, head.Paginated(posts))
//
// It keeps the paginator's page query parameter (such as "page" or "cursor")
// in the canonical link and adds rel="prev" and rel="next" links when those
// pages exist.
func Paginated(p Paginator) Head {
	pageName := "page"
	if named, ok := p.(interface{ PageName() string }); ok {
		if name := named.PageName(); name != "" {
			pageName = name
		}
	}

	h := Head{Canonical: CurrentURL(pageName)}
	if prev := p.PreviousPageURL(); prev != "" {
		h.Links = append(h.Links, Link{Rel: "prev", Href: prev})
	}
	if next := p.NextPageURL(); next != "" {
		h.Links = append(h.Links, Link{Rel: "next", Href: next})
	}

	return h
}

// Config holds the application-wide head metadata that every page starts from.
type Config struct {
	// Defaults supplies the baseline [Head] for every page.
	Defaults Head
	// Errors returns the [Head] applied to error pages for the given HTTP status
	// code, such as robots rules that exclude error pages from search results.
	// Its fields override route and handler metadata. Error pages default their
	// title to the HTTP status text (such as "Not Found") and omit any canonical
	// link unless Errors sets one.
	Errors func(status int) Head
}

type contextKey struct{}

// state is the head of one request: the application's metadata and what
// routes and handlers merged.
type state struct {
	config Config
	page   Page

	mu     sync.Mutex
	merged Head
	status int
}

// NewContext attaches fresh head state for a single request to ctx, starting
// from cfg and page. Laravel calls NewContext automatically for every request
// it handles.
func NewContext(ctx context.Context, cfg Config, page Page) context.Context {
	return context.WithValue(ctx, contextKey{}, &state{config: cfg, page: page})
}

func from(ctx context.Context, caller string) *state {
	st, ok := ctx.Value(contextKey{}).(*state)
	if !ok {
		panic("head." + caller + " needs the context of a request that Laravel handles: pass r, or the ctx that a handler or middleware passes on")
	}

	return st
}

// Merge overlays h onto the head metadata for the request carried by ctx. In a
// handler, pass r directly. Later calls override earlier ones, so handler
// metadata takes precedence over middleware and route metadata. Call Merge
// before the response renders, which happens when a handler returns a view or
// Inertia response.
//
// Merge panics if ctx does not belong to a request handled by Laravel.
func Merge(ctx context.Context, h Head) {
	st := from(ctx, "Merge")
	st.mu.Lock()
	defer st.mu.Unlock()

	st.merged = overlay(st.merged, h)
}

// ErrorPage marks the request carried by ctx as an error page with the given
// HTTP status code. The rendered head takes its default title from the status
// text and overlays [Config.Errors] on top of any route or handler metadata.
// Laravel calls ErrorPage for error views and Inertia error responses, and
// custom error responses may call it too.
//
// ErrorPage panics if ctx does not belong to a request handled by Laravel.
func ErrorPage(ctx context.Context, status int) {
	st := from(ctx, "ErrorPage")
	st.mu.Lock()
	defer st.mu.Unlock()

	st.status = status
}

// overlay returns low with high's values over it.
func overlay(low, high Head) Head {
	merged := low
	for _, field := range []struct{ low, high *string }{
		{&merged.Title, &high.Title},
		{&merged.TitleTemplate, &high.TitleTemplate},
		{&merged.Description, &high.Description},
		{&merged.Robots, &high.Robots},
		{&merged.Type, &high.Type},
		{&merged.SiteName, &high.SiteName},
		{&merged.TwitterCard, &high.TwitterCard},
	} {
		if *field.high != "" {
			*field.low = *field.high
		}
	}
	if high.Canonical != nil {
		merged.Canonical = high.Canonical
	}
	if len(high.Images) > 0 {
		merged.Images = slices.Clone(high.Images)
	}

	if len(high.Meta) > 0 {
		merged.Meta = maps.Clone(low.Meta)
		if merged.Meta == nil {
			merged.Meta = map[string]string{}
		}
		maps.Copy(merged.Meta, high.Meta)
	}

	if len(high.Schemas) > 0 {
		merged.Schemas = append(slices.Clone(low.Schemas), high.Schemas...)
	}

	merged.Links = slices.Clone(low.Links)
	for _, link := range high.Links {
		at := slices.IndexFunc(merged.Links, func(l Link) bool { return l.Rel == link.Rel && l.Hreflang == link.Hreflang })
		if at >= 0 {
			merged.Links[at] = link
		} else {
			merged.Links = append(merged.Links, link)
		}
	}

	return merged
}
