package validation

import (
	"cmp"
	"encoding/json/jsontext"
	"slices"
	"strconv"
	"strings"
)

func (r *run) message(field Field, failure *Failure) string {
	text := cmp.Or(failure.Message, defaultMessage(failure.Rule, field.Kind()))
	if !strings.ContainsRune(text, ':') {
		return text
	}

	// Compute the label and positions at most once per failure, and only when
	// the message actually names them.
	var label, index, position string
	var hasPosition, labelReady bool
	return fillPlaceholders(text, failure.Replace, func(name string) (string, bool) {
		if value, ok := failure.Replace[name]; ok {
			return value, true
		}
		switch name {
		case "attribute", "Attribute", "ATTRIBUTE":
			if !labelReady {
				label, index, position, hasPosition = field.labelParts()
				labelReady = true
			}
			switch name {
			case "attribute":
				return label, true
			case "Attribute":
				return upperFirst(label), true
			default:
				return strings.ToUpper(label), true
			}
		case "index", "position":
			if !labelReady {
				label, index, position, hasPosition = field.labelParts()
				labelReady = true
			}
			if !hasPosition {
				return "", false
			}
			if name == "index" {
				return index, true
			}
			return position, true
		}

		return "", false
	})
}

// labelParts returns the field's display label with :index and :position filled
// in, along with those position values for the message itself.
func (f Field) labelParts() (label, index, position string, hasPosition bool) {
	label = f.rawLabel()
	index, position, hasPosition = f.positionParts()
	if hasPosition {
		label = fillPositions(label, index, position)
	}

	return label, index, position, hasPosition
}

// rawLabel returns the field's label before :index and :position are filled in.
func (f Field) rawLabel() string {
	if f.run == nil {
		return defaultLabel(f.Path, f.pathSegments())
	}

	return f.run.labelFor(f.pathSegments(), f.Path)
}

// positionParts returns the :index and :position of the list item that holds
// the field, counted from 0 and from 1, or nothing outside a list.
func (f Field) positionParts() (index, position string, ok bool) {
	for _, star := range f.stars {
		if value, err := strconv.Atoi(star); err == nil {
			return star, strconv.Itoa(value + 1), true
		}
	}

	return "", "", false
}

// fixedPlaceholders are the placeholders every message may use without a
// rule-supplied replacement.
var fixedPlaceholders = [...]string{"attribute", "Attribute", "ATTRIBUTE", "index", "position"}

// fillPlaceholders replaces each :name in text in one pass, preferring the
// longest matching name so :values is not read as :value. Values that hold a
// placeholder are left as they are.
func fillPlaceholders(text string, extra map[string]string, lookup func(string) (string, bool)) string {
	var b strings.Builder
	last := 0
	for i := 0; i < len(text); {
		if text[i] != ':' {
			i++
			continue
		}
		name := ""
		matched := false
		for _, candidate := range fixedPlaceholders {
			if len(candidate) > len(name) && strings.HasPrefix(text[i+1:], candidate) {
				name, matched = candidate, true
			}
		}
		for candidate := range extra {
			if len(candidate) > len(name) && strings.HasPrefix(text[i+1:], candidate) {
				name, matched = candidate, true
			}
		}
		if !matched {
			// An empty replacement key matches any remaining colon, as the
			// previous strings.Replacer-based implementation did.
			if _, ok := extra[""]; ok {
				name, matched = "", true
			}
		}
		if !matched {
			i++
			continue
		}
		value, ok := lookup(name)
		if !ok {
			i++
			continue
		}
		if b.Cap() == 0 {
			b.Grow(len(text) + 16)
		}
		b.WriteString(text[last:i])
		b.WriteString(value)
		i += 1 + len(name)
		last = i
	}
	if last == 0 {
		return text
	}
	b.WriteString(text[last:])

	return b.String()
}

func fillPositions(text, index, position string) string {
	if !strings.ContainsRune(text, ':') {
		return text
	}

	return fillPlaceholders(text, nil, func(name string) (string, bool) {
		switch name {
		case "index":
			return index, true
		case "position":
			return position, true
		}

		return "", false
	})
}

func defaultMessage(rule string, kind Kind) string {
	if text, ok := messages[rule+"."+kind.messageKey()]; ok {
		return text
	}
	if text, ok := messages[rule]; ok {
		return text
	}

	return "The :attribute field is invalid."
}

func upperFirst(text string) string {
	for i := range text {
		if i > 0 {
			return strings.ToUpper(text[:i]) + text[i:]
		}
	}

	return strings.ToUpper(text)
}

func (r *run) labelFor(segments []string, path string) string {
	ptr := pointerOf(segments)
	if text, ok := r.labelCache[ptr]; ok {
		return text
	}
	text := r.labelOf(path, segments)
	if r.labelCache == nil {
		r.labelCache = map[jsontext.Pointer]string{}
	}
	r.labelCache[ptr] = text

	return text
}

func (r *run) labelOf(path string, segments []string) string {
	for _, entry := range r.labels {
		if matchesScopedPattern(entry.base, entry.pattern, segments) {
			return entry.text
		}
	}

	return defaultLabel(path, segments)
}

func (r *run) invalidMessage(segments []string) (string, bool) {
	for _, entry := range r.invalidMsgs {
		if matchesScopedPattern(entry.base, entry.pattern, segments) {
			return entry.text, true
		}
	}

	return "", false
}

// defaultLabel returns the field's path in lowercase words, so last_name and
// lastName read "last name". A path into a list, such as items.2.quantity,
// stays as it is, as in Laravel.
func defaultLabel(path string, segments []string) string {
	if slices.ContainsFunc(segments, isIndex) {
		return path
	}

	var label strings.Builder
	for i, r := range path {
		if i > 0 && 'A' <= r && r <= 'Z' {
			label.WriteByte(' ')
		}
		if r == '_' {
			r = ' '
		}
		label.WriteRune(r)
	}

	return strings.ToLower(label.String())
}

func isIndex(segment string) bool {
	_, err := strconv.ParseUint(segment, 10, 64)

	return err == nil
}

// messages holds the default English validation messages keyed by rule name.
// Size rules define one message per field kind, such as "max.string".
var messages = map[string]string{
	"accepted":               "The :attribute field must be accepted.",
	"accepted_if":            "The :attribute field must be accepted when :other is :value.",
	"active_url":             "The :attribute field must be a valid URL.",
	"after":                  "The :attribute field must be a date after :date.",
	"after_or_equal":         "The :attribute field must be a date after or equal to :date.",
	"after_today":            "The :attribute field must be a date after today.",
	"alpha":                  "The :attribute field must only contain letters.",
	"alpha_dash":             "The :attribute field must only contain letters, numbers, dashes, and underscores.",
	"allowed_keys":           "The :attribute field must only contain the following keys: :values.",
	"alpha_num":              "The :attribute field must only contain letters and numbers.",
	"any_of":                 "The :attribute field is invalid.",
	"array":                  "The :attribute field must be an array.",
	"ascii":                  "The :attribute field must only contain single-byte alphanumeric characters and symbols.",
	"base64":                 "The :attribute field must be a valid Base64 string.",
	"before":                 "The :attribute field must be a date before :date.",
	"before_or_equal":        "The :attribute field must be a date before or equal to :date.",
	"before_today":           "The :attribute field must be a date before today.",
	"between.array":          "The :attribute field must have between :min and :max items.",
	"between.file":           "The :attribute field must be between :min and :max kilobytes.",
	"between.numeric":        "The :attribute field must be between :min and :max.",
	"between.string":         "The :attribute field must be between :min and :max characters.",
	"boolean":                "The :attribute field must be true or false.",
	"can":                    "The :attribute field contains an unauthorized value.",
	"confirmed":              "The :attribute field confirmation does not match.",
	"contains":               "The :attribute field is missing a required value.",
	"current_password":       "The password is incorrect.",
	"date":                   "The :attribute field must be a valid date.",
	"date_equals":            "The :attribute field must be a date equal to :date.",
	"date_format":            "The :attribute field must match the format :format.",
	"decimal":                "The :attribute field must have :decimal decimal places.",
	"declined":               "The :attribute field must be declined.",
	"declined_if":            "The :attribute field must be declined when :other is :value.",
	"different":              "The :attribute field and :other must be different.",
	"digits":                 "The :attribute field must be :digits digits.",
	"digits_between":         "The :attribute field must be between :min and :max digits.",
	"dimensions":             "The :attribute field has invalid image dimensions.",
	"distinct":               "The :attribute field has a duplicate value.",
	"doesnt_contain":         "The :attribute field must not contain any of the following: :values.",
	"doesnt_end_with":        "The :attribute field must not end with one of the following: :values.",
	"doesnt_start_with":      "The :attribute field must not start with one of the following: :values.",
	"email":                  "The :attribute field must be a valid email address.",
	"encoding":               "The :attribute field must be encoded in :encoding.",
	"ends_with":              "The :attribute field must end with one of the following: :values.",
	"enum":                   "The selected :attribute is invalid.",
	"exists":                 "The selected :attribute is invalid.",
	"extensions":             "The :attribute field must have one of the following extensions: :values.",
	"file":                   "The :attribute field must be a file.",
	"filled":                 "The :attribute field must have a value.",
	"gt.array":               "The :attribute field must have more than :value items.",
	"gt.file":                "The :attribute field must be greater than :value kilobytes.",
	"gt.numeric":             "The :attribute field must be greater than :value.",
	"gt.string":              "The :attribute field must be greater than :value characters.",
	"gte.array":              "The :attribute field must have :value items or more.",
	"gte.file":               "The :attribute field must be greater than or equal to :value kilobytes.",
	"gte.numeric":            "The :attribute field must be greater than or equal to :value.",
	"gte.string":             "The :attribute field must be greater than or equal to :value characters.",
	"hex_color":              "The :attribute field must be a valid hexadecimal color.",
	"image":                  "The :attribute field must be an image.",
	"in":                     "The selected :attribute is invalid.",
	"in_array":               "The :attribute field must exist in :other.",
	"in_array_keys":          "The :attribute field must contain at least one of the following keys: :values.",
	"integer":                "The :attribute field must be an integer.",
	"ip":                     "The :attribute field must be a valid IP address.",
	"ipv4":                   "The :attribute field must be a valid IPv4 address.",
	"ipv6":                   "The :attribute field must be a valid IPv6 address.",
	"json":                   "The :attribute field must be a valid JSON string.",
	"list":                   "The :attribute field must be a list.",
	"lowercase":              "The :attribute field must be lowercase.",
	"lt.array":               "The :attribute field must have less than :value items.",
	"lt.file":                "The :attribute field must be less than :value kilobytes.",
	"lt.numeric":             "The :attribute field must be less than :value.",
	"lt.string":              "The :attribute field must be less than :value characters.",
	"lte.array":              "The :attribute field must not have more than :value items.",
	"lte.file":               "The :attribute field must be less than or equal to :value kilobytes.",
	"lte.numeric":            "The :attribute field must be less than or equal to :value.",
	"lte.string":             "The :attribute field must be less than or equal to :value characters.",
	"mac_address":            "The :attribute field must be a valid MAC address.",
	"max.array":              "The :attribute field must not have more than :max items.",
	"max.file":               "The :attribute field must not be greater than :max kilobytes.",
	"max.numeric":            "The :attribute field must not be greater than :max.",
	"max.string":             "The :attribute field must not be greater than :max characters.",
	"max_digits":             "The :attribute field must not have more than :max digits.",
	"mimes":                  "The :attribute field must be a file of type: :values.",
	"min.array":              "The :attribute field must have at least :min items.",
	"min.file":               "The :attribute field must be at least :min kilobytes.",
	"min.numeric":            "The :attribute field must be at least :min.",
	"min.string":             "The :attribute field must be at least :min characters.",
	"min_digits":             "The :attribute field must have at least :min digits.",
	"missing":                "The :attribute field must be missing.",
	"missing_if":             "The :attribute field must be missing when :other is :value.",
	"missing_unless":         "The :attribute field must be missing unless :other is :value.",
	"missing_with":           "The :attribute field must be missing when :values is present.",
	"missing_with_all":       "The :attribute field must be missing when :values are present.",
	"multiple_of":            "The :attribute field must be a multiple of :value.",
	"not_in":                 "The selected :attribute is invalid.",
	"not_regex":              "The :attribute field format is invalid.",
	"numeric":                "The :attribute field must be a number.",
	"password.letters":       "The :attribute field must contain at least one letter.",
	"password.mixed":         "The :attribute field must contain at least one uppercase and one lowercase letter.",
	"password.numbers":       "The :attribute field must contain at least one number.",
	"password.symbols":       "The :attribute field must contain at least one symbol.",
	"password.uncompromised": "The given :attribute has appeared in a data leak. Please choose a different :attribute.",
	"present":                "The :attribute field must be present.",
	"present_if":             "The :attribute field must be present when :other is :value.",
	"present_unless":         "The :attribute field must be present unless :other is :value.",
	"present_with":           "The :attribute field must be present when :values is present.",
	"present_with_all":       "The :attribute field must be present when :values are present.",
	"prohibited":             "The :attribute field is prohibited.",
	"prohibited_if":          "The :attribute field is prohibited when :other is :value.",
	"prohibited_if_accepted": "The :attribute field is prohibited when :other is accepted.",
	"prohibited_if_declined": "The :attribute field is prohibited when :other is declined.",
	"prohibited_unless":      "The :attribute field is prohibited unless :other is in :values.",
	"prohibits":              "The :attribute field prohibits :other from being present.",
	"regex":                  "The :attribute field format is invalid.",
	"required":               "The :attribute field is required.",
	"required_if":            "The :attribute field is required when :other is :value.",
	"required_if_accepted":   "The :attribute field is required when :other is accepted.",
	"required_if_declined":   "The :attribute field is required when :other is declined.",
	"required_unless":        "The :attribute field is required unless :other is in :values.",
	"required_with":          "The :attribute field is required when :values is present.",
	"required_with_all":      "The :attribute field is required when :values are present.",
	"required_without":       "The :attribute field is required when :values is not present.",
	"required_without_all":   "The :attribute field is required when none of :values are present.",
	"required_keys":          "The :attribute field must contain entries for: :values.",
	"same":                   "The :attribute field must match :other.",
	"size.array":             "The :attribute field must contain :size items.",
	"size.file":              "The :attribute field must be :size kilobytes.",
	"size.numeric":           "The :attribute field must be :size.",
	"size.string":            "The :attribute field must be :size characters.",
	"starts_with":            "The :attribute field must start with one of the following: :values.",
	"string":                 "The :attribute field must be a string.",
	"today_or_after":         "The :attribute field must be a date after or equal to today.",
	"today_or_before":        "The :attribute field must be a date before or equal to today.",
	"timezone":               "The :attribute field must be a valid timezone.",
	"unique":                 "The :attribute has already been taken.",
	"uploaded":               "The :attribute failed to upload.",
	"uppercase":              "The :attribute field must be uppercase.",
	"url":                    "The :attribute field must be a valid URL.",
	"ulid":                   "The :attribute field must be a valid ULID.",
	"uuid":                   "The :attribute field must be a valid UUID.",
}
