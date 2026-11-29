package web_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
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

func (updateProfile) Rules() validation.Rules {
	return validation.Rules{
		"name":     {rule.Required},
		"nickname": {rule.Max(10), rule.Alpha},
	}
}

func (updateProfile) Labels() validation.Labels {
	return validation.Labels{"age": "your age", "nickname": "nick"}
}

func (updateProfile) Messages() validation.Messages {
	return validation.Messages{"name.required": "Who are you?", "age.integer": ":Attribute is a whole number."}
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

func (form storeMonitor) Rules(r *web.Request) (validation.Rules, error) {
	if r.URL.Query().Has("flags-down") {
		return nil, errors.New("the feature flags can't be read")
	}
	target := []validation.Rule{rule.Required, rule.Max(form.limit)}
	if form.Kind == "http" {
		target = append(target, rule.URL)
	}

	return validation.Rules{"kind": {rule.In("http", "ping")}, "target": target}, nil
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

type storeOrder struct {
	Items []struct {
		Quantity uint `json:"quantity"`
	} `json:"items"`
}

func (storeOrder) Labels() validation.Labels {
	return validation.Labels{"items.*.quantity": "quantity of item #:position"}
}

func (storeOrder) Messages() validation.Messages {
	return validation.Messages{"items.*.quantity.integer": "Item #:position needs a whole number."}
}

func TestValueOfTheWrongTypeFailsAsARuleWithTheFormsMessages(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		if _, err := r.Validate[storeOrder](); err != nil {
			return web.Fail(err)
		}

		return web.NoContent()
	})

	c.PostJSON("/", map[string]any{"items": []any{map[string]any{"quantity": 2}, map[string]any{"quantity": "two"}, map[string]any{"quantity": -1}}}).
		AssertStatus(http.StatusUnprocessableEntity).
		AssertJSONPath("errors", map[string][]string{
			"items.1.quantity": {"Item #2 needs a whole number."},
			"items.2.quantity": {"The quantity of item #3 field must be at least 0."},
		})
}

type signUp struct {
	Name     string `json:"name"`
	Email    string `json:"email"`
	Password string `json:"password"`
	Terms    bool   `json:"terms"`
}

func (signUp) Rules() validation.Rules {
	return validation.Rules{
		"name":     {rule.Required},
		"email":    {rule.Required},
		"password": {rule.Required},
		"terms":    {rule.Accepted},
	}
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

func (bigOrder) Rules() validation.Rules {
	return validation.Rules{
		"id":       {rule.Required, rule.Integer, rule.Min(1)},
		"quantity": {rule.Numeric},
		"ref":      {rule.In("9007199254740993")},
	}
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

func (tagPost) Rules() validation.Rules {
	return validation.Rules{"Tags": {rule.Max(2)}}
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

func (searchPosts) Rules() validation.Rules {
	return validation.Rules{"page": {rule.Max(100)}, "per_page": {rule.Max(50)}}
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

type editProfile struct {
	Name    validation.Sometimes[string]  `json:"name,omitzero"`
	Bio     validation.Sometimes[*string] `json:"bio,omitzero"`
	Age     validation.Sometimes[int]     `json:"age,omitzero"`
	Address validation.Sometimes[struct {
		City string `json:"city"`
	}] `json:"address,omitzero"`
}

func (editProfile) Rules() validation.Rules {
	return validation.Rules{
		"name":         {rule.Required, rule.Max(5)},
		"bio":          {rule.Max(10)},
		"age":          {rule.Max(120)},
		"address.city": {rule.Required},
	}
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

func (issueFilters) Rules() validation.Rules {
	return validation.Rules{
		"priority": {rule.In("low", "high")},
		"page":     {rule.Min(1)},
		"q":        {rule.Max(5)},
	}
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

type oauthCallback struct {
	Code  string `json:"code"`
	State string `json:"state"`
	Page  int    `json:"page"`
}

func (oauthCallback) Rules() validation.Rules {
	return validation.Rules{
		"code":  {rule.Required, rule.Max(10)},
		"state": {rule.Required},
		"page":  {rule.Min(1)},
	}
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

func (dateFilterQuery) Rules() validation.Rules {
	return validation.Rules{
		"to": {rule.RequiredWith("from"), rule.After("from")},
	}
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
		AssertJSONPath("errors.to", []string{"The to field is required when from is present."})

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

func (newTicket) Rules() validation.Rules {
	return validation.Rules{"attachments": {rule.Max(2)}, "attachments.*": {rule.File}}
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

type signUpWithUploads struct {
	Username string   `json:"username"`
	Tags     []string `json:"tags"`
	Replies  []struct {
		Body string `json:"body"`
	} `json:"replies"`
	Photos []*web.Upload `json:"photos"`
}

func (signUpWithUploads) Rules() validation.Rules {
	return validation.Rules{
		"username":       {rule.NotIn("admin")},
		"tags.*":         {rule.NotIn("admin")},
		"replies.*.body": {rule.Max(5)},
		"photos.*":       {rule.Image},
	}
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

func (changeAvatar) Rules() validation.Rules {
	return validation.Rules{"avatar": {rule.Max(2)}}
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

func (appointment) Rules() validation.Rules {
	return validation.Rules{"ends_at": {rule.DateTime}}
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

func (dottedMapForm) Rules() validation.Rules {
	return validation.Rules{
		"prices.*": {rule.Decimal(2)},
		"data.*.*": {rule.Min(10)},
		"docs.*":   {rule.Image},
	}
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

func (bypassMember) Rules() validation.Rules {
	return validation.Rules{
		"role":        {rule.Required, rule.In("member", "admin")},
		"invite_code": {rule.RequiredIf("role", "admin")},
	}
}

type bypassForm struct {
	Users   map[string]*bypassMember `json:"users"`
	Matrix  map[string][]int         `json:"matrix"`
	Slice   []bypassMember           `json:"slice"`
	Choice  string                   `json:"choice"`
	Choices []any                    `json:"choices"`
	Tags    []any                    `json:"tags"`
}

func (bypassForm) Rules() validation.Rules {
	return validation.Rules{
		"matrix.*.*": {rule.Min(1)},
		"choice":     {rule.In("1", "2", "3")},
		"choices":    {rule.In("empty", "full")},
		"tags":       {rule.Contains("empty")},
	}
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
