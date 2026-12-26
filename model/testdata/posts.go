package posts

import (
	"context"

	"go.laravel.com/model"
)

type post struct {
	model.Model
	ID int64
}

// Any reports whether there are any posts.
func Any(ctx context.Context) (bool, error) {
	return model.Query[post]().Exists(ctx)
}
