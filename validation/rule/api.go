package rule

import (
	"cmp"
	"math"

	"go.laravel.com/internal/apispec"
)

func init() {
	apispec.InspectRule = inspectRule
}

func inspectRule(r any) (apispec.RuleConstraint, bool) {
	if cm, ok := r.(customMessage); ok {
		return inspectRule(cm.inner)
	}
	c, ok := r.(Check)
	if !ok {
		return apispec.RuleConstraint{}, false
	}

	kind := cmp.Or(c.schemaKind, c.name)
	out := apispec.RuleConstraint{Kind: kind}

	switch c.sizeOp {
	case sizeOpMin:
		out.HasMin = true
		out.Min = boundFloat64(c.boundA, c.boundAKind)
		if n, ok := boundExactInt(c.boundA, c.boundAKind); ok {
			out.HasMinInt = true
			out.MinInt = n
		}
		return out, true
	case sizeOpMax:
		out.HasMax = true
		out.Max = boundFloat64(c.boundA, c.boundAKind)
		if n, ok := boundExactInt(c.boundA, c.boundAKind); ok {
			out.HasMaxInt = true
			out.MaxInt = n
		}
		return out, true
	case sizeOpEq:
		v := boundFloat64(c.boundA, c.boundAKind)
		out.HasMin, out.Min = true, v
		out.HasMax, out.Max = true, v
		if n, ok := boundExactInt(c.boundA, c.boundAKind); ok {
			out.HasMinInt, out.MinInt = true, n
			out.HasMaxInt, out.MaxInt = true, n
		}
		return out, true
	case sizeOpBetween:
		out.HasMin, out.Min = true, boundFloat64(c.boundA, c.boundAKind)
		out.HasMax, out.Max = true, boundFloat64(c.boundB, c.boundBKind)
		if n, ok := boundExactInt(c.boundA, c.boundAKind); ok {
			out.HasMinInt, out.MinInt = true, n
		}
		if n, ok := boundExactInt(c.boundB, c.boundBKind); ok {
			out.HasMaxInt, out.MaxInt = true, n
		}
		return out, true
	}

	switch kind {
	case "required", "accepted", "declined", "email", "url", "uuid", "ulid",
		"ip", "ipv4", "ipv6", "date", "date_time", "distinct",
		"integer", "numeric", "boolean", "string":
		if c.pattern != "" {
			out.Pattern = c.pattern
		}
		return out, true
	case "regex", "hex_color":
		if c.pattern != "" {
			out.Pattern = c.pattern
			return out, true
		}
	case "multiple_of":
		step := boundFloat64(c.boundA, c.boundAKind)
		if step > 0 && !math.IsInf(step, 0) && !math.IsNaN(step) {
			out.HasStep = true
			out.Step = step
			return out, true
		}
	case "in":
		if c.stringListOp == stringListIn && len(c.stringList) > 0 {
			out.Enum = make([]any, len(c.stringList))
			for i, s := range c.stringList {
				out.Enum[i] = s
			}
			return out, true
		}
		if len(c.enumValues) > 0 {
			out.Enum = c.enumValues
			return out, true
		}
	}

	return apispec.RuleConstraint{}, false
}

func boundExactInt(raw uint64, kind numBoundKind) (int, bool) {
	switch kind {
	case numBoundInt:
		v := int64(raw)
		if v < math.MinInt || v > math.MaxInt {
			return 0, false
		}
		return int(v), true
	case numBoundUint:
		if raw > math.MaxInt {
			return 0, false
		}
		return int(raw), true
	default:
		f := math.Float64frombits(raw)
		if math.IsNaN(f) || math.IsInf(f, 0) || math.Trunc(f) != f || f < math.MinInt || f > math.MaxInt {
			return 0, false
		}
		return int(f), true
	}
}
