package rule

import (
	"slices"

	"go.laravel.com/validation"
)

var (
	// Required requires a field to be present and non-empty. Missing, null,
	// whitespace-only strings, and empty slices or maps fail. Zero numbers and
	// false booleans pass.
	Required validation.Rule = check{name: "required", implicit: true, passes: filled}
	// Filled requires a field to be non-empty when the request includes it.
	// Omitted fields pass.
	Filled validation.Rule = check{name: "filled", implicit: true, passes: func(f validation.Field) bool {
		return !f.Present || filled(f)
	}}
	// Present requires the request to include the field key, even if its value
	// is null or empty.
	Present validation.Rule = check{name: "present", implicit: true, passes: present}
	// Missing requires the request to omit the field key entirely. Even a null
	// value fails.
	Missing validation.Rule = check{name: "missing", implicit: true, passes: missing}
	// Prohibited requires the field to be missing or empty. Unlike other
	// presence rules, a Prohibited failure does not stop later rules on the
	// field from running.
	Prohibited validation.Rule = check{name: "prohibited", passes: func(f validation.Field) bool {
		return !filled(f)
	}}
	// Accepted requires the field to be "yes", "on", "1", 1, true, or "true",
	// such as a checked terms-of-service checkbox.
	Accepted validation.Rule = check{name: "accepted", implicit: true, passes: accepted}
	// Declined requires the field to be "no", "off", "0", 0, false, or "false".
	Declined validation.Rule = check{name: "declined", implicit: true, passes: declined}
)

func filled(f validation.Field) bool {
	return !f.Empty()
}

func present(f validation.Field) bool {
	return f.Present
}

func missing(f validation.Field) bool {
	return !f.Present
}

func accepted(f validation.Field) bool {
	return f.Value != nil && slices.Contains([]string{"yes", "on", "1", "true"}, f.String())
}

func declined(f validation.Field) bool {
	return f.Value != nil && slices.Contains([]string{"no", "off", "0", "false"}, f.String())
}
