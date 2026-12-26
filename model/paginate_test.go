package model_test

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/pagination"
)

func TestExistsDoesNotCompilePaginatorsOrIterators(t *testing.T) {
	archive := filepath.Join(t.TempDir(), "posts.a")
	if out, err := exec.Command("go", "build", "-o", archive, "./testdata/posts.go").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}

	out, err := exec.Command("go", "tool", "nm", archive).CombinedOutput()
	if err != nil {
		t.Fatalf("go tool nm: %v\n%s", err, out)
	}

	symbols := string(out)
	for _, prefix := range []string{"Paginate", "SimplePaginate", "Cursor", "Chunk", "LazyByID"} {
		if strings.Contains(symbols, ")."+prefix) {
			t.Errorf("Exists compiled an unused %s method", prefix)
		}
	}
}

func TestModelQueriesPaginate(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		ctx := conn.Context(t.Context())
		popular := model.Query[Post]().Scope(Published).OrderByDesc("votes")

		second, err := popular.Paginate(ctx, pagination.Page{Number: 2, Size: 1})
		if err != nil {
			t.Fatal(err)
		}
		if got := titles(second.Items()); !cmp.Equal(got, []string{"Hello"}) || second.Total() != 2 {
			t.Errorf("page 2 holds %v of %d, want [Hello] of 2", got, second.Total())
		}

		first, err := popular.SimplePaginate(ctx, pagination.Page{Size: 1})
		if err != nil || !cmp.Equal(titles(first.Items()), []string{"Popular"}) || !first.HasMorePages() {
			t.Errorf("the simple first page holds %v, more: %v (%v)", titles(first.Items()), first.HasMorePages(), err)
		}
	})
}

func TestModelQueriesCursorPaginateByQualifiedColumns(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		ctx := conn.Context(t.Context())
		// Create stamps every post in the same second, so the ID decides.
		newest := model.Query[Post]().Latest().Latest("id")

		first, err := newest.CursorPaginate(ctx, pagination.Page{Size: 2})
		if err != nil {
			t.Fatal(err)
		}
		next, err := pagination.ParseCursor(first.NextCursor().String())
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := next.Values["modeltest_posts.created_at"]; !ok {
			t.Errorf("the cursor holds %v, want columns named as the order names them", next.Values)
		}

		second, err := newest.CursorPaginate(ctx, pagination.Page{Size: 2, Cursor: next})
		if err != nil {
			t.Fatal(err)
		}
		if got := [][]string{titles(first.Items()), titles(second.Items())}; !cmp.Equal(got, [][]string{{"Draft", "Popular"}, {"Hello"}}) {
			t.Errorf("the pages hold %v", got)
		}

		back, err := newest.CursorPaginate(ctx, pagination.Page{Size: 2, Cursor: second.PreviousCursor()})
		if err != nil || !cmp.Equal(titles(back.Items()), []string{"Draft", "Popular"}) || !back.OnFirstPage() {
			t.Errorf("the page before holds %v, first: %v (%v)", titles(back.Items()), back.OnFirstPage(), err)
		}

		// A model query without an order pages by ID.
		byID, err := model.Query[Post]().CursorPaginate(ctx, pagination.Page{Size: 2})
		if err != nil || !cmp.Equal(titles(byID.Items()), []string{"Hello", "Popular"}) {
			t.Errorf("an unordered query's first page holds %v (%v)", titles(byID.Items()), err)
		}
	})
}
