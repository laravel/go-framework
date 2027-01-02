package validation

import "go.laravel.com/internal/apispec"

func init() {
	apispec.InspectRules = func(rules any) []apispec.FieldRuleSpec {
		rs, ok := rules.(Rules)
		if !ok || !rs.set {
			return nil
		}
		out := make([]apispec.FieldRuleSpec, len(rs.fields))
		for i, spec := range rs.fields {
			list := make([]any, len(spec.rules))
			for j, r := range spec.rules {
				list[j] = r
			}
			out[i] = apispec.FieldRuleSpec{Pattern: spec.pattern, Rules: list}
		}
		return out
	}
}
