package source_test

import (
	"maps"
	"reflect"
	"testing"

	"go.laravel.com/internal/wayfinder/source"
)

const testapp = "go.laravel.com/internal/wayfinder/testapp"

func TestParseName(t *testing.T) {
	for name, want := range map[string]source.Name{
		"app/handlers/users.Show":              {ImportPath: "app/handlers/users", Function: "Show"},
		"app/handlers.(*Users).Show":           {ImportPath: "app/handlers", Receiver: "Users", Function: "Show"},
		"app/handlers.Pages.Index":             {ImportPath: "app/handlers", Receiver: "Pages", Function: "Index"},
		"app/handlers.(*Res[...]).Show":        {ImportPath: "app/handlers", Receiver: "Res", Function: "Show"},
		"app/routes.Web.func2.1":               {ImportPath: "app/routes", Function: "Web", Literals: []int{2, 1}},
		"app/routes.Wrap[...].func1":           {ImportPath: "app/routes", Function: "Wrap", Literals: []int{1}},
		"app/handlers.Pages.Index.func3":       {ImportPath: "app/handlers", Receiver: "Pages", Function: "Index", Literals: []int{3}},
		"example.com/app/handlers.Users.Index": {ImportPath: "example.com/app/handlers", Receiver: "Users", Function: "Index"},
	} {
		got, ok := source.ParseName(name)
		if !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("ParseName(%q) = %+v, %t, want %+v", name, got, ok, want)
		}
	}

	for _, name := range []string{"*handlers.Hook", "main", "app/routes.glob..func1", "app/routes.Web.funcX"} {
		if got, ok := source.ParseName(name); ok {
			t.Errorf("ParseName(%q) = %+v, want no name", name, got)
		}
	}
}

func TestHandler(t *testing.T) {
	module := source.Open("../../..")

	for name, want := range map[string]source.Handler{
		testapp + ".Web.func1":                            {Path: "internal/wayfinder/testapp/routes.go", Line: 28},
		testapp + ".Web.func9":                            {Path: "[unknown]"},
		testapp + "/handlers/posts.(*Admin).HTMLReport":   {Path: "internal/wayfinder/testapp/handlers/posts/posts.go", Line: 52},
		testapp + "/handlers/posts.Pages.Index":           {Path: "internal/wayfinder/testapp/handlers/posts/posts.go", Line: 76},
		testapp + "/handlers/posts.(*Resource[...]).Show": {Path: "internal/wayfinder/testapp/handlers/posts/posts.go", Line: 82},
		testapp + "/handlers/posts.Missing":               {Path: "[unknown]"},
		"github.com/google/go-cmp/cmp.Diff":               {Path: "[unknown]"},
		"go.laravel.comx/handlers.Go":                     {Path: "[unknown]"},
	} {
		got := module.Handler(name)
		if got.Path != want.Path || got.Line != want.Line {
			t.Errorf("Handler(%q) = %s:%d, want %s:%d", name, got.Path, got.Line, want.Path, want.Line)
		}
	}
}

func TestHandlerBindings(t *testing.T) {
	module := source.Open("../../..")
	post := map[string]string{"id": "number", "title": "string", "permalink": "string"}

	for _, tt := range []struct {
		handler, param, key string
		columns             map[string]string
	}{
		{"Show", "post", "id", post},
		{"ByPermalink", "post", "permalink", post},
		{"Team", "team", "slug", map[string]string{"id": "number", "slug": "string"}},
		{"Comment", "comment", "id", map[string]string{"id": "number", "body": "string"}},
		{"Tag", "tag", "slug", map[string]string{
			"id": "number", "name": "string", "slug": "string", "score": "number",
			"address_city": "string", "address_zip": "number",
		}},
	} {
		got := module.Handler(testapp + "/handlers/posts." + tt.handler).Bindings[tt.param]
		if got.Key != tt.key || !maps.Equal(got.Columns, tt.columns) {
			t.Errorf("%s binds %s to %+v, want key %s and columns %v", tt.handler, tt.param, got, tt.key, tt.columns)
		}
	}
}
