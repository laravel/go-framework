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
	valuerType          = reflect.TypeFor[driver.Valuer]()
	textMarshalerType   = reflect.TypeFor[encoding.TextMarshaler]()
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// QueryValue returns the scalar value to compare against a database column for
// f, preferring f's bound Go value (or coerced typed value when validating
// without a target) so non-canonical spellings cannot bypass uniqueness or
// existence checks. Lists, objects, uploads, uncoercible values for concrete
// target types, non-finite floats, and uint64 values exceeding math.MaxInt64
// (which database/sql rejects) return false.
func QueryValue(f validation.Field) (any, bool) {
	if bound, ok := f.Bound(); ok {
		if isScalar(bound) && !isUnsupportedUint(bound) && !isNonFiniteFloat(bound) {
			return bound, true
		}
		return nil, false
	}

	switch v := f.Value.(type) {
	case string, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, bool, numeric.Decimal, time.Time, date.Date:
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, false
		}
	case float32:
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			return nil, false
		}
	default:
		return nil, false
	}

	if typ := f.Type(); typ != nil && typ.Kind() != reflect.Interface {
		coerced, ok := coerceScalar(f, typ)
		if !ok || isUnsupportedUint(coerced) || isNonFiniteFloat(coerced) {
			return nil, false
		}
		return coerced, true
	}
	if isUnsupportedUint(f.Value) {
		return nil, false
	}

	return f.Value, true
}

func isNonFiniteFloat(value any) bool {
	rv := reflect.ValueOf(value)
	if !rv.IsValid() || !rv.CanFloat() {
		return false
	}
	fv := rv.Float()

	return math.IsNaN(fv) || math.IsInf(fv, 0)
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
		switch v := f.Value.(type) {
		case time.Time:
			return v, true
		case string:
			if parsed, ok := datetime.Time(v); ok {
				return parsed, true
			}
		}
		return nil, false
	case dateType:
		switch v := f.Value.(type) {
		case date.Date:
			return v, true
		case string:
			if parsed, ok := datetime.Date(v); ok {
				return date.Of(parsed), true
			}
		}
		return nil, false
	case decimalType:
		if dec, ok := f.Value.(numeric.Decimal); ok {
			return dec, true
		}
		switch f.Value.(type) {
		case string, float64, float32, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
			if parsed, err := numeric.Parse(strings.TrimSpace(f.NumberText())); err == nil {
				return parsed, true
			}
		}
		return nil, false
	}

	if reflect.PointerTo(typ).Implements(textUnmarshalerType) {
		var text string
		switch f.Value.(type) {
		case string, float64, float32, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, numeric.Decimal:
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
	case reflect.String:
		text, ok := f.Value.(string)
		if !ok {
			return nil, false
		}
		if typ.Implements(valuerType) {
			return reflect.ValueOf(text).Convert(typ).Interface(), true
		}
		return text, true
	case reflect.Bool:
		b, ok := scalar.ParseBool(f.Value)
		if !ok {
			return nil, false
		}
		if typ.Implements(valuerType) {
			return reflect.ValueOf(b).Convert(typ).Interface(), true
		}
		return b, true
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, ok := scalar.ParseInt(f.Value, f.NumberText())
		if !ok || reflect.Zero(typ).OverflowInt(n) {
			return nil, false
		}
		if typ.Implements(valuerType) {
			return reflect.ValueOf(n).Convert(typ).Interface(), true
		}
		return n, true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, negative, ok := scalar.ParseUint(f.Value, f.NumberText())
		if negative || !ok || reflect.Zero(typ).OverflowUint(n) {
			return nil, false
		}
		if typ.Implements(valuerType) {
			return reflect.ValueOf(n).Convert(typ).Interface(), true
		}
		return n, true
	case reflect.Float32, reflect.Float64:
		n, ok := f.Number()
		if !ok || reflect.Zero(typ).OverflowFloat(n) {
			return nil, false
		}
		if typ.Kind() == reflect.Float32 {
			n = float64(float32(n))
		}
		if typ.Implements(valuerType) {
			return reflect.ValueOf(n).Convert(typ).Interface(), true
		}
		return n, true
	}

	return nil, false
}
