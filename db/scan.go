package db

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
	"unsafe"

	"go.laravel.com/internal/modelstate"
	"go.laravel.com/str"
)

// Field maps an exported struct field to its database column name and
// reflection index path.
type Field struct {
	// Column is the database column name for this field.
	Column string
	// Index is the field index path passed to [reflect.Value.FieldByIndex].
	Index []int
}

// Fields returns the database column mappings for struct type t. Each exported
// field maps to the snake-case form of its name (for example, PublishedAt maps
// to published_at) unless a db struct tag specifies another name such as
// `db:"email_address"`. Fields tagged `db:"-"` and fields with a model tag are
// skipped. Anonymous embedded structs and pointers to structs contribute their
// fields. A field shadows embedded fields with the same column at a greater
// embedding depth; if two fields map to the same column at the same depth, the
// first wins.
//
// A struct field tagged `db:",embed"` flattens its fields into prefixed columns
// using the outer column name followed by an underscore. For example, a Total
// Money field maps to total_amount and total_currency, and `db:"price,embed"`
// maps to price_amount and price_currency. Fields panics if `db:",embed"` is
// applied to a non-struct field or a [time.Time].
//
// The mappings are computed once per type and shared, so callers must not
// modify them.
func Fields(t reflect.Type) []Field {
	if fields, ok := typeFields.Load(t); ok {
		return fields.([]Field)
	}
	fields, _ := typeFields.LoadOrStore(t, slices.Clip(fieldsOf(t)))

	return fields.([]Field)
}

// typeFields caches [Fields] by struct type.
var typeFields sync.Map

type rankedField struct {
	Field
	depth int
}

// fieldsOf computes the column mappings that [Fields] returns.
func fieldsOf(t reflect.Type) []Field {
	ranked := collectFields(t, 0)
	kept := make([]Field, 0, len(ranked))
	depths := make([]int, 0, len(ranked))
	at := make(map[string]int, len(ranked))
	for _, rf := range ranked {
		if i, ok := at[rf.Column]; ok {
			if rf.depth < depths[i] {
				kept[i] = rf.Field
				depths[i] = rf.depth
			}
			continue
		}
		at[rf.Column] = len(kept)
		kept = append(kept, rf.Field)
		depths = append(depths, rf.depth)
	}

	return kept
}

func collectFields(t reflect.Type, depth int) []rankedField {
	var out []rankedField
	for i := range t.NumField() {
		f := t.Field(i)
		tag, options, _ := strings.Cut(f.Tag.Get("db"), ",")
		if _, relationship := f.Tag.Lookup("model"); tag == "-" || relationship {
			continue
		}
		if embedded := f.Type; f.Anonymous && tag == "" {
			if embedded.Kind() == reflect.Pointer {
				embedded = embedded.Elem()
			}
			// Reflection can't allocate an unexported embedded pointer.
			allocatable := f.IsExported() || f.Type.Kind() != reflect.Pointer
			if embedded.Kind() == reflect.Struct && embedded != timeType && allocatable {
				for _, inner := range collectFields(embedded, depth+1) {
					out = append(out, rankedField{
						Field: Field{Column: inner.Column, Index: append([]int{i}, inner.Index...)},
						depth: inner.depth,
					})
				}
				continue
			}
		}
		if !f.IsExported() {
			continue
		}

		column := tag
		if column == "" {
			column = ColumnName(f.Name)
		}
		if slices.Contains(strings.Split(options, ","), "embed") {
			if f.Type.Kind() != reflect.Struct || f.Type == timeType {
				panic(fmt.Sprintf("db: %s.%s is tagged db:\",embed\", so it's a struct whose fields are columns, but it's a %s", t.Name(), f.Name, f.Type))
			}
			for _, inner := range Fields(f.Type) {
				out = append(out, rankedField{
					Field: Field{Column: column + "_" + inner.Column, Index: append([]int{i}, inner.Index...)},
					depth: depth,
				})
			}
			continue
		}
		out = append(out, rankedField{
			Field: Field{Column: column, Index: []int{i}},
			depth: depth,
		})
	}

	return out
}

// ColumnName converts a Go struct field name to its snake-case database column
// name, turning UserID into user_id and PublishedAt into published_at.
func ColumnName(name string) string {
	return str.Snake(name)
}

// A source is where scanned rows come from: the table a query read, and
// whether it read every column, in which case each field of a struct must
// have one.
type source struct {
	table       string
	everyColumn bool
	// keys records the page keys that the rows hold, or is nil.
	keys *pageKeys
}

// scanAll scans every row into dst, a pointer to a slice.
func scanAll(rows *rows, dst any, from source) error {
	defer rows.Close()

	return scanSet(rows, dst, from)
}

type fieldTargetKind uint8

const (
	targetPlain fieldTargetKind = iota
	targetTime
	targetTimePtr
	targetTextual
	targetEncrypted
)

type directScanKind uint8

const (
	directOther directScanKind = iota
	directInt64
	directInt
	directInt32
	directInt16
	directInt8
	directUint64
	directUint
	directUint32
	directUint16
	directUint8
	directString
	directBool
	directFloat64
	directFloat32
	directBytes
	directPtrInt64
	directPtrInt
	directPtrString
	directPtrBool
	directPtrFloat64
)

var (
	int64Type      = reflect.TypeFor[int64]()
	intType        = reflect.TypeFor[int]()
	int32Type      = reflect.TypeFor[int32]()
	int16Type      = reflect.TypeFor[int16]()
	int8Type       = reflect.TypeFor[int8]()
	uint64Type     = reflect.TypeFor[uint64]()
	uintType       = reflect.TypeFor[uint]()
	uint32Type     = reflect.TypeFor[uint32]()
	uint16Type     = reflect.TypeFor[uint16]()
	uint8Type      = reflect.TypeFor[uint8]()
	stringType     = reflect.TypeFor[string]()
	boolType       = reflect.TypeFor[bool]()
	float64Type    = reflect.TypeFor[float64]()
	float32Type    = reflect.TypeFor[float32]()
	timePtrType    = reflect.TypeFor[*time.Time]()
	ptrInt64Type   = reflect.TypeFor[*int64]()
	ptrIntType     = reflect.TypeFor[*int]()
	ptrStringType  = reflect.TypeFor[*string]()
	ptrBoolType    = reflect.TypeFor[*bool]()
	ptrFloat64Type = reflect.TypeFor[*float64]()
)

type fieldSpec struct {
	column     string
	index      []int
	offset     uintptr
	direct     bool
	fieldType  reflect.Type
	directKind directScanKind
	targetKind fieldTargetKind
}

type structScanMeta struct {
	scansWhole      bool
	model           []int
	idSpec          int
	fields          []Field
	specs           []fieldSpec
	byColumn        map[string]int
	allColSpec      []int // [0, 1, ..., len(fields)-1]
	allTimeCount    int
	allTimePtrCount int
	allTimeColIdx   []int
	allTimePtrIdx   []int
	snapshot        *modelstate.SnapshotLayout
}

var scanMetaCache sync.Map // reflect.Type -> *structScanMeta

func scanMetaFor(t reflect.Type) *structScanMeta {
	if cached, ok := scanMetaCache.Load(t); ok {
		return cached.(*structScanMeta)
	}
	m := buildScanMeta(t)
	actual, _ := scanMetaCache.LoadOrStore(t, m)

	return actual.(*structScanMeta)
}

func buildScanMeta(t reflect.Type) *structScanMeta {
	if scansWhole(t) {
		return &structScanMeta{scansWhole: true}
	}
	fields := Fields(t)
	specs := make([]fieldSpec, len(fields))
	byColumn := make(map[string]int, len(fields))
	allColSpec := make([]int, len(fields))
	timeCount := 0
	timePtrCount := 0
	for i, f := range fields {
		off, direct, fType := fieldLayout(t, f.Index)
		tk := classifyTarget(fType)
		specs[i] = fieldSpec{
			column:     f.Column,
			index:      f.Index,
			offset:     off,
			direct:     direct,
			fieldType:  fType,
			directKind: classifyDirect(fType),
			targetKind: tk,
		}
		byColumn[f.Column] = i
		allColSpec[i] = i
		if direct {
			switch tk {
			case targetTime:
				timeCount++
			case targetTimePtr:
				timePtrCount++
			}
		}
	}

	idSpec := -1
	if idField, hasID := t.FieldByName("ID"); hasID {
		for i, sp := range specs {
			if slices.Equal(sp.index, idField.Index) {
				idSpec = i
				break
			}
		}
	}

	m := &structScanMeta{
		model:           modelstate.Index(t),
		idSpec:          idSpec,
		fields:          fields,
		specs:           specs,
		byColumn:        byColumn,
		allColSpec:      allColSpec,
		allTimeCount:    timeCount,
		allTimePtrCount: timePtrCount,
	}
	if m.model != nil {
		cols := make([]string, len(specs))
		types := make([]reflect.Type, len(specs))
		for i, sp := range specs {
			cols[i] = sp.column
			types[i] = sp.fieldType
		}
		m.snapshot = modelstate.NewSnapshotLayout(cols, types)
	}
	if timeCount > 0 {
		m.allTimeColIdx = slotIndex(specs, allColSpec, targetTime)
	}
	if timePtrCount > 0 {
		m.allTimePtrIdx = slotIndex(specs, allColSpec, targetTimePtr)
	}

	return m
}

func fieldLayout(t reflect.Type, index []int) (uintptr, bool, reflect.Type) {
	var off uintptr
	cur := t
	direct := true
	for i, x := range index {
		if i > 0 && cur.Kind() == reflect.Pointer {
			direct = false
			cur = cur.Elem()
		}
		sf := cur.Field(x)
		if direct {
			off += sf.Offset
		}
		cur = sf.Type
	}

	return off, direct, cur
}

func classifyTarget(t reflect.Type) fieldTargetKind {
	if t == timeType {
		return targetTime
	}
	if t == timePtrType {
		return targetTimePtr
	}
	elem := t
	if elem.Kind() == reflect.Pointer {
		elem = elem.Elem()
	}
	switch {
	case textual(elem):
		return targetTextual
	case reflect.PointerTo(elem).Implements(encryptedColumnType):
		return targetEncrypted
	}

	return targetPlain
}

func classifyDirect(t reflect.Type) directScanKind {
	switch t {
	case int64Type:
		return directInt64
	case intType:
		return directInt
	case int32Type:
		return directInt32
	case int16Type:
		return directInt16
	case int8Type:
		return directInt8
	case uint64Type:
		return directUint64
	case uintType:
		return directUint
	case uint32Type:
		return directUint32
	case uint16Type:
		return directUint16
	case uint8Type:
		return directUint8
	case stringType:
		return directString
	case boolType:
		return directBool
	case float64Type:
		return directFloat64
	case float32Type:
		return directFloat32
	case bytesType:
		return directBytes
	case ptrInt64Type:
		return directPtrInt64
	case ptrIntType:
		return directPtrInt
	case ptrStringType:
		return directPtrString
	case ptrBoolType:
		return directPtrBool
	case ptrFloat64Type:
		return directPtrFloat64
	default:
		return directOther
	}
}

type scanPlan struct {
	meta            *structScanMeta
	colSpec         []int // -1 for unmatched columns
	allColumns      bool
	timeSlots       []sqliteTimeScanner
	timePtrSlots    []sqliteTimePtrScanner
	timeColIndex    []int // column index -> index into timeSlots (-1 if none)
	timePtrColIndex []int // column index -> index into timePtrSlots (-1 if none)
	inlineTime      [4]sqliteTimeScanner
	inlineTimePtr   [4]sqliteTimePtrScanner
}

func resolvePlanInto(plan *scanPlan, t reflect.Type, dialect Dialect, columns []string, from source) (bool, error) {
	meta := scanMetaFor(t)
	if meta.scansWhole {
		return false, nil
	}

	// Fast path: result columns match struct fields in exact order (covers
	// nearly all model queries, table selects, and returning clauses).
	if len(columns) == len(meta.fields) {
		exact := true
		for i, col := range columns {
			if col != meta.fields[i].Column {
				exact = false
				break
			}
		}
		if exact {
			plan.meta = meta
			plan.colSpec = meta.allColSpec
			plan.allColumns = true
			if dialect == SQLite {
				if meta.allTimeCount > 0 {
					plan.timeColIndex = meta.allTimeColIdx
					plan.timeSlots = slots(plan.inlineTime[:], meta.allTimeCount)
				}
				if meta.allTimePtrCount > 0 {
					plan.timePtrColIndex = meta.allTimePtrIdx
					plan.timePtrSlots = slots(plan.inlineTimePtr[:], meta.allTimePtrCount)
				}
			}
			return true, nil
		}
	}

	colSpec := make([]int, len(columns))
	var seenMask uint64
	var seenSlice []bool
	if from.everyColumn && len(meta.specs) > 64 {
		seenSlice = make([]bool, len(meta.specs))
	}

	timeCount := 0
	timePtrCount := 0
	for i, col := range columns {
		idx, ok := meta.byColumn[col]
		if !ok {
			colSpec[i] = -1
			continue
		}
		colSpec[i] = idx
		if from.everyColumn {
			if seenSlice != nil {
				seenSlice[idx] = true
			} else {
				seenMask |= 1 << uint(idx)
			}
		}
		if dialect == SQLite && meta.specs[idx].direct {
			switch meta.specs[idx].targetKind {
			case targetTime:
				timeCount++
			case targetTimePtr:
				timePtrCount++
			}
		}
	}

	if from.everyColumn {
		var missing []string
		for i, f := range meta.fields {
			present := false
			if seenSlice != nil {
				present = seenSlice[i]
			} else {
				present = (seenMask & (1 << uint(i))) != 0
			}
			if !present {
				missing = append(missing, fmt.Sprintf("%s for %s.%s", f.Column, t.Name(), t.FieldByIndex(f.Index).Name))
			}
		}
		if len(missing) > 0 {
			return false, fmt.Errorf("db: %s has no column %s: name the column in a db tag, such as db:\"column_name\", or tag a field that isn't a column db:\"-\"", from.table, strings.Join(missing, ", "))
		}
	}

	plan.meta = meta
	plan.colSpec = colSpec
	if timeCount > 0 {
		plan.timeSlots = slots(plan.inlineTime[:], timeCount)
		plan.timeColIndex = slotIndex(meta.specs, colSpec, targetTime)
	}
	if timePtrCount > 0 {
		plan.timePtrSlots = slots(plan.inlineTimePtr[:], timePtrCount)
		plan.timePtrColIndex = slotIndex(meta.specs, colSpec, targetTimePtr)
	}

	return true, nil
}

// slotIndex returns, for each column, the slot of the field of kind that it
// scans into, numbering only the directly addressed fields of kind, or -1.
func slotIndex(specs []fieldSpec, colSpec []int, kind fieldTargetKind) []int {
	index := make([]int, len(colSpec))
	slot := 0
	for i, idx := range colSpec {
		if idx >= 0 && specs[idx].direct && specs[idx].targetKind == kind {
			index[i] = slot
			slot++
		} else {
			index[i] = -1
		}
	}

	return index
}

// slots returns n scanners, from inline when it holds enough.
func slots[T any](inline []T, n int) []T {
	if n <= len(inline) {
		return inline[:n]
	}

	return make([]T, n)
}

func (p *scanPlan) fillTargets(d *DB, dests []any, elem reflect.Value, discard *any) {
	base := unsafe.Pointer(elem.UnsafeAddr())
	specs := p.meta.specs
	isSQLite := d.dialect == SQLite
	for i, specIdx := range p.colSpec {
		if specIdx < 0 {
			dests[i] = discard
			continue
		}
		sp := &specs[specIdx]
		if !sp.direct {
			dests[i] = d.target(field(elem, sp.index))
			continue
		}
		addr := unsafe.Add(base, sp.offset)
		switch sp.targetKind {
		case targetPlain:
			switch sp.directKind {
			case directInt64:
				dests[i] = (*int64)(addr)
			case directString:
				dests[i] = (*string)(addr)
			case directBool:
				dests[i] = (*bool)(addr)
			case directInt:
				dests[i] = (*int)(addr)
			case directFloat64:
				dests[i] = (*float64)(addr)
			case directInt32:
				dests[i] = (*int32)(addr)
			case directUint64:
				dests[i] = (*uint64)(addr)
			case directBytes:
				dests[i] = (*[]byte)(addr)
			case directPtrInt64:
				dests[i] = (**int64)(addr)
			case directPtrString:
				dests[i] = (**string)(addr)
			case directPtrBool:
				dests[i] = (**bool)(addr)
			case directPtrInt:
				dests[i] = (**int)(addr)
			case directPtrFloat64:
				dests[i] = (**float64)(addr)
			case directInt16:
				dests[i] = (*int16)(addr)
			case directInt8:
				dests[i] = (*int8)(addr)
			case directUint:
				dests[i] = (*uint)(addr)
			case directUint32:
				dests[i] = (*uint32)(addr)
			case directUint16:
				dests[i] = (*uint16)(addr)
			case directUint8:
				dests[i] = (*uint8)(addr)
			case directFloat32:
				dests[i] = (*float32)(addr)
			default:
				dests[i] = reflect.NewAt(sp.fieldType, addr).Interface()
			}
		case targetTime:
			if isSQLite {
				s := &p.timeSlots[p.timeColIndex[i]]
				s.dst = (*time.Time)(addr)
				dests[i] = s
			} else {
				dests[i] = (*time.Time)(addr)
			}
		case targetTimePtr:
			if isSQLite {
				s := &p.timePtrSlots[p.timePtrColIndex[i]]
				s.dst = (**time.Time)(addr)
				dests[i] = s
			} else {
				dests[i] = (**time.Time)(addr)
			}
		case targetTextual:
			dests[i] = fieldScanner{reflect.NewAt(sp.fieldType, addr).Elem(), readText}
		case targetEncrypted:
			dests[i] = fieldScanner{reflect.NewAt(sp.fieldType, addr).Elem(), d.readEncrypted}
		}
	}
}

// checkSlicePointer returns the slice that dst points to, or panics when dst
// is not a non-nil pointer to a slice.
func checkSlicePointer(dst any) reflect.Value {
	slice := reflect.ValueOf(dst)
	if slice.Kind() != reflect.Pointer || slice.Type().Elem().Kind() != reflect.Slice {
		panic(fmt.Sprintf("db: scanning rows needs a pointer to a slice, but it was given %T", dst))
	}
	if slice.IsNil() {
		panic(fmt.Sprintf("db: scanning rows needs a non-nil pointer to a slice, but it was given a nil %T", dst))
	}

	return slice.Elem()
}

// checkRowPointer returns the value that dst points to, or panics when dst is
// not a non-nil pointer.
func checkRowPointer(dst any, what string) reflect.Value {
	ptr := reflect.ValueOf(dst)
	if ptr.Kind() != reflect.Pointer {
		panic(fmt.Sprintf("db: %s needs a pointer, but it was given %T", what, dst))
	}
	if ptr.IsNil() {
		panic(fmt.Sprintf("db: %s needs a non-nil pointer, but it was given a nil %T", what, dst))
	}

	return ptr.Elem()
}

// scanSet scans every row of the current result set into dst, a pointer to
// a slice, and leaves rows open for the next set.
func scanSet(rows *rows, dst any, from source) error {
	slice := checkSlicePointer(dst)
	reused := slice.Cap()
	slice.SetLen(0)

	columns, err := rows.Columns()
	if err != nil {
		return err
	}
	keys, columns, err := scanKeys(rows, columns, from.keys)
	if err != nil {
		return err
	}
	elemType := slice.Type().Elem()
	var planBuf scanPlan
	hasPlan, err := resolvePlanInto(&planBuf, elemType, rows.db.dialect, columns, from)
	if err != nil {
		return err
	}
	var plan *scanPlan
	var dests []any
	var discard any
	if hasPlan {
		plan = &planBuf
		dests = make([]any, len(columns))
	}
	for rows.Next() {
		n := slice.Len()
		if n == slice.Cap() {
			grow := max(n, 8)
			slice.Grow(grow)
		}
		slice.SetLen(n + 1)
		elem := slice.Index(n)
		if n < reused {
			elem.SetZero()
		}
		if err := scanRowPlan(rows, plan, dests, &discard, elem, keys); err != nil {
			slice.SetLen(n)
			return err
		}
	}

	return rows.Err()
}

// scanOne scans the first row into dst, a pointer.
func scanOne(rows *rows, dst any, from source) error {
	defer rows.Close()

	elem := checkRowPointer(dst, "scanning a row")
	columns, err := rows.Columns()
	if err != nil {
		return err
	}
	var planBuf scanPlan
	hasPlan, err := resolvePlanInto(&planBuf, elem.Type(), rows.db.dialect, columns, from)
	if err != nil {
		return err
	}
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return err
		}
		return &NotFoundError{Table: from.table}
	}

	var plan *scanPlan
	var dests []any
	var discard any
	if hasPlan {
		plan = &planBuf
		dests = make([]any, len(columns))
	}

	if hasPlan && plan.meta.model != nil {
		scannedID := plan.meta.idSpec >= 0 && (plan.allColumns || slices.Contains(plan.colSpec, plan.meta.idSpec))
		return modelstate.ScanInto(elem, plan.meta.model, rows.db.pool, scannedID, func() error {
			return scanRow(rows, plan, dests, &discard, elem, nil)
		}, func(m *modelstate.Model, merge, replaced bool) {
			if replaced && !plan.allColumns {
				plan.zeroUnscanned(elem)
			}
			plan.recordOriginal(m, elem, merge)
		})
	}

	return scanRowPlan(rows, plan, dests, &discard, elem, nil)
}

// scansWhole reports whether t scans as a single column value rather than a
// struct whose fields map to columns.
func scansWhole(t reflect.Type) bool {
	return t.Kind() != reflect.Struct || t == timeType || textual(t) || reflect.PointerTo(t).Implements(scannerType) || reflect.PointerTo(t).Implements(encryptedColumnType)
}

func scanRowPlan(rows *rows, plan *scanPlan, dests []any, discard *any, elem reflect.Value, keys *keyScan) error {
	if err := scanRow(rows, plan, dests, discard, elem, keys); err != nil {
		return err
	}
	if plan != nil && plan.meta.model != nil {
		m := field(elem, plan.meta.model).Addr().Interface().(*modelstate.Model)
		modelstate.ReadFrom(m, rows.db.pool)
		plan.recordOriginal(m, elem, false)
	}

	return nil
}

func (p *scanPlan) zeroUnscanned(elem reflect.Value) {
	specs := p.meta.specs
	scanned := make([]bool, len(specs))
	for _, specIdx := range p.colSpec {
		if specIdx >= 0 {
			scanned[specIdx] = true
		}
	}
	for i := range specs {
		if !scanned[i] {
			if f, err := elem.FieldByIndexErr(specs[i].index); err == nil {
				f.SetZero()
			}
		}
	}
}

func (p *scanPlan) recordOriginal(m *modelstate.Model, elem reflect.Value, merge bool) {
	layout := p.meta.snapshot
	orig, data := layout.NewOriginal(modelstate.OriginalOf(m), merge)
	base := unsafe.Pointer(elem.UnsafeAddr())
	specs := p.meta.specs

	if p.allColumns {
		orig.MarkAll()
		for i := range specs {
			copySnapshotField(data, layout, &specs[i], i, base, elem)
		}
	} else {
		for _, specIdx := range p.colSpec {
			if specIdx < 0 {
				continue
			}
			orig.Mark(specIdx)
			copySnapshotField(data, layout, &specs[specIdx], specIdx, base, elem)
		}
	}

	modelstate.SetOriginal(m, orig)
}

func copySnapshotField(data unsafe.Pointer, layout *modelstate.SnapshotLayout, sp *fieldSpec, idx int, base unsafe.Pointer, elem reflect.Value) {
	dst := unsafe.Add(data, layout.Offset(idx))
	if sp.direct {
		src := unsafe.Add(base, sp.offset)
		switch sp.targetKind {
		case targetPlain:
			switch sp.directKind {
			case directInt64:
				*(*int64)(dst) = *(*int64)(src)
				return
			case directString:
				*(*string)(dst) = *(*string)(src)
				return
			case directBool:
				*(*bool)(dst) = *(*bool)(src)
				return
			case directInt:
				*(*int)(dst) = *(*int)(src)
				return
			case directFloat64:
				*(*float64)(dst) = *(*float64)(src)
				return
			case directInt32:
				*(*int32)(dst) = *(*int32)(src)
				return
			case directUint64:
				*(*uint64)(dst) = *(*uint64)(src)
				return
			case directInt16:
				*(*int16)(dst) = *(*int16)(src)
				return
			case directInt8:
				*(*int8)(dst) = *(*int8)(src)
				return
			case directUint:
				*(*uint)(dst) = *(*uint)(src)
				return
			case directUint32:
				*(*uint32)(dst) = *(*uint32)(src)
				return
			case directUint16:
				*(*uint16)(dst) = *(*uint16)(src)
				return
			case directUint8:
				*(*uint8)(dst) = *(*uint8)(src)
				return
			case directFloat32:
				*(*float32)(dst) = *(*float32)(src)
				return
			case directBytes:
				if b := *(*[]byte)(src); b != nil {
					cp := make([]byte, len(b))
					copy(cp, b)
					*(*[]byte)(dst) = cp
				} else {
					*(*[]byte)(dst) = nil
				}
				return
			case directPtrInt64:
				if p := *(**int64)(src); p != nil {
					v := *p
					*(**int64)(dst) = &v
				} else {
					*(**int64)(dst) = nil
				}
				return
			case directPtrString:
				if p := *(**string)(src); p != nil {
					v := *p
					*(**string)(dst) = &v
				} else {
					*(**string)(dst) = nil
				}
				return
			case directPtrBool:
				if p := *(**bool)(src); p != nil {
					v := *p
					*(**bool)(dst) = &v
				} else {
					*(**bool)(dst) = nil
				}
				return
			case directPtrInt:
				if p := *(**int)(src); p != nil {
					v := *p
					*(**int)(dst) = &v
				} else {
					*(**int)(dst) = nil
				}
				return
			case directPtrFloat64:
				if p := *(**float64)(src); p != nil {
					v := *p
					*(**float64)(dst) = &v
				} else {
					*(**float64)(dst) = nil
				}
				return
			}
		case targetTime:
			*(*time.Time)(dst) = *(*time.Time)(src)
			return
		case targetTimePtr:
			if p := *(**time.Time)(src); p != nil {
				v := *p
				*(**time.Time)(dst) = &v
			} else {
				*(**time.Time)(dst) = nil
			}
			return
		}
	}

	var srcVal reflect.Value
	if sp.direct {
		srcVal = reflect.NewAt(sp.fieldType, unsafe.Add(base, sp.offset)).Elem()
	} else {
		srcVal = field(elem, sp.index)
	}
	dstVal := reflect.NewAt(sp.fieldType, dst).Elem()
	if layout.Mutable(idx) {
		dstVal.Set(modelstate.CloneValue(srcVal))
	} else {
		dstVal.Set(srcVal)
	}
}

func scanRow(rows *rows, plan *scanPlan, dests []any, discard *any, elem reflect.Value, keys *keyScan) error {
	if keys == nil {
		if plan == nil {
			return rows.Scan(rows.db.target(elem))
		}
		plan.fillTargets(rows.db, dests, elem, discard)
		return rows.Scan(dests...)
	}

	var plain []any
	if plan == nil {
		read := 0
		for _, k := range keys.at {
			if k < 0 {
				read++
			}
		}
		if read != 1 {
			return fmt.Errorf("db: a %s holds one column, but the query reads %d", elem.Type(), read)
		}
		plain = []any{rows.db.target(elem)}
	} else {
		plan.fillTargets(rows.db, dests, elem, discard)
		plain = dests
	}

	values := keys.targets()
	merged := make([]any, 0, len(keys.at))
	for _, k := range keys.at {
		if k >= 0 {
			merged = append(merged, rows.db.target(values[k]))
			continue
		}
		merged, plain = append(merged, plain[0]), plain[1:]
	}
	if err := rows.Scan(merged...); err != nil {
		return err
	}
	keys.add(values)

	return nil
}

// Value returns the field within addressable struct v, allocating any nil
// embedded struct pointers along [Field.Index].
func (f Field) Value(v reflect.Value) reflect.Value {
	return field(v, f.Index)
}

// field returns the field of v at index, allocating the embedded pointers
// on the way to it.
func field(v reflect.Value, index []int) reflect.Value {
	for i, x := range index {
		if i > 0 && v.Kind() == reflect.Pointer {
			if v.IsNil() {
				v.Set(reflect.New(v.Type().Elem()))
			}
			v = v.Elem()
		}
		v = v.Field(x)
	}

	return v
}
