// Package dbrule extracts database-comparable scalar values from validation
// fields for Unique and Exists rules across validation/rule and model.
package dbrule

import (
	"database/sql"
	"database/sql/driver"
	"encoding"
	"math"
	"reflect"
	"strings"
	"time"

	"go.laravel.com/date"
	"go.laravel.com/internal/datetime"
	"go.laravel.com/internal/scalar"
	"go.laravel.com/numeric"
	"go.laravel.com/validation"
)

var (
	timeType            = reflect.TypeFor[time.Time]()
	dateType            = reflect.TypeFor[date.Date]()
	decimalType         = reflect.TypeFor[numeric.Decimal]()
	scannerType         = reflect.TypeFor[sql.Scanner]()
	textMarshalerType   = reflect.TypeFor[encoding.TextMarshaler]()
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// QueryValue returns the scalar value to compare against a database column for
// f, preferring f's bound Go value (or coerced typed value when validating
// without a target) so non-canonical spellings cannot bypass uniqueness or
// existence checks. Lists, objects, uploads, and uint64 values exceeding
// math.MaxInt64 (which database/sql rejects) return false.
func QueryValue(f validation.Field) (any, bool) {
	if bound, ok := f.Bound(); ok {
		if isScalar(bound) && !isUnsupportedUint(bound) {
			return bound, true
		}
		return nil, false
	}

	switch f.Value.(type) {
	case string, float64, int64, uint64, bool:
	default:
		return nil, false
	}

	if typ := f.Type(); typ != nil && typ.Kind() != reflect.Interface {
		if coerced, ok := coerceScalar(f, typ); ok {
			if isUnsupportedUint(coerced) {
				return nil, false
			}
			return coerced, true
		}
	}
	if isUnsupportedUint(f.Value) {
		return nil, false
	}

	return f.Value, true
}

func isUnsupportedUint(value any) bool {
	if _, ok := value.(driver.Valuer); ok {
		return false
	}
	rv := reflect.ValueOf(value)

	return rv.IsValid() && rv.CanUint() && rv.Uint() > math.MaxInt64
}

func isScalar(value any) bool {
	if value == nil {
		return false
	}
	switch value.(type) {
	case time.Time, driver.Valuer:
		return true
	}

	rv := reflect.ValueOf(value)
	switch rv.Kind() {
	case reflect.Bool, reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	}

	t := rv.Type()

	return t.Implements(textMarshalerType) &&
		reflect.PointerTo(t).Implements(textUnmarshalerType) &&
		!reflect.PointerTo(t).Implements(scannerType)
}

func coerceScalar(f validation.Field, typ reflect.Type) (any, bool) {
	switch typ {
	case timeType:
		if text, ok := f.Value.(string); ok {
			if parsed, ok := datetime.Time(text); ok {
				return parsed, true
			}
		}
		return nil, false
	case dateType:
		if text, ok := f.Value.(string); ok {
			if parsed, ok := datetime.Date(text); ok {
				return date.Of(parsed), true
			}
		}
		return nil, false
	case decimalType:
		if parsed, err := numeric.Parse(strings.TrimSpace(f.NumberText())); err == nil {
			return parsed, true
		}
		return nil, false
	}

	if reflect.PointerTo(typ).Implements(textUnmarshalerType) {
		var text string
		switch f.Value.(type) {
		case string, float64, int64, uint64:
			text = f.NumberText()
		default:
			return nil, false
		}
		ptr := reflect.New(typ)
		if ptr.Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(text)) == nil {
			val := ptr.Elem().Interface()
			if isScalar(val) {
				return val, true
			}
		}
		return nil, false
	}

	switch typ.Kind() {
	case reflect.Bool:
		return scalar.ParseBool(f.Value)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return scalar.ParseInt(f.Value, f.NumberText())
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, negative, ok := scalar.ParseUint(f.Value, f.NumberText())
		return n, !negative && ok
	case reflect.Float32, reflect.Float64:
		return f.Number()
	}

	return nil, false
}
