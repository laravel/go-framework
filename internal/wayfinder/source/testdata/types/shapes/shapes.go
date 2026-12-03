// Package shapes holds the shapes the code-check found mistyped.
package shapes

import (
	"context"

	"go.laravel.com/inertia"
	"go.laravel.com/model"
	"go.laravel.com/web"
)

// Kind converts its constants.
type Kind string

const (
	A Kind = Kind("a")
	B Kind = "b"
	C Kind = "a"
)

// Base is generic and embedded.
type Base[K any] struct {
	ID K `json:"id"`
}

// Named and Other both have a name at the same depth.
type Named struct {
	Name string `json:"name"`
}

type Other struct {
	Name string `json:"name"`
}

// Address is both input and output.
type Address struct {
	Street string `json:"street"`
	City   string `json:"city"`
}

// Place embeds a generic and two clashing structs.
type Place struct {
	Base[int64]
	Named
	Other
	Address Address `json:"address"`
}

// Loop and Back embed each other through pointers.
type Loop struct {
	*Back
	A int `json:"a"`
}

type Back struct {
	*Loop
	B int `json:"b"`
}

// Tree refers to itself through a generic.
type Tree[T any] struct {
	Value    T          `json:"value"`
	Children []*Tree[T] `json:"children"`
}

type Forest struct {
	Tree Tree[string] `json:"tree"`
	Loop Loop         `json:"loop"`
}

type client interface{ JSON() any }

func Save(r *web.Request) *web.Response {
	_, _ = r.Validate[Address]()
	var resp struct{ web.Response }
	_ = resp
	place, _ := model.Find[Place](context.Background(), 1)
	_ = place
	return inertia.Render("forest", inertia.Props{"forest": Forest{}})
}

type weather struct{ Sunny bool }

type apiResponse struct{}

func (apiResponse) JSON() any { return nil }

func Remote(r *web.Request) *web.Response {
	var resp apiResponse
	_ = resp.JSON
	return nil
}
