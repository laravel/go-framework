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
	"go.laravel.com/numeric"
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
		var form updateProfile
		if err := r.Validate(&form); err != nil {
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
		if err := r.Validate(&form); err != nil {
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
		var form storeOrder
		if err := r.Validate(&form); err != nil {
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
		var form signUp
		if err := r.Validate(&form); err != nil {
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
		var order bigOrder
		if err := r.Validate(&order); err != nil {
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
		var form tagPost
		if err := r.Validate(&form); err != nil {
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
		var form editProfile
		if err := r.Validate(&form); err != nil {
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
}

type issueFilters struct {
	Priority string                       `json:"priority"`
	Assignee int64                        `json:"assignee"`
	Search   validation.Sometimes[string] `json:"q,omitzero"`
	Labels   []int64                      `json:"labels"`
}

func (issueFilters) Rules() validation.Rules {
	return validation.Rules{
		"priority": {rule.In("low", "high")},
		"q":        {rule.Max(5)},
	}
}

func TestValidateLenientDropsTheFieldsThatFail(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		var filters issueFilters
		if err := r.ValidateLenient(&filters); err != nil {
			return web.Fail(err)
		}

		return web.JSON(filters)
	})

	c.Get("/?priority=bogus&assignee=7&q=bookmarked&labels[]=1&labels[]=urgent").
		AssertOK().
		AssertJSON(map[string]any{"priority": "", "assignee": 7, "labels": []int{}})
	c.Get("/?priority=high&assignee=me&q=bug&labels[]=1&labels[]=2").
		AssertOK().
		AssertJSON(map[string]any{"priority": "high", "assignee": 0, "q": "bug", "labels": []int{1, 2}})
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
		var form newTicket
		if err := r.Validate(&form); err != nil {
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
		var form payload
		if err := r.Bind(&form); err != nil {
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

func TestValidateUsesFormFieldAsErrorBag(t *testing.T) {
	var bag string
	k := &web.Kernel{Handler: func(r *web.Request) *web.Response {
		var form struct {
			Name string `json:"name"`
		}
		err := r.Bind(&form)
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
		var form payload
		if err := r.Bind(&form); err != nil {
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
		var form appointment
		if err := r.Validate(&form); err != nil {
			return web.Fail(err)
		}

		return web.JSON(map[string]string{"starts_at": form.StartsAt.UTC().Format(time.RFC3339), "on": form.On.String()})
	})

	c.PostJSON("/", map[string]string{"starts_at": "2024-02-29t09:30:00-05:00", "ends_at": "2024-02-29t10:30:00-05:00", "on": "2024-02-29"}).
		AssertOK().AssertJSON(map[string]string{"starts_at": "2024-02-29T14:30:00Z", "on": "2024-02-29"})
	c.PostJSON("/", map[string]string{"starts_at": "2024-02-29T09:30:00+01:60", "ends_at": "2024-02-29T10:30:00+01:60", "on": "0000-02-29"}).
		AssertStatus(422).AssertInvalid("starts_at", "ends_at", "on")
}
