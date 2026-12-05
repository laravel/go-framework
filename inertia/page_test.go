package inertia

import (
	"context"
	"encoding/json/v2"
	"maps"
	"reflect"
	"slices"
	"testing"
)

// component gives the pages of these tests their Component method, and no
// props.
type component struct{}

func (component) Component() string { return "Posts/Show" }

type postBase struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

type postMiddle struct {
	Title string `json:"title"`
	postBase
}

type postWrapper struct {
	postBase
}

type postOuter struct {
	postWrapper
}

type PostAuthor struct {
	Author string `json:"author"`
	Title  string `json:"title"`
}

type postStats struct {
	Views int `json:"views"`
}

type PostName struct {
	Name string
}

type postTaggedName struct {
	Name string `json:"Name"`
}

type PostNode struct {
	Name string `json:"name"`
	*PostNode
}

type PostTags []string

func TestAStructPagesPropsAreTheFieldsEncodingJSONEncodes(t *testing.T) {
	base := postBase{Title: "Base", Body: "Hello"}
	for name, page := range map[string]Page{
		"an outer field and an embedded one of the same name": struct {
			component
			Title string `json:"title"`
			postBase
		}{Title: "Outer", postBase: base},
		"embedded fields at two depths": struct {
			component
			postMiddle
		}{postMiddle: postMiddle{Title: "Middle", postBase: base}},
		"fields three embeddings deep": struct {
			component
			postOuter
		}{postOuter: postOuter{postWrapper{base}}},
		"an untagged field over a tagged one a level deeper": struct {
			component
			Name string
			postTaggedName
		}{Name: "Shallow", postTaggedName: postTaggedName{Name: "Deep"}},
		"a struct field tagged embed": struct {
			component
			Title string   `json:"title"`
			Meta  postBase `json:",embed"`
		}{Title: "Outer", Meta: base},
		"a nil embedded pointer over a deeper field": struct {
			component
			*PostAuthor
			postWrapper
		}{postWrapper: postWrapper{base}},
		"embedded pointers, exported or not": &struct {
			component
			*PostAuthor
			*postStats
		}{PostAuthor: &PostAuthor{Author: "Taylor", Title: "Hello"}, postStats: &postStats{Views: 3}},
		"an exported and an unexported embedded struct": struct {
			component
			PostName
			postStats
		}{PostName: PostName{Name: "Taylor"}, postStats: postStats{Views: 3}},
		"two tagged fields at one depth over a deeper one": struct {
			component
			*PostAuthor
			postMiddle
		}{PostAuthor: &PostAuthor{Author: "Taylor", Title: "Author"}, postMiddle: postMiddle{Title: "Middle", postBase: base}},
		"a tagged and an untagged field at one depth": struct {
			component
			postTaggedName
			PostName
		}{postTaggedName: postTaggedName{Name: "Tagged"}, PostName: PostName{Name: "Untagged"}},
		"one struct embedded twice at one depth": struct {
			component
			postMiddle
			postWrapper
		}{postMiddle: postMiddle{Title: "Middle", postBase: base}, postWrapper: postWrapper{base}},
		"a struct that embeds a pointer to itself": struct {
			component
			PostNode
		}{PostNode: PostNode{Name: "Outer", PostNode: &PostNode{Name: "Inner"}}},
		"an ignored and an unexported field over embedded ones": struct {
			component
			Title string `json:"-"`
			body  string
			postBase
		}{Title: "Outer", body: "Outer", postBase: base},
		"empty omitted fields over an embedded one": struct {
			component
			Title string `json:"title,omitempty"`
			Draft bool   `json:"draft,omitzero"`
			postBase
		}{postBase: base},
		"an embedded struct with a json name": struct {
			component
			PostAuthor `json:"author"`
		}{PostAuthor: PostAuthor{Author: "Taylor", Title: "Hello"}},
	} {
		want, err := json.Marshal(page)
		if err != nil {
			t.Fatalf("encoding the page with %s: %v", name, err)
		}
		got, err := json.Marshal(pageProps(page))
		if err != nil {
			t.Fatalf("encoding the props of the page with %s: %v", name, err)
		}
		var wantProps, gotProps map[string]any
		if err := json.Unmarshal(want, &wantProps); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(got, &gotProps); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(gotProps, wantProps) {
			t.Errorf("the page with %s has the props %s, want %s as encoding/json encodes it", name, got, want)
		}
	}
}

// encoding/json encodes an unexported embedded struct with a JSON name as an
// object, or a nil pointer to one as null, but reflection can't read it, so
// the page leaves it out. Its name still hides the deeper fields of that name.
func TestAnUnexportedEmbeddedStructWithAJSONNameHidesTheDeeperFieldsOfItsName(t *testing.T) {
	author := PostAuthor{Author: "Taylor", Title: "Hello"}
	for name, page := range map[string]Page{
		"a struct": struct {
			component
			postStats `json:"author"`
			PostAuthor
		}{postStats: postStats{Views: 3}, PostAuthor: author},
		"a nil pointer": struct {
			component
			*postStats `json:"author"`
			PostAuthor
		}{PostAuthor: author},
	} {
		if props := pageProps(page); !maps.Equal(props, Props{"title": "Hello"}) {
			t.Errorf("the page with %s has the props %v, want only the title", name, props)
		}
	}
}

// The shapes encoding/json/v2 rejects follow the encoding/json (v1) API: it
// promotes the fields of an embedded struct tagged only with options, and
// names an untagged embedded field of another type after its type, though a
// nil one is left out where v1 encodes null.
func TestAStructPagesPropsKeepTheirValues(t *testing.T) {
	comments := Optional(func(context.Context) ([]string, error) { return []string{"nice"}, nil })
	props := pageProps(&struct {
		component
		PostTags
		*Props
		postStats `json:",omitempty"`
		Count     int   `json:"count,string"`
		Comments  *Prop `json:"comments"`
	}{PostTags: PostTags{"go"}, Props: &Props{"related": 2}, postStats: postStats{Views: 3}, Count: 5, Comments: comments})

	if props["comments"] != comments {
		t.Errorf("the comments prop is %v, want the page's *Prop", props["comments"])
	}
	if props["count"] != 5 || props["views"] != 3 {
		t.Errorf("the count and views props are %v and %v, want 5 and 3", props["count"], props["views"])
	}
	if tags, ok := props["PostTags"].(PostTags); !ok || !slices.Equal(tags, PostTags{"go"}) {
		t.Errorf("the PostTags prop is %v, want [go]", props["PostTags"])
	}
	// The props an embedded *Props points to stay Props, which resolve as
	// nested props do.
	if related, ok := props["Props"].(Props); !ok || related["related"] != 2 {
		t.Errorf("the Props prop is %#v, want the Props it points to", props["Props"])
	}
	if props := pageProps(struct {
		component
		*Props
	}{}); len(props) != 0 {
		t.Errorf("the page with a nil embedded *Props has the props %v, want none", props)
	}
}

// The encoding/json (v1) API ignores an unexported field that isn't embedded,
// even one tagged `json:",embed"`, which encoding/json/v2 rejects, so its
// fields hide no others. go vet rejects that tag, so the page's type is built
// at run time.
func TestAnUnexportedFieldTaggedEmbedIsIgnored(t *testing.T) {
	base := reflect.TypeFor[postBase]()
	page := reflect.New(reflect.StructOf([]reflect.StructField{
		{Name: "meta", PkgPath: base.PkgPath(), Type: base, Tag: `json:",embed"`},
		{Name: "PostAuthor", Type: reflect.TypeFor[PostAuthor](), Anonymous: true},
	})).Elem()
	page.Field(1).Set(reflect.ValueOf(PostAuthor{Author: "Taylor", Title: "Hello"}))

	props := Props{}
	collectStructProps(props, page)
	if want := (Props{"author": "Taylor", "title": "Hello"}); !maps.Equal(props, want) {
		t.Errorf("the page has the props %v, want %v", props, want)
	}
}

type postBasePointer *postBase

// The encoding/json (v1) API sends a field of a named pointer type tagged
// `json:",embed"` as one member, which encoding/json/v2 rejects.
func TestAFieldOfANamedPointerTypeTaggedEmbedStaysOneProp(t *testing.T) {
	base := &postBase{Title: "Base", Body: "Hello"}
	props := pageProps(struct {
		component
		Meta postBasePointer `json:",embed"`
	}{Meta: base})

	if meta, ok := props["Meta"].(postBasePointer); !ok || meta != base || len(props) != 1 {
		t.Errorf("the page has the props %v, want only Meta, the pointer", props)
	}
}
