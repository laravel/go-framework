package web_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"net/netip"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.laravel.com/date"
	"go.laravel.com/middleware"
	"go.laravel.com/numeric"
	"go.laravel.com/session"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"
	"go.laravel.com/webtest"
)

type updateProfile struct {
	Name     string `json:"name"`
	Age      int    `json:"age"`
	Nickname string `json:"nickname"`
}

func (f *updateProfile) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Name, rule.Required.Message("Who are you?")),
		rule.Field(&f.Age).Label("your age").Invalid(":Attribute is a whole number."),
		rule.Field(&f.Nickname, rule.Max(10), rule.Alpha).Label("nick"),
	)
}

func TestValidateUsesTheFormsRulesLabelsAndMessages(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		if _, err := r.Validate[updateProfile](); err != nil {
			return web.Fail(err)
		}

		return web.NoContent()
	})

	c.PostJSON("/", map[string]any{"age": "old", "nickname": "taylor_otwell"}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("message", "Who are you? (and 3 more errors)").
		AssertJSONPath("errors.age", []string{"Your age is a whole number."}).
		AssertJSONPath("errors.nickname", []string{
			"The nick field must not be greater than 10 characters.",
			"The nick field must only contain letters.",
		})
}

type storeMonitor struct {
	Kind   string `json:"kind"`
	Target string `json:"target"`
	limit  int
}

func (form *storeMonitor) Rules(r *web.Request) (validation.Rules, error) {
	if r.URL.Query().Has("flags-down") {
		return validation.Rules{}, errors.New("the feature flags can't be read")
	}

	return validation.For(form,
		rule.Field(&form.Kind, rule.In("http", "ping")),
		rule.Field(&form.Target,
			rule.Required,
			rule.Max(form.limit),
			rule.When(form.Kind == "http", rule.URL),
		),
	), nil
}

func TestRulesFromTheRequestSeeTheBoundInputAndTheHandlersFields(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		form := storeMonitor{limit: 20}
		if err := r.ValidateInto(&form); err != nil {
			return web.Fail(err)
		}

		return web.NoContent()
	})

	c.PostJSON("/", map[string]any{"kind": "http", "target": "example.com"}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors.target", []string{"The target field must be a valid URL."})
	c.PostJSON("/", map[string]any{"kind": "ping", "target": "example.com"}).AssertNoContent()
	c.PostJSON("/", map[string]any{"kind": "ping", "target": "status.example.com.internal"}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors.target", []string{"The target field must not be greater than 20 characters."})
	c.PostJSON("/?flags-down", map[string]any{"kind": "ping", "target": "example.com"}).
		AssertStatus(http.StatusInternalServerError)
}

type checkoutConfirmation struct {
	Shipping struct {
		Country string `json:"countryCode"`
	} `json:"shippingAddress"`
	Country string `json:"confirmedCountry"`
}

func (f *checkoutConfirmation) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Shipping.Country).Label("shipping country"),
		rule.Field(&f.Country, rule.Same(&f.Shipping.Country).Message("Choose the same country as :other.")),
	)
}

func TestValidateComparesTheBoundNestedField(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		if _, err := r.Validate[checkoutConfirmation](); err != nil {
			return web.Fail(err)
		}
		return web.NoContent()
	})

	c.PostJSON("/", map[string]any{
		"shippingAddress":  map[string]any{"countryCode": "CA"},
		"confirmedCountry": "US",
	}).AssertInvalidMessage("confirmedCountry", "Choose the same country as shipping country.")
	c.PostJSON("/", map[string]any{
		"shippingAddress":  map[string]any{"countryCode": "CA"},
		"confirmedCountry": "CA",
	}).AssertNoContent()
}

type storeOrderItem struct {
	Quantity uint `json:"quantity"`
}

func (i *storeOrderItem) Rules() validation.Rules {
	return validation.For(i,
		rule.Field(&i.Quantity, rule.Min(1)).
			Label("quantity of item #:position").
			Invalid("Item #:position needs a whole number."),
	)
}

type storeOrder struct {
	Items []storeOrderItem `json:"items"`
}

func TestValueOfTheWrongTypeFailsAsARuleWithTheFormsMessages(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		if _, err := r.Validate[storeOrder](); err != nil {
			return web.Fail(err)
		}

		return web.NoContent()
	})

	c.PostJSON("/", map[string]any{"items": []any{map[string]any{"quantity": 2}, map[string]any{"quantity": "two"}, map[string]any{"quantity": 0}}}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors", map[string][]string{
			"items.1.quantity": {"Item #2 needs a whole number."},
			"items.2.quantity": {"The quantity of item #3 field must be at least 1."},
		})
}

type signUp struct {
	Name     string `json:"name"`
	Email    string `json:"email"`
	Password string `json:"password"`
	Terms    bool   `json:"terms"`
}

func (f *signUp) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Name, rule.Required),
		rule.Field(&f.Email, rule.Required),
		rule.Field(&f.Password, rule.Required),
		rule.Field(&f.Terms, rule.Accepted),
	)
}

func TestTheJSONErrorsFollowTheFormsFields(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		if _, err := r.Validate[signUp](); err != nil {
			return web.Fail(err)
		}

		return web.NoContent()
	})

	for range 5 {
		body := c.PostJSON("/", map[string]any{}).AssertStatus(http.StatusUnprocessableEntity).Body
		at := -1
		for _, field := range []string{"name", "email", "password", "terms"} {
			next := strings.Index(body, `"`+field+`":`)
			if next < at {
				t.Fatalf("the errors aren't in the form's order: %s", body)
			}
			at = next
		}
	}
}

type bigOrder struct {
	ID       int64   `json:"id"`
	Quantity float64 `json:"quantity"`
	Ref      string  `json:"ref"`
}

func (f *bigOrder) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.ID, rule.Required, rule.Integer, rule.Min(1)),
		rule.Field(&f.Quantity, rule.Numeric),
		rule.Field(&f.Ref, rule.In("9007199254740993")),
	)
}

func TestValidateKeepsAJSONIntegerPast2To53Exact(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		order, err := r.Validate[bigOrder]()
		if err != nil {
			return web.Fail(err)
		}

		return web.JSON(map[string]any{"id": order.ID, "quantity": order.Quantity})
	})

	c.PostJSON("/", map[string]any{"id": int64(9007199254740993), "quantity": int64(9007199254740993), "ref": "9007199254740993"}).
		AssertOK().
		AssertJSON(map[string]any{"id": int64(9007199254740993), "quantity": 9007199254740992.0})
}

type Tags []string

type tagPost struct {
	Title string `json:"title"`
	Tags
}

func (f *tagPost) Rules() validation.Rules {
	return validation.For(f, rule.Field(&f.Tags, rule.Max(2)))
}

func TestAnEmbeddedFieldThatIsntAStructIsNamedByItsType(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		form, err := r.Validate[tagPost]()
		if err != nil {
			return web.Fail(err)
		}

		return web.JSON(form.Tags)
	})

	c.PostJSON("/", map[string]any{"title": "Go", "Tags": []string{"web", "go"}}).
		AssertOK().
		AssertJSON([]string{"web", "go"})
	c.PostJSON("/", map[string]any{"title": "Go", "Tags": "web"}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors", map[string][]string{"Tags": {"The tags field must be a list."}})
}

type Paging struct {
	Page    string `json:"page"`
	PerPage int    `json:"per_page"`
}

type searchPosts struct {
	Paging
	Page int `json:"page"`
}

func (f *searchPosts) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Page, rule.Max(100)),
		rule.Field(&f.PerPage, rule.Max(50)),
	)
}

func TestAFieldHidesAnEmbeddedFieldOfTheSameName(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		var form searchPosts
		var err error
		if r.URL.Query().Has("query") {
			form, err = r.Query[searchPosts]()
		} else {
			form, err = r.Validate[searchPosts]()
		}
		if err != nil {
			return web.Fail(err)
		}

		return web.JSON(map[string]any{"page": form.Page, "embedded_page": form.Paging.Page, "per_page": form.PerPage})
	}).WithHeader("Accept", "application/json")

	// As in encoding/json, the form's own page hides the embedded one, so
	// the rules measure the int the handler reads, not the string's length.
	c.Post("/", url.Values{"page": {"500"}, "per_page": {"60"}}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors", map[string][]string{
			"page":     {"The page field must not be greater than 100."},
			"per_page": {"The per page field must not be greater than 50."},
		})
	c.Post("/", url.Values{"page": {"7"}, "per_page": {"20"}}).
		AssertOK().
		AssertJSON(map[string]any{"page": 7, "embedded_page": "", "per_page": 20})
	c.Get("/?query=1&page=500&per_page=20").
		AssertOK().
		AssertJSON(map[string]any{"page": 0, "embedded_page": "", "per_page": 20})
}

type editProfileAddress struct {
	City string `json:"city"`
}

func (a *editProfileAddress) Rules() validation.Rules {
	return validation.For(a, rule.Field(&a.City, rule.Required))
}

type editProfile struct {
	Name    validation.Sometimes[string]             `json:"name,omitzero"`
	Bio     validation.Sometimes[*string]            `json:"bio,omitzero"`
	Age     validation.Sometimes[int]                `json:"age,omitzero"`
	Address validation.Sometimes[editProfileAddress] `json:"address,omitzero"`
}

func (f *editProfile) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Name, rule.Required, rule.Max(5)),
		rule.Field(&f.Bio, rule.Max(10)),
		rule.Field(&f.Age, rule.Max(120)),
	)
}

func TestSometimesSkipsTheRulesOfAFieldTheRequestLeavesOut(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		form, err := r.Validate[editProfile]()
		if err != nil {
			return web.Fail(err)
		}

		return web.JSON(form)
	})

	c.PatchJSON("/", map[string]any{}).AssertOK().AssertJSON(map[string]any{})
	c.PatchJSON("/", map[string]any{"name": "Tay", "bio": nil}).AssertOK().AssertJSON(map[string]any{"name": "Tay", "bio": nil})

	c.PatchJSON("/", map[string]any{"name": nil, "address": map[string]any{}}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors.name", []string{"The name field is required."}).
		AssertJSONPath("errors", map[string]any{
			"name":         []any{"The name field is required."},
			"address.city": []any{"The address.city field is required."},
		})

	// A form sends the age as text, which the rules measure as the number
	// the field holds.
	form := c.WithHeader("Accept", "application/json")
	form.Patch("/", url.Values{"age": {"150"}}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors.age", []string{"The age field must not be greater than 120."})
	form.Patch("/", url.Values{"age": {"old"}}).
		AssertJSONPath("errors.age", []string{"The age field must be an integer."})

	// An int can't hold null, and rules skip null, so a null age would
	// write a 0 that Max never checked.
	c.PatchJSON("/", map[string]any{"age": nil}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors", map[string]any{"age": []any{"The age field is required."}})
}

type issueFilters struct {
	Priority string                       `json:"priority"`
	Page     int                          `json:"page"`
	Assignee int64                        `json:"assignee"`
	Search   validation.Sometimes[string] `json:"q,omitzero"`
	Labels   []int64                      `json:"labels"`
}

func (f *issueFilters) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Priority, rule.In("low", "high")),
		rule.Field(&f.Page, rule.Min(1)),
		rule.Field(&f.Search, rule.Max(5)),
	)
}

func TestQueryDropsOptionalInvalidFieldsAndKeepsDefaults(t *testing.T) {
	c := client(t, web.Handler(func(r *web.Request) *web.Response {
		filters := issueFilters{Page: 1}
		if err := r.QueryInto(&filters); err != nil {
			return web.Fail(err)
		}

		return web.JSON(filters)
	}).Through(middleware.TrimStrings{}, middleware.ConvertEmptyStrings{}))

	c.Get("/?priority=bogus&page=0&assignee=7&q=bookmarked&labels[]=1&labels[]=urgent").
		AssertOK().
		AssertJSON(map[string]any{"priority": "", "page": 1, "assignee": 7, "labels": []int{}})
	c.Get("/?priority=high&page=abc&assignee=me&q=bug&labels[]=1&labels[]=2").
		AssertOK().
		AssertJSON(map[string]any{"priority": "high", "page": 1, "assignee": 0, "q": "bug", "labels": []int{1, 2}})
	c.Get("/?page=").
		AssertOK().
		AssertJSON(map[string]any{"priority": "", "page": 1, "assignee": 0, "labels": []int{}})
	c.Get("/?page=3").
		AssertOK().
		AssertJSON(map[string]any{"priority": "", "page": 3, "assignee": 0, "labels": []int{}})

	// Query ignores the request body completely.
	c.PostJSON("/?priority=high", map[string]any{"priority": "low", "page": 9, "assignee": 42}).
		AssertOK().
		AssertJSON(map[string]any{"priority": "high", "page": 1, "assignee": 0, "labels": []int{}})
}

type bigLimit struct {
	Limit big.Int `json:"limit"`
}

func (f *bigLimit) Rules() validation.Rules {
	return validation.For(f, rule.Field(&f.Limit, rule.Max(1000)))
}

func TestQueryIntoKeepsATextUnmarshalerDefaultWhenItsValueFails(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		var filters bigLimit
		filters.Limit.SetInt64(7)
		if err := r.QueryInto(&filters); err != nil {
			return web.Fail(err)
		}

		return web.JSON(map[string]string{"limit": filters.Limit.String()})
	})

	// big.Int's UnmarshalText reuses the digits of the value it replaces, so
	// decoding in place used to overwrite the default QueryInto restores.
	c.Get("/?limit=100000").AssertOK().AssertJSON(map[string]any{"limit": "7"})
	c.Get("/?limit=abc").AssertOK().AssertJSON(map[string]any{"limit": "7"})
	c.Get("/?limit=999").AssertOK().AssertJSON(map[string]any{"limit": "999"})
}

type oauthCallback struct {
	Code  string `json:"code"`
	State string `json:"state"`
	Page  int    `json:"page"`
}

func (f *oauthCallback) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Code, rule.Required, rule.Max(10)),
		rule.Field(&f.State, rule.Required),
		rule.Field(&f.Page, rule.Min(1)),
	)
}

func TestQueryFailsWith400OnRequiredFields(t *testing.T) {
	handler := web.Handler(func(r *web.Request) *web.Response {
		r.SetSession(session.New("", nil))
		params := oauthCallback{Page: 1}
		if err := r.QueryInto(&params); err != nil {
			return web.Fail(err)
		}

		return web.JSON(params)
	}).Through(middleware.TrimStrings{}, middleware.ConvertEmptyStrings{})

	c := client(t, handler).WithoutRedirects()
	api := c.WithHeader("Accept", "application/json")

	// Missing required query params return 400 JSON with errors for API clients.
	api.Get("/?page=bad").
		AssertStatus(http.StatusBadRequest).
		AssertJSONPath("errors", map[string][]string{
			"code":  {"The code field is required."},
			"state": {"The state field is required."},
		})

	// Rule failure on a required query param keeps the original rule error (not "required").
	api.Get("/?code=waytoolongcode&state=ok&page=0").
		AssertStatus(http.StatusBadRequest).
		AssertJSONPath("errors", map[string][]string{
			"code": {"The code field must not be greater than 10 characters."},
		})

	// Browser requests with a session receive a 400 error page, never a redirect.
	c.Get("/?state=ok").
		AssertStatus(http.StatusBadRequest).
		AssertSee("Bad Request")

	// Valid required params succeed while an invalid optional param falls back to its default.
	api.Get("/?code=abc123&state=xyz&page=0").
		AssertOK().
		AssertJSON(map[string]any{"code": "abc123", "state": "xyz", "page": 1})
}

type dateFilterQuery struct {
	From *date.Date `json:"from"`
	To   *date.Date `json:"to"`
}

func (q *dateFilterQuery) Rules() validation.Rules {
	return validation.For(q,
		rule.Field(&q.To,
			rule.When(q.From != nil, rule.Required),
			rule.After(&q.From),
		),
	)
}

func TestQueryEnforcesConditionalRequiredRules(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		q, err := r.Query[dateFilterQuery]()
		if err != nil {
			return web.Fail(err)
		}

		return web.JSON(q)
	}).WithHeader("Accept", "application/json")

	// Missing `to` when `from` is present fails with 400.
	c.Get("/?from=2026-01-10").
		AssertStatus(http.StatusBadRequest).
		AssertJSONPath("errors.to", []string{"The to field is required."})

	// Invalid `to` when `from` is present fails with 400 using the date error.
	c.Get("/?from=2026-01-10&to=nope").
		AssertStatus(http.StatusBadRequest).
		AssertJSONPath("errors.to", []string{"The to field must be a valid date."})

	// Invalid `to` when `from` is absent falls back leniently to nil.
	c.Get("/?to=nope").
		AssertOK().
		AssertJSON(map[string]any{"from": nil, "to": nil})
}

func TestInvalidAnswersAsAFailedValidation(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		return web.Invalid("starts_on", "The arrival date can't be in the past.")
	})

	c.PostJSON("/", map[string]any{"starts_on": "2020-01-01"}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertJSON(map[string]any{
			"message": "The arrival date can't be in the past.",
			"errors":  map[string]any{"starts_on": []string{"The arrival date can't be in the past."}},
		})
}

type newTicket struct {
	Attachments []*web.Upload `json:"attachments"`
	Replies     []struct {
		Body  string        `json:"body"`
		Files []*web.Upload `json:"files"`
	} `json:"replies"`
}

func (f *newTicket) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Attachments, rule.Max(2), rule.Each(rule.File)),
	)
}

func TestFilesWithIndexedKeysBindInIndexOrder(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		form, err := r.Validate[newTicket]()
		if err != nil {
			return web.Fail(err)
		}
		var names []string
		for _, upload := range form.Attachments {
			names = append(names, upload.Name)
		}
		for _, reply := range form.Replies {
			for _, upload := range reply.Files {
				names = append(names, upload.Name)
			}
		}

		return web.Text(strings.Join(names, " "))
	})

	// Inertia sends a list of files with indexed keys by default.
	c.Upload("/", url.Values{"replies[0][body]": {"Here's the log."}},
		webtest.File{Field: "attachments[1]", Name: "b.txt", Content: []byte("b")},
		webtest.File{Field: "attachments[0]", Name: "a.txt", Content: []byte("a")},
		webtest.File{Field: "replies[0][files][0]", Name: "c.txt", Content: []byte("c")},
	).AssertOK().AssertSee("a.txt b.txt c.txt")

	// A list whose items hold only files gets an item for each index.
	c.Upload("/", nil,
		webtest.File{Field: "replies[1][files][0]", Name: "d.txt", Content: []byte("d")},
		webtest.File{Field: "replies[0][files][0]", Name: "c.txt", Content: []byte("c")},
		webtest.File{Field: "replies[1][files][1]", Name: "e.txt", Content: []byte("e")},
	).AssertOK().AssertSee("c.txt d.txt e.txt")

	// ...and the list's rules see every file.
	c.WithHeader("Accept", "application/json").Upload("/", nil,
		webtest.File{Field: "attachments[0]", Name: "a.txt", Content: []byte("a")},
		webtest.File{Field: "attachments[1]", Name: "b.txt", Content: []byte("b")},
		webtest.File{Field: "attachments[2]", Name: "c.txt", Content: []byte("c")},
	).AssertStatus(http.StatusUnprocessableEntity).AssertJSONPath("message", "The attachments field must not have more than 2 items.")
}

func TestBindKeepsFileOnlyItemsInMixedSlices(t *testing.T) {
	type attachment struct {
		File *web.Upload `json:"file"`
	}
	type payload struct {
		Replies []struct {
			Body        string        `json:"body"`
			Files       []*web.Upload `json:"files"`
			Attachments []attachment  `json:"attachments"`
		} `json:"replies"`
	}

	c := client(t, func(r *web.Request) *web.Response {
		form, err := r.Bind[payload]()
		if err != nil {
			return web.Fail(err)
		}
		var parts []string
		for i, reply := range form.Replies {
			var names []string
			for _, f := range reply.Files {
				names = append(names, f.Name)
			}
			for _, a := range reply.Attachments {
				if a.File != nil {
					names = append(names, "att:"+a.File.Name)
				}
			}
			parts = append(parts, fmt.Sprintf("%d:%s[%s]", i, reply.Body, strings.Join(names, ",")))
		}

		return web.Text(strings.Join(parts, " "))
	}).WithHeader("Accept", "application/json")

	// Text on index 0 makes nest turn replies into []any; index 1 has only files.
	c.Upload("/", url.Values{"replies[0][body]": {"text"}},
		webtest.File{Field: "replies[1][files][0]", Name: "d.txt", Content: []byte("d")},
		webtest.File{Field: "replies[1][files][1]", Name: "e.txt", Content: []byte("e")},
	).AssertOK().AssertSee("0:text[] 1:[d.txt,e.txt]")

	// Sparse index beyond the text slice length and nested file-only slice inside index 0.
	c.Upload("/", url.Values{"replies[0][body]": {"first"}},
		webtest.File{Field: "replies[0][attachments][0][file]", Name: "a.txt", Content: []byte("a")},
		webtest.File{Field: "replies[2][files][0]", Name: "sparse.txt", Content: []byte("s")},
	).AssertOK().AssertSee("0:first[att:a.txt] 1:[sparse.txt]")

	// A scalar value at replies still fails as a list mismatch.
	c.Upload("/", url.Values{"replies": {"not-a-list"}},
		webtest.File{Field: "replies[1][files][0]", Name: "d.txt", Content: []byte("d")},
	).AssertStatus(http.StatusUnprocessableEntity).AssertJSONPath("errors.replies.0", "The replies field must be a list.")
}

type signUpReply struct {
	Body string `json:"body"`
}

func (r *signUpReply) Rules() validation.Rules {
	return validation.For(r, rule.Field(&r.Body, rule.Max(5)))
}

type signUpWithUploads struct {
	Username string        `json:"username"`
	Tags     []string      `json:"tags"`
	Replies  []signUpReply `json:"replies"`
	Photos   []*web.Upload `json:"photos"`
}

func (f *signUpWithUploads) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Username, rule.NotIn("admin")),
		rule.Field(&f.Tags, rule.Each(rule.NotIn("admin"))),
		rule.Field(&f.Photos, rule.Each(rule.Image)),
	)
}

func TestAnUploadSharesItsPathWithNoOtherInput(t *testing.T) {
	gif := []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;")
	script := []byte("<?php system($_GET['c']);")
	c := client(t, func(r *web.Request) *web.Response {
		if _, err := r.Validate[signUpWithUploads](); err != nil {
			return web.Fail(err)
		}

		return web.NoContent()
	}).WithHeader("Accept", "application/json")

	// Validation reads only the body, so a query parameter named avatar
	// cannot collide with or poison an avatar file upload, while a text
	// field inside the same multipart body still fails.
	avatarClient := client(t, func(r *web.Request) *web.Response {
		form, err := r.Validate[changeAvatar]()
		if err != nil {
			return web.Fail(err)
		}

		return web.Text(form.Avatar.Name)
	}).WithHeader("Accept", "application/json")
	avatarClient.Upload("/?avatar=evil", nil, webtest.File{Field: "avatar", Name: "small.png", Content: []byte("x")}).
		AssertOK().
		AssertSee("small.png")
	avatarClient.Upload("/", url.Values{"avatar": {"evil"}}, webtest.File{Field: "avatar", Name: "small.png", Content: []byte("x")}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors", map[string][]string{"avatar": {"The avatar field must be a file."}})

	// Validation sees the uploads where text and uploads meet, so binding
	// the text would hand the handler a value no rule checked.
	c.Upload("/", url.Values{"username": {"admin"}}, webtest.File{Field: "username", Name: "a.gif", Content: gif}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors", map[string][]string{"username": {"The username field must be a string."}})
	c.Upload("/?username=admin", nil, webtest.File{Field: "username", Name: "a.gif", Content: gif}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertInvalid("username")
	c.Upload("/", url.Values{"username": {"admin"}}, webtest.File{Field: "username[x]", Name: "a.gif", Content: gif}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors", map[string][]string{"username": {"The username field must be a string."}})
	c.Upload("/", url.Values{"tags[0]": {"admin"}}, webtest.File{Field: "tags[0][x]", Name: "a.gif", Content: gif}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors", map[string][]string{"tags.0": {"The tags.0 field must be a string."}})
	c.Upload("/", url.Values{"replies[0][body]": {"far too long"}}, webtest.File{Field: "replies[0]", Name: "a.gif", Content: gif}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors", map[string][]string{"replies": {"The replies field must be a list."}})

	// Uploads beneath another upload's path would replace it where
	// validation looks, while photos still binds the script.
	for _, field := range []string{"photos", "photos[]"} {
		c.Upload("/", nil,
			webtest.File{Field: field, Name: "shell.php", Content: script},
			webtest.File{Field: "photos[0]", Name: "a.gif", Content: gif},
			webtest.File{Field: "photos[2]", Name: "b.gif", Content: gif},
		).AssertStatus(http.StatusUnprocessableEntity).
			AssertJSONPath("errors.photos", []string{"The photos field must be a file."})
	}
}

type changeAvatar struct {
	Avatar *web.Upload `json:"avatar"`
}

func (f *changeAvatar) Rules() validation.Rules {
	return validation.For(f, rule.Field(&f.Avatar, rule.Max(2)))
}

func TestAFieldForOneUploadTakesOnlyOne(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		form, err := r.Validate[changeAvatar]()
		if err != nil {
			return web.Fail(err)
		}

		return web.Text(form.Avatar.Name)
	}).WithHeader("Accept", "application/json")

	// Fields such as avatar, avatar[], and avatar[0] all upload to avatar.
	// Max would count two uploads as two items, while the field bound the
	// first, which is larger than Max allows.
	large := []byte(strings.Repeat("x", 4<<10))
	for _, second := range []string{"avatar", "avatar[]", "avatar[0]"} {
		c.Upload("/", nil,
			webtest.File{Field: "avatar", Name: "large.png", Content: large},
			webtest.File{Field: second, Name: "small.png", Content: []byte("x")},
		).AssertStatus(http.StatusUnprocessableEntity).
			AssertJSONPath("errors", map[string][]string{"avatar": {"The avatar field must be a file."}})
	}
	c.Upload("/", nil, webtest.File{Field: "avatar[]", Name: "small.png", Content: []byte("x")}).
		AssertOK().
		AssertSee("small.png")
}

func TestValidateUsesFormFieldAsErrorBag(t *testing.T) {
	var bag string
	k := &web.Kernel{Handler: func(r *web.Request) *web.Response {
		var form struct {
			Name string `json:"name"`
		}
		err := r.BindInto(&form)
		if err != nil {
			if invalid, ok := errors.AsType[*web.InputError](err); ok {
				bag = invalid.Bag
			}
			return web.Fail(err)
		}
		return web.Text("ok")
	}}
	c := webtest.New(t, k)
	c.PostJSON("/", map[string]any{"_form": "item-7", "name": 123}).AssertStatus(http.StatusUnprocessableEntity)
	if bag != "item-7" {
		t.Errorf("InputError.Bag = %q, want %q", bag, "item-7")
	}
}

type tokenID [4]byte

func (id *tokenID) UnmarshalText(text []byte) error {
	if len(text) != 4 {
		return errors.New("bad token")
	}
	copy(id[:], text)

	return nil
}

func TestBindRejectsNonTextValuesForTextUnmarshalers(t *testing.T) {
	type payload struct {
		StartsAt time.Time       `json:"starts_at"`
		On       date.Date       `json:"on"`
		IP       netip.Addr      `json:"ip"`
		Amount   numeric.Decimal `json:"amount"`
		Token    tokenID         `json:"token"`
	}

	c := client(t, func(r *web.Request) *web.Response {
		if _, err := r.Bind[payload](); err != nil {
			return web.Fail(err)
		}

		return web.NoContent()
	})

	for _, bad := range []any{map[string]any{"a": 1}, true, []any{"x"}} {
		c.PostJSON("/", map[string]any{
			"starts_at": bad,
			"on":        bad,
			"ip":        bad,
			"amount":    bad,
			"token":     bad,
		}).
			AssertStatus(http.StatusUnprocessableEntity).
			AssertJSONPath("errors", map[string][]string{
				"starts_at": {"The starts at field must be a valid date."},
				"on":        {"The on field must be a valid date."},
				"ip":        {"The ip field must be a valid IP address."},
				"amount":    {"The amount field must be a number."},
				"token":     {"The token field is invalid."},
			})
	}
}

type appointment struct {
	StartsAt time.Time `json:"starts_at"`
	EndsAt   string    `json:"ends_at"`
	On       date.Date `json:"on"`
}

func (f *appointment) Rules() validation.Rules {
	return validation.For(f, rule.Field(&f.EndsAt, rule.DateTime))
}

func TestTimeFieldsUseTheSameFormatAsTheDateTimeRule(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		form, err := r.Validate[appointment]()
		if err != nil {
			return web.Fail(err)
		}

		return web.JSON(map[string]string{"starts_at": form.StartsAt.UTC().Format(time.RFC3339), "on": form.On.String()})
	})

	c.PostJSON("/", map[string]string{"starts_at": "2024-02-29t09:30:00-05:00", "ends_at": "2024-02-29t10:30:00-05:00", "on": "2024-02-29"}).
		AssertOK().AssertJSON(map[string]string{"starts_at": "2024-02-29T14:30:00Z", "on": "2024-02-29"})
	c.PostJSON("/", map[string]string{"starts_at": "2024-02-29T09:30:00+01:60", "ends_at": "2024-02-29T10:30:00+01:60", "on": "0000-02-29"}).
		AssertStatus(422).AssertInvalid("starts_at", "ends_at", "on")
}

type dottedMapForm struct {
	Prices map[string]numeric.Decimal `json:"prices"`
	Data   map[string]map[string]int  `json:"data"`
	Docs   map[string]*web.Upload     `json:"docs"`
}

func (f *dottedMapForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Prices, rule.Each(rule.Decimal(2))),
		rule.Field(&f.Data, rule.Each(rule.Each(rule.Min(10)))),
		rule.Field(&f.Docs, rule.Each(rule.Image)),
	)
}

func TestValidatePreservesExactMapKeysWithDotsInJSONAndUploads(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		form, err := r.Validate[dottedMapForm]()
		if err != nil {
			return web.Fail(err)
		}

		return web.JSON(map[string]any{
			"price": form.Prices["item.1"].String(),
		})
	}).WithHeader("Accept", "application/json")

	// Trailing zeros in a JSON decimal under a dotted map key survive numberText tracking.
	c.PostBody("/", "application/json", []byte(`{"prices":{"item.1":1.00}}`)).
		AssertOK().
		AssertJSON(map[string]any{"price": "1.00"})

	// A bind mismatch on data["a.b"]["c"] must not skip validation on data["a"]["b.c"].
	c.PostBody("/", "application/json", []byte(`{"data":{"a.b":{"c":"nope"},"a":{"b.c":3}}}`)).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors", map[string][]string{
			"data.a.b.c": {
				"The data.a.b.c field must be at least 10.",
				"The data.a.b.c field must be an integer.",
			},
		})

	// A multipart upload under a dotted map key binds and validates at docs["a.b"] instead of splitting into docs["a"]["b"].
	c.Upload("/", nil,
		webtest.File{Field: "docs[a.b]", Name: "note.txt", Content: []byte("plain text")},
	).AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors", map[string][]string{
			"docs.a.b": {"The docs.a.b field must be an image."},
		})

	// A valid PNG upload under a dotted map key binds into form.Docs["a.b"].
	png := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53,
		0xde, 0x00, 0x00, 0x00, 0x0c, 0x49, 0x44, 0x41,
		0x54, 0x08, 0xd7, 0x63, 0xf8, 0xcf, 0xc0, 0x00,
		0x00, 0x03, 0x01, 0x01, 0x00, 0x18, 0xdd, 0x8d,
		0xb0, 0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4e,
		0x44, 0xae, 0x42, 0x60, 0x82,
	}
	c2 := client(t, func(r *web.Request) *web.Response {
		form, err := r.Validate[dottedMapForm]()
		if err != nil {
			return web.Fail(err)
		}
		if form.Docs["a.b"] == nil {
			return web.Text("missing")
		}

		return web.Text(form.Docs["a.b"].Name)
	})
	c2.Upload("/", nil,
		webtest.File{Field: "docs[a.b]", Name: "dot.png", Content: png},
	).AssertOK().AssertSee("dot.png")
}

type bypassMember struct {
	Role       string `json:"role"`
	InviteCode string `json:"invite_code"`
}

func (m *bypassMember) Rules() validation.Rules {
	return validation.For(m,
		rule.Field(&m.Role, rule.Required, rule.In("member", "admin")),
		rule.Field(&m.InviteCode, rule.When(m.Role == "admin", rule.Required)),
	)
}

type bypassForm struct {
	Users   map[string]*bypassMember `json:"users"`
	Matrix  map[string][]int         `json:"matrix"`
	Slice   []bypassMember           `json:"slice"`
	Choice  string                   `json:"choice"`
	Choices []any                    `json:"choices"`
	Tags    []any                    `json:"tags"`
}

func (f *bypassForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Matrix, rule.Each(rule.Each(rule.Min(1)))),
		rule.Field(&f.Choice, rule.In("1", "2", "3")),
		rule.Field(&f.Choices, rule.In("empty", "full")),
		rule.Field(&f.Tags, rule.Contains("empty")),
	)
}

func TestValidationBypassPayloads(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		if _, err := r.Validate[bypassForm](); err != nil {
			return web.Fail(err)
		}

		return web.NoContent()
	}).WithHeader("Accept", "application/json")

	// Special map keys (dots, asterisks, empty string, backslashes, slashes, tildes,
	// and Laravel PHP placeholder names) must all be validated in JSON and form bodies.
	for _, key := range []string{"a.b", "*", "", `\`, `1\`, "a/b", "a~1b", "__dot__", "__asterisk__"} {
		c.PostJSON("/", map[string]any{
			"users": map[string]any{
				key: map[string]any{"role": "admin", "invite_code": ""},
			},
		}).AssertStatus(http.StatusUnprocessableEntity).
			AssertInvalid("users." + key + ".invite_code")

		if key != "" {
			c.Post("/", url.Values{
				"users[" + key + "][role]":        {"admin"},
				"users[" + key + "][invite_code]": {""},
			}).AssertStatus(http.StatusUnprocessableEntity).
				AssertInvalid("users." + key + ".invite_code")
		}
	}
	// Empty brackets in a form parse as a list, which must be rejected for a map field.
	c.Post("/", url.Values{
		"users[][role]": {"admin"},
	}).AssertStatus(http.StatusUnprocessableEntity).
		AssertInvalid("users")

	// Backslash keys in nested matrix (PHP's testPassingSlashVulnerability).
	c.PostBody("/", "application/json", []byte(`{"matrix":{"\\":["invalid"],"1\\":["invalid"]}}`)).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertInvalid(`matrix.\.0`, `matrix.1\.0`)
	c.PostBody("/", "application/json", []byte(`{"matrix":{"\\":[1],"1\\":[1]}}`)).
		AssertNoContent()

	// Duplicate JSON keys are rejected before validation.
	c.PostBody("/", "application/json", []byte(`{"choice":"1","choice":"evil"}`)).
		AssertStatus(http.StatusBadRequest)

	// Negative or non-canonical numeric object keys cannot bind into slices.
	for _, raw := range []string{
		`{"slice":{"-1":{"role":"admin","invite_code":"ok"}}}`,
		`{"slice":{"00":{"role":"admin","invite_code":"ok"}}}`,
		`{"slice":{"+0":{"role":"admin","invite_code":"ok"}}}`,
	} {
		c.PostBody("/", "application/json", []byte(raw)).
			AssertStatus(http.StatusUnprocessableEntity).
			AssertInvalid("slice")
	}

	// Loose-comparison bypass payloads against rule.In (PHP #61146).
	for _, bad := range []string{" 1", "1 ", "\t1", "1\n", "01", "+1", "1.0", "1e0"} {
		c.PostJSON("/", map[string]any{"choice": bad}).
			AssertStatus(http.StatusUnprocessableEntity).
			AssertInvalid("choice")
	}
	c.PostJSON("/", map[string]any{"choice": "1"}).AssertNoContent()

	// Null and object elements must not match "empty" or "" in In / Contains.
	c.PostBody("/", "application/json", []byte(`{"choices":["full",null]}`)).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertInvalid("choices")
	c.PostBody("/", "application/json", []byte(`{"tags":[null]}`)).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertInvalid("tags")
	c.PostBody("/", "application/json", []byte(`{"tags":[{}]}`)).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertInvalid("tags")
}

type requestAwareItem struct {
	SKU      string `json:"sku"`
	Quantity int    `json:"quantity"`
}

func (i *requestAwareItem) Rules(r *web.Request) (validation.Rules, error) {
	if r.URL.Query().Has("item-err") {
		return validation.Rules{}, errors.New("inventory service down")
	}
	maxQty := 5
	if r.Header.Get("X-VIP") == "1" {
		maxQty = 50
	}

	return validation.For(i,
		rule.Field(&i.SKU, rule.Required),
		rule.Field(&i.Quantity, rule.Min(1), rule.Max(maxQty)),
	), nil
}

type RequestAwareMeta struct {
	Source string `json:"source"`
}

func (m *RequestAwareMeta) Rules(r *web.Request) (validation.Rules, error) {
	allowed := []string{"web", "mobile"}
	if r.Header.Get("X-Internal") == "1" {
		allowed = append(allowed, "cli")
	}

	return validation.For(m,
		rule.Field(&m.Source, rule.Required, rule.In(allowed...)),
	), nil
}

type requestAwareOrder struct {
	RequestAwareMeta
	Items []requestAwareItem `json:"items"`
}

func TestNestedAndEmbeddedRequestRulesRunInValidateAndQuery(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		if _, err := r.Validate[requestAwareOrder](); err != nil {
			return web.Fail(err)
		}

		return web.NoContent()
	}).WithHeader("Accept", "application/json")

	// Nested slice item and embedded struct both invoke Rules(r *web.Request).
	c.PostJSON("/", map[string]any{
		"source": "cli",
		"items":  []any{map[string]any{"sku": "A1", "quantity": 10}},
	}).AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors", map[string][]string{
			"source":           {"The selected source is invalid."},
			"items.0.quantity": {"The items.0.quantity field must not be greater than 5."},
		})

	// Request headers change both embedded and nested Rules(r).
	c.WithHeader("X-VIP", "1").WithHeader("X-Internal", "1").PostJSON("/", map[string]any{
		"source": "cli",
		"items":  []any{map[string]any{"sku": "A1", "quantity": 10}},
	}).AssertNoContent()

	// Error returned by a nested Rules(r) aborts validation with 500.
	c.PostJSON("/?item-err=1", map[string]any{
		"source": "web",
		"items":  []any{map[string]any{"sku": "A1", "quantity": 1}},
	}).AssertStatus(http.StatusInternalServerError)

	// Standalone Validator.Validate without web panics instead of silently skipping Rules(*web.Request).
	defer func() {
		if v := recover(); v == nil || !strings.Contains(fmt.Sprint(v), "cannot be called here") {
			t.Fatalf("expected panic for standalone validation of Rules(*web.Request), got %v", v)
		}
	}()
	_, _ = validation.Validator{}.Validate(t.Context(), validation.Input{
		Target: &requestAwareOrder{},
		Data:   map[string]any{},
	})
}

var (
	authMixinACalls int
	authMixinBCalls int
)

type AuthMixinA struct{}

func (AuthMixinA) Authorize(r *web.Request) error {
	authMixinACalls++
	if r.Header.Get("X-Auth-A") != "ok" {
		return &web.Error{Status: http.StatusForbidden, Message: "missing A"}
	}

	return nil
}

type AuthMixinB struct{}

func (AuthMixinB) Authorize(r *web.Request) error {
	authMixinBCalls++
	if r.Header.Get("X-Auth-B") != "ok" {
		return &web.Error{Status: http.StatusForbidden, Message: "missing B"}
	}

	return nil
}

type formWithEmbeddedAuth struct {
	AuthMixinA
	Name string `json:"name"`
}

type formWithTwoEmbeddedAuths struct {
	AuthMixinA
	AuthMixinB
	Name string `json:"name"`
}

type formWithNestedAuth struct {
	Child AuthMixinA `json:"child"`
}

type formWithNilPtrEmbeddedAuth struct {
	*AuthMixinA
}

type badAuthorizeSig struct {
	Name string `json:"name"`
}

func (badAuthorizeSig) Authorize() error { return nil }

func assertPanics(t *testing.T, want string, handler func(r *web.Request)) {
	t.Helper()
	var got any
	c := client(t, func(r *web.Request) *web.Response {
		defer func() { got = recover() }()
		handler(r)
		return web.NoContent()
	})
	c.PostJSON("/", map[string]any{})
	if got == nil || !strings.Contains(fmt.Sprint(got), want) {
		t.Fatalf("recovered %v, want panic containing %q", got, want)
	}
}

func TestEmbeddedAuthorizeRunsOnceAndNestedOrBadAuthorizePanics(t *testing.T) {
	c1 := client(t, func(r *web.Request) *web.Response {
		if _, err := r.Validate[formWithEmbeddedAuth](); err != nil {
			return web.Fail(err)
		}
		return web.NoContent()
	})
	authMixinACalls = 0
	c1.PostJSON("/", map[string]any{"name": "ok"}).AssertStatus(http.StatusForbidden)
	if authMixinACalls != 1 {
		t.Fatalf("AuthMixinA.Authorize called %d times, want 1", authMixinACalls)
	}
	authMixinACalls = 0
	c1.WithHeader("X-Auth-A", "ok").PostJSON("/", map[string]any{"name": "ok"}).AssertNoContent()
	if authMixinACalls != 1 {
		t.Fatalf("AuthMixinA.Authorize called %d times, want 1", authMixinACalls)
	}

	// Two embedded structs defining Authorize both run.
	c2 := client(t, func(r *web.Request) *web.Response {
		if _, err := r.Validate[formWithTwoEmbeddedAuths](); err != nil {
			return web.Fail(err)
		}
		return web.NoContent()
	})
	authMixinACalls, authMixinBCalls = 0, 0
	c2.WithHeader("X-Auth-A", "ok").PostJSON("/", map[string]any{}).AssertStatus(http.StatusForbidden)
	if authMixinACalls != 1 || authMixinBCalls != 1 {
		t.Fatalf("calls = (%d, %d), want (1, 1)", authMixinACalls, authMixinBCalls)
	}

	// Nested Authorize panics rather than being silently bypassed.
	assertPanics(t, "nested struct", func(r *web.Request) {
		_, _ = r.Validate[formWithNestedAuth]()
	})

	// Nil pointer-embedded Authorize panics cleanly.
	assertPanics(t, "nil pointer", func(r *web.Request) {
		_, _ = r.Validate[formWithNilPtrEmbeddedAuth]()
	})

	// Unsupported Authorize signature panics.
	assertPanics(t, "Authorize(*web.Request) error", func(r *web.Request) {
		_, _ = r.Validate[badAuthorizeSig]()
	})
}

type paginatedStrictQuery struct {
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

func (q *paginatedStrictQuery) Rules() validation.Rules {
	return validation.For(q,
		rule.Field(&q.Limit, rule.Max(100)),
		rule.Field(&q.Offset, rule.Required, rule.LTE(&q.Limit)),
	)
}

type paginatedOptionalQuery struct {
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

func (q *paginatedOptionalQuery) Rules() validation.Rules {
	return validation.For(q,
		rule.Field(&q.Limit, rule.Max(100)),
		rule.Field(&q.Offset, rule.LTE(&q.Limit)),
	)
}

type strictModeQuery struct {
	Mode string `json:"mode"`
	Q    string `json:"q"`
}

func (q *strictModeQuery) Rules() validation.Rules {
	return validation.For(q,
		rule.Field(&q.Mode, rule.In("strict", "relaxed")),
		rule.Field(&q.Q, rule.When(q.Mode == "strict", rule.Required)),
	)
}

type nestedQueryFilter struct {
	Kind  string `json:"kind"`
	Token string `json:"token"`
}

func (f *nestedQueryFilter) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Kind, rule.In("public", "private")),
		rule.Field(&f.Token, rule.When(f.Kind == "private", rule.Required)),
	)
}

type nestedFilterQuery struct {
	Filter nestedQueryFilter `json:"filter"`
}

func TestQueryIntoPreventsCrossFieldAndConditionalFallbackBypasses(t *testing.T) {
	// Bug A (strict): ?limit=999999&offset=500 fails limit; dropping limit breaks
	// offset's LTE(&f.Limit) and offset is required, so QueryInto must fail 400.
	cStrict := client(t, func(r *web.Request) *web.Response {
		q := paginatedStrictQuery{Limit: 10}
		if err := r.QueryInto(&q); err != nil {
			return web.Fail(err)
		}
		return web.JSON(q)
	}).WithHeader("Accept", "application/json")

	cStrict.Get("/?limit=999999&offset=500").
		AssertStatus(http.StatusBadRequest).
		AssertJSONPath("errors", map[string][]string{
			"offset": {"The offset field must be less than or equal to 10."},
		})
	cStrict.Get("/?limit=999999&offset=5").
		AssertOK().
		AssertJSON(map[string]any{"limit": 10, "offset": 5})
	cStrict.Get("/?limit=50&offset=25").
		AssertOK().
		AssertJSON(map[string]any{"limit": 50, "offset": 25})

	// Bug A (optional): when offset is optional, dropping invalid limit also
	// drops inconsistent offset back to its default instead of returning Limit: 10, Offset: 500.
	cOpt := client(t, func(r *web.Request) *web.Response {
		q := paginatedOptionalQuery{Limit: 10}
		if err := r.QueryInto(&q); err != nil {
			return web.Fail(err)
		}
		return web.JSON(q)
	}).WithHeader("Accept", "application/json")

	cOpt.Get("/?limit=999999&offset=500").
		AssertOK().
		AssertJSON(map[string]any{"limit": 10, "offset": 0})

	// Bug B: ?mode=bogus resets Mode to default "strict", which makes Q required -> 400.
	cMode := client(t, func(r *web.Request) *web.Response {
		q := strictModeQuery{Mode: "strict"}
		if err := r.QueryInto(&q); err != nil {
			return web.Fail(err)
		}
		return web.JSON(q)
	}).WithHeader("Accept", "application/json")

	cMode.Get("/?mode=bogus").
		AssertStatus(http.StatusBadRequest).
		AssertJSONPath("errors.q", []string{"The q field is required."})
	cMode.Get("/?mode=bogus&q=hello").
		AssertOK().
		AssertJSON(map[string]any{"mode": "strict", "q": "hello"})

	// Bug C: nested struct's Rules() sees reset default Filter (Kind: "private")
	// rather than attacker's bound Kind: "bogus" during re-validation -> 400.
	cNested := client(t, func(r *web.Request) *web.Response {
		q := nestedFilterQuery{Filter: nestedQueryFilter{Kind: "private"}}
		if err := r.QueryInto(&q); err != nil {
			return web.Fail(err)
		}
		return web.JSON(q)
	}).WithHeader("Accept", "application/json")

	cNested.Get("/?filter[kind]=bogus").
		AssertStatus(http.StatusBadRequest).
		AssertJSONPath("errors", map[string][]string{
			"filter.kind": {"The selected filter.kind is invalid."},
		})
}

type transferForm struct {
	FromAccountID int64           `json:"from_account_id"`
	ToAccountID   int64           `json:"to_account_id"`
	AccountIDs    []int64         `json:"account_ids"`
	Flags         []bool          `json:"flags"`
	Admin         bool            `json:"admin"`
	BlockedID     int64           `json:"blocked_id"`
	StartsAt      time.Time       `json:"starts_at"`
	EndsAt        time.Time       `json:"ends_at"`
	Amount        numeric.Decimal `json:"amount"`
	Limit         int64           `json:"limit"`
}

func (f *transferForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.ToAccountID, rule.Different(&f.FromAccountID)),
		rule.Field(&f.AccountIDs, rule.DoesntContain(int64(1)), rule.Each(rule.Distinct)),
		rule.Field(&f.Flags, rule.DoesntContain(true), rule.Each(rule.Distinct)),
		rule.Field(&f.Admin, rule.NotIn(true)),
		rule.Field(&f.BlockedID, rule.NotIn(int64(1))),
		rule.Field(&f.EndsAt, rule.Different(&f.StartsAt)),
		rule.Field(&f.Amount, rule.Max(100)),
		rule.Field(&f.Limit, rule.Max(int64(9007199254740992))),
	)
}

func TestValidateRejectsCoercionAndPrecisionBypassPayloads(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		if _, err := r.Validate[transferForm](); err != nil {
			return web.Fail(err)
		}
		return web.NoContent()
	}).WithHeader("Accept", "application/json")

	c.PostBody("/", "application/json", []byte(`{
		"from_account_id": 42,
		"to_account_id": "042",
		"account_ids": ["1", "01", "+1"],
		"flags": ["yes", "on", "TRUE"],
		"admin": "yes",
		"blocked_id": "+1",
		"starts_at": "2026-01-01T13:00:00+01:00",
		"ends_at": "2026-01-01T12:00:00Z",
		"amount": 100.00000000000000001,
		"limit": 9007199254740993
	}`)).AssertStatus(http.StatusUnprocessableEntity).
		AssertInvalid(
			"to_account_id",
			"account_ids", "account_ids.0", "account_ids.1", "account_ids.2",
			"flags", "flags.0", "flags.1", "flags.2",
			"admin",
			"blocked_id",
			"ends_at",
			"amount",
			"limit",
		)

	// Valid payload passes.
	c.PostBody("/", "application/json", []byte(`{
		"from_account_id": 42,
		"to_account_id": "43",
		"account_ids": ["2", "3"],
		"flags": ["no"],
		"admin": "no",
		"blocked_id": "2",
		"starts_at": "2026-01-01T12:00:00Z",
		"ends_at": "2026-01-01T13:00:00Z",
		"amount": 100.00,
		"limit": 9007199254740992
	}`)).AssertNoContent()
}

type arrayAndBoundsForm struct {
	Codes    [2]int                                    `json:"codes"`
	Items    [2]storeOrderItem                         `json:"items"`
	Signed   int64                                     `json:"signed"`
	Unsigned uint64                                    `json:"unsigned"`
	Addr     validation.Sometimes[editProfileAddress]  `json:"addr"`
	OptAddr  validation.Sometimes[*editProfileAddress] `json:"opt_addr"`
	List     []editProfileAddress                      `json:"list"`
}

func (f *arrayAndBoundsForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Codes, rule.Each(rule.Min(1))),
		rule.Field(&f.Unsigned, rule.Max(uint64(math.MaxUint64))),
	)
}

func TestBindArraysExactIntegersUint64AndNullValueStructs(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		form, err := r.Validate[arrayAndBoundsForm]()
		if err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]any{
			"codes":    form.Codes,
			"signed":   form.Signed,
			"unsigned": fmt.Sprint(form.Unsigned),
			"opt_pres": form.OptAddr.Present,
			"opt_nil":  form.OptAddr.Value == nil,
		})
	}).WithHeader("Accept", "application/json")

	// Fixed-size arrays bind, enforce length cap, validate elements, and run nested struct Rules.
	c.PostBody("/", "application/json", []byte(`{
		"codes": [10, 20],
		"items": [{"quantity": 1}, {"quantity": 2}],
		"signed": 9007199254740993.0,
		"unsigned": 18446744073709551615,
		"opt_addr": null
	}`)).AssertOK().AssertJSON(map[string]any{
		"codes":    []int{10, 20},
		"signed":   int64(9007199254740993),
		"unsigned": "18446744073709551615",
		"opt_pres": true,
		"opt_nil":  true,
	})

	// Excess array items, int64 overflow (2^63 must not clamp on ARM64), uint64 overflow,
	// and null in Sometimes[Struct] / []Struct all fail validation.
	c.PostBody("/", "application/json", []byte(`{
		"codes": [1, 2, 3],
		"items": [{"quantity": 1}, {"quantity": 0}],
		"signed": 9223372036854775808,
		"unsigned": 18446744073709551616,
		"addr": null,
		"list": [null]
	}`)).AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors", map[string][]string{
			"codes":            {"The codes field must not have more than 2 items."},
			"items.1.quantity": {"The quantity of item #2 field must be at least 1."},
			"signed":           {"The signed field must be an integer."},
			"unsigned":         {"The unsigned field must be an integer."},
			"addr":             {"The addr field is required."},
			"list.0":           {"The list.0 field is required."},
		})

	// Fractional float past 2^53 fails int64; negative fails uint64 with min:0.
	c.PostBody("/", "application/json", []byte(`{
		"codes": "not-an-array",
		"items": [{"quantity": 1}, {"quantity": 1}],
		"signed": 9007199254740993.5,
		"unsigned": -1
	}`)).AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors.codes", []string{"The codes field must be a list."}).
		AssertJSONPath("errors.signed", []string{"The signed field must be an integer."}).
		AssertJSONPath("errors.unsigned", []string{"The unsigned field must be at least 0."})
}

// --- Regression tests for validation audit hardening ---

type nonDirectSometimesPtr struct {
	Opt *validation.Sometimes[editProfileAddress] `json:"opt"`
}

type nonDirectSometimesSlice struct {
	Items []validation.Sometimes[editProfileAddress] `json:"items"`
}

type nonDirectSometimesArray struct {
	Items [2]validation.Sometimes[editProfileAddress] `json:"items"`
}

type nonDirectSometimesMap struct {
	Items map[string]validation.Sometimes[editProfileAddress] `json:"items"`
}

type nonDirectSometimesNested struct {
	Opt validation.Sometimes[validation.Sometimes[editProfileAddress]] `json:"opt"`
}

type nonDirectSometimesEmbed struct {
	validation.Sometimes[editProfileAddress]
}

func TestNonDirectSometimesPanicsInBindValidateAndQuery(t *testing.T) {
	assertPanics(t, "can only be used as a direct struct field", func(r *web.Request) {
		_, _ = r.Validate[nonDirectSometimesPtr]()
	})
	assertPanics(t, "can only be used as a direct struct field", func(r *web.Request) {
		_, _ = r.Validate[nonDirectSometimesSlice]()
	})
	assertPanics(t, "can only be used as a direct struct field", func(r *web.Request) {
		_, _ = r.Validate[nonDirectSometimesArray]()
	})
	assertPanics(t, "can only be used as a direct struct field", func(r *web.Request) {
		_, _ = r.Validate[nonDirectSometimesMap]()
	})
	assertPanics(t, "can only be used as a direct struct field", func(r *web.Request) {
		_, _ = r.Validate[nonDirectSometimesNested]()
	})
	assertPanics(t, "can only be used as a direct struct field", func(r *web.Request) {
		_, _ = r.Validate[nonDirectSometimesEmbed]()
	})
	assertPanics(t, "can only be used as a direct struct field", func(r *web.Request) {
		_, _ = r.Validate[validation.Sometimes[editProfileAddress]]()
	})
	assertPanics(t, "can only be used as a direct struct field", func(r *web.Request) {
		_, _ = r.Bind[nonDirectSometimesPtr]()
	})
	assertPanics(t, "can only be used as a direct struct field", func(r *web.Request) {
		_, _ = r.Query[nonDirectSometimesPtr]()
	})
}

type strictBoolForm struct {
	Opt   validation.Sometimes[bool] `json:"opt"`
	Ptr   *bool                      `json:"ptr"`
	Flags []bool                     `json:"flags"`
	Plain bool                       `json:"plain"`
}

func (f *strictBoolForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Opt, rule.In(true)),
		rule.Field(&f.Ptr, rule.NotIn(false)),
		rule.Field(&f.Flags, rule.Each(rule.Boolean)),
		rule.Field(&f.Plain, rule.Func(func(_ context.Context, field validation.Field) error {
			return field.Fail("must not bypass")
		})),
	)
}

func TestEmptyStringDoesNotCoerceToBoolFalse(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		if _, err := r.Validate[strictBoolForm](); err != nil {
			return web.Fail(err)
		}
		return web.NoContent()
	}).WithHeader("Accept", "application/json")

	c.PostJSON("/", map[string]any{
		"opt":   "",
		"ptr":   "",
		"flags": []any{""},
		"plain": "",
	}).AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors", map[string][]string{
			"opt":     {"The opt field must be true or false."},
			"ptr":     {"The ptr field must be true or false."},
			"flags.0": {"The flags.0 field must be true or false."},
			"plain":   {"The plain field must be true or false."},
		})
}

type sparseArrayItem struct {
	Name string `json:"name"`
	Role string `json:"role"`
}

func (f *sparseArrayItem) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Name, rule.Required),
		rule.Field(&f.Role, rule.Required),
	)
}

type sparseArrayForm struct {
	Items [2]sparseArrayItem `json:"items"`
}

func TestSparseFormIndexOnFixedSizeArrayValidatesUnpopulatedSlot(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		if _, err := r.Validate[sparseArrayForm](); err != nil {
			return web.Fail(err)
		}
		return web.NoContent()
	}).WithHeader("Accept", "application/json")

	c.Post("/", url.Values{
		"items[1][name]": {"ok"},
		"items[1][role]": {"user"},
	}).AssertStatus(http.StatusUnprocessableEntity).
		AssertInvalid("items.0.name", "items.0.role")
}

type diffQueryStrict struct {
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

func (q *diffQueryStrict) Rules() validation.Rules {
	return validation.For(q,
		rule.Field(&q.Limit, rule.Max(100)),
		rule.Field(&q.Offset, rule.Required, rule.Different(&q.Limit)),
	)
}

type diffQueryOptional struct {
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

func (q *diffQueryOptional) Rules() validation.Rules {
	return validation.For(q,
		rule.Field(&q.Limit, rule.Max(100)),
		rule.Field(&q.Offset, rule.Different(&q.Limit)),
	)
}

func TestQueryIntoEnforcesDifferentAgainstRestoredAndOmittedDefaults(t *testing.T) {
	cStrict := client(t, web.Handler(func(r *web.Request) *web.Response {
		q := diffQueryStrict{Limit: 10}
		if err := r.QueryInto(&q); err != nil {
			return web.Fail(err)
		}
		return web.JSON(q)
	}).Through(middleware.ConvertEmptyStrings{})).WithHeader("Accept", "application/json")

	// Failing limit restores default 10, so offset=10 violates Different(&q.Limit).
	cStrict.Get("/?limit=999999&offset=10").
		AssertStatus(http.StatusBadRequest).
		AssertJSONPath("errors.offset", []string{"The offset field and limit must be different."})

	// Omitted limit keeps default 10, so offset=10 violates Different(&q.Limit).
	cStrict.Get("/?offset=10").
		AssertStatus(http.StatusBadRequest).
		AssertJSONPath("errors.offset", []string{"The offset field and limit must be different."})

	// Empty limit converted to nil keeps default 10, so offset=10 violates Different(&q.Limit).
	cStrict.Get("/?limit=&offset=10").
		AssertStatus(http.StatusBadRequest).
		AssertJSONPath("errors.offset", []string{"The offset field and limit must be different."})

	// Different offset passes when limit falls back to 10.
	cStrict.Get("/?limit=999999&offset=20").
		AssertOK().
		AssertJSON(map[string]any{"limit": 10, "offset": 20})

	// Optional offset conflicting with restored default limit drops back to 0.
	cOpt := client(t, func(r *web.Request) *web.Response {
		q := diffQueryOptional{Limit: 10}
		if err := r.QueryInto(&q); err != nil {
			return web.Fail(err)
		}
		return web.JSON(q)
	}).WithHeader("Accept", "application/json")

	cOpt.Get("/?limit=999999&offset=10").
		AssertOK().
		AssertJSON(map[string]any{"limit": 10, "offset": 0})
}

type floatPrecisionForm struct {
	Cap    float64 `json:"cap"`
	Amount float64 `json:"amount"`
	Zero   float32 `json:"zero"`
	Rate   float32 `json:"rate"`
	Limit  float32 `json:"limit"`
	Score  float32 `json:"score"`
}

func (f *floatPrecisionForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Amount, rule.LT(&f.Cap)),
		rule.Field(&f.Rate, rule.GT(&f.Zero)),
		rule.Field(&f.Score, rule.LT(&f.Limit), rule.Max(float32(0.9999999))),
	)
}

func TestFloat64AndFloat32RoundingCannotBypassNumericComparisons(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		if _, err := r.Validate[floatPrecisionForm](); err != nil {
			return web.Fail(err)
		}
		return web.NoContent()
	}).WithHeader("Accept", "application/json")

	c.PostBody("/", "application/json", []byte(`{
		"cap": 1,
		"amount": 0.99999999999999999,
		"zero": 0,
		"rate": 1e-50,
		"limit": 1,
		"score": 0.99999999
	}`)).AssertStatus(http.StatusUnprocessableEntity).
		AssertInvalid("amount", "rate", "score")

	c.PostBody("/", "application/json", []byte(`{
		"cap": 1,
		"amount": 0.5,
		"zero": 0,
		"rate": 0.25,
		"limit": 1,
		"score": 0.5
	}`)).AssertNoContent()
}

type numberTextRulesForm struct {
	Amount  numeric.Decimal `json:"amount"`
	ID      uint64          `json:"id"`
	Big     big.Int         `json:"big"`
	FloatIn float64         `json:"float_in"`
	Items   []int           `json:"items"`
}

func (f *numberTextRulesForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Amount,
			rule.Integer,
			rule.Digits(2),
			rule.AlphaNum,
			rule.NotRegex(`\.`),
			rule.EndsWith("0"),
			rule.DoesntEndWith("1"),
		),
		rule.Field(&f.ID, rule.Integer, rule.EndsWith("000"), rule.DoesntEndWith("5")),
		rule.Field(&f.Big, rule.Max(uint64(18446744073709551615))),
		rule.Field(&f.Items, rule.Each(rule.Distinct)),
	)
}

func TestNumberTextPrecisionBigIntUnmarshalerAndBoundedExponents(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		form, err := r.Validate[numberTextRulesForm]()
		if err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]any{"big": form.Big.String()})
	}).WithHeader("Accept", "application/json")

	// Decimal precision beyond float64 must fail Integer/Digits/AlphaNum/NotRegex/EndsWith/DoesntEndWith;
	// uint64 must use exact digits; Go-only underscore float must fail binding; huge exponent must not OOM.
	c.PostBody("/", "application/json", []byte(`{
		"amount": 10.000000000000000001,
		"id": 18446744073709551615,
		"big": 18446744073709551615,
		"float_in": "1_000",
		"items": ["1e1000000000", 1]
	}`)).AssertStatus(http.StatusUnprocessableEntity).
		AssertInvalid("amount", "id", "float_in", "items.0")

	// Hex float syntax also fails float binding.
	c.PostBody("/", "application/json", []byte(`{
		"float_in": "0x1p10"
	}`)).AssertStatus(http.StatusUnprocessableEntity).
		AssertInvalid("float_in")

	// Exact big.Int (non-Decimal TextUnmarshaler) preserves full JSON number precision.
	cBig := client(t, func(r *web.Request) *web.Response {
		type bigForm struct {
			Big big.Int `json:"big"`
		}
		form, err := r.Validate[bigForm]()
		if err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]any{"big": form.Big.String()})
	}).WithHeader("Accept", "application/json")

	cBig.PostBody("/", "application/json", []byte(`{"big": 18446744073709551615}`)).
		AssertOK().
		AssertJSON(map[string]any{"big": "18446744073709551615"})
}

type compositePair struct {
	ID   int  `json:"id"`
	Flag bool `json:"flag"`
}

type compositeEvent struct {
	At    time.Time       `json:"at"`
	Price numeric.Decimal `json:"price"`
}

type compositeDistinctAndCompareForm struct {
	Pairs  []compositePair  `json:"pairs"`
	Groups [][]int          `json:"groups"`
	Maps   []map[string]int `json:"maps"`
	Events []compositeEvent `json:"events"`
	First  compositeEvent   `json:"first"`
	Second compositeEvent   `json:"second"`
}

func (f *compositeDistinctAndCompareForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Pairs, rule.Each(rule.Distinct)),
		rule.Field(&f.Groups, rule.Each(rule.Distinct)),
		rule.Field(&f.Maps, rule.Each(rule.Distinct)),
		rule.Field(&f.Events, rule.Each(rule.Distinct)),
		rule.Field(&f.Second, rule.Different(&f.First)),
	)
}

func TestDistinctAndDifferentCanonicalizeCompositeBoundValues(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		if _, err := r.Validate[compositeDistinctAndCompareForm](); err != nil {
			return web.Fail(err)
		}
		return web.NoContent()
	}).WithHeader("Accept", "application/json")

	c.PostJSON("/", map[string]any{
		"pairs": []any{
			map[string]any{"id": 1, "flag": true},
			map[string]any{"id": "01", "flag": "yes", "ignored": 123},
		},
		"groups": []any{[]any{1}, []any{"01"}},
		"maps":   []any{map[string]any{"a": 1}, map[string]any{"a": "01"}},
		"events": []any{
			map[string]any{"at": "2026-01-01T12:00:00Z", "price": "1.0"},
			map[string]any{"at": "2026-01-01T13:00:00+01:00", "price": "1.00"},
		},
		"first":  map[string]any{"at": "2026-01-01T12:00:00Z", "price": "1.0"},
		"second": map[string]any{"at": "2026-01-01T13:00:00+01:00", "price": "1.00"},
	}).AssertStatus(http.StatusUnprocessableEntity).
		AssertInvalid(
			"pairs.0", "pairs.1",
			"groups.0", "groups.1",
			"maps.0", "maps.1",
			"events.0", "events.1",
			"second",
		)

	c.PostJSON("/", map[string]any{
		"pairs": []any{
			map[string]any{"id": 1, "flag": true},
			map[string]any{"id": 2, "flag": true},
		},
		"groups": []any{[]any{1}, []any{2}},
		"maps":   []any{map[string]any{"a": 1}, map[string]any{"a": 2}},
		"events": []any{
			map[string]any{"at": "2026-01-01T12:00:00Z", "price": "1.0"},
			map[string]any{"at": "2026-01-01T12:00:00Z", "price": "2.0"},
		},
		"first":  map[string]any{"at": "2026-01-01T12:00:00Z", "price": "1.0"},
		"second": map[string]any{"at": "2026-01-01T14:00:00Z", "price": "1.00"},
	}).AssertNoContent()
}

type unexportedAuthEmbed struct{}

func (unexportedAuthEmbed) Authorize(*web.Request) error {
	return &web.Error{Status: http.StatusForbidden}
}

type formWithUnexportedAuthEmbed struct {
	unexportedAuthEmbed
	Title string `json:"title"`
}

type DualAuthWrapper struct {
	AuthMixinA
}

type formWithEmbeddedAndNestedAuthWrapper struct {
	DualAuthWrapper
	Child DualAuthWrapper `json:"child"`
}

func TestUnexportedEmbedAuthorizeAndRootPlusNestedAuthWrapperPanic(t *testing.T) {
	assertPanics(t, "unexported embedded struct", func(r *web.Request) {
		_, _ = r.Validate[formWithUnexportedAuthEmbed]()
	})
	assertPanics(t, "nested struct", func(r *web.Request) {
		_, _ = r.Validate[formWithEmbeddedAndNestedAuthWrapper]()
	})
}

// --- Regression tests for Round 2 red-team hardening ---

type nestedQueryRangeDiff struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

func (r *nestedQueryRangeDiff) Rules() validation.Rules {
	return validation.For(r,
		rule.Field(&r.Max, rule.Different(&r.Min)),
	)
}

type nestedQueryRangeGTE struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

func (r *nestedQueryRangeGTE) Rules() validation.Rules {
	return validation.For(r,
		rule.Field(&r.Max, rule.GTE(&r.Min)),
	)
}

type nestedQuerySearch struct {
	Range nestedQueryRangeDiff `json:"range"`
	Limit int                  `json:"limit"`
}

func (s *nestedQuerySearch) Rules() validation.Rules {
	return validation.For(s,
		rule.Field(&s.Limit, rule.Required, rule.Different(&s.Range.Min)),
	)
}

type nestedQuerySearchGTE struct {
	Range nestedQueryRangeGTE `json:"range"`
}

type nestedQueryPtrSearch struct {
	Range *nestedQueryRangeGTE `json:"range"`
}

func TestQueryIntoPreservesNestedStructDefaultsWhenPartiallySent(t *testing.T) {
	// Case 1: ?range[max]=10 with Different(&r.Min) when Min defaults to 10 resets range.
	cDiff := client(t, func(r *web.Request) *web.Response {
		s := nestedQuerySearch{Range: nestedQueryRangeDiff{Min: 10, Max: 20}, Limit: 5}
		if err := r.QueryInto(&s); err != nil {
			return web.Fail(err)
		}
		return web.JSON(s)
	}).WithHeader("Accept", "application/json")

	cDiff.Get("/?range[max]=10&limit=5").
		AssertOK().
		AssertJSON(map[string]any{
			"range": map[string]any{"min": 10, "max": 20},
			"limit": 5,
		})

	// Case 2: ?range[max]=30&limit=10 with Different(&s.Range.Min) fails 400.
	cDiff.Get("/?range[max]=30&limit=10").
		AssertStatus(http.StatusBadRequest).
		AssertJSONPath("errors.limit", []string{"The limit field and range.min must be different."})

	// Case 3: ?range[max]=25 with GTE(&r.Min) passes with Min=10, Max=25; ?range[max]=5 resets.
	cGTE := client(t, func(r *web.Request) *web.Response {
		s := nestedQuerySearchGTE{Range: nestedQueryRangeGTE{Min: 10, Max: 20}}
		if err := r.QueryInto(&s); err != nil {
			return web.Fail(err)
		}
		return web.JSON(s)
	}).WithHeader("Accept", "application/json")

	cGTE.Get("/?range[max]=25").
		AssertOK().
		AssertJSON(map[string]any{
			"range": map[string]any{"min": 10, "max": 25},
		})
	cGTE.Get("/?range[max]=5").
		AssertOK().
		AssertJSON(map[string]any{
			"range": map[string]any{"min": 10, "max": 20},
		})

	// Nested pointer-to-struct default is also preserved without mutating saved snapshot.
	cPtr := client(t, func(r *web.Request) *web.Response {
		s := nestedQueryPtrSearch{Range: &nestedQueryRangeGTE{Min: 10, Max: 20}}
		if err := r.QueryInto(&s); err != nil {
			return web.Fail(err)
		}
		return web.JSON(s)
	}).WithHeader("Accept", "application/json")

	cPtr.Get("/?range[max]=25").
		AssertOK().
		AssertJSON(map[string]any{
			"range": map[string]any{"min": 10, "max": 25},
		})
	cPtr.Get("/?range[max]=5").
		AssertOK().
		AssertJSON(map[string]any{
			"range": map[string]any{"min": 10, "max": 20},
		})
}

type fixedArrayRulesForm struct {
	Codes [3]int  `json:"codes"`
	Ptrs  [3]*int `json:"ptrs"`
	Pairs [2]struct {
		A int `json:"a"`
	} `json:"pairs"`
}

func (f *fixedArrayRulesForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Codes,
			rule.DoesntContain(0),
			rule.In(10, 20, 30),
			rule.Each(rule.Required, rule.Min(10), rule.NotIn(0), rule.Distinct),
		),
		rule.Field(&f.Ptrs, rule.Each(rule.Required)),
		rule.Field(&f.Pairs, rule.Each(rule.Distinct)),
	)
}

func TestFixedSizeArrayUnsubmittedSlotsCannotBypassRulesOrKeepStaleData(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		form := fixedArrayRulesForm{Codes: [3]int{99, 98, 97}}
		err := r.ValidateInto(&form)
		if err != nil {
			// Verify trailing slots were zeroed rather than keeping stale values.
			if form.Codes[1] != 0 || form.Codes[2] != 0 {
				t.Errorf("stale trailing array slots left behind: %v", form.Codes)
			}
			return web.Fail(err)
		}
		return web.JSON(form.Codes)
	}).WithHeader("Accept", "application/json")

	// Short array on [3]int, [3]*int, and [2]Pair (whose unsubmitted zero Pair duplicates {a:0}) all fail.
	c.PostJSON("/", map[string]any{
		"codes": []any{20},
		"ptrs":  []any{20},
		"pairs": []any{map[string]any{"a": 0}},
	}).AssertStatus(http.StatusUnprocessableEntity).
		AssertInvalid("codes.1", "codes.2", "ptrs.1", "ptrs.2", "pairs.0")

	// Full valid arrays pass.
	c.PostJSON("/", map[string]any{
		"codes": []any{10, 20, 30},
		"ptrs":  []any{1, 2, 3},
		"pairs": []any{map[string]any{"a": 1}, map[string]any{"a": 2}},
	}).AssertOK().AssertJSON([]int{10, 20, 30})
}

type opaqueToken struct {
	raw string
}

func (t *opaqueToken) UnmarshalText(b []byte) error {
	t.raw = strings.ToLower(string(b))
	return nil
}

type opaqueSliceToken struct {
	raw []byte
}

func (t *opaqueSliceToken) UnmarshalText(b []byte) error {
	t.raw = append([]byte(nil), b...)
	return nil
}

type opaqueTokenForm struct {
	Primary      opaqueToken        `json:"primary"`
	Confirm      opaqueToken        `json:"confirm"`
	Secret       opaqueToken        `json:"secret"`
	SecretConf   opaqueToken        `json:"secret_confirmation"`
	Tokens       []opaqueToken      `json:"tokens"`
	SlicePrimary opaqueSliceToken   `json:"slice_primary"`
	SliceConfirm opaqueSliceToken   `json:"slice_confirm"`
	SliceTokens  []opaqueSliceToken `json:"slice_tokens"`
}

func (f *opaqueTokenForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Confirm, rule.Same(&f.Primary)),
		rule.Field(&f.Secret, rule.Confirmed),
		rule.Field(&f.Tokens, rule.Each(rule.Distinct)),
		rule.Field(&f.SliceConfirm, rule.Same(&f.SlicePrimary)),
		rule.Field(&f.SliceTokens, rule.Each(rule.Distinct)),
	)
}

func TestUnexportedFieldTextUnmarshalerRespectsSameConfirmedAndDistinct(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		if _, err := r.Validate[opaqueTokenForm](); err != nil {
			return web.Fail(err)
		}
		return web.NoContent()
	}).WithHeader("Accept", "application/json")

	// Different values must fail Same and Confirmed; normalized duplicates fail Distinct.
	c.PostJSON("/", map[string]any{
		"primary":             "abc",
		"confirm":             "xyz",
		"secret":              "one",
		"secret_confirmation": "two",
		"tokens":              []any{"abc", "ABC"},
		"slice_primary":       "foo",
		"slice_confirm":       "bar",
		"slice_tokens":        []any{"dup", "dup"},
	}).AssertStatus(http.StatusUnprocessableEntity).
		AssertInvalid("confirm", "secret", "tokens.0", "tokens.1", "slice_confirm", "slice_tokens.0", "slice_tokens.1")

	// Matching values pass Same and Confirmed; distinct values pass Distinct (not collapsed to O:{};).
	c.PostJSON("/", map[string]any{
		"primary":             "ABC",
		"confirm":             "abc",
		"secret":              "One",
		"secret_confirmation": "one",
		"tokens":              []any{"abc", "xyz"},
		"slice_primary":       "foo",
		"slice_confirm":       "foo",
		"slice_tokens":        []any{"alpha", "beta"},
	}).AssertNoContent()
}

type normSlug string

func (s *normSlug) UnmarshalText(b []byte) error {
	*s = normSlug(strings.ToLower(strings.TrimSpace(string(b))))
	return nil
}

type definedRole string
type definedFlag bool

type definedTypesForm struct {
	Slugs    []normSlug  `json:"slugs"`
	RoleA    definedRole `json:"role_a"`
	RoleB    string      `json:"role_b"`
	SameRole string      `json:"same_role"`
	FlagA    definedFlag `json:"flag_a"`
	FlagB    bool        `json:"flag_b"`
	SameFlag bool        `json:"same_flag"`
}

func (f *definedTypesForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Slugs, rule.Each(rule.Distinct)),
		rule.Field(&f.RoleB, rule.Different(&f.RoleA)),
		rule.Field(&f.SameRole, rule.Same(&f.RoleA)),
		rule.Field(&f.FlagB, rule.Different(&f.FlagA)),
		rule.Field(&f.SameFlag, rule.Same(&f.FlagA)),
	)
}

func TestDefinedStringAndBoolTypesEnforceDistinctDifferentAndSame(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		if _, err := r.Validate[definedTypesForm](); err != nil {
			return web.Fail(err)
		}
		return web.NoContent()
	}).WithHeader("Accept", "application/json")

	c.PostJSON("/", map[string]any{
		"slugs":     []any{"Admin", "admin"},
		"role_a":    "admin",
		"role_b":    "admin",
		"same_role": "guest",
		"flag_a":    true,
		"flag_b":    true,
		"same_flag": false,
	}).AssertStatus(http.StatusUnprocessableEntity).
		AssertInvalid("slugs.0", "slugs.1", "role_b", "same_role", "flag_b", "same_flag")

	c.PostJSON("/", map[string]any{
		"slugs":     []any{"Admin", "editor"},
		"role_a":    "admin",
		"role_b":    "guest",
		"same_role": "admin",
		"flag_a":    true,
		"flag_b":    false,
		"same_flag": true,
	}).AssertNoContent()
}

type validateIntoClearForm struct {
	Title  string                        `json:"title"`
	Count  int                           `json:"count"`
	Note   *string                       `json:"note"`
	Tags   []string                      `json:"tags"`
	Meta   map[string]string             `json:"meta"`
	Codes  [2]int                        `json:"codes"`
	At     time.Time                     `json:"at"`
	Opt    validation.Sometimes[*string] `json:"opt"`
	secret string
}

func (f *validateIntoClearForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Title, rule.Max(50)),
	)
}

func TestValidateIntoZeroesPrePopulatedExportedFieldsOnNullAndKeepsUnexported(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		note := "stale-note"
		optNote := "stale-opt"
		form := validateIntoClearForm{
			Title:  "stale-title",
			Count:  42,
			Note:   &note,
			Tags:   []string{"a"},
			Meta:   map[string]string{"k": "v"},
			Codes:  [2]int{1, 2},
			At:     time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
			Opt:    validation.Sometimes[*string]{Value: &optNote, Present: true},
			secret: "keep-me",
		}
		if err := r.ValidateInto(&form); err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]any{
			"title":       form.Title,
			"count":       form.Count,
			"note_nil":    form.Note == nil,
			"tags_nil":    form.Tags == nil,
			"meta_nil":    form.Meta == nil,
			"codes":       form.Codes,
			"at_zero":     form.At.IsZero(),
			"opt_present": form.Opt.Present,
			"opt_nil":     form.Opt.Value == nil,
			"secret":      form.secret,
		})
	}).WithHeader("Accept", "application/json")

	// Explicit JSON nulls must clear every pre-populated exported field while preserving unexported fields.
	c.PostBody("/", "application/json", []byte(`{
		"title": null,
		"count": null,
		"note": null,
		"tags": null,
		"meta": null,
		"codes": null,
		"at": null,
		"opt": null
	}`)).AssertOK().AssertJSON(map[string]any{
		"title":       "",
		"count":       0,
		"note_nil":    true,
		"tags_nil":    true,
		"meta_nil":    true,
		"codes":       []int{0, 0},
		"at_zero":     true,
		"opt_present": true,
		"opt_nil":     true,
		"secret":      "keep-me",
	})

	// Omitted fields in ValidateInto also clear pre-populated exported fields.
	c.PostBody("/", "application/json", []byte(`{}`)).AssertOK().AssertJSON(map[string]any{
		"title":       "",
		"count":       0,
		"note_nil":    true,
		"tags_nil":    true,
		"meta_nil":    true,
		"codes":       []int{0, 0},
		"at_zero":     true,
		"opt_present": false,
		"opt_nil":     true,
		"secret":      "keep-me",
	})

	// QueryInto with explicit nil on Sometimes[*string] clears the pointer value.
	type queryOptForm struct {
		Opt validation.Sometimes[*string] `json:"opt"`
	}
	cQuery := client(t, web.Handler(func(r *web.Request) *web.Response {
		old := "stale"
		q := queryOptForm{Opt: validation.Sometimes[*string]{Value: &old, Present: true}}
		if err := r.QueryInto(&q); err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]any{
			"present": q.Opt.Present,
			"is_nil":  q.Opt.Value == nil,
		})
	}).Through(middleware.ConvertEmptyStrings{})).WithHeader("Accept", "application/json")

	cQuery.Get("/?opt=").AssertOK().AssertJSON(map[string]any{
		"present": true,
		"is_nil":  true,
	})
}

func TestHugeDecimalMantissaRejectedQuicklyInValidate(t *testing.T) {
	type hugeForm struct {
		Amount numeric.Decimal `json:"amount"`
		Raw    string          `json:"raw"`
	}
	c := client(t, func(r *web.Request) *web.Response {
		var f hugeForm
		if err := r.ValidateInto(&f); err != nil {
			return web.Fail(err)
		}
		rules := validation.For(&f, rule.Field(&f.Raw, rule.Min(1)))
		errs, err := validation.Validator{Rules: rules}.Validate(r, validation.Input{
			Data:   map[string]any{"raw": f.Raw},
			Target: &f,
		})
		if err != nil {
			return web.Fail(err)
		}
		if len(errs) > 0 {
			return web.InvalidErrors(errs)
		}
		return web.NoContent()
	}).WithHeader("Accept", "application/json")

	huge := "0." + strings.Repeat("5", 500_000)
	start := time.Now()
	c.PostJSON("/", map[string]any{"amount": huge, "raw": huge}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertInvalid("amount")
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("validating huge decimal took %v, want fast rejection", elapsed)
	}
}

type authAndRulesForm struct {
	Name string `json:"name"`
}

func (authAndRulesForm) Authorize(*web.Request) error {
	return &web.Error{Status: http.StatusForbidden}
}

func (f *authAndRulesForm) Rules() validation.Rules {
	return validation.For(f, rule.Field(&f.Name, rule.Required))
}

func TestValidatePanicsOnNonStructTargets(t *testing.T) {
	assertPanics(t, "non-nil pointer to a struct", func(r *web.Request) {
		_, _ = r.Validate[*authAndRulesForm]()
	})
	assertPanics(t, "non-nil pointer to a struct", func(r *web.Request) {
		_, _ = r.Validate[map[string]authAndRulesForm]()
	})
	assertPanics(t, "non-nil pointer to a struct", func(r *web.Request) {
		_, _ = r.Validate[[]authAndRulesForm]()
	})
	assertPanics(t, "non-nil pointer to a struct", func(r *web.Request) {
		_, _ = r.Validate[[2]authAndRulesForm]()
	})
	assertPanics(t, "non-nil pointer to a struct", func(r *web.Request) {
		_, _ = r.Validate[int]()
	})
	assertPanics(t, "non-nil pointer to a struct", func(r *web.Request) {
		_ = r.ValidateInto(nil)
	})
	assertPanics(t, "non-nil pointer to a struct", func(r *web.Request) {
		_ = r.ValidateInto((*authAndRulesForm)(nil))
	})
	assertPanics(t, "non-nil pointer to a struct", func(r *web.Request) {
		_ = r.ValidateInto(authAndRulesForm{})
	})

	// Bind still accepts non-struct pointer targets such as map[string]any.
	c := client(t, func(r *web.Request) *web.Response {
		got, err := r.Bind[map[string]any]()
		if err != nil {
			return web.Fail(err)
		}
		return web.JSON(got)
	}).WithHeader("Accept", "application/json")
	c.PostJSON("/", map[string]any{"k": "v"}).AssertOK().AssertJSON(map[string]any{"k": "v"})
}

type NestedEmbedPaging struct {
	Page    int `json:"page"`
	PerPage int `json:"per_page"`
}

func (p *NestedEmbedPaging) Rules() validation.Rules {
	return validation.For(p,
		rule.Field(&p.Page, rule.Min(1), rule.Max(100), rule.Different(&p.PerPage)),
		rule.Field(&p.PerPage, rule.Min(1), rule.Max(100)),
	)
}

type nestedEmbedFilter struct {
	*NestedEmbedPaging
	Sort string `json:"sort"`
}

type nestedEmbedSearch struct {
	Filter nestedEmbedFilter `json:"filter"`
}

func TestQueryIntoPreservesDefaultsForNestedEmbeddedPointerStruct(t *testing.T) {
	origPaging := &NestedEmbedPaging{Page: 1, PerPage: 20}
	c := client(t, func(r *web.Request) *web.Response {
		s := nestedEmbedSearch{
			Filter: nestedEmbedFilter{
				NestedEmbedPaging: origPaging,
				Sort:              "asc",
			},
		}
		if err := r.QueryInto(&s); err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]any{
			"page":     s.Filter.Page,
			"per_page": s.Filter.PerPage,
			"sort":     s.Filter.Sort,
		})
	}).WithHeader("Accept", "application/json")

	// Failing nested embedded pointer field drops filter and restores untouched defaults.
	c.Get("/?filter[page]=999999").AssertOK().AssertJSON(map[string]any{
		"page":     1,
		"per_page": 20,
		"sort":     "asc",
	})
	if origPaging.Page != 1 {
		t.Fatalf("caller's shared *NestedEmbedPaging was mutated to Page=%d, want 1", origPaging.Page)
	}

	// Cross-field Different(&p.PerPage) sees preserved default PerPage=20 and drops filter.
	c.Get("/?filter[page]=20").AssertOK().AssertJSON(map[string]any{
		"page":     1,
		"per_page": 20,
		"sort":     "asc",
	})
	if origPaging.Page != 1 {
		t.Fatalf("caller's shared *NestedEmbedPaging was mutated to Page=%d, want 1", origPaging.Page)
	}

	// Valid query updates page while keeping defaults and leaving caller's original pointer untouched.
	c.Get("/?filter[page]=5").AssertOK().AssertJSON(map[string]any{
		"page":     5,
		"per_page": 20,
		"sort":     "asc",
	})
	if origPaging.Page != 1 {
		t.Fatalf("caller's shared *NestedEmbedPaging was mutated to Page=%d, want 1", origPaging.Page)
	}
}

type queryRange struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

func (rg *queryRange) Rules() validation.Rules {
	return validation.For(rg,
		rule.Field(&rg.Max, rule.Different(&rg.Min)),
	)
}

func TestQueryIntoPreservesDefaultsForSometimesStruct(t *testing.T) {
	type valueForm struct {
		Range validation.Sometimes[queryRange] `json:"range"`
	}
	cVal := client(t, func(r *web.Request) *web.Response {
		f := valueForm{
			Range: validation.Sometimes[queryRange]{
				Value:   queryRange{Min: 50, Max: 100},
				Present: true,
			},
		}
		if err := r.QueryInto(&f); err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]any{
			"present": f.Range.Present,
			"min":     f.Range.Value.Min,
			"max":     f.Range.Value.Max,
		})
	}).WithHeader("Accept", "application/json")

	// ?range[max]=50 collides with preserved default Min=50 via Different(&rg.Min) and reverts to default.
	cVal.Get("/?range[max]=50").AssertOK().AssertJSON(map[string]any{
		"present": true,
		"min":     50,
		"max":     100,
	})
	// ?range[max]=75 differs from preserved default Min=50 and succeeds.
	cVal.Get("/?range[max]=75").AssertOK().AssertJSON(map[string]any{
		"present": true,
		"min":     50,
		"max":     75,
	})

	// Same behavior for Sometimes[*queryRange].
	type ptrForm struct {
		Range validation.Sometimes[*queryRange] `json:"range"`
	}
	origRange := &queryRange{Min: 50, Max: 100}
	cPtr := client(t, func(r *web.Request) *web.Response {
		f := ptrForm{
			Range: validation.Sometimes[*queryRange]{
				Value:   origRange,
				Present: true,
			},
		}
		if err := r.QueryInto(&f); err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]any{
			"present": f.Range.Present,
			"min":     f.Range.Value.Min,
			"max":     f.Range.Value.Max,
		})
	}).WithHeader("Accept", "application/json")

	cPtr.Get("/?range[max]=50").AssertOK().AssertJSON(map[string]any{
		"present": true,
		"min":     50,
		"max":     100,
	})
	cPtr.Get("/?range[max]=75").AssertOK().AssertJSON(map[string]any{
		"present": true,
		"min":     50,
		"max":     75,
	})
	if origRange.Max != 100 {
		t.Fatalf("caller's shared *queryRange was mutated to Max=%d, want 100", origRange.Max)
	}

	// An absent Sometimes (Present: false) does not leak stale struct values as defaults.
	cAbsent := client(t, func(r *web.Request) *web.Response {
		f := valueForm{
			Range: validation.Sometimes[queryRange]{
				Value:   queryRange{Min: 50, Max: 100},
				Present: false,
			},
		}
		if err := r.QueryInto(&f); err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]any{
			"present": f.Range.Present,
			"min":     f.Range.Value.Min,
			"max":     f.Range.Value.Max,
		})
	}).WithHeader("Accept", "application/json")

	cAbsent.Get("/?range[max]=50").AssertOK().AssertJSON(map[string]any{
		"present": true,
		"min":     0,
		"max":     50,
	})
}

type itemWithUnexportedField struct {
	meta  string
	Price numeric.Decimal `json:"price"`
	At    time.Time       `json:"at"`
	ID    *int            `json:"id"`
}

type unexportedFieldsCompareForm struct {
	Items []itemWithUnexportedField `json:"items"`
	A     itemWithUnexportedField   `json:"a"`
	B     itemWithUnexportedField   `json:"b"`
}

func (f *unexportedFieldsCompareForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Items, rule.Each(rule.Distinct)),
		rule.Field(&f.A, rule.Different(&f.B)),
	)
}

func TestUnexportedFieldsWithCanonicalExportedTypesInDistinctAndDifferent(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		if _, err := r.Validate[unexportedFieldsCompareForm](); err != nil {
			return web.Fail(err)
		}
		return web.NoContent()
	}).WithHeader("Accept", "application/json")

	// Equivalent Decimal scales, equivalent UTC instants, and distinct *int pointers with same value
	// must be treated as equal in both Distinct and Different even when the struct has unexported fields.
	c.PostJSON("/", map[string]any{
		"items": []map[string]any{
			{"price": "10.00", "at": "2026-01-01T00:00:00Z", "id": 7},
			{"price": "10", "at": "2026-01-01T02:00:00+02:00", "id": 7},
		},
		"a": map[string]any{"price": "25.00", "at": "2026-06-01T12:00:00Z", "id": 3},
		"b": map[string]any{"price": "25", "at": "2026-06-01T14:00:00+02:00", "id": 3},
	}).AssertStatus(http.StatusUnprocessableEntity).
		AssertInvalid("items.0", "items.1", "a")

	// Distinct values pass.
	c.PostJSON("/", map[string]any{
		"items": []map[string]any{
			{"price": "10.00", "at": "2026-01-01T00:00:00Z", "id": 7},
			{"price": "10.01", "at": "2026-01-01T00:00:00Z", "id": 7},
		},
		"a": map[string]any{"price": "25.00", "at": "2026-06-01T12:00:00Z", "id": 3},
		"b": map[string]any{"price": "25.00", "at": "2026-06-01T12:00:00Z", "id": 4},
	}).AssertStatus(http.StatusNoContent)

	// Pre-populated distinct unexported fields via ValidateInto remain distinct even when exported fields match.
	cInto := client(t, func(r *web.Request) *web.Response {
		form := unexportedFieldsCompareForm{
			A: itemWithUnexportedField{meta: "first"},
			B: itemWithUnexportedField{meta: "second"},
		}
		if err := r.ValidateInto(&form); err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]string{"a": form.A.meta, "b": form.B.meta})
	}).WithHeader("Accept", "application/json")

	cInto.PostJSON("/", map[string]any{
		"a": map[string]any{"price": "25.00", "at": "2026-06-01T12:00:00Z", "id": 3},
		"b": map[string]any{"price": "25", "at": "2026-06-01T14:00:00+02:00", "id": 3},
	}).AssertOK().AssertJSON(map[string]string{"a": "first", "b": "second"})
}

type fixedPtrArrayInForm struct {
	Codes [3]*int `json:"codes"`
}

func (f *fixedPtrArrayInForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Codes, rule.In(1, 2)),
	)
}

func TestFixedArrayRuleInRejectsUnsubmittedSlots(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		if _, err := r.Validate[fixedPtrArrayInForm](); err != nil {
			return web.Fail(err)
		}
		return web.NoContent()
	}).WithHeader("Accept", "application/json")

	// Submitting only 1 item into [3]*int leaves 2 unsubmitted nil slots, which must fail rule.In.
	c.PostJSON("/", map[string]any{"codes": []any{1}}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertInvalid("codes")

	// Submitting all 3 valid items passes.
	c.PostJSON("/", map[string]any{"codes": []any{1, 2, 1}}).
		AssertStatus(http.StatusNoContent)
}

// --- Regression tests for Round 4 red-team hardening ---

type ptrEnumRole int

const (
	ptrEnumUser ptrEnumRole = iota
	ptrEnumAdmin
)

func (r *ptrEnumRole) MarshalText() ([]byte, error) {
	switch *r {
	case ptrEnumUser:
		return []byte("user"), nil
	case ptrEnumAdmin:
		return []byte("admin"), nil
	default:
		return nil, errors.New("unknown role")
	}
}

func (r *ptrEnumRole) UnmarshalText(text []byte) error {
	switch string(text) {
	case "user":
		*r = ptrEnumUser
	case "admin":
		*r = ptrEnumAdmin
	default:
		return errors.New("unknown role")
	}

	return nil
}

type ptrEnumRoleForm struct {
	Role  ptrEnumRole   `json:"role"`
	Roles []ptrEnumRole `json:"roles"`
}

func (f *ptrEnumRoleForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Role, rule.Required, rule.NotIn(ptrEnumAdmin)),
		rule.Field(&f.Roles, rule.DoesntContain(ptrEnumAdmin)),
	)
}

func TestPointerReceiverTextMarshalerCannotBypassNotInOrDoesntContain(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		if _, err := r.Validate[ptrEnumRoleForm](); err != nil {
			return web.Fail(err)
		}
		return web.NoContent()
	}).WithHeader("Accept", "application/json")

	c.PostJSON("/", map[string]any{
		"role":  "admin",
		"roles": []string{"user", "admin"},
	}).AssertStatus(http.StatusUnprocessableEntity).
		AssertInvalid("role", "roles")

	c.PostJSON("/", map[string]any{
		"role":  "user",
		"roles": []string{"user"},
	}).AssertStatus(http.StatusNoContent)
}

type unexportedRequestRulesEmbed struct {
	Title string `json:"title"`
}

func (u *unexportedRequestRulesEmbed) Rules(*web.Request) (validation.Rules, error) {
	return validation.For(u, rule.Field(&u.Title, rule.Required)), nil
}

type formWithUnexportedReqRulesEmbed struct {
	unexportedRequestRulesEmbed
	Body string `json:"body"`
}

type ExportedReqRulesEmbed struct {
	Title string `json:"title"`
}

func (e *ExportedReqRulesEmbed) Rules(*web.Request) (validation.Rules, error) {
	return validation.For(e, rule.Field(&e.Title, rule.Required)), nil
}

type formWithJSONIgnoredReqRulesEmbed struct {
	ExportedReqRulesEmbed `json:"-"`
	Body                  string `json:"body"`
}

type RequestRulesInterface interface {
	Rules(*web.Request) (validation.Rules, error)
}

type formWithReqRulesInterface struct {
	RequestRulesInterface `json:"-"`
	Title                 string `json:"title"`
}

type reqRulesImpl struct {
	Title string `json:"title"`
}

func (p *reqRulesImpl) Rules(*web.Request) (validation.Rules, error) {
	return validation.For(p, rule.Field(&p.Title, rule.Required)), nil
}

type AuthInterface interface {
	Authorize(*web.Request) error
}

type unexportedAuthInterface interface {
	Authorize(*web.Request) error
}

type BadAuthInterface interface {
	Authorize() error
}

type formWithAuthInterface struct {
	AuthInterface `json:"-"`
	Name          string `json:"name"`
}

type AuthInterfaceWrapper struct {
	AuthInterface `json:"-"`
}

type formWithOwnAuthAndWrappedAuthInterface struct {
	AuthInterfaceWrapper
	Name string `json:"name"`
}

func (formWithOwnAuthAndWrappedAuthInterface) Authorize(*web.Request) error {
	return nil
}

type formWithUnexportedAuthInterface struct {
	unexportedAuthInterface
}

type formWithBadAuthInterface struct {
	BadAuthInterface
}

type formWithNestedAuthInterface struct {
	Child AuthInterfaceWrapper `json:"child"`
}

type formWithNilPtrWrappedAuthInterface struct {
	*AuthInterfaceWrapper
}

type formWithJSONIgnoredAuthMixin struct {
	AuthMixinA `json:"-"`
	Name       string `json:"name"`
}

type denyAllAuth struct {
	calls int
}

func (d *denyAllAuth) Authorize(*web.Request) error {
	d.calls++
	return &web.Error{Status: http.StatusForbidden, Message: "denied by interface"}
}

func TestEmbeddedRulesAndAuthorizeInterfacesAndIgnoredEmbeds(t *testing.T) {
	// Unexported and json:"-" Rules(*web.Request) embeds must panic rather than silently skip.
	assertPanics(t, "unexported embedded struct", func(r *web.Request) {
		_, _ = r.Validate[formWithUnexportedReqRulesEmbed]()
	})
	assertPanics(t, `json:"-"`, func(r *web.Request) {
		_, _ = r.Validate[formWithJSONIgnoredReqRulesEmbed]()
	})
	assertPanics(t, "nil interface", func(r *web.Request) {
		_, _ = r.Validate[formWithReqRulesInterface]()
	})

	// Non-nil embedded Rules(*web.Request) interface runs via ValidateInto.
	cRules := client(t, func(r *web.Request) *web.Response {
		form := formWithReqRulesInterface{RequestRulesInterface: &reqRulesImpl{}}
		if err := r.ValidateInto(&form); err != nil {
			return web.Fail(err)
		}
		return web.NoContent()
	}).WithHeader("Accept", "application/json")
	cRules.PostJSON("/", map[string]any{}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertInvalid("title")
	cRules.PostJSON("/", map[string]any{"title": "hello"}).
		AssertStatus(http.StatusNoContent)

	// Embedded Authorize interface inside an exported embedded struct MUST run even
	// when the outer form defines its own Authorize method.
	auth := &denyAllAuth{}
	cAuth := client(t, func(r *web.Request) *web.Response {
		form := formWithOwnAuthAndWrappedAuthInterface{
			AuthInterfaceWrapper: AuthInterfaceWrapper{AuthInterface: auth},
		}
		if err := r.ValidateInto(&form); err != nil {
			return web.Fail(err)
		}
		return web.NoContent()
	}).WithHeader("Accept", "application/json")
	cAuth.PostJSON("/", map[string]any{"name": "ok"}).AssertStatus(http.StatusForbidden)
	if auth.calls != 1 {
		t.Fatalf("wrapped AuthInterface.Authorize called %d times, want 1", auth.calls)
	}

	// Nil, unexported, bad-signature, nested, and nil-ptr-wrapped Authorize interfaces all panic.
	assertPanics(t, "nil interface", func(r *web.Request) {
		_, _ = r.Validate[formWithAuthInterface]()
	})
	assertPanics(t, "unexported embedded interface", func(r *web.Request) {
		_, _ = r.Validate[formWithUnexportedAuthInterface]()
	})
	assertPanics(t, "Authorize(*web.Request) error", func(r *web.Request) {
		_, _ = r.Validate[formWithBadAuthInterface]()
	})
	assertPanics(t, "nested struct", func(r *web.Request) {
		_, _ = r.Validate[formWithNestedAuthInterface]()
	})
	assertPanics(t, "nil pointer", func(r *web.Request) {
		_, _ = r.Validate[formWithNilPtrWrappedAuthInterface]()
	})

	// Exported json:"-" embedded Authorize struct still runs (never silently skipped).
	authMixinACalls = 0
	cIgnoredAuth := client(t, func(r *web.Request) *web.Response {
		if _, err := r.Validate[formWithJSONIgnoredAuthMixin](); err != nil {
			return web.Fail(err)
		}
		return web.NoContent()
	})
	cIgnoredAuth.PostJSON("/", map[string]any{"name": "ok"}).AssertStatus(http.StatusForbidden)
	if authMixinACalls != 1 {
		t.Fatalf("json:\"-\" AuthMixinA.Authorize called %d times, want 1", authMixinACalls)
	}
}

type largeDecimalForm struct {
	Amount numeric.Decimal `json:"amount"`
	Limit  numeric.Decimal `json:"limit"`
}

func (f *largeDecimalForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Amount, rule.Required, rule.Min(0), rule.LT(&f.Limit)),
		rule.Field(&f.Limit, rule.Required, rule.GT(&f.Amount)),
	)
}

func TestLargeNumericDecimalValidationEndToEnd(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		if _, err := r.Validate[largeDecimalForm](); err != nil {
			return web.Fail(err)
		}
		return web.NoContent()
	}).WithHeader("Accept", "application/json")

	// 1e400 < 1e500 exceeds float64 range (~1.8e308) and must pass.
	c.PostJSON("/", map[string]any{
		"amount": "1e400",
		"limit":  "1e500",
	}).AssertStatus(http.StatusNoContent)

	// Reversed order must fail LT/GT.
	c.PostJSON("/", map[string]any{
		"amount": "1e500",
		"limit":  "1e400",
	}).AssertStatus(http.StatusUnprocessableEntity).
		AssertInvalid("amount", "limit")
}

// --- Regression tests for Round 5 red-team hardening ---

type uint64PrecisionForm struct {
	MaxCheck uint64          `json:"max_check"`
	InCheck  uint64          `json:"in_check"`
	Signed   int64           `json:"signed"`
	ExactDec numeric.Decimal `json:"exact_dec"`
}

func (f *uint64PrecisionForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.MaxCheck, rule.Max(uint64(9223372036854775808))),
		rule.Field(&f.InCheck, rule.In(uint64(9223372036854775808))),
	)
}

func TestJSONUint64ExactPrecisionAndInt64Underflow(t *testing.T) {
	// BindInto preserves exact uint64 values whose shortest-round-trip float64 string equals their text.
	cBind := client(t, func(r *web.Request) *web.Response {
		var payload struct {
			A   uint64          `json:"a"`
			B   uint64          `json:"b"`
			Dec numeric.Decimal `json:"dec"`
		}
		if err := r.BindInto(&payload); err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]string{
			"a":   fmt.Sprint(payload.A),
			"b":   fmt.Sprint(payload.B),
			"dec": payload.Dec.String(),
		})
	}).WithHeader("Accept", "application/json")

	cBind.PostBody("/", "application/json", []byte(`{
		"a": 9223372036854776000,
		"b": 18446744073709550000,
		"dec": -9223372036854776000
	}`)).AssertOK().AssertJSON(map[string]string{
		"a":   "9223372036854776000",
		"b":   "18446744073709550000",
		"dec": "-9223372036854776000",
	})

	// Validate rejects 9223372036854776000 against Max(2^63) and In(2^63), and rejects -9223372036854776000 for int64.
	cVal := client(t, func(r *web.Request) *web.Response {
		form, err := r.Validate[uint64PrecisionForm]()
		if err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]string{
			"max_check": fmt.Sprint(form.MaxCheck),
			"in_check":  fmt.Sprint(form.InCheck),
			"signed":    fmt.Sprint(form.Signed),
			"exact_dec": form.ExactDec.String(),
		})
	}).WithHeader("Accept", "application/json")

	cVal.PostBody("/", "application/json", []byte(`{
		"max_check": 9223372036854776000,
		"in_check": 9223372036854776000,
		"signed": -9223372036854776000
	}`)).AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors", map[string][]string{
			"max_check": {"The max check field must not be greater than 9223372036854775808."},
			"in_check":  {"The selected in check is invalid."},
			"signed":    {"The signed field must be an integer."},
		})

	// Exact boundary values (2^63 for uint64, -2^63 for int64) pass and preserve exact values.
	cVal.PostBody("/", "application/json", []byte(`{
		"max_check": 9223372036854775808,
		"in_check": 9223372036854775808,
		"signed": -9223372036854775808,
		"exact_dec": 9223372036854776000
	}`)).AssertOK().AssertJSON(map[string]string{
		"max_check": "9223372036854775808",
		"in_check":  "9223372036854775808",
		"signed":    "-9223372036854775808",
		"exact_dec": "9223372036854776000",
	})
}

type DupAuthGuard struct {
	Token string `json:"token"`
}

func (DupAuthGuard) Authorize(*web.Request) error {
	return &web.Error{Status: http.StatusForbidden, Message: "denied"}
}

type DupRulesInner struct {
	Code string `json:"code"`
}

func (d *DupRulesInner) Rules() validation.Rules {
	return validation.For(d, rule.Field(&d.Code, rule.Required))
}

type DupEmbedAuthA struct {
	Auth DupAuthGuard `json:"Other"`
}

type DupEmbedAuthB struct {
	Other string
}

func TestDuplicateJSONTagsCannotHideAuthorizeOrRules(t *testing.T) {
	type dupPromotedAuthorize struct {
		DupAuthGuard `json:"Guard"`
		Guard        string
	}
	type dupNestedAuthorize struct {
		Auth  DupAuthGuard `json:"Other"`
		Other string
	}
	type dupPromotedRules struct {
		DupRulesInner `json:"Item"`
		Item          string
	}
	type dupSiblingEmbedAuthorize struct {
		DupEmbedAuthA
		DupEmbedAuthB
	}
	explicitDupAuth := reflect.StructOf([]reflect.StructField{
		{Name: "Auth", Type: reflect.TypeFor[DupAuthGuard](), Tag: `json:"auth"`},
		{Name: "Other", Type: reflect.TypeFor[string](), Tag: `json:"auth"`},
	})

	assertPanics(t, `multiple fields with JSON name "Guard"`, func(r *web.Request) {
		_, _ = r.Validate[dupPromotedAuthorize]()
	})
	assertPanics(t, `multiple fields with JSON name "Other"`, func(r *web.Request) {
		_, _ = r.Validate[dupNestedAuthorize]()
	})
	assertPanics(t, `multiple fields with JSON name "Item"`, func(r *web.Request) {
		_, _ = r.Validate[dupPromotedRules]()
	})
	assertPanics(t, `multiple fields with JSON name "Other"`, func(r *web.Request) {
		_, _ = r.Validate[dupSiblingEmbedAuthorize]()
	})
	assertPanics(t, `multiple fields with JSON name "auth"`, func(r *web.Request) {
		_ = r.ValidateInto(reflect.New(explicitDupAuth).Interface())
	})
}

type WithIgnoredReqRulesInterface struct {
	RequestRulesInterface `json:"-"`
}

type formWithPtrToIgnoredReqRules struct {
	*WithIgnoredReqRulesInterface
	Title string `json:"title"`
}

func TestNilEmbeddedPointerStructWrappingRulesInterfacePanics(t *testing.T) {
	// Nil *WithIgnoredReqRulesInterface must panic rather than silently skipping Rules(*web.Request).
	assertPanics(t, "nil pointer", func(r *web.Request) {
		_, _ = r.Validate[formWithPtrToIgnoredReqRules]()
	})

	// Initialized via ValidateInto runs the embedded Rules(*web.Request) interface.
	c := client(t, func(r *web.Request) *web.Response {
		form := formWithPtrToIgnoredReqRules{
			WithIgnoredReqRulesInterface: &WithIgnoredReqRulesInterface{
				RequestRulesInterface: &reqRulesImpl{},
			},
		}
		if err := r.ValidateInto(&form); err != nil {
			return web.Fail(err)
		}
		return web.NoContent()
	}).WithHeader("Accept", "application/json")

	c.PostJSON("/", map[string]any{}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertInvalid("title")
	c.PostJSON("/", map[string]any{"title": "ok"}).
		AssertStatus(http.StatusNoContent)
}

type queryDateRange struct {
	Start date.Date `json:"start"`
	End   date.Date `json:"end"`
	Page  int       `json:"page"`
}

func (q *queryDateRange) Rules() validation.Rules {
	return validation.For(q,
		rule.Field(&q.End, rule.AfterOrEqual(&q.Start)),
		rule.Field(&q.Page, rule.Min(1)),
	)
}

type queryDateRangeRequiredStart struct {
	Start date.Date `json:"start"`
	End   date.Date `json:"end"`
}

func (q *queryDateRangeRequiredStart) Rules() validation.Rules {
	return validation.For(q,
		rule.Field(&q.Start, rule.Required),
		rule.Field(&q.End, rule.AfterOrEqual(&q.Start)),
	)
}

type queryNumericRange struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

func (q *queryNumericRange) Rules() validation.Rules {
	return validation.For(q,
		rule.Field(&q.Max, rule.GTE(&q.Min)),
	)
}

type queryDiffOnDefault struct {
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

func (q *queryDiffOnDefault) Rules() validation.Rules {
	return validation.For(q,
		rule.Field(&q.Limit, rule.Max(100), rule.Different(&q.Offset)),
	)
}

type queryDiffOnDefaultStrict struct {
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

func (q *queryDiffOnDefaultStrict) Rules() validation.Rules {
	return validation.For(q,
		rule.Field(&q.Limit, rule.Max(100), rule.Different(&q.Offset)),
		rule.Field(&q.Offset, rule.Required),
	)
}

type queryModeLimit struct {
	Mode  string `json:"mode"`
	Limit int    `json:"limit"`
}

func (q *queryModeLimit) Rules() validation.Rules {
	return validation.For(q,
		rule.Field(&q.Mode, rule.In("relaxed", "strict")),
		rule.Field(&q.Limit, rule.When(q.Mode == "strict", rule.Max(10))),
	)
}

type querySometimesDateRange struct {
	Start date.Date                       `json:"start"`
	End   validation.Sometimes[date.Date] `json:"end"`
}

func (q *querySometimesDateRange) Rules() validation.Rules {
	return validation.For(q,
		rule.Field(&q.End, rule.AfterOrEqual(&q.Start)),
	)
}

func TestQueryIntoEnforcesCrossFieldRulesOnDefaultBearingOmittedFields(t *testing.T) {
	jan1 := date.Date{Year: 2026, Month: time.January, Day: 1}
	jan31 := date.Date{Year: 2026, Month: time.January, Day: 31}

	// 1. DateRange with default Start/End and rule on End (AfterOrEqual(&q.Start)).
	cDate := client(t, web.Handler(func(r *web.Request) *web.Response {
		q := queryDateRange{Start: jan1, End: jan31, Page: 1}
		if err := r.QueryInto(&q); err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]any{
			"start": q.Start.String(),
			"end":   q.End.String(),
			"page":  q.Page,
		})
	}).Through(middleware.ConvertEmptyStrings{})).WithHeader("Accept", "application/json")

	cDate.Get("/").AssertOK().AssertJSON(map[string]any{
		"start": "2026-01-01", "end": "2026-01-31", "page": 1,
	})
	cDate.Get("/?start=2026-01-10").AssertOK().AssertJSON(map[string]any{
		"start": "2026-01-10", "end": "2026-01-31", "page": 1,
	})
	// Omitted End holds default 2026-01-31, which conflicts with start=2099-01-01;
	// start is dropped while unrelated valid page=3 is preserved.
	cDate.Get("/?start=2099-01-01&page=3").AssertOK().AssertJSON(map[string]any{
		"start": "2026-01-01", "end": "2026-01-31", "page": 3,
	})
	// Submitted end=2026-01-15 fails Pass 1 and reverts to 2026-01-31, which STILL
	// conflicts with start=2099-01-01 on Pass 2, so start is also dropped.
	cDate.Get("/?start=2099-01-01&end=2026-01-15").AssertOK().AssertJSON(map[string]any{
		"start": "2026-01-01", "end": "2026-01-31", "page": 1,
	})
	cDate.Get("/?start=2099-01-01&end=bad").AssertOK().AssertJSON(map[string]any{
		"start": "2026-01-01", "end": "2026-01-31", "page": 1,
	})
	cDate.Get("/?start=2099-01-01&end=").AssertOK().AssertJSON(map[string]any{
		"start": "2026-01-01", "end": "2026-01-31", "page": 1,
	})
	// Valid start=2026-01-10 with invalid end=2026-01-05 keeps start and reverts only end.
	cDate.Get("/?start=2026-01-10&end=2026-01-05").AssertOK().AssertJSON(map[string]any{
		"start": "2026-01-10", "end": "2026-01-31", "page": 1,
	})

	// Strict Start: ?start=2099-01-01 conflicts with default End and must fail 400.
	cDateStrict := client(t, func(r *web.Request) *web.Response {
		q := queryDateRangeRequiredStart{Start: jan1, End: jan31}
		if err := r.QueryInto(&q); err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]any{"start": q.Start.String(), "end": q.End.String()})
	}).WithHeader("Accept", "application/json")

	cDateStrict.Get("/?start=2099-01-01").
		AssertStatus(http.StatusBadRequest).
		AssertJSONPath("errors.end", []string{"The end field must be a date after or equal to start."})
	cDateStrict.Get("/?start=2099-01-01&end=2026-01-15").
		AssertStatus(http.StatusBadRequest).
		AssertJSONPath("errors.end", []string{"The end field must be a date after or equal to start."})
	cDateStrict.Get("/").
		AssertStatus(http.StatusBadRequest).
		AssertJSONPath("errors.start", []string{"The start field is required."})
	cDateStrict.Get("/?start=2026-01-10").AssertOK().AssertJSON(map[string]any{
		"start": "2026-01-10", "end": "2026-01-31",
	})

	// 2. NumericRange with default Min/Max (and zero Min) and rule on Max (GTE(&q.Min)).
	cNum := client(t, func(r *web.Request) *web.Response {
		q := queryNumericRange{Min: 10, Max: 20}
		if err := r.QueryInto(&q); err != nil {
			return web.Fail(err)
		}
		return web.JSON(q)
	}).WithHeader("Accept", "application/json")

	cNum.Get("/?min=15").AssertOK().AssertJSON(map[string]any{"min": 15, "max": 20})
	cNum.Get("/?min=30").AssertOK().AssertJSON(map[string]any{"min": 10, "max": 20})
	cNum.Get("/?min=30&max=15").AssertOK().AssertJSON(map[string]any{"min": 10, "max": 20})

	cNumZeroMin := client(t, func(r *web.Request) *web.Response {
		q := queryNumericRange{Min: 0, Max: 20}
		if err := r.QueryInto(&q); err != nil {
			return web.Fail(err)
		}
		return web.JSON(q)
	}).WithHeader("Accept", "application/json")

	cNumZeroMin.Get("/").AssertOK().AssertJSON(map[string]any{"min": 0, "max": 20})
	cNumZeroMin.Get("/?min=30").AssertOK().AssertJSON(map[string]any{"min": 0, "max": 20})

	// 3. DiffQuery with rule on Limit (Different(&q.Offset)) where Limit carries default 10.
	cDiff := client(t, func(r *web.Request) *web.Response {
		q := queryDiffOnDefault{Limit: 10}
		if err := r.QueryInto(&q); err != nil {
			return web.Fail(err)
		}
		return web.JSON(q)
	}).WithHeader("Accept", "application/json")

	cDiff.Get("/").AssertOK().AssertJSON(map[string]any{"limit": 10, "offset": 0})
	cDiff.Get("/?offset=5").AssertOK().AssertJSON(map[string]any{"limit": 10, "offset": 5})
	cDiff.Get("/?offset=10").AssertOK().AssertJSON(map[string]any{"limit": 10, "offset": 0})
	cDiff.Get("/?limit=999&offset=10").AssertOK().AssertJSON(map[string]any{"limit": 10, "offset": 0})

	cDiffStrict := client(t, func(r *web.Request) *web.Response {
		q := queryDiffOnDefaultStrict{Limit: 10}
		if err := r.QueryInto(&q); err != nil {
			return web.Fail(err)
		}
		return web.JSON(q)
	}).WithHeader("Accept", "application/json")

	cDiffStrict.Get("/?offset=10").
		AssertStatus(http.StatusBadRequest).
		AssertJSONPath("errors.limit", []string{"The limit field and offset must be different."})
	cDiffStrict.Get("/?limit=999&offset=10").
		AssertStatus(http.StatusBadRequest).
		AssertJSONPath("errors.limit", []string{"The limit field and offset must be different."})

	// 4. Nested range default (?range[min]=30 vs default Max=20), conditional rule.When,
	// and Sometimes[date.Date]{Present: true} default.
	cNested := client(t, func(r *web.Request) *web.Response {
		s := nestedQuerySearchGTE{Range: nestedQueryRangeGTE{Min: 10, Max: 20}}
		if err := r.QueryInto(&s); err != nil {
			return web.Fail(err)
		}
		return web.JSON(s)
	}).WithHeader("Accept", "application/json")

	cNested.Get("/?range[min]=30").AssertOK().AssertJSON(map[string]any{
		"range": map[string]any{"min": 10, "max": 20},
	})
	cNested.Get("/?range[min]=15").AssertOK().AssertJSON(map[string]any{
		"range": map[string]any{"min": 15, "max": 20},
	})

	cWhen := client(t, func(r *web.Request) *web.Response {
		q := queryModeLimit{Mode: "relaxed", Limit: 50}
		if err := r.QueryInto(&q); err != nil {
			return web.Fail(err)
		}
		return web.JSON(q)
	}).WithHeader("Accept", "application/json")

	cWhen.Get("/?mode=strict").AssertOK().AssertJSON(map[string]any{"mode": "relaxed", "limit": 50})
	cWhen.Get("/?mode=strict&limit=5").AssertOK().AssertJSON(map[string]any{"mode": "strict", "limit": 5})

	cSometimes := client(t, func(r *web.Request) *web.Response {
		q := querySometimesDateRange{
			Start: jan1,
			End:   validation.Sometimes[date.Date]{Value: jan31, Present: true},
		}
		if err := r.QueryInto(&q); err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]any{
			"start":   q.Start.String(),
			"end":     q.End.Value.String(),
			"present": q.End.Present,
		})
	}).WithHeader("Accept", "application/json")

	cSometimes.Get("/?start=2099-01-01").AssertOK().AssertJSON(map[string]any{
		"start": "2026-01-01", "end": "2026-01-31", "present": true,
	})
	cSometimes.Get("/?start=2026-01-10").AssertOK().AssertJSON(map[string]any{
		"start": "2026-01-10", "end": "2026-01-31", "present": true,
	})
}

type untaggedRulesInterfaceForm struct {
	RequestRulesInterface
	Title string `json:"title"`
}

type allowAuthImpl struct {
	calls int
}

func (a *allowAuthImpl) Authorize(*web.Request) error {
	a.calls++
	return nil
}

type untaggedAuthInterfaceForm struct {
	AuthInterface
	Title string `json:"title"`
}

type untaggedStringerForm struct {
	fmt.Stringer
	Title string `json:"title"`
}

type stringerStub string

func (s stringerStub) String() string { return string(s) }

type namedInterfaceForm struct {
	Actor fmt.Stringer `json:"actor"`
	Title string       `json:"title"`
}

func (f *namedInterfaceForm) Rules() validation.Rules {
	return validation.For(f, rule.Field(&f.Actor, rule.Required))
}

type taggedEmbeddedInterfaceForm struct {
	fmt.Stringer `json:"actor"`
	Title        string `json:"title"`
}

type unbindableFuncForm struct {
	OnSave func() `json:"on_save"`
	Title  string `json:"title"`
}

type unbindableChanForm struct {
	Ch chan int `json:"ch"`
}

type unbindableComplexForm struct {
	Z complex128 `json:"z"`
}

type ignoredInterfaceForm struct {
	Actor  fmt.Stringer `json:"-"`
	onSave func()
	Title  string `json:"title"`
}

type WebDiamondShared struct {
	Role string
}

type WebDiamondLeft struct {
	WebDiamondShared
}

type WebDiamondRight struct {
	WebDiamondShared
}

func (r *WebDiamondRight) Rules() validation.Rules {
	return validation.For(r, rule.Field(&r.Role, rule.NotIn("admin")))
}

type webDiamondForm struct {
	WebDiamondLeft
	WebDiamondRight
	Title string `json:"title"`
}

func TestUntaggedEmbeddedInterfacesPreservedAndUnbindableFieldsPanic(t *testing.T) {
	// Untagged embedded Rules(*web.Request) interface is preserved (not wiped to nil) in ValidateInto.
	cRules := client(t, func(r *web.Request) *web.Response {
		form := untaggedRulesInterfaceForm{RequestRulesInterface: &reqRulesImpl{}}
		if err := r.ValidateInto(&form); err != nil {
			return web.Fail(err)
		}
		if form.RequestRulesInterface == nil {
			t.Error("untagged embedded RequestRulesInterface was wiped to nil")
		}
		return web.NoContent()
	}).WithHeader("Accept", "application/json")

	cRules.PostJSON("/", map[string]any{}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertInvalid("title")
	cRules.PostJSON("/", map[string]any{"title": "ok"}).
		AssertStatus(http.StatusNoContent)

	// Untagged embedded Authorize interface runs and stays non-nil after ValidateInto.
	auth := &allowAuthImpl{}
	cAuth := client(t, func(r *web.Request) *web.Response {
		form := untaggedAuthInterfaceForm{AuthInterface: auth}
		if err := r.ValidateInto(&form); err != nil {
			return web.Fail(err)
		}
		if form.AuthInterface == nil {
			t.Error("untagged embedded AuthInterface was wiped to nil")
		}
		return web.NoContent()
	}).WithHeader("Accept", "application/json")

	cAuth.PostJSON("/", map[string]any{"title": "ok"}).AssertStatus(http.StatusNoContent)
	if auth.calls != 1 {
		t.Fatalf("AuthInterface.Authorize called %d times, want 1", auth.calls)
	}

	// General untagged embedded interface (fmt.Stringer) is also preserved in ValidateInto.
	cStr := client(t, func(r *web.Request) *web.Response {
		form := untaggedStringerForm{Stringer: stringerStub("keep-me")}
		if err := r.ValidateInto(&form); err != nil {
			return web.Fail(err)
		}
		if form.Stringer == nil || form.String() != "keep-me" {
			t.Errorf("untagged embedded Stringer = %v, want keep-me", form.Stringer)
		}
		return web.NoContent()
	}).WithHeader("Accept", "application/json")

	cStr.PostJSON("/", map[string]any{"title": "ok"}).AssertStatus(http.StatusNoContent)

	// json:"-" and unexported non-empty interface / func fields are preserved untouched.
	cIgnored := client(t, func(r *web.Request) *web.Response {
		called := false
		form := ignoredInterfaceForm{Actor: stringerStub("alice"), onSave: func() { called = true }}
		if err := r.ValidateInto(&form); err != nil {
			return web.Fail(err)
		}
		if form.Actor == nil || form.Actor.String() != "alice" || form.onSave == nil {
			t.Fatalf("ignored fields were mutated: %#v", form)
		}
		form.onSave()
		if !called {
			t.Error("onSave did not run")
		}
		return web.NoContent()
	}).WithHeader("Accept", "application/json")
	cIgnored.PostJSON("/", map[string]any{"title": "ok"}).AssertStatus(http.StatusNoContent)

	// Named non-empty interface, explicitly tagged embedded interface, and unbindable kinds panic.
	assertPanics(t, "non-empty interface", func(r *web.Request) {
		_, _ = r.Validate[namedInterfaceForm]()
	})
	assertPanics(t, "non-empty interface", func(r *web.Request) {
		form := namedInterfaceForm{Actor: stringerStub("stale")}
		_ = r.ValidateInto(&form)
	})
	assertPanics(t, "non-empty interface", func(r *web.Request) {
		_, _ = r.Bind[namedInterfaceForm]()
	})
	assertPanics(t, "non-empty interface", func(r *web.Request) {
		_, _ = r.Query[namedInterfaceForm]()
	})
	assertPanics(t, "non-empty interface", func(r *web.Request) {
		_, _ = r.Validate[taggedEmbeddedInterfaceForm]()
	})
	assertPanics(t, "unbindable type", func(r *web.Request) {
		_, _ = r.Validate[unbindableFuncForm]()
	})
	assertPanics(t, "unbindable type", func(r *web.Request) {
		_, _ = r.Validate[unbindableChanForm]()
	})
	assertPanics(t, "unbindable type", func(r *web.Request) {
		_, _ = r.Validate[unbindableComplexForm]()
	})

	// Diamond embedding panics in Validate instead of silently dropping embedded Rules().
	assertPanics(t, `multiple fields with JSON name "Role"`, func(r *web.Request) {
		_, _ = r.Validate[webDiamondForm]()
	})
}

type queryDefaultSliceMapForm struct {
	Tags   []string                                `json:"tags"`
	PtrTag *[]string                               `json:"ptr_tags"`
	OptTag validation.Sometimes[[]string]          `json:"opt_tags"`
	Meta   map[string]string                       `json:"meta"`
	PtrMap *map[string]string                      `json:"ptr_meta"`
	OptMap validation.Sometimes[map[string]string] `json:"opt_meta"`
	Scores []int                                   `json:"scores"`
	Limits map[string]int                          `json:"limits"`
	Matrix [][]int                                 `json:"matrix"`
	Groups map[string][]string                     `json:"groups"`
	Ban    string                                  `json:"ban"`
	Cap    int                                     `json:"cap"`
	Mode   string                                  `json:"mode"`
	Page   int                                     `json:"page"`
}

func (f *queryDefaultSliceMapForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Tags, rule.Each(rule.Required, rule.Different(&f.Ban)), rule.When(f.Mode == "strict", rule.Each(rule.In("only")))),
		rule.Field(&f.PtrTag, rule.Each(rule.Different(&f.Ban))),
		rule.Field(&f.OptTag, rule.Each(rule.Different(&f.Ban))),
		rule.Field(&f.Meta, rule.Each(rule.Required, rule.Different(&f.Ban)), rule.When(f.Mode == "strict_map", rule.Each(rule.In("only")))),
		rule.Field(&f.PtrMap, rule.Each(rule.Different(&f.Ban))),
		rule.Field(&f.OptMap, rule.Each(rule.Different(&f.Ban))),
		rule.Field(&f.Scores, rule.Each(rule.LTE(&f.Cap))),
		rule.Field(&f.Limits, rule.Each(rule.LTE(&f.Cap))),
		rule.Field(&f.Matrix, rule.Each(rule.Each(rule.LTE(&f.Cap)))),
		rule.Field(&f.Groups, rule.Each(rule.Each(rule.Different(&f.Ban)))),
		rule.Field(&f.Page, rule.Min(1)),
	)
}

type queryStrictSliceMapForm struct {
	Tags []string          `json:"tags"`
	Meta map[string]string `json:"meta"`
	Ban  string            `json:"ban"`
}

func (f *queryStrictSliceMapForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Tags, rule.Required, rule.Each(rule.Different(&f.Ban))),
		rule.Field(&f.Meta, rule.Required, rule.Each(rule.Different(&f.Ban))),
	)
}

func TestQueryIntoEnforcesEachRulesOnOmittedDefaultSlicesAndMaps(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		ptrTags := []string{"ptr_a"}
		ptrMeta := map[string]string{"pk": "pm_a"}
		f := queryDefaultSliceMapForm{
			Tags:   []string{"alpha", "beta"},
			PtrTag: &ptrTags,
			OptTag: validation.Sometimes[[]string]{Value: []string{"opt_a"}, Present: true},
			Meta:   map[string]string{"k1": "m_alpha"},
			PtrMap: &ptrMeta,
			OptMap: validation.Sometimes[map[string]string]{Value: map[string]string{"ok": "om_a"}, Present: true},
			Scores: []int{10, 30},
			Limits: map[string]int{"max": 40},
			Matrix: [][]int{{5, 25}, {50}},
			Groups: map[string][]string{"eng": {"go", "rust"}},
			Ban:    "none",
			Cap:    100,
			Mode:   "open",
			Page:   1,
		}
		if err := r.QueryInto(&f); err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]any{
			"tags": f.Tags,
			"meta": f.Meta,
			"ban":  f.Ban,
			"cap":  f.Cap,
			"mode": f.Mode,
			"page": f.Page,
		})
	}).WithHeader("Accept", "application/json")

	// Omitted slices/maps with Each(Required, ...) succeed on GET / with defaults intact.
	c.Get("/").AssertOK().AssertJSON(map[string]any{
		"tags": []string{"alpha", "beta"},
		"meta": map[string]string{"k1": "m_alpha"},
		"ban":  "none",
		"cap":  100,
		"mode": "open",
		"page": 1,
	})

	// Submitting ban matching an omitted default element in slice, *slice, Sometimes[slice],
	// map, *map, Sometimes[map], or nested map[string][]string drops ONLY ban and keeps page.
	for _, banned := range []string{"alpha", "ptr_a", "opt_a", "m_alpha", "pm_a", "om_a", "rust"} {
		c.Get("/?ban=" + banned + "&page=3").AssertOK().AssertJSON(map[string]any{
			"tags": []string{"alpha", "beta"},
			"meta": map[string]string{"k1": "m_alpha"},
			"ban":  "none",
			"cap":  100,
			"mode": "open",
			"page": 3,
		})
	}

	// Non-conflicting ban is accepted.
	c.Get("/?ban=gamma&page=2").AssertOK().AssertJSON(map[string]any{
		"tags": []string{"alpha", "beta"},
		"meta": map[string]string{"k1": "m_alpha"},
		"ban":  "gamma",
		"cap":  100,
		"mode": "open",
		"page": 2,
	})

	// Each(LTE(&f.Cap)) on omitted []int, map[string]int, and [][]int drops conflicting cap.
	for _, lowCap := range []string{"20", "35", "45"} {
		c.Get("/?cap=" + lowCap + "&page=4").AssertOK().AssertJSON(map[string]any{
			"tags": []string{"alpha", "beta"},
			"meta": map[string]string{"k1": "m_alpha"},
			"ban":  "none",
			"cap":  100,
			"mode": "open",
			"page": 4,
		})
	}
	c.Get("/?cap=60&page=4").AssertOK().AssertJSON(map[string]any{
		"tags": []string{"alpha", "beta"},
		"meta": map[string]string{"k1": "m_alpha"},
		"ban":  "none",
		"cap":  60,
		"mode": "open",
		"page": 4,
	})

	// rule.When(..., rule.Each(rule.In(...))) on omitted default slice and map drops mode.
	c.Get("/?mode=strict").AssertOK().AssertJSON(map[string]any{
		"tags": []string{"alpha", "beta"},
		"meta": map[string]string{"k1": "m_alpha"},
		"ban":  "none",
		"cap":  100,
		"mode": "open",
		"page": 1,
	})
	c.Get("/?mode=strict_map").AssertOK().AssertJSON(map[string]any{
		"tags": []string{"alpha", "beta"},
		"meta": map[string]string{"k1": "m_alpha"},
		"ban":  "none",
		"cap":  100,
		"mode": "open",
		"page": 1,
	})

	// Explicitly submitting a blank slice element fails Each(Required) and restores defaults.
	c.Get("/?tags[]=").AssertOK().AssertJSON(map[string]any{
		"tags": []string{"alpha", "beta"},
		"meta": map[string]string{"k1": "m_alpha"},
		"ban":  "none",
		"cap":  100,
		"mode": "open",
		"page": 1,
	})

	// Strict rule.Required on the slice/map itself still rejects omitted defaults with 400.
	cStrict := client(t, func(r *web.Request) *web.Response {
		f := queryStrictSliceMapForm{
			Tags: []string{"alpha"},
			Meta: map[string]string{"k": "v"},
		}
		if err := r.QueryInto(&f); err != nil {
			return web.Fail(err)
		}
		return web.JSON(f)
	}).WithHeader("Accept", "application/json")

	cStrict.Get("/").
		AssertStatus(http.StatusBadRequest).
		AssertJSONPath("errors.tags", []string{"The tags field is required."}).
		AssertJSONPath("errors.meta", []string{"The meta field is required."})
}

type queryArrayRange struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

func (rg *queryArrayRange) Rules() validation.Rules {
	return validation.For(rg,
		rule.Field(&rg.Max, rule.Different(&rg.Min), rule.Func(func(_ context.Context, field validation.Field) error {
			raw, ok := field.Input()["cap"]
			if !ok {
				return nil
			}
			capField := validation.Field{Value: raw}
			limit, ok := capField.Number()
			if !ok {
				return nil
			}
			val, ok := field.Number()
			if ok && val > limit {
				return field.Fail("The :attribute exceeds cap.")
			}
			return nil
		})),
	)
}

type queryArrayStructForm struct {
	Cap    int                `json:"cap"`
	Ranges [2]queryArrayRange `json:"ranges"`
}

type queryArrayPtrStructForm struct {
	Cap    int                 `json:"cap"`
	Ranges [2]*queryArrayRange `json:"ranges"`
}

func TestQueryIntoFixedSizeArrayStructsClearStaleDefaultsAndValidateOmitted(t *testing.T) {
	cVal := client(t, func(r *web.Request) *web.Response {
		f := queryArrayStructForm{
			Cap:    200,
			Ranges: [2]queryArrayRange{{Min: 50, Max: 100}, {Min: 60, Max: 120}},
		}
		if err := r.QueryInto(&f); err != nil {
			return web.Fail(err)
		}
		return web.JSON(f)
	}).WithHeader("Accept", "application/json")

	// Submitting partial element on index 0 or non-contiguous index 1 zeroes array elements
	// before decoding instead of leaking stale Min=50 (which would violate Different(&rg.Min)
	// with max=50!).
	cVal.Get("/?ranges[0][max]=50").AssertOK().AssertJSON(map[string]any{
		"cap": 200,
		"ranges": []any{
			map[string]any{"min": 0, "max": 50},
			map[string]any{"min": 0, "max": 0},
		},
	})
	cVal.Get("/?ranges[1][max]=50").AssertOK().AssertJSON(map[string]any{
		"cap": 200,
		"ranges": []any{
			map[string]any{"min": 0, "max": 50},
			map[string]any{"min": 0, "max": 0},
		},
	})
	// Invalid submitted range (min == max violates Different) reverts to the saved default array.
	cVal.Get("/?ranges[0][min]=30&ranges[0][max]=30").AssertOK().AssertJSON(map[string]any{
		"cap": 200,
		"ranges": []any{
			map[string]any{"min": 50, "max": 100},
			map[string]any{"min": 60, "max": 120},
		},
	})
	// When ranges is omitted, element rules still run against default array values.
	cVal.Get("/?cap=10").AssertOK().AssertJSON(map[string]any{
		"cap": 200,
		"ranges": []any{
			map[string]any{"min": 50, "max": 100},
			map[string]any{"min": 60, "max": 120},
		},
	})
	cVal.Get("/?cap=150").AssertOK().AssertJSON(map[string]any{
		"cap": 150,
		"ranges": []any{
			map[string]any{"min": 50, "max": 100},
			map[string]any{"min": 60, "max": 120},
		},
	})

	// Same checks for [2]*queryArrayRange without mutating caller's shared pointers.
	shared0 := &queryArrayRange{Min: 50, Max: 100}
	shared1 := &queryArrayRange{Min: 60, Max: 120}
	cPtr := client(t, func(r *web.Request) *web.Response {
		f := queryArrayPtrStructForm{
			Cap:    200,
			Ranges: [2]*queryArrayRange{shared0, shared1},
		}
		if err := r.QueryInto(&f); err != nil {
			return web.Fail(err)
		}
		return web.JSON(f)
	}).WithHeader("Accept", "application/json")

	cPtr.Get("/?ranges[0][max]=50").AssertOK().AssertJSON(map[string]any{
		"cap": 200,
		"ranges": []any{
			map[string]any{"min": 0, "max": 50},
			nil,
		},
	})
	cPtr.Get("/?ranges[1][max]=50").AssertOK().AssertJSON(map[string]any{
		"cap": 200,
		"ranges": []any{
			map[string]any{"min": 0, "max": 50},
			nil,
		},
	})
	cPtr.Get("/?cap=10").AssertOK().AssertJSON(map[string]any{
		"cap": 200,
		"ranges": []any{
			map[string]any{"min": 50, "max": 100},
			map[string]any{"min": 60, "max": 120},
		},
	})
	if shared0.Min != 50 || shared0.Max != 100 || shared1.Min != 60 || shared1.Max != 120 {
		t.Fatalf("caller's shared array element pointers were mutated: %+v %+v", shared0, shared1)
	}
}

type queryBlankSiblingSame struct {
	Primary   string `json:"primary"`
	Secondary string `json:"secondary"`
	Page      int    `json:"page"`
}

func (f *queryBlankSiblingSame) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Primary, rule.Same(&f.Secondary)),
	)
}

type queryBlankSiblingDates struct {
	Start string `json:"start"`
	End   string `json:"end"`
	Page  int    `json:"page"`
}

func (f *queryBlankSiblingDates) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Start, rule.BeforeOrEqual(&f.End)),
	)
}

func TestQueryIntoCatchesBlankSiblingWithoutConvertEmptyStrings(t *testing.T) {
	// Without ConvertEmptyStrings, ?secondary= sends secondary:"" in data.
	// Omitted Primary default must compare against it, fail Same, and drop secondary.
	cSame := client(t, func(r *web.Request) *web.Response {
		f := queryBlankSiblingSame{Primary: "alpha", Secondary: "alpha", Page: 1}
		if err := r.QueryInto(&f); err != nil {
			return web.Fail(err)
		}
		return web.JSON(f)
	}).WithHeader("Accept", "application/json")

	cSame.Get("/?secondary=&page=3").AssertOK().AssertJSON(map[string]any{
		"primary":   "alpha",
		"secondary": "alpha",
		"page":      3,
	})

	// Truly absent sibling (omitted from query and zero default) still skips the check.
	cSameZero := client(t, func(r *web.Request) *web.Response {
		f := queryBlankSiblingSame{Primary: "alpha", Page: 1}
		if err := r.QueryInto(&f); err != nil {
			return web.Fail(err)
		}
		return web.JSON(f)
	}).WithHeader("Accept", "application/json")

	cSameZero.Get("/").AssertOK().AssertJSON(map[string]any{
		"primary":   "alpha",
		"secondary": "",
		"page":      1,
	})

	// Same for BeforeOrEqual when ?end= is blank without ConvertEmptyStrings.
	cDate := client(t, func(r *web.Request) *web.Response {
		f := queryBlankSiblingDates{Start: "2026-01-01", End: "2026-01-31", Page: 1}
		if err := r.QueryInto(&f); err != nil {
			return web.Fail(err)
		}
		return web.JSON(f)
	}).WithHeader("Accept", "application/json")

	cDate.Get("/?end=&page=2").AssertOK().AssertJSON(map[string]any{
		"start": "2026-01-01",
		"end":   "2026-01-31",
		"page":  2,
	})
}

type queryRequiredDateRange struct {
	Start date.Date `json:"start"`
	End   date.Date `json:"end"`
}

func (d *queryRequiredDateRange) Rules() validation.Rules {
	return validation.For(d,
		rule.Field(&d.Start, rule.Required),
		rule.Field(&d.End, rule.Required, rule.AfterOrEqual(&d.Start)),
	)
}

type queryPartialRequiredDateRange struct {
	Start date.Date `json:"start"`
	End   date.Date `json:"end"`
}

func (d *queryPartialRequiredDateRange) Rules() validation.Rules {
	return validation.For(d,
		rule.Field(&d.Start, rule.Required),
		rule.Field(&d.End, rule.AfterOrEqual(&d.Start)),
	)
}

type queryPtrNestedRequiredForm struct {
	Page  int                     `json:"page"`
	Range *queryRequiredDateRange `json:"range"`
}

type queryPtrNestedPartialForm struct {
	Page  int                            `json:"page"`
	Range *queryPartialRequiredDateRange `json:"range"`
}

type queryPtrNestedStrictParentForm struct {
	Range *queryRequiredDateRange `json:"range"`
}

func (f *queryPtrNestedStrictParentForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Range, rule.Required),
	)
}

func TestQueryIntoAllowsOmittedPointerNestedStructDefaultsWithRequired(t *testing.T) {
	jan1 := date.Date{Year: 2026, Month: time.January, Day: 1}
	jan31 := date.Date{Year: 2026, Month: time.January, Day: 31}

	c := client(t, func(r *web.Request) *web.Response {
		f := queryPtrNestedRequiredForm{
			Page:  1,
			Range: &queryRequiredDateRange{Start: jan1, End: jan31},
		}
		if err := r.QueryInto(&f); err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]any{
			"page":  f.Page,
			"start": f.Range.Start.String(),
			"end":   f.Range.End.String(),
		})
	}).WithHeader("Accept", "application/json")

	// Omitted *NestedStruct default skips inner Required on GET / and GET /?page=2.
	c.Get("/").AssertOK().AssertJSON(map[string]any{
		"page": 1, "start": "2026-01-01", "end": "2026-01-31",
	})
	c.Get("/?page=2").AssertOK().AssertJSON(map[string]any{
		"page": 2, "start": "2026-01-01", "end": "2026-01-31",
	})
	// Submitting complete valid range updates it.
	c.Get("/?range[start]=2026-01-10&range[end]=2026-01-20").AssertOK().AssertJSON(map[string]any{
		"page": 1, "start": "2026-01-10", "end": "2026-01-20",
	})
	// Submitting incomplete range triggers inner Required on end, drops range, restores defaults.
	c.Get("/?range[start]=2026-01-10").AssertOK().AssertJSON(map[string]any{
		"page": 1, "start": "2026-01-01", "end": "2026-01-31",
	})

	// When End is optional (not Required), partial ?range[start]=... keeps default End and checks AfterOrEqual.
	cPartial := client(t, func(r *web.Request) *web.Response {
		f := queryPtrNestedPartialForm{
			Page:  1,
			Range: &queryPartialRequiredDateRange{Start: jan1, End: jan31},
		}
		if err := r.QueryInto(&f); err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]any{
			"page":  f.Page,
			"start": f.Range.Start.String(),
			"end":   f.Range.End.String(),
		})
	}).WithHeader("Accept", "application/json")

	cPartial.Get("/?range[start]=2026-01-10").AssertOK().AssertJSON(map[string]any{
		"page": 1, "start": "2026-01-10", "end": "2026-01-31",
	})
	cPartial.Get("/?range[start]=2026-02-10").AssertOK().AssertJSON(map[string]any{
		"page": 1, "start": "2026-01-01", "end": "2026-01-31",
	})

	// Empty non-nil *NestedStruct with no other defaults also succeeds on GET /.
	cEmpty := client(t, func(r *web.Request) *web.Response {
		f := queryPtrNestedRequiredForm{Range: &queryRequiredDateRange{}}
		if err := r.QueryInto(&f); err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]any{"non_nil": f.Range != nil})
	}).WithHeader("Accept", "application/json")
	cEmpty.Get("/").AssertOK().AssertJSON(map[string]any{"non_nil": true})

	// Explicit rule.Required on the pointer field itself still fails 400 when omitted.
	cStrict := client(t, func(r *web.Request) *web.Response {
		f := queryPtrNestedStrictParentForm{Range: &queryRequiredDateRange{Start: jan1, End: jan31}}
		if err := r.QueryInto(&f); err != nil {
			return web.Fail(err)
		}
		return web.NoContent()
	}).WithHeader("Accept", "application/json")
	cStrict.Get("/").
		AssertStatus(http.StatusBadRequest).
		AssertJSONPath("errors.range", []string{"The range field is required."})

	// Regular Validate / ValidateInto without Defaults keeps exact existing behavior.
	cPost := client(t, func(r *web.Request) *web.Response {
		f := queryPtrNestedRequiredForm{Range: &queryRequiredDateRange{Start: jan1, End: jan31}}
		if err := r.ValidateInto(&f); err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]any{"nil_range": f.Range == nil})
	}).WithHeader("Accept", "application/json")
	cPost.PostJSON("/", map[string]any{}).AssertOK().AssertJSON(map[string]any{"nil_range": true})
	cPost.PostJSON("/", map[string]any{"range": map[string]any{"start": "2026-01-10"}}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertInvalid("range.end")
}

type queryFloat32DecimalForm struct {
	Step float32 `json:"step"`
	Page int     `json:"page"`
}

func (f *queryFloat32DecimalForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Step, rule.Decimal(1), rule.MultipleOf(0.1)),
		rule.Field(&f.Page, rule.Min(1)),
	)
}

func TestQueryIntoPreservesFloat32DefaultPrecisionForDecimalRule(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		f := queryFloat32DecimalForm{Step: float32(0.1), Page: 1}
		if err := r.QueryInto(&f); err != nil {
			return web.Fail(err)
		}
		return web.JSON(f)
	}).WithHeader("Accept", "application/json")

	c.Get("/").AssertOK().AssertJSON(map[string]any{"step": float32(0.1), "page": 1})
	c.Get("/?page=2").AssertOK().AssertJSON(map[string]any{"step": float32(0.1), "page": 2})
	c.Get("/?step=0.25&page=3").AssertOK().AssertJSON(map[string]any{"step": float32(0.1), "page": 3})
	c.Get("/?step=0.5&page=4").AssertOK().AssertJSON(map[string]any{"step": float32(0.5), "page": 4})
}

type queryBlankDefaultForm struct {
	Mode   string                       `json:"mode"`
	Status *string                      `json:"status"`
	Role   validation.Sometimes[string] `json:"role"`
	Secret string                       `json:"secret"`
}

func (f *queryBlankDefaultForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Mode, rule.In("strict", "relaxed")),
		rule.Field(&f.Secret, rule.When(f.Mode == "strict", rule.Required)),
	)
}

func TestQueryIntoPreservesStringDefaultsWhenBlankWithoutConvertEmptyStrings(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		active := "active"
		f := queryBlankDefaultForm{
			Mode:   "strict",
			Status: &active,
			Role:   validation.Sometimes[string]{Value: "user", Present: true},
		}
		if err := r.QueryInto(&f); err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]any{
			"mode":         f.Mode,
			"status":       *f.Status,
			"role":         f.Role.Value,
			"role_present": f.Role.Present,
			"secret":       f.Secret,
		})
	}).WithHeader("Accept", "application/json")

	// Without ConvertEmptyStrings, ?mode= must NOT wipe Mode:"strict", so
	// rule.When(f.Mode == "strict", rule.Required) still rejects missing secret.
	c.Get("/?mode=").
		AssertStatus(http.StatusBadRequest).
		AssertJSONPath("errors.secret", []string{"The secret field is required."})
	c.Get("/?mode=%20%20").
		AssertStatus(http.StatusBadRequest).
		AssertJSONPath("errors.secret", []string{"The secret field is required."})

	// Blank ?secret= on a Required string field also fails with 400.
	c.Get("/?mode=&secret=").
		AssertStatus(http.StatusBadRequest).
		AssertJSONPath("errors.secret", []string{"The secret field is required."})

	// Blank ?mode=, ?status=, ?role= preserve defaults when secret is provided.
	c.Get("/?mode=&status=&role=&secret=ok").
		AssertOK().
		AssertJSON(map[string]any{
			"mode":         "strict",
			"status":       "active",
			"role":         "user",
			"role_present": true,
			"secret":       "ok",
		})

	// Explicit non-blank values still overwrite defaults cleanly.
	c.Get("/?mode=relaxed&status=paused&role=admin").
		AssertOK().
		AssertJSON(map[string]any{
			"mode":         "relaxed",
			"status":       "paused",
			"role":         "admin",
			"role_present": true,
			"secret":       "",
		})
}

type listShapeForm struct {
	Tags   []string  `json:"tags"`
	Fixed  [2]string `json:"fixed"`
	Fixed3 [3]string `json:"fixed3"`
}

func (f *listShapeForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Tags, rule.List),
		rule.Field(&f.Fixed, rule.List),
		rule.Field(&f.Fixed3, rule.List),
	)
}

func TestRuleListRejectsSparseMapsOnSlicesAndArrays(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		form, err := r.Validate[listShapeForm]()
		if err != nil {
			return web.Fail(err)
		}
		return web.JSON(form)
	}).WithHeader("Accept", "application/json")

	// Sparse numeric index maps in form encoding and JSON must fail rule.List on []T and [N]T.
	c.Post("/", url.Values{"tags[0]": {"a"}, "tags[2]": {"b"}}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors.tags", []string{"The tags field must be a list."})
	c.PostJSON("/", map[string]any{"tags": map[string]any{"0": "a", "2": "b"}}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors.tags", []string{"The tags field must be a list."})
	c.PostJSON("/", map[string]any{"fixed": map[string]any{"0": "a", "2": "b"}}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors.fixed", []string{"The fixed field must be a list."})
	c.PostJSON("/", map[string]any{"fixed3": map[string]any{"0": "a", "2": "b"}}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors.fixed3", []string{"The fixed3 field must be a list."})

	// Genuine lists pass in JSON, form encoding, and direct struct validation.
	c.PostJSON("/", map[string]any{
		"tags":   []string{"a", "b"},
		"fixed":  []string{"x", "y"},
		"fixed3": []string{"p", "q", "r"},
	}).AssertOK()
	c.Post("/", url.Values{
		"tags[0]":  {"a"},
		"tags[1]":  {"b"},
		"fixed[0]": {"x"},
		"fixed[1]": {"y"},
	}).AssertOK()

	direct := listShapeForm{
		Tags:   []string{"a", "b"},
		Fixed:  [2]string{"x", "y"},
		Fixed3: [3]string{"p", "q", "r"},
	}
	errs, err := (validation.Validator{}).Validate(t.Context(), validation.Input{Target: &direct})
	if err != nil || len(errs) != 0 {
		t.Fatalf("expected direct Target slices/arrays to pass rule.List, got errs=%v err=%v", errs, err)
	}
}

type rateFloat32 float32
type amountFloat64 float64

type fractionalFloatIntegerForm struct {
	Raw32  float32       `json:"raw32"`
	Rate   rateFloat32   `json:"rate"`
	Amount amountFloat64 `json:"amount"`
}

func (f *fractionalFloatIntegerForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Raw32, rule.Integer),
		rule.Field(&f.Rate, rule.Integer),
		rule.Field(&f.Amount, rule.Integer),
	)
}

func TestRuleIntegerRejectsFractionalFloat32AndDefinedFloats(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		form, err := r.Validate[fractionalFloatIntegerForm]()
		if err != nil {
			return web.Fail(err)
		}
		return web.JSON(form)
	}).WithHeader("Accept", "application/json")

	// Non-integer fractional floats that round to integers in float32/float64 must fail rule.Integer.
	c.PostBody("/", "application/json", []byte(`{
		"raw32": 16777216.5,
		"rate": 16777216.5,
		"amount": 9007199254740992.5
	}`)).AssertStatus(http.StatusUnprocessableEntity).
		AssertInvalid("raw32", "rate", "amount")

	// True whole numbers pass.
	c.PostBody("/", "application/json", []byte(`{
		"raw32": 16777216,
		"rate": 42,
		"amount": 9007199254740992
	}`)).AssertOK()
}

type equalCustomRole string

type mixedEqualityForm struct {
	FromID    int64           `json:"from_id"`
	ToAny     any             `json:"to_any"`
	Role      equalCustomRole `json:"role"`
	OtherRole any             `json:"other_role"`
	AnyA      any             `json:"any_a"`
	AnyB      any             `json:"any_b"`
	Code      int             `json:"code"`
	Day       date.Date       `json:"day"`
	At        time.Time       `json:"at"`
}

func (f *mixedEqualityForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.FromID, rule.Different(&f.ToAny)),
		rule.Field(&f.Role, rule.Different(&f.OtherRole), rule.Confirmed),
		rule.Field(&f.AnyA, rule.Different(&f.AnyB)),
		rule.Field(&f.Code, rule.Confirmed),
		rule.Field(&f.Day, rule.Confirmed),
		rule.Field(&f.At, rule.Confirmed),
	)
}

func TestEqualFieldsAcrossConcreteAnyAndUndeclaredConfirmation(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		form, err := r.Validate[mixedEqualityForm]()
		if err != nil {
			return web.Fail(err)
		}
		return web.JSON(form)
	}).WithHeader("Accept", "application/json")

	// Different must fail across int64 vs any(float64), customRole vs any(string),
	// and any(int64) vs any(float64) with equal mathematical value.
	c.PostBody("/", "application/json", []byte(`{
		"from_id": 42,
		"to_any": 42,
		"role": "admin",
		"role_confirmation": "admin",
		"other_role": "admin",
		"any_a": 9007199254740994,
		"any_b": 9007199254740994.0,
		"code": 42,
		"code_confirmation": 42,
		"day": "2026-01-02",
		"day_confirmation": "2026-01-02",
		"at": "2026-01-02T03:04:05Z",
		"at_confirmation": "2026-01-02T05:04:05+02:00"
	}`)).AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors", map[string][]string{
			"from_id": {"The from id field and to any must be different."},
			"role":    {"The role field and other role must be different."},
			"any_a":   {"The any a field and any b must be different."},
		})

	// Distinct values with matching undeclared *_confirmation fields pass all rules.
	c.PostBody("/", "application/json", []byte(`{
		"from_id": 42,
		"to_any": 43,
		"role": "admin",
		"role_confirmation": "admin",
		"other_role": "user",
		"any_a": 9007199254740992,
		"any_b": 9007199254740992.5,
		"code": 42,
		"code_confirmation": 42,
		"day": "2026-01-02",
		"day_confirmation": "2026-01-02",
		"at": "2026-01-02T03:04:05Z",
		"at_confirmation": "2026-01-02T05:04:05+02:00"
	}`)).AssertOK()

	// Mismatched undeclared *_confirmation fails Confirmed on customRole and int.
	c.PostBody("/", "application/json", []byte(`{
		"role": "admin",
		"role_confirmation": "guest",
		"code": 42,
		"code_confirmation": 99
	}`)).AssertStatus(http.StatusUnprocessableEntity).
		AssertInvalid("role", "code")
}

func TestMultipartNestedNumericUploadConflictsFailDeterministically(t *testing.T) {
	type docsForm struct {
		Docs []*web.Upload `json:"docs"`
	}
	c := client(t, func(r *web.Request) *web.Response {
		form, err := r.Validate[docsForm]()
		if err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]int{"count": len(form.Docs)})
	}).WithHeader("Accept", "application/json")

	// Nested numeric paths docs[0] + docs[0][0] must deterministically return 422.
	for range 100 {
		c.Upload("/", nil,
			webtest.File{Field: "docs[0]", Name: "a.txt", Content: []byte("a")},
			webtest.File{Field: "docs[0][0]", Name: "b.txt", Content: []byte("b")},
		).AssertStatus(http.StatusUnprocessableEntity).
			AssertJSONPath("errors.docs", []string{"The docs field must be a file."})
	}

	// Direct upload beside indexed child (docs + docs[0]) also fails deterministically.
	c.Upload("/", nil,
		webtest.File{Field: "docs", Name: "a.txt", Content: []byte("a")},
		webtest.File{Field: "docs[0]", Name: "b.txt", Content: []byte("b")},
	).AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors.docs", []string{"The docs field must be a file."})

	// Normal indexed uploads docs[0] + docs[1] continue to succeed.
	c.Upload("/", nil,
		webtest.File{Field: "docs[0]", Name: "a.txt", Content: []byte("a")},
		webtest.File{Field: "docs[1]", Name: "b.txt", Content: []byte("b")},
	).AssertOK().AssertJSON(map[string]any{"count": 2})
}

type queryArrayRequiredStructForm struct {
	Page   int                       `json:"page"`
	Ranges [2]queryRequiredDateRange `json:"ranges"`
	Tags   [2]string                 `json:"tags"`
}

func (f *queryArrayRequiredStructForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Tags, rule.Each(rule.Required, rule.Min(1))),
	)
}

type queryArrayZeroElementForm struct {
	Codes [2]int `json:"codes"`
}

func (f *queryArrayZeroElementForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Codes, rule.Each(rule.Min(1))),
	)
}

type queryArrayStrictParentForm struct {
	Ranges [2]queryRequiredDateRange `json:"ranges"`
}

func (f *queryArrayStrictParentForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Ranges, rule.Required),
	)
}

func TestQueryIntoOmittedFixedSizeArrayDefaults(t *testing.T) {
	jan1 := date.Date{Year: 2026, Month: time.January, Day: 1}
	jan31 := date.Date{Year: 2026, Month: time.January, Day: 31}

	c := client(t, func(r *web.Request) *web.Response {
		f := queryArrayRequiredStructForm{
			Page: 1,
			Ranges: [2]queryRequiredDateRange{
				{Start: jan1, End: jan31},
				{Start: jan1, End: jan31},
			},
			Tags: [2]string{"a", "b"},
		}
		if err := r.QueryInto(&f); err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]any{"page": f.Page, "tags": f.Tags})
	}).WithHeader("Accept", "application/json")

	// Omitted [N]Struct and [N]T defaults skip inner Required on GET / and GET /?page=2.
	c.Get("/").AssertOK().AssertJSON(map[string]any{"page": 1, "tags": []string{"a", "b"}})
	c.Get("/?page=2").AssertOK().AssertJSON(map[string]any{"page": 2, "tags": []string{"a", "b"}})

	// Non-zero default array with a zero element [2]int{0, 5} still enforces Each(Min(1)).
	cZeroElem := client(t, func(r *web.Request) *web.Response {
		f := queryArrayZeroElementForm{Codes: [2]int{0, 5}}
		if err := r.QueryInto(&f); err != nil {
			return web.Fail(err)
		}
		return web.JSON(f)
	}).WithHeader("Accept", "application/json")
	cZeroElem.Get("/").
		AssertStatus(http.StatusBadRequest).
		AssertJSONPath("errors", map[string][]string{
			"codes.0": {"The codes.0 field must be at least 1."},
		})

	// Unset all-zero array default [2]int{0, 0} passes on GET /.
	cUnset := client(t, func(r *web.Request) *web.Response {
		var f queryArrayZeroElementForm
		if err := r.QueryInto(&f); err != nil {
			return web.Fail(err)
		}
		return web.JSON(f)
	}).WithHeader("Accept", "application/json")
	cUnset.Get("/").AssertOK().AssertJSON(map[string]any{"codes": []int{0, 0}})

	// Explicit rule.Required on the array field itself still fails 400 when omitted.
	cStrict := client(t, func(r *web.Request) *web.Response {
		f := queryArrayStrictParentForm{
			Ranges: [2]queryRequiredDateRange{{Start: jan1, End: jan31}, {Start: jan1, End: jan31}},
		}
		if err := r.QueryInto(&f); err != nil {
			return web.Fail(err)
		}
		return web.NoContent()
	}).WithHeader("Accept", "application/json")
	cStrict.Get("/").
		AssertStatus(http.StatusBadRequest).
		AssertJSONPath("errors.ranges", []string{"The ranges field is required."})
}

type invalidAncestorEachForm struct {
	Items []int  `json:"items"`
	Fixed [2]int `json:"fixed"`
}

func (f *invalidAncestorEachForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Items, rule.Each(rule.Min(10))),
		rule.Field(&f.Fixed, rule.Each(rule.Min(10))),
	)
}

func TestInvalidAncestorSkipsChildEachRulesInHTTP(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		form, err := r.Validate[invalidAncestorEachForm]()
		if err != nil {
			return web.Fail(err)
		}
		return web.JSON(form)
	}).WithHeader("Accept", "application/json")

	c.PostJSON("/", map[string]any{
		"items": map[string]any{"a": 1},
		"fixed": []int{1, 2, 3},
	}).AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors", map[string][]string{
			"items": {"The items field must be a list."},
			"fixed": {"The fixed field must not have more than 2 items."},
		})
}

type modeConditionalRequiredQuery struct {
	Mode  string `json:"mode"`
	Token string `json:"token"`
}

func (q *modeConditionalRequiredQuery) Rules() validation.Rules {
	return validation.For(q,
		rule.Field(&q.Mode, rule.In("strict", "relaxed")),
		rule.Field(&q.Token, rule.Required, rule.When(q.Mode != "relaxed", rule.Min(10))),
	)
}

type boundedPaginatedStrictQuery struct {
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

func (q *boundedPaginatedStrictQuery) Rules() validation.Rules {
	return validation.For(q,
		rule.Field(&q.Limit, rule.Min(1), rule.Max(100)),
		rule.Field(&q.Offset, rule.Required, rule.Min(0), rule.LTE(&q.Limit)),
	)
}

func TestQueryIntoKeepsValidRequiredSiblingWhenOptionalSiblingFails(t *testing.T) {
	cStrict := client(t, func(r *web.Request) *web.Response {
		q := boundedPaginatedStrictQuery{Limit: 10}
		if err := r.QueryInto(&q); err != nil {
			return web.Fail(err)
		}
		return web.JSON(q)
	}).WithHeader("Accept", "application/json")

	// Optional limit fails binding (abc), Min (0), or Max (999999); restoring
	// Limit:10 first allows valid required offset=5 to pass.
	cStrict.Get("/?limit=abc&offset=5").AssertOK().AssertJSON(map[string]any{"limit": 10, "offset": 5})
	cStrict.Get("/?limit=0&offset=5").AssertOK().AssertJSON(map[string]any{"limit": 10, "offset": 5})
	cStrict.Get("/?limit=999999&offset=5").AssertOK().AssertJSON(map[string]any{"limit": 10, "offset": 5})

	// Offset exceeding the restored Limit:10 still fails 400 with the accurate limit message.
	cStrict.Get("/?limit=abc&offset=50").
		AssertStatus(http.StatusBadRequest).
		AssertJSONPath("errors", map[string][]string{
			"offset": {"The offset field must be less than or equal to 10."},
		})
	cStrict.Get("/?limit=0&offset=50").
		AssertStatus(http.StatusBadRequest).
		AssertJSONPath("errors", map[string][]string{
			"offset": {"The offset field must be less than or equal to 10."},
		})

	// Conditional rule.When on required sibling also re-evaluates after dropping optional mode.
	cMode := client(t, func(r *web.Request) *web.Response {
		q := modeConditionalRequiredQuery{Mode: "relaxed"}
		if err := r.QueryInto(&q); err != nil {
			return web.Fail(err)
		}
		return web.JSON(q)
	}).WithHeader("Accept", "application/json")
	cMode.Get("/?mode=bogus&token=abc").AssertOK().AssertJSON(map[string]any{"mode": "relaxed", "token": "abc"})
}

type bigIntHTTPForm struct {
	Big big.Int `json:"big"`
}

func (f *bigIntHTTPForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Big, rule.Max(uint64(18446744073709551615))),
	)
}

func TestBigIntValidationInHTTP(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		form, err := r.Validate[bigIntHTTPForm]()
		if err != nil {
			return web.Fail(err)
		}
		return web.JSON(map[string]any{"big": form.Big.String()})
	}).WithHeader("Accept", "application/json")

	c.PostBody("/", "application/json", []byte(`{"big": 1}`)).
		AssertOK().
		AssertJSON(map[string]any{"big": "1"})
	c.PostBody("/", "application/json", []byte(`{"big": 18446744073709551615}`)).
		AssertOK().
		AssertJSON(map[string]any{"big": "18446744073709551615"})
	c.PostBody("/", "application/json", []byte(`{"big": "18446744073709551616"}`)).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors.big", []string{"The big field must not be greater than 18446744073709551615."})
}
