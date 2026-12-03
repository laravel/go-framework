package shapes

import "go.laravel.com/inertia"

type sharer struct{}

func (sharer) share() {}

var _ = inertia.Middleware{ErrorPage: "Error"}
