package rule

import (
	"slices"

	"go.laravel.com/validation"
)

var (
	// Required fails a field that is missing, null, blank, or an empty
	// list. Zero and false pass.
	Required validation.Rule = check{name: "required", implicit: true, passes: filled}
	// Filled fails a field that the request sends empty. A missing field
	// passes.
	Filled validation.Rule = check{name: "filled", implicit: true, passes: func(f validation.Field) bool {
		return !f.Present || filled(f)
	}}
	// Present fails a field that the request leaves out. A field sent empty
	// passes.
	Present validation.Rule = check{name: "present", implicit: true, passes: present}
	// Missing fails a field that the request sends, even as null.
	Missing validation.Rule = check{name: "missing", implicit: true, passes: missing}
	// Prohibited fails a field that isn't empty. Unlike the other
	// presence rules, its failure doesn't stop the field's later rules.
	Prohibited validation.Rule = check{name: "prohibited", passes: func(f validation.Field) bool {
		return !filled(f)
	}}
	// Accepted passes "yes", "on", "1", 1, true, and "true", as a checked
	// terms of service box sends.
	Accepted validation.Rule = check{name: "accepted", implicit: true, passes: accepted}
	// Declined passes "no", "off", "0", 0, false, and "false".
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
