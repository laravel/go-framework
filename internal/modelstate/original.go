package modelstate

import (
	"bytes"
	"database/sql"
	"database/sql/driver"
	"encoding"
	"reflect"
	"strconv"
	"unsafe"
)

// SnapshotLayout describes the flat struct that holds a model type's original
// column values, built once per scanned struct type by package db.
type SnapshotLayout struct {
	typ      reflect.Type
	columns  []string
	byColumn map[string]int
	offsets  []uintptr
	mutable  []bool
	types    []reflect.Type
	allMask  uint64
}

// NewSnapshotLayout builds the snapshot layout for columns and their Go field
// types.
func NewSnapshotLayout(columns []string, types []reflect.Type) *SnapshotLayout {
	fields := make([]reflect.StructField, len(columns))
	byColumn := make(map[string]int, len(columns))
	mutable := make([]bool, len(columns))
	for i, column := range columns {
		fields[i] = reflect.StructField{
			Name: "F" + strconv.Itoa(i),
			Type: types[i],
		}
		byColumn[column] = i
		mutable[i] = IsMutable(types[i])
	}

	typ := reflect.StructOf(fields)
	offsets := make([]uintptr, len(columns))
	for i := range columns {
		offsets[i] = typ.Field(i).Offset
	}

	var allMask uint64
	if len(columns) == 64 {
		allMask = ^uint64(0)
	} else if len(columns) < 64 {
		allMask = (uint64(1) << len(columns)) - 1
	}

	return &SnapshotLayout{
		typ:      typ,
		columns:  columns,
		byColumn: byColumn,
		offsets:  offsets,
		mutable:  mutable,
		types:    types,
		allMask:  allMask,
	}
}

// Offset returns the byte offset of column i within the layout's struct.
func (l *SnapshotLayout) Offset(i int) uintptr {
	return l.offsets[i]
}

// Mutable reports whether column i may hold a pointer, slice, map, or
// interface that needs cloning when snapshotting.
func (l *SnapshotLayout) Mutable(i int) bool {
	return l.mutable[i]
}

// Original is an immutable snapshot of the column values last read from the
// database for one model instance.
type Original struct {
	layout      *SnapshotLayout
	data        unsafe.Pointer
	loaded      uint64
	loadedExtra []bool
}

// NewOriginal allocates a new snapshot for l. When merge is true and prev is
// non-nil, loaded columns from prev are copied into the new snapshot so a
// partial rescan (such as Update returning only written columns) preserves the
// original values of untouched columns.
func (l *SnapshotLayout) NewOriginal(prev *Original, merge bool) (*Original, unsafe.Pointer) {
	data := reflect.New(l.typ).UnsafePointer()
	orig := &Original{layout: l, data: data}
	if len(l.columns) > 64 {
		orig.loadedExtra = make([]bool, len(l.columns))
	}

	if merge && prev != nil {
		if prev.layout == l {
			reflect.NewAt(l.typ, data).Elem().Set(reflect.NewAt(l.typ, prev.data).Elem())
			orig.loaded = prev.loaded
			if prev.loadedExtra != nil {
				copy(orig.loadedExtra, prev.loadedExtra)
			}
		} else {
			for i, col := range l.columns {
				if pv, ok := prev.Column(col); ok && pv.Type().AssignableTo(l.types[i]) {
					reflect.NewAt(l.types[i], unsafe.Add(data, l.offsets[i])).Elem().Set(pv)
					orig.Mark(i)
				}
			}
		}
	}

	return orig, data
}

// Mark marks column index i as loaded in this snapshot.
func (o *Original) Mark(i int) {
	if o.loadedExtra != nil {
		o.loadedExtra[i] = true
		return
	}
	o.loaded |= uint64(1) << uint(i)
}

// MarkAll marks every column of this snapshot's layout as loaded.
func (o *Original) MarkAll() {
	if o.loadedExtra != nil {
		for i := range o.loadedExtra {
			o.loadedExtra[i] = true
		}
		return
	}
	o.loaded = o.layout.allMask
}

func (o *Original) has(i int) bool {
	if o.loadedExtra != nil {
		return o.loadedExtra[i]
	}

	return o.loaded&(uint64(1)<<uint(i)) != 0
}

// Loaded reports whether column was recorded in this snapshot.
func (o *Original) Loaded(column string) bool {
	if o == nil {
		return false
	}
	i, ok := o.layout.byColumn[column]

	return ok && o.has(i)
}

// AllLoaded reports whether every column in columns was recorded in this
// snapshot.
func (o *Original) AllLoaded(columns []string) bool {
	if o == nil {
		return false
	}
	for _, column := range columns {
		if !o.Loaded(column) {
			return false
		}
	}

	return true
}

// Column returns the recorded value of column and whether it was loaded.
func (o *Original) Column(column string) (reflect.Value, bool) {
	if o == nil {
		return reflect.Value{}, false
	}
	i, ok := o.layout.byColumn[column]
	if !ok || !o.has(i) {
		return reflect.Value{}, false
	}

	return reflect.NewAt(o.layout.types[i], unsafe.Add(o.data, o.layout.offsets[i])).Elem(), true
}

// IsMutable reports whether a value of type t can contain a mutable pointer,
// slice, map, or interface.
func IsMutable(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Interface:
		return true
	case reflect.Array:
		return IsMutable(t.Elem())
	case reflect.Struct:
		// time.Time and netip.Addr hold internal pointers that nothing mutates.
		if path := t.PkgPath(); path == "time" || path == "unique" {
			return false
		}
		for i := range t.NumField() {
			if IsMutable(t.Field(i).Type) {
				return true
			}
		}
	}

	return false
}

type cloneRef struct {
	typ reflect.Type
	ptr uintptr
}

// CloneValue returns a deep copy of v for mutable types (pointers, slices,
// maps, interfaces, and structs containing them), preserving unexported struct
// fields such as crypt.Encrypted's key flag.
func CloneValue(v reflect.Value) reflect.Value {
	if !v.IsValid() || !IsMutable(v.Type()) {
		return v
	}

	return cloneValue(v, 0, nil)
}

func cloneValue(v reflect.Value, depth int, seen map[cloneRef]reflect.Value) reflect.Value {
	t := v.Type()
	if !IsMutable(t) {
		return v
	}

	switch t.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return reflect.Zero(t)
		}
		if depth > 8 {
			if seen == nil {
				seen = map[cloneRef]reflect.Value{}
			}
			key := cloneRef{typ: t, ptr: v.Pointer()}
			if existing, ok := seen[key]; ok {
				return existing
			}
			cp := reflect.New(t.Elem())
			seen[key] = cp
			cp.Elem().Set(cloneValue(v.Elem(), depth+1, seen))
			return cp
		}
		cp := reflect.New(t.Elem())
		if !IsMutable(t.Elem()) {
			cp.Elem().Set(v.Elem())
		} else {
			cp.Elem().Set(cloneValue(v.Elem(), depth+1, seen))
		}
		return cp

	case reflect.Slice:
		if v.IsNil() {
			return reflect.Zero(t)
		}
		n := v.Len()
		if n == 0 {
			return reflect.MakeSlice(t, 0, 0)
		}
		if depth > 8 {
			if seen == nil {
				seen = map[cloneRef]reflect.Value{}
			}
			key := cloneRef{typ: t, ptr: v.Pointer()}
			if existing, ok := seen[key]; ok {
				return existing
			}
			cp := reflect.MakeSlice(t, n, n)
			seen[key] = cp
			for i := range n {
				cp.Index(i).Set(cloneValue(v.Index(i), depth+1, seen))
			}
			return cp
		}
		cp := reflect.MakeSlice(t, n, n)
		if !IsMutable(t.Elem()) {
			reflect.Copy(cp, v)
		} else {
			for i := range n {
				cp.Index(i).Set(cloneValue(v.Index(i), depth+1, seen))
			}
		}
		return cp

	case reflect.Map:
		if v.IsNil() {
			return reflect.Zero(t)
		}
		if depth > 8 {
			if seen == nil {
				seen = map[cloneRef]reflect.Value{}
			}
			key := cloneRef{typ: t, ptr: v.Pointer()}
			if existing, ok := seen[key]; ok {
				return existing
			}
			cp := reflect.MakeMapWithSize(t, v.Len())
			seen[key] = cp
			iter := v.MapRange()
			for iter.Next() {
				cp.SetMapIndex(cloneValue(iter.Key(), depth+1, seen), cloneValue(iter.Value(), depth+1, seen))
			}
			return cp
		}
		cp := reflect.MakeMapWithSize(t, v.Len())
		keyMut := IsMutable(t.Key())
		valMut := IsMutable(t.Elem())
		iter := v.MapRange()
		for iter.Next() {
			k := iter.Key()
			if keyMut {
				k = cloneValue(k, depth+1, seen)
			}
			val := iter.Value()
			if valMut {
				val = cloneValue(val, depth+1, seen)
			}
			cp.SetMapIndex(k, val)
		}
		return cp

	case reflect.Interface:
		if v.IsNil() {
			return reflect.Zero(t)
		}
		elem := v.Elem()
		if !IsMutable(elem.Type()) {
			return v
		}
		return cloneValue(elem, depth+1, seen)

	case reflect.Array:
		cp := reflect.New(t).Elem()
		for i := range v.Len() {
			cp.Index(i).Set(cloneValue(v.Index(i), depth+1, seen))
		}
		return cp

	case reflect.Struct:
		if hasUnexportedMutable(t) {
			if cp, ok := cloneViaInterfaces(v); ok {
				return cp
			}
		}
		cp := reflect.New(t).Elem()
		cp.Set(v)
		for i := range t.NumField() {
			sf := t.Field(i)
			if sf.IsExported() && IsMutable(sf.Type) {
				cp.Field(i).Set(cloneValue(v.Field(i), depth+1, seen))
			}
		}
		return cp
	}

	return v
}

func hasUnexportedMutable(t reflect.Type) bool {
	for i := range t.NumField() {
		sf := t.Field(i)
		if !sf.IsExported() && IsMutable(sf.Type) {
			return true
		}
	}

	return false
}

// cloneViaInterfaces deep-copies a struct that has unexported mutable fields
// (such as big.Int, decimal.Decimal, url.URL, or custom Scanner/Valuer types)
// by round-tripping through driver.Valuer/sql.Scanner, TextMarshaler/Unmarshaler,
// or BinaryMarshaler/Unmarshaler.
func cloneViaInterfaces(v reflect.Value) (reflect.Value, bool) {
	t := v.Type()
	ptrType := reflect.PointerTo(t)
	tmp := reflect.New(t)
	tmp.Elem().Set(v)

	if ptrType.Implements(reflect.TypeFor[sql.Scanner]()) {
		if valuer, ok := tmp.Interface().(driver.Valuer); ok {
			if dv, err := valuer.Value(); err == nil {
				if b, isBytes := dv.([]byte); isBytes {
					dv = bytes.Clone(b)
				}
				cp := reflect.New(t)
				if err := cp.Interface().(sql.Scanner).Scan(dv); err == nil {
					return cp.Elem(), true
				}
			}
		}
	}

	if ptrType.Implements(reflect.TypeFor[encoding.TextUnmarshaler]()) {
		if marshaler, ok := tmp.Interface().(encoding.TextMarshaler); ok {
			if text, err := marshaler.MarshalText(); err == nil {
				cp := reflect.New(t)
				if err := cp.Interface().(encoding.TextUnmarshaler).UnmarshalText(bytes.Clone(text)); err == nil {
					return cp.Elem(), true
				}
			}
		}
	}

	if ptrType.Implements(reflect.TypeFor[encoding.BinaryUnmarshaler]()) {
		if marshaler, ok := tmp.Interface().(encoding.BinaryMarshaler); ok {
			if data, err := marshaler.MarshalBinary(); err == nil {
				cp := reflect.New(t)
				if err := cp.Interface().(encoding.BinaryUnmarshaler).UnmarshalBinary(bytes.Clone(data)); err == nil {
					return cp.Elem(), true
				}
			}
		}
	}

	return reflect.Value{}, false
}
