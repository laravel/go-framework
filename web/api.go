package web

import (
	"net/http"

	"go.laravel.com/internal/apispec"
	"go.laravel.com/validation"
)

func init() {
	apispec.BindStrictQuery = func(req any, dst any) error {
		return req.(*Request).strictQueryInto(dst)
	}
}

// strictQueryInto binds and validates query string parameters strictly into dst,
// returning a 400 Bad Request error wrapping *InputError on any type mismatch
// or validation failure rather than silently falling back to defaults.
func (r *Request) strictQueryInto(dst any) error {
	elem := structTarget("Query", dst)
	if err := r.authorize(elem); err != nil {
		return err
	}

	query, err := r.queryData()
	if err != nil {
		return err
	}

	b := binder{failed: &bindFailures{}}
	b.decode(elem, query)

	failed, err := (validation.Validator{}).Validate(r.Context(), validation.Input{
		Data:         query,
		Target:       dst,
		Invalid:      b.failed.entries,
		RuleResolver: requestRuleResolver{r},
	})
	if err != nil {
		return err
	}
	if len(failed) == 0 {
		return nil
	}

	invalid := &InputError{Fields: failed}
	return &Error{Status: http.StatusBadRequest, Message: invalid.Error(), Err: invalid}
}
