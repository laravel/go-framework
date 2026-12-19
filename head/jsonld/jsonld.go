// Package jsonld provides common schema.org types for JSON-LD structured data
// that search engines use to render rich results, such as product prices and
// availability. Pass them in [go.laravel.com/head.Head.Schemas]:
//
//	head.Merge(r, head.Head{Schemas: []head.Schema{
//		jsonld.Product{
//			Name:   "Running shoes",
//			Offers: &jsonld.Offer{Price: "49.99", Currency: "USD", Availability: jsonld.InStock},
//		},
//	}})
//
// Fields left at their zero value are omitted from the encoded JSON. For
// schema.org types not listed in this package, use [Thing] or define a struct
// that implements SchemaType.
package jsonld

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"time"
)

// Thing represents an arbitrary schema.org object as a property map with its
// schema.org type stored under the "@type" key:
//
//	jsonld.Thing{"@type": "Recipe", "name": "Pancakes", "recipeYield": 4}
type Thing map[string]any

// SchemaType returns the "@type" string stored in t, or an empty string if
// absent.
func (t Thing) SchemaType() string {
	kind, _ := t["@type"].(string)

	return kind
}

// Article represents a schema.org Article, such as a news story or essay.
type Article struct {
	Headline      string        `json:"headline,omitzero"`
	Description   string        `json:"description,omitzero"`
	Image         string        `json:"image,omitzero"`
	URL           string        `json:"url,omitzero"`
	Author        *Person       `json:"author,omitzero"`
	Publisher     *Organization `json:"publisher,omitzero"`
	DatePublished time.Time     `json:"datePublished,omitzero"`
	DateModified  time.Time     `json:"dateModified,omitzero"`
}

// SchemaType returns "Article".
func (Article) SchemaType() string { return "Article" }

// MarshalJSON encodes a as a JSON-LD object with "@type": "Article".
func (a Article) MarshalJSON() ([]byte, error) {
	type plain Article
	return typed(a.SchemaType(), plain(a))
}

// BlogPosting represents a schema.org BlogPosting.
type BlogPosting Article

// SchemaType returns "BlogPosting".
func (BlogPosting) SchemaType() string { return "BlogPosting" }

// MarshalJSON encodes p as a JSON-LD object with "@type": "BlogPosting".
func (p BlogPosting) MarshalJSON() ([]byte, error) {
	type plain BlogPosting
	return typed(p.SchemaType(), plain(p))
}

// Product represents a schema.org Product offered for sale.
type Product struct {
	Name        string `json:"name,omitzero"`
	Description string `json:"description,omitzero"`
	Image       string `json:"image,omitzero"`
	SKU         string `json:"sku,omitzero"`
	Brand       *Brand `json:"brand,omitzero"`
	Offers      *Offer `json:"offers,omitzero"`
}

// SchemaType returns "Product".
func (Product) SchemaType() string { return "Product" }

// MarshalJSON encodes p as a JSON-LD object with "@type": "Product".
func (p Product) MarshalJSON() ([]byte, error) {
	type plain Product
	return typed(p.SchemaType(), plain(p))
}

// Offer represents a schema.org Offer to sell a [Product].
type Offer struct {
	// Price is the decimal price string, such as "19.99".
	Price string `json:"price,omitzero"`
	// Currency is the ISO 4217 currency code, such as "USD".
	Currency     string       `json:"priceCurrency,omitzero"`
	Availability Availability `json:"availability,omitzero"`
	URL          string       `json:"url,omitzero"`
}

// SchemaType returns "Offer".
func (Offer) SchemaType() string { return "Offer" }

// MarshalJSON encodes o as a JSON-LD object with "@type": "Offer".
func (o Offer) MarshalJSON() ([]byte, error) {
	type plain Offer
	return typed(o.SchemaType(), plain(o))
}

// Availability identifies a product's stock state as a schema.org
// ItemAvailability URL.
type Availability string

// Standard schema.org [Availability] values for an [Offer].
const (
	InStock             Availability = "https://schema.org/InStock"
	OutOfStock          Availability = "https://schema.org/OutOfStock"
	PreOrder            Availability = "https://schema.org/PreOrder"
	BackOrder           Availability = "https://schema.org/BackOrder"
	Discontinued        Availability = "https://schema.org/Discontinued"
	LimitedAvailability Availability = "https://schema.org/LimitedAvailability"
	OnlineOnly          Availability = "https://schema.org/OnlineOnly"
	SoldOut             Availability = "https://schema.org/SoldOut"
)

// Brand represents a schema.org Brand associated with a [Product].
type Brand struct {
	Name string `json:"name,omitzero"`
	Logo string `json:"logo,omitzero"`
}

// SchemaType returns "Brand".
func (Brand) SchemaType() string { return "Brand" }

// MarshalJSON encodes b as a JSON-LD object with "@type": "Brand".
func (b Brand) MarshalJSON() ([]byte, error) {
	type plain Brand
	return typed(b.SchemaType(), plain(b))
}

// Organization represents a schema.org Organization, such as a company or
// publisher.
type Organization struct {
	Name string `json:"name,omitzero"`
	URL  string `json:"url,omitzero"`
	Logo string `json:"logo,omitzero"`
	// SameAs lists URLs for the organization's profiles on other sites, such as
	// social networks.
	SameAs []string `json:"sameAs,omitzero"`
}

// SchemaType returns "Organization".
func (Organization) SchemaType() string { return "Organization" }

// MarshalJSON encodes o as a JSON-LD object with "@type": "Organization".
func (o Organization) MarshalJSON() ([]byte, error) {
	type plain Organization
	return typed(o.SchemaType(), plain(o))
}

// Person represents a schema.org Person, such as an article author.
type Person struct {
	Name  string `json:"name,omitzero"`
	URL   string `json:"url,omitzero"`
	Image string `json:"image,omitzero"`
	// SameAs lists URLs for the person's profiles on other sites, such as
	// social networks.
	SameAs []string `json:"sameAs,omitzero"`
}

// SchemaType returns "Person".
func (Person) SchemaType() string { return "Person" }

// MarshalJSON encodes p as a JSON-LD object with "@type": "Person".
func (p Person) MarshalJSON() ([]byte, error) {
	type plain Person
	return typed(p.SchemaType(), plain(p))
}

// WebPage represents a schema.org WebPage.
type WebPage struct {
	Name        string `json:"name,omitzero"`
	Description string `json:"description,omitzero"`
	URL         string `json:"url,omitzero"`
}

// SchemaType returns "WebPage".
func (WebPage) SchemaType() string { return "WebPage" }

// MarshalJSON encodes p as a JSON-LD object with "@type": "WebPage".
func (p WebPage) MarshalJSON() ([]byte, error) {
	type plain WebPage
	return typed(p.SchemaType(), plain(p))
}

// WebSite represents a schema.org WebSite.
type WebSite struct {
	Name string `json:"name,omitzero"`
	URL  string `json:"url,omitzero"`
}

// SchemaType returns "WebSite".
func (WebSite) SchemaType() string { return "WebSite" }

// MarshalJSON encodes s as a JSON-LD object with "@type": "WebSite".
func (s WebSite) MarshalJSON() ([]byte, error) {
	type plain WebSite
	return typed(s.SchemaType(), plain(s))
}

// Breadcrumbs represents a schema.org BreadcrumbList describing the navigation
// trail from the home page to the current page:
//
//	jsonld.Breadcrumbs{{Name: "Home", URL: "https://example.com"}, {Name: "Shop", URL: "https://example.com/shop"}}
type Breadcrumbs []Breadcrumb

// Breadcrumb is a single page entry inside [Breadcrumbs].
type Breadcrumb struct {
	Name string
	URL  string
}

// SchemaType returns "BreadcrumbList".
func (Breadcrumbs) SchemaType() string { return "BreadcrumbList" }

// MarshalJSON encodes b as a JSON-LD BreadcrumbList with 1-based positions.
func (b Breadcrumbs) MarshalJSON() ([]byte, error) {
	type item struct {
		Type     string `json:"@type"`
		Position int    `json:"position"`
		Name     string `json:"name"`
		Item     string `json:"item,omitzero"`
	}
	items := make([]item, len(b))
	for i, crumb := range b {
		items[i] = item{"ListItem", i + 1, crumb.Name, crumb.URL}
	}

	return json.Marshal(struct {
		Type  string `json:"@type"`
		Items []item `json:"itemListElement"`
	}{b.SchemaType(), items})
}

// FAQ represents a schema.org FAQPage listing frequently asked questions and
// their answers:
//
//	jsonld.FAQ{{Question: "Is it free?", Answer: "Yes, it is open source."}}
type FAQ []Question

// Question is a single question-and-answer pair inside an [FAQ].
type Question struct {
	Question string
	Answer   string
}

// SchemaType returns "FAQPage".
func (FAQ) SchemaType() string { return "FAQPage" }

// MarshalJSON encodes f as a JSON-LD FAQPage.
func (f FAQ) MarshalJSON() ([]byte, error) {
	type answer struct {
		Type string `json:"@type"`
		Text string `json:"text"`
	}
	type question struct {
		Type   string `json:"@type"`
		Name   string `json:"name"`
		Answer answer `json:"acceptedAnswer"`
	}
	questions := make([]question, len(f))
	for i, q := range f {
		questions[i] = question{"Question", q.Question, answer{"Answer", q.Answer}}
	}

	return json.Marshal(struct {
		Type     string     `json:"@type"`
		Entities []question `json:"mainEntity"`
	}{f.SchemaType(), questions})
}

// typed encodes value's properties with its @type, so a value nested in
// another keeps its type.
func typed(kind string, value any) ([]byte, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var properties map[string]jsontext.Value
	if err := json.Unmarshal(encoded, &properties); err != nil {
		return nil, err
	}
	properties["@type"], _ = json.Marshal(kind)

	return json.Marshal(properties, json.Deterministic(true))
}
