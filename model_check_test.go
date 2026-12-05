package laravel_test

import (
	"strings"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/laraveltest"
)

type startAuthor struct {
	ID int64
}

type startPost struct {
	ID     int64
	Author startAuthor `model:"belongs_to"`
}

type startComment struct {
	ID       int64
	PostID   int64
	Post     *startPost `model:"belongs_to"`
	Password string
}

type startCommentUsers struct {
	auth.ModelUsers[startComment]
}

func TestStartingStopsOnAModelWrittenWrong(t *testing.T) {
	const want = "startPost.Author is a belongs_to relationship, so it's a pointer to a model"

	tests := []struct {
		name    string
		options laravel.Options
	}{
		{"morph model", laravel.Options{Morphs: []any{startPost{}}}},
		{"searchable model", laravel.Options{Searchable: []any{&startPost{}}}},
		{"model a registered model holds", laravel.Options{Morphs: []any{startComment{}}}},
		{"user model", laravel.Options{Users: []laravel.UserProvider{laravel.Users[startComment](startCommentUsers{})}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.options.Config = laraveltest.Config()
			_, err := laravel.New(tt.options)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("New returned %v, want an error containing %q", err, want)
			}
		})
	}
}
