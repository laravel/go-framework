package bladert

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.laravel.com/internal/bladeval"
	"go.laravel.com/view"
)

var contextType = reflect.TypeFor[context.Context]()

// display returns value as {{ }} shows it, as fmt prints it, with nil as
// nothing and floats without an exponent.
func display(value any) string {
	if bladeval.IsNil(value) {
		return ""
	}
	switch v := value.(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(v), 'f', -1, 32)
	case fmt.Stringer:
		return v.String()
	}

	return fmt.Sprint(value)
}

// A num is a number of any of Go's integer and float types.
type num struct {
	i       int64
	f       float64
	isFloat bool
}

func (n num) int() int64 {
	if n.isFloat {
		return int64(n.f)
	}

	return n.i
}

func (n num) float() float64 {
	if n.isFloat {
		return n.f
	}

	return float64(n.i)
}

// toNumber returns value as a number, and reports whether it is one.
func toNumber(value any) (num, bool) {
	rv := reflect.ValueOf(value)
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return num{i: rv.Int()}, true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return num{i: int64(rv.Uint())}, true
	case reflect.Float32, reflect.Float64:
		return num{f: rv.Float(), isFloat: true}, true
	}

	return num{}, false
}

// family returns the kind of value that Go compares value with: a number,
// a string, a bool, or anything else.
func family(value any) reflect.Kind {
	if _, ok := toNumber(value); ok {
		return reflect.Float64
	}
	switch k := reflect.ValueOf(value).Kind(); k {
	case reflect.String, reflect.Bool:
		return k
	}

	return reflect.Invalid
}

// equal reports whether a == b. Numbers of different types compare by
// value, as Go's untyped constants do, and values of a named string type
// compare with strings.
func equal(a, b any) (bool, error) {
	if bladeval.IsNil(a) || bladeval.IsNil(b) {
		return bladeval.IsNil(a) && bladeval.IsNil(b), nil
	}
	fa, fb := family(a), family(b)
	if fa != fb {
		return false, fmt.Errorf("invalid comparison: mismatched types %T and %T", a, b)
	}
	switch fa {
	case reflect.Float64:
		na, _ := toNumber(a)
		nb, _ := toNumber(b)
		if na.isFloat || nb.isFloat {
			return na.float() == nb.float(), nil
		}

		return na.i == nb.i, nil
	case reflect.String:
		return reflect.ValueOf(a).String() == reflect.ValueOf(b).String(), nil
	case reflect.Bool:
		return reflect.ValueOf(a).Bool() == reflect.ValueOf(b).Bool(), nil
	}
	if ta, ok := a.(time.Time); ok {
		if tb, ok := b.(time.Time); ok {
			return ta.Equal(tb), nil
		}
	}
	if reflect.TypeOf(a) == reflect.TypeOf(b) && reflect.TypeOf(a).Comparable() {
		return a == b, nil
	}

	return reflect.DeepEqual(a, b), nil
}

// compare returns -1, 0, or 1 for two numbers, strings, or times.
func compare(a, b any) (int, error) {
	if ta, ok := a.(time.Time); ok {
		if tb, ok := b.(time.Time); ok {
			return ta.Compare(tb), nil
		}
	}
	fa, fb := family(a), family(b)
	switch {
	case fa != fb:
		return 0, fmt.Errorf("invalid comparison: mismatched types %T and %T", a, b)
	case fa == reflect.Float64:
		na, _ := toNumber(a)
		nb, _ := toNumber(b)
		if na.isFloat || nb.isFloat {
			return cmp.Compare(na.float(), nb.float()), nil
		}

		return cmp.Compare(na.i, nb.i), nil
	case fa == reflect.String:
		return strings.Compare(reflect.ValueOf(a).String(), reflect.ValueOf(b).String()), nil
	}

	return 0, fmt.Errorf("invalid comparison: %T can't be ordered", a)
}

// arithmetic applies op to two numbers, as Go does: integers stay
// integers, so 7 / 2 is 3, and + joins two strings.
func arithmetic(op string, a, b any) (any, error) {
	if op == "+" && family(a) == reflect.String && family(b) == reflect.String {
		return reflect.ValueOf(a).String() + reflect.ValueOf(b).String(), nil
	}
	na, okA := toNumber(a)
	nb, okB := toNumber(b)
	if !okA || !okB {
		return nil, fmt.Errorf("invalid operation: %s needs numbers, or two strings for +, not %T and %T", op, a, b)
	}
	if na.isFloat || nb.isFloat {
		x, y := na.float(), nb.float()
		switch op {
		case "+":
			return x + y, nil
		case "-":
			return x - y, nil
		case "*":
			return x * y, nil
		case "/":
			if y == 0 {
				return nil, fmt.Errorf("division by zero")
			}

			return x / y, nil
		}

		return nil, fmt.Errorf("invalid operation: %% needs integers")
	}
	x, y := na.i, nb.i
	switch op {
	case "+":
		return x + y, nil
	case "-":
		return x - y, nil
	case "*":
		return x * y, nil
	case "/", "%":
		if y == 0 {
			return nil, fmt.Errorf("integer division by zero")
		}
		if op == "/" {
			return x / y, nil
		}

		return x % y, nil
	}

	return nil, fmt.Errorf("unknown operator %s", op)
}

// A Loop is the loop variable of a @for.
type Loop struct {
	Index     int
	Iteration int
	Remaining int
	Count     int
	First     bool
	Last      bool
	Even      bool
	Odd       bool
	Depth     int
	Parent    *Loop
	Key       any
	Value     any
}

// loop returns the $loop of each item of a list, map, or Blade array.
func loop(items any, parent *Loop) ([]*Loop, error) {
	pairs, err := iterate(items)
	if err != nil {
		return nil, err
	}
	depth := 1
	if parent != nil {
		depth = parent.Depth + 1
	}
	loops := make([]*Loop, len(pairs))
	for i, pair := range pairs {
		loops[i] = &Loop{
			Index: i, Iteration: i + 1, Remaining: len(pairs) - i - 1, Count: len(pairs),
			First: i == 0, Last: i == len(pairs)-1, Even: (i+1)%2 == 0, Odd: (i+1)%2 == 1,
			Depth: depth, Parent: parent, Key: pair.Key, Value: pair.Value,
		}
	}

	return loops, nil
}

func iterate(items any) ([]bladeval.Pair, error) {
	if bladeval.IsNil(items) {
		return nil, nil
	}
	if a, ok := items.(view.Attributes); ok {
		return a.Pairs(), nil
	}
	rv := reflect.ValueOf(items)
	if rv.Kind() == reflect.Func {
		return iterateSeq(rv)
	}
	if rv.Kind() >= reflect.Int && rv.Kind() <= reflect.Uint64 {
		n := int(rv.Convert(reflect.TypeFor[int64]()).Int())
		pairs := make([]bladeval.Pair, max(n, 0))
		for i := range pairs {
			pairs[i] = bladeval.Pair{Key: i, Value: i}
		}

		return pairs, nil
	}
	if rv.Kind() == reflect.String {
		// As in Go, the key is the byte offset and the value is the rune.
		var pairs []bladeval.Pair
		for i, r := range rv.String() {
			pairs = append(pairs, bladeval.Pair{Key: i, Value: r})
		}

		return pairs, nil
	}
	pairs, err := bladeval.Pairs(items)
	if err != nil {
		return nil, fmt.Errorf("cannot range over %T", items)
	}

	return pairs, nil
}

// iterateSeq collects an iter.Seq or iter.Seq2.
func iterateSeq(fn reflect.Value) ([]bladeval.Pair, error) {
	t := fn.Type()
	if t.NumIn() != 1 || t.In(0).Kind() != reflect.Func || t.In(0).NumIn() < 1 || t.In(0).NumIn() > 2 {
		return nil, fmt.Errorf("cannot range over a %s", t)
	}
	var pairs []bladeval.Pair
	yield := reflect.MakeFunc(t.In(0), func(args []reflect.Value) []reflect.Value {
		if len(args) == 1 {
			// A range over an iter.Seq sets its one variable to the value.
			pairs = append(pairs, bladeval.Pair{Key: args[0].Interface(), Value: args[0].Interface()})
		} else {
			pairs = append(pairs, bladeval.Pair{Key: args[0].Interface(), Value: args[1].Interface()})
		}

		return []reflect.Value{reflect.ValueOf(true)}
	})
	fn.Call([]reflect.Value{yield})

	return pairs, nil
}

// forRange returns the counter's values of a @for loop.
func forRange(from, to, step any, op string) ([]any, error) {
	f, ok1 := toNumber(from)
	t, ok2 := toNumber(to)
	s, ok3 := toNumber(step)
	if !ok1 || !ok2 || !ok3 {
		return nil, fmt.Errorf("@for's counter needs numbers")
	}
	if s.float() == 0 {
		return nil, fmt.Errorf("@for's step can't be zero")
	}
	floats := f.isFloat || t.isFloat || s.isFloat
	var values []any
	for i := f.float(); ; i += s.float() {
		inRange := map[string]bool{"<": i < t.float(), "<=": i <= t.float(), ">": i > t.float(), ">=": i >= t.float()}[op]
		if !inRange {
			return values, nil
		}
		if len(values) > 1_000_000 {
			return nil, fmt.Errorf("@for runs more than a million times")
		}
		if floats {
			values = append(values, i)
		} else {
			values = append(values, int64(i))
		}
	}
}

// get returns a field, map key, or no-argument method of obj, or nil when
// obj is nil or has none.
func get(obj any, name string) any {
	v, ok := lookup(reflect.ValueOf(obj), name)
	if !ok {
		return nil
	}

	return v.Interface()
}

func lookup(v reflect.Value, name string) (reflect.Value, bool) {
	if !v.IsValid() {
		return reflect.Value{}, false
	}
	if a, ok := v.Interface().(*bladeval.Array); ok && a != nil {
		value, ok := a.Get(name)
		if !ok {
			value, ok = a.Get(strings.ToLower(name[:1]) + name[1:])
		}

		return reflect.ValueOf(value), ok && value != nil
	}
	if m := v.MethodByName(name); m.IsValid() && m.Type().NumIn() == 0 && m.Type().NumOut() > 0 {
		return m.Call(nil)[0], true
	}
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return reflect.Value{}, false
		}
		v = v.Elem()
	}
	switch v.Kind() {
	case reflect.Struct:
		if f := v.FieldByName(name); f.IsValid() && f.CanInterface() {
			return f, true
		}
		if v.CanAddr() {
			if m := v.Addr().MethodByName(name); m.IsValid() && m.Type().NumIn() == 0 && m.Type().NumOut() > 0 {
				return m.Call(nil)[0], true
			}
		}
	case reflect.Map:
		if v.Type().Key().Kind() == reflect.String {
			if value := v.MapIndex(reflect.ValueOf(name).Convert(v.Type().Key())); value.IsValid() {
				return value, true
			}
		}
	}

	return reflect.Value{}, false
}

// index returns obj[key]: as in Go, a map's zero value for a missing key,
// and an error for an index out of range.
func index(obj, key any) (any, error) {
	if bladeval.IsNil(obj) {
		return nil, nil
	}
	switch o := obj.(type) {
	case *bladeval.Array:
		value, _ := o.Get(key)

		return value, nil
	case view.Attributes:
		return o.Get(display(key)), nil
	}
	v := reflect.ValueOf(obj)
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return nil, nil
		}
		v = v.Elem()
	}
	switch v.Kind() {
	case reflect.Map:
		k := reflect.ValueOf(key)
		if !k.IsValid() {
			return nil, nil
		}
		if !k.Type().AssignableTo(v.Type().Key()) {
			if !k.Type().ConvertibleTo(v.Type().Key()) || k.Kind() != v.Type().Key().Kind() && v.Type().Key().Kind() == reflect.String {
				if v.Type().Key().Kind() != reflect.String {
					return nil, fmt.Errorf("can't index a %s with %T", v.Type(), key)
				}
				k = reflect.ValueOf(display(key))
			}
			k = k.Convert(v.Type().Key())
		}
		if value := v.MapIndex(k); value.IsValid() {
			return value.Interface(), nil
		}

		return reflect.Zero(v.Type().Elem()).Interface(), nil
	case reflect.Slice, reflect.Array, reflect.String:
		n, ok := toNumber(key)
		if !ok || n.isFloat {
			return nil, fmt.Errorf("invalid argument: index must be an integer, not %T", key)
		}
		i := n.i
		if i < 0 || int(i) >= v.Len() {
			return nil, fmt.Errorf("index out of range [%d] with length %d", i, v.Len())
		}
		if v.Kind() == reflect.String {
			return v.String()[i], nil
		}

		return v.Index(int(i)).Interface(), nil
	}

	return nil, fmt.Errorf("can't index a %T", obj)
}

// convert converts value to t, parsing strings as a component's attributes
// need, so count="3" sets an int prop.
func convert(value any, t reflect.Type) (reflect.Value, error) {
	if bladeval.IsNil(value) {
		return reflect.Zero(t), nil
	}
	v := reflect.ValueOf(value)
	if v.Type().AssignableTo(t) {
		return v, nil
	}
	if a, ok := value.(*bladeval.Array); ok {
		switch t.Kind() {
		case reflect.Map:
			return convert(a.Map(), t)
		case reflect.Slice:
			return convert(a.Values(), t)
		}
	}
	if s, ok := value.(string); ok {
		switch t.Kind() {
		case reflect.Bool:
			b := s == "" || s == "true" || s == "1"
			return reflect.ValueOf(b).Convert(t), nil
		case reflect.Int64:
			if t == reflect.TypeFor[time.Duration]() {
				d, err := time.ParseDuration(s)
				if err != nil {
					return reflect.Value{}, err
				}

				return reflect.ValueOf(d), nil
			}
		}
	}
	if s, ok := value.(string); ok {
		switch t.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
			if err != nil {
				return reflect.Value{}, fmt.Errorf("needs a %s, not %q", t, s)
			}
			value = n
		case reflect.Float32, reflect.Float64:
			n, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
			if err != nil {
				return reflect.Value{}, fmt.Errorf("needs a %s, not %q", t, s)
			}
			value = n
		}
	}
	if n, ok := toNumber(value); ok {
		i, f := n.int(), n.float()
		switch t.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			return reflect.ValueOf(i).Convert(t), nil
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			return reflect.ValueOf(uint64(i)).Convert(t), nil
		case reflect.Float32, reflect.Float64:
			return reflect.ValueOf(f).Convert(t), nil
		}
	}
	if t.Kind() == reflect.String {
		return reflect.ValueOf(display(value)).Convert(t), nil
	}
	if t.Kind() == reflect.Slice && v.Kind() == reflect.Slice {
		out := reflect.MakeSlice(t, v.Len(), v.Len())
		for i := range v.Len() {
			item, err := convert(v.Index(i).Interface(), t.Elem())
			if err != nil {
				return reflect.Value{}, err
			}
			out.Index(i).Set(item)
		}

		return out, nil
	}
	if v.Type().ConvertibleTo(t) && v.Kind() == t.Kind() {
		return v.Convert(t), nil
	}

	return reflect.Value{}, fmt.Errorf("needs a %s, not a %T", t, value)
}

// callValue calls fn with args, giving it ctx first when it takes a
// context.Context that args don't, and returns its result and error.
func callValue(ctx context.Context, fn reflect.Value, args []any) (any, error) {
	t := fn.Type()
	var in []reflect.Value
	if t.NumIn() > 0 && t.In(0) == contextType && (len(args) == 0 || !isContext(args[0])) {
		in = append(in, reflect.ValueOf(ctx))
	}
	for _, arg := range args {
		i := len(in)
		var target reflect.Type
		switch {
		case t.IsVariadic() && i >= t.NumIn()-1:
			target = t.In(t.NumIn() - 1).Elem()
		case i < t.NumIn():
			target = t.In(i)
		default:
			return nil, fmt.Errorf("takes %d arguments, not %d", t.NumIn(), len(args))
		}
		v, err := convert(arg, target)
		if err != nil {
			return nil, fmt.Errorf("argument %d %v", i+1, err)
		}
		in = append(in, v)
	}
	minimum := t.NumIn()
	if t.IsVariadic() {
		minimum--
	}
	if len(in) < minimum {
		return nil, fmt.Errorf("takes %d arguments, not %d", minimum, len(args))
	}
	out := fn.Call(in)
	switch len(out) {
	case 0:
		return nil, nil
	case 1:
		if t.Out(0) == reflect.TypeFor[error]() {
			err, _ := out[0].Interface().(error)

			return nil, err
		}

		return out[0].Interface(), nil
	default:
		err, _ := out[len(out)-1].Interface().(error)

		return out[0].Interface(), err
	}
}

func isContext(value any) bool {
	_, ok := value.(context.Context)

	return ok
}

// method calls obj's method name.
func method(ctx context.Context, obj any, name string, args []any) (any, error) {
	if bladeval.IsNil(obj) {
		return nil, fmt.Errorf("can't call %s on nil", name)
	}
	v := reflect.ValueOf(obj)
	m := v.MethodByName(name)
	if !m.IsValid() && v.Kind() != reflect.Pointer {
		p := reflect.New(v.Type())
		p.Elem().Set(v)
		m = p.MethodByName(name)
	}
	if !m.IsValid() {
		return nil, fmt.Errorf("%T has no method %s", obj, name)
	}
	result, err := callValue(ctx, m, args)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}

	return result, nil
}

// toMap returns the fields of a struct, or the entries of a map or Blade
// array, by name.
func toMap(value any) (map[string]any, error) {
	m := map[string]any{}
	if bladeval.IsNil(value) {
		return m, nil
	}
	v := reflect.ValueOf(value)
	for v.Kind() == reflect.Pointer {
		v = v.Elem()
	}
	if v.Kind() == reflect.Struct {
		for _, f := range reflect.VisibleFields(v.Type()) {
			if f.IsExported() && !f.Anonymous {
				m[f.Name] = v.FieldByIndex(f.Index).Interface()
			}
		}

		return m, nil
	}

	return bladeval.StringMap(value)
}

func toJSON(value any) (string, error) {
	if a, ok := value.(*bladeval.Array); ok {
		if slices.ContainsFunc(a.Keys(), func(k any) bool { return !bladeval.IsPositional(k) }) {
			value = a.Map()
		} else {
			value = a.Values()
		}
	}
	encoded, err := json.Marshal(value)

	return string(encoded), err
}

// styles returns the declarations of a list, or of a map or Blade array
// whose keys are declarations that apply when their values are true.
func styles(value any) (string, error) {
	pairs, err := bladeval.Pairs(value)
	if err != nil {
		return "", err
	}
	var list []string
	for _, p := range pairs {
		declaration := display(p.Value)
		if !bladeval.IsPositional(p.Key) {
			if !bladeval.Truthy(p.Value) {
				continue
			}
			declaration = bladeval.KeyString(p.Key)
		}
		list = append(list, strings.TrimSuffix(strings.TrimSpace(declaration), ";")+";")
	}

	return strings.Join(list, " "), nil
}
