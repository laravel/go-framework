package view

import "go.laravel.com/pagination"

// A pageLink is one of the links that pagination::links shows, with the
// rel of the previous and next links.
type pageLink struct {
	pagination.Link
	Rel string
}

// pageLinks returns a paginator's links for pagination::links, or none
// when every item fits on one page.
func pageLinks(paginator interface{ Links() []pagination.Link }) []pageLink {
	links := paginator.Links()
	if len(links) <= 3 {
		return nil
	}

	shown := make([]pageLink, len(links))
	for i, link := range links {
		shown[i] = pageLink{Link: link}
	}
	shown[0].Rel = "prev"
	shown[len(shown)-1].Rel = "next"

	return shown
}
