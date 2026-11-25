package web

import (
	"net/url"
	"strconv"

	"go.laravel.com/pagination"
)

// Page returns the page of a list that the request asks for, with size
// items a page, for a query's Paginate:
//
//	posts, err := model.Query[models.Post]().Latest("id").Paginate(r, r.Page(15))
//
// It reads the page number from the page query parameter, and a cursor
// for CursorPaginate from the cursor parameter. A missing page, or one that
// isn't a whole number of at least 1, is page 1, and a cursor that doesn't
// parse reads the first page. Page URLs start from the request's URL.
func (r *Request) Page(size int) pagination.Page {
	return r.page("page", "cursor", "", size)
}

// PageNamed returns the page that the query parameter name asks for, as a
// page number or a cursor, so one page can show two paginated lists. Page
// URLs put the page in that parameter.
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

	return pagination.Page{Number: max(number, 1), Size: size, Cursor: cursor, Name: name, URL: link}
}
