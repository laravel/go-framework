package web

import (
	"net/url"
	"strconv"

	"go.laravel.com/internal/translations"
	"go.laravel.com/pagination"
)

// Page builds a [pagination.Page] with size items per page from the request's
// "page" and "cursor" query parameters, ready to pass to a query's Paginate or
// CursorPaginate method:
//
//	posts, err := model.Query[models.Post]().Latest("id").Paginate(r, r.Page(15))
//
// Missing or invalid page numbers default to page 1, and an invalid cursor
// reads from the first page. Generated pagination links are rooted at
// [Request.FullURL], and their labels are in the request's language.
func (r *Request) Page(size int) pagination.Page {
	return r.page("page", "cursor", "", size)
}

// PageNamed builds a [pagination.Page] reading both the page number and cursor
// from the query parameter named name, allowing multiple independent paginated
// lists on the same page.
func (r *Request) PageNamed(name string, size int) pagination.Page {
	return r.page(name, name, name, size)
}

func (r *Request) page(numberParam, cursorParam, name string, size int) pagination.Page {
	query := r.URL.Query()
	// A page that isn't a number is 0, which max makes page 1.
	number, _ := strconv.Atoi(query.Get(numberParam))
	// A cursor that doesn't parse reads the first page.
	cursor, _ := pagination.ParseCursor(query.Get(cursorParam))
	link, _ := url.Parse(r.FullURL())

	return pagination.Page{
		Number: max(number, 1), Size: size, Cursor: cursor, Name: name, URL: link,
		PreviousLabel: translations.Text(r, "Previous"), NextLabel: translations.Text(r, "Next"),
	}
}
