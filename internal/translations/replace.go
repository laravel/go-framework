package translations

import (
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.laravel.com/numeric"
)

func checkPairs(pairs []any) error {
	if len(pairs)%2 != 0 {
		return errors.New(`give the placeholders as names and values in pairs, such as "name", user.Name`)
	}
	for i := 0; i < len(pairs); i += 2 {
		if _, ok := pairs[i].(string); !ok {
			return fmt.Errorf(`give the placeholders as names and values in pairs, such as "name", user.Name: %v is a %T, not a name`, pairs[i], pairs[i])
		}
	}

	return nil
}

// replace fills in the :name placeholders of text from pairs of names and
// values. :Name capitalizes the value's first letter, :NAME all of it, and a
// placeholder without a value stays as written.
func replace(text string, pairs []any) string {
	if len(pairs) == 0 || strings.IndexByte(text, ':') < 0 {
		return text
	}

	var b strings.Builder
	b.Grow(len(text) + 32)
	for {
		colon := strings.IndexByte(text, ':')
		if colon < 0 {
			b.WriteString(text)
			return b.String()
		}
		b.WriteString(text[:colon])
		text = text[colon:]

		end := 1
		for end < len(text) && isNameByte(text[end]) {
			end++
		}
		if value, ok := replacement(text[1:end], pairs); ok {
			b.WriteString(value)
		} else {
			b.WriteString(text[:end])
		}
		text = text[end:]
	}
}

func isNameByte(c byte) bool {
	return c == '_' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

func replacement(placeholder string, pairs []any) (string, bool) {
	if placeholder == "" {
		return "", false
	}
	for i := 0; i < len(pairs); i += 2 {
		if pairs[i].(string) == placeholder {
			return format(pairs[i+1]), true
		}
	}
	for i := 0; i < len(pairs); i += 2 {
		switch name := pairs[i].(string); placeholder {
		case upperFirst(name):
			return upperFirst(format(pairs[i+1])), true
		case strings.ToUpper(name):
			return strings.ToUpper(format(pairs[i+1])), true
		}
	}

	return "", false
}

func upperFirst(text string) string {
	_, size := utf8.DecodeRuneInString(text)

	return strings.ToUpper(text[:size]) + text[size:]
}

// format returns a value as people read it. fmt would write a large float
// with an exponent.
func format(value any) string {
	switch value := value.(type) {
	case string:
		return value
	case float64:
		return strconv.FormatFloat(value, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(value), 'f', -1, 32)
	}

	return fmt.Sprint(value)
}

// formatCount returns the decimal digits of a number of any type.
func formatCount(count any) (string, error) {
	if decimal, ok := count.(numeric.Decimal); ok {
		return decimal.String(), nil
	}
	switch v := reflect.ValueOf(count); {
	case v.CanInt():
		return strconv.FormatInt(v.Int(), 10), nil
	case v.CanUint():
		return strconv.FormatUint(v.Uint(), 10), nil
	case v.CanFloat():
		return strconv.FormatFloat(v.Float(), 'f', -1, v.Type().Bits()), nil
	}

	return "", fmt.Errorf("the count must be a number, not %T", count)
}

// Preferred returns the language that a recipient, such as a user, prefers to
// read, by its PreferredLocale method, or "" when it doesn't say.
func Preferred(recipient any) string {
	if r, ok := recipient.(interface{ PreferredLocale() string }); ok {
		return r.PreferredLocale()
	}

	// A model passed by value lacks the methods of its pointer, and ignoring
	// one would send the wrong language without an error.
	v := reflect.ValueOf(recipient)
	if !v.IsValid() || v.Kind() == reflect.Pointer || !reflect.PointerTo(v.Type()).Implements(preferrer) {
		return ""
	}
	p := reflect.New(v.Type())
	p.Elem().Set(v)

	return p.Interface().(interface{ PreferredLocale() string }).PreferredLocale()
}

var preferrer = reflect.TypeFor[interface{ PreferredLocale() string }]()
