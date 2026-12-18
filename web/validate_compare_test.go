package web_test

import (
	"errors"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.laravel.com/date"
	"go.laravel.com/numeric"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"
)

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

// TestValidateComparesBoundValues checks that Same, Different, Confirmed, Distinct, In, and Contains compare the values a form binds, whatever their Go type.
func TestValidateComparesBoundValues(t *testing.T) {
	t.Run("distinct and different canonicalize composite bound values", func(t *testing.T) {
		c := validateClient[compositeDistinctAndCompareForm](t)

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
	})

	t.Run("defined string and bool types enforce distinct different and same", func(t *testing.T) {
		c := validateClient[definedTypesForm](t)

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
	})

	t.Run("unexported field text unmarshaler respects same confirmed and distinct", func(t *testing.T) {
		c := validateClient[opaqueTokenForm](t)

		// Different values must fail Same and Confirmed; normalized duplicates fail Distinct.
		assertRequests(t, c, []requestCase{
			{body: map[string]any{
				"primary":             "abc",
				"confirm":             "xyz",
				"secret":              "one",
				"secret_confirmation": "two",
				"tokens":              []any{"abc", "ABC"},
				"slice_primary":       "foo",
				"slice_confirm":       "bar",
				"slice_tokens":        []any{"dup", "dup"},
			}, status: http.StatusUnprocessableEntity, invalid: []string{"confirm", "secret", "tokens.0", "tokens.1", "slice_confirm", "slice_tokens.0", "slice_tokens.1"}},
			// Matching values pass Same and Confirmed; distinct values pass Distinct (not collapsed to O:{};).
			{body: map[string]any{
				"primary":             "ABC",
				"confirm":             "abc",
				"secret":              "One",
				"secret_confirmation": "one",
				"tokens":              []any{"abc", "xyz"},
				"slice_primary":       "foo",
				"slice_confirm":       "foo",
				"slice_tokens":        []any{"alpha", "beta"},
			}, status: http.StatusNoContent},
		})
	})

	t.Run("unexported fields with canonical exported types in distinct and different", func(t *testing.T) {
		c := validateClient[unexportedFieldsCompareForm](t)

		// Equivalent Decimal scales, equivalent UTC instants, and distinct *int pointers with same value
		// must be treated as equal in both Distinct and Different even when the struct has unexported fields.
		assertRequests(t, c, []requestCase{
			{body: map[string]any{
				"items": []map[string]any{
					{"price": "10.00", "at": "2026-01-01T00:00:00Z", "id": 7},
					{"price": "10", "at": "2026-01-01T02:00:00+02:00", "id": 7},
				},
				"a": map[string]any{"price": "25.00", "at": "2026-06-01T12:00:00Z", "id": 3},
				"b": map[string]any{"price": "25", "at": "2026-06-01T14:00:00+02:00", "id": 3},
			}, status: http.StatusUnprocessableEntity, invalid: []string{"items.0", "items.1", "a"}},
			{body: map[string]any{
				"items": []map[string]any{
					{"price": "10.00", "at": "2026-01-01T00:00:00Z", "id": 7},
					{"price": "10.01", "at": "2026-01-01T00:00:00Z", "id": 7},
				},
				"a": map[string]any{"price": "25.00", "at": "2026-06-01T12:00:00Z", "id": 3},
				"b": map[string]any{"price": "25.00", "at": "2026-06-01T12:00:00Z", "id": 4},
			}, status: http.StatusNoContent},
		})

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
	})

	t.Run("pointer receiver text marshaler cannot bypass not in or doesnt contain", func(t *testing.T) {
		c := validateClient[ptrEnumRoleForm](t)

		c.PostJSON("/", map[string]any{
			"role":  "admin",
			"roles": []string{"user", "admin"},
		}).AssertStatus(http.StatusUnprocessableEntity).
			AssertInvalid("role", "roles")

		c.PostJSON("/", map[string]any{
			"role":  "user",
			"roles": []string{"user"},
		}).AssertStatus(http.StatusNoContent)
	})

	t.Run("equal fields across concrete any and undeclared confirmation", func(t *testing.T) {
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
	})
}

type marshaledBool bool

func (b marshaledBool) MarshalText() ([]byte, error) {
	return strconv.AppendBool(nil, bool(b)), nil
}

func TestValidateCollectionMembershipPreservesScalarTypes(t *testing.T) {
	tests := []struct {
		name  string
		body  string
		check rule.Check
		match bool
	}{
		{"bool against text", `{"items":[false]}`, rule.Contains("false"), false},
		{"text against bool", `{"items":["true"]}`, rule.Contains(true), false},
		{"bool against forbidden text", `{"items":[false]}`, rule.DoesntContain("false"), true},
		{"text against forbidden bool", `{"items":["true"]}`, rule.DoesntContain(true), true},
		{"bool matches bool", `{"items":[false]}`, rule.Contains(false), true},
		{"bool matches forbidden bool", `{"items":[true]}`, rule.DoesntContain(true), false},
		{"number against text", `{"items":[0]}`, rule.Contains("0"), false},
		{"text against number", `{"items":["0"]}`, rule.Contains(0), false},
		{"null against empty text", `{"items":[null]}`, rule.Contains(""), false},
		{"nested value against scalar", `{"items":[[true]]}`, rule.Contains(true), false},
		{"enum text against bool", `{"items":[true]}`, rule.Contains(marshaledBool(true)), true},
		{"forbidden enum text against bool", `{"items":[true]}`, rule.DoesntContain(marshaledBool(true)), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := client(t, func(r *web.Request) *web.Response {
				var form struct {
					Items []any `json:"items"`
				}
				if err := r.ValidateInto(&form, rule.Field(&form.Items, tc.check)); err != nil {
					return web.Fail(err)
				}
				return web.NoContent()
			}).WithHeader("Accept", "application/json")

			res := c.PostBody("/", "application/json", []byte(tc.body))
			if tc.match {
				res.AssertNoContent()
			} else {
				res.AssertStatus(http.StatusUnprocessableEntity).AssertInvalid("items")
			}
		})
	}
}

func TestValidateDistinctPreservesScalarTypes(t *testing.T) {
	c := client(t, func(r *web.Request) *web.Response {
		var form struct {
			Items []any `json:"items"`
		}
		if err := r.ValidateInto(&form, rule.Field(&form.Items, rule.Each(rule.Distinct))); err != nil {
			return web.Fail(err)
		}
		return web.NoContent()
	}).WithHeader("Accept", "application/json")

	for _, body := range []string{
		`{"items":[false,"false",true,"true",1,"1",0,"0"]}`,
		`{"items":[[false],[{"flag":false}],[{"flag":"false"}],["false"]]}`,
		`{"items":[null,"",[],{}]}`,
	} {
		c.PostBody("/", "application/json", []byte(body)).AssertNoContent()
	}
	for _, body := range []string{
		`{"items":[false,false]}`,
		`{"items":[{"flag":false,"ids":[1]},{"ids":[1],"flag":false}]}`,
	} {
		c.PostBody("/", "application/json", []byte(body)).
			AssertStatus(http.StatusUnprocessableEntity).AssertInvalid("items.0", "items.1")
	}
}

func TestValidateCollectionMembershipComparesBoundTypes(t *testing.T) {
	type flag bool
	c := client(t, func(r *web.Request) *web.Response {
		var form struct {
			Flags  []*flag           `json:"flags"`
			Prices []numeric.Decimal `json:"prices"`
		}
		if err := r.ValidateInto(&form,
			rule.Field(&form.Flags,
				rule.Contains(flag(false), flag(true)),
				rule.Contains("false", "true"),
				rule.DoesntContain("1"),
				rule.In("", "1"),
				rule.Each(rule.Distinct),
			),
			rule.Field(&form.Prices, rule.Contains(1), rule.Contains("1.0")),
		); err != nil {
			return web.Fail(err)
		}
		return web.NoContent()
	}).WithHeader("Accept", "application/json")

	c.PostBody("/", "application/json", []byte(`{"flags":["off","on"],"prices":["1.00"]}`)).
		AssertNoContent()
	c.PostBody("/", "application/json", []byte(`{"flags":[false,"off","on"],"prices":["1.00"]}`)).
		AssertStatus(http.StatusUnprocessableEntity).AssertInvalid("flags.0", "flags.1")
}

func TestCollectionMembershipPreservesNumericTextMarshaling(t *testing.T) {
	form := struct {
		Items []any `json:"items"`
	}{Items: []any{ptrEnumAdmin}}

	for _, tc := range []struct {
		name  string
		check rule.Check
		match bool
	}{
		{"plain text cannot match a numeric enum", rule.Contains("admin"), false},
		{"forbidden plain text cannot match a numeric enum", rule.DoesntContain("admin"), true},
		{"enum matches its marshaled text", rule.Contains(ptrEnumAdmin), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			errs, err := validation.Validate(t.Context(), &form, rule.Field(&form.Items, tc.check))
			if err != nil {
				t.Fatal(err)
			}
			if valid := len(errs.Messages("items")) == 0; valid != tc.match {
				t.Fatalf("expected valid=%v, got %v", tc.match, errs)
			}
		})
	}
}

func TestDistinctComparesUntypedNumericValues(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value any
	}{
		{"decimal", numeric.MustParse("1")},
		{"big integer", *big.NewInt(1)},
		{"big integer pointer", big.NewInt(1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			form := struct {
				Items []any `json:"items"`
			}{Items: []any{tc.value, 1}}
			errs, err := validation.Validate(t.Context(), &form, rule.Field(&form.Items, rule.Each(rule.Distinct)))
			if err != nil {
				t.Fatal(err)
			}
			if len(errs.Messages("items.0")) == 0 || len(errs.Messages("items.1")) == 0 {
				t.Fatalf("expected both equal numbers to be reported as duplicates, got %v", errs)
			}
		})
	}
}
