package model

import (
	"cmp"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"

	"go.laravel.com/db"
)

// Fields returns the probe for model type T: a *T that holds no data and
// exists so that pointers to its fields can name T's columns with [Column].
// Declare one next to each model, named in the plural:
//
//	var Posts = model.Fields[Post]()
//
//	posts, err := model.Query[models.Post]().
//		WhereGe(model.Column(&models.Posts.Votes), 10).
//		Get(ctx)
//
// Every call for T returns the same probe. Never write to it or pass it to a
// write such as [Save]: it isn't a row.
//
// Fields panics if T is not a struct with an ID field, or if T is a join-row
// wrapper type, as [Query] does.
func Fields[T any]() *T {
	t := reflect.TypeFor[T]()
	if p, ok := probeTypes.Load(t); ok {
		return p.(*T)
	}
	s := schemaFor(t)
	if s.join != nil {
		panic(fmt.Sprintf("model: %s holds a %s with its join row, so it has no columns of its own: use model.Fields[%[2]s]()", t, s.name))
	}

	probesMu.Lock()
	defer probesMu.Unlock()
	if p, ok := probeTypes.Load(t); ok {
		return p.(*T)
	}
	p := new(T)
	registerProbe(s, reflect.ValueOf(p))
	probeTypes.Store(t, p)

	return p
}

// Column returns the name of the column that field names, where field is a
// pointer to a field of a probe from [Fields], such as "votes" for
// &Posts.Votes. It follows the same rules as the rest of the package (db
// tags, snake case, and db:",embed" fields), so its result goes wherever a
// column name does:
//
//	model.Query[Post]().OrderByDesc(model.Column(&Posts.PublishedAt))
//	rule.Field(&f.Email, model.Unique[User](model.Column(&Users.Email)))
//
// Because field is a Go expression, a misspelled field fails to compile.
//
// Column panics if field is nil, if it doesn't point into a probe (such as a
// field of a Post variable), or if it points to a field that isn't a column:
// a relationship, a field tagged db:"-", or a field inside a column's struct.
func Column[V any](field *V) string {
	if field == nil {
		panic("model: Column needs a pointer to a field of a model.Fields probe, not nil")
	}
	addr := uintptr(unsafe.Pointer(field))
	p := probeAt(addr)
	if p == nil {
		panic(fmt.Sprintf("model: Column needs a pointer to a field of a model.Fields probe, as in &Posts.Votes for var Posts = model.Fields[Post](), but this %T points elsewhere", field))
	}
	key := probeKey{addr: addr, typ: reflect.TypeFor[V]()}
	if column, ok := p.columns[key]; ok {
		return column
	}

	panic(p.notColumn(key))
}

// A probe is what Column knows about a model's probe: the column each of its
// fields names, by address and type, since a struct and its first field
// share an address.
type probe struct {
	schema  *schema
	columns map[probeKey]string
	// ambiguous holds the names of zero-sized fields that share an address
	// and a type, which a pointer can't tell apart.
	ambiguous map[probeKey][2]string
	// fields are the probe's exported fields, which find its embedded
	// values and explain Column's panics.
	fields []probeField
}

type probeKey struct {
	addr uintptr
	typ  reflect.Type
}

type probeField struct {
	start, end uintptr
	typ        reflect.Type
	name       string
	// column is the field's column, or "" when it isn't one.
	column string
	// model is the field's model tag, and relation reports whether the
	// field is one of the model's relationships.
	model    string
	relation bool
}

// A probeRange is the memory of a probe, or of a struct one of its embedded
// pointers points to.
type probeRange struct {
	start, end uintptr
	probe      *probe
}

var (
	probeTypes sync.Map // reflect.Type -> *T
	// probeRanges is sorted by start, and it's replaced, never changed, so
	// Column reads it without a lock.
	probeRanges atomic.Pointer[[]probeRange]
	probesMu    sync.Mutex
	// probePinner keeps probes where they are, since Column finds them by
	// address. It's never unpinned, as probes live as long as the process.
	probePinner runtime.Pinner
)

// registerProbe indexes the probe v, a pointer to a model of schema s, and
// adds its memory to probeRanges. The caller holds probesMu.
func registerProbe(s *schema, v reflect.Value) {
	p := &probe{schema: s, columns: map[probeKey]string{}}
	ranges := p.walk(v, slices.Clone(*cmp.Or(probeRanges.Load(), &[]probeRange{})))

	root := v.Elem()
	relations := s.relationAddrs(root)
	for i, f := range p.fields {
		p.fields[i].relation = f.model != "" && relations[f.start]
	}
	for _, f := range s.fields {
		p.add(probeKey{addr: root.FieldByIndex(f.Index).UnsafeAddr(), typ: f.typ}, f.Column, root.Type().FieldByIndex(f.Index).Name)
	}
	for _, f := range p.fields {
		if _, ok := s.embedded(f.column); ok {
			p.add(probeKey{addr: f.start, typ: f.typ}, f.column, f.name)
		}
	}

	slices.SortFunc(ranges, func(a, b probeRange) int { return cmp.Compare(a.start, b.start) })
	probeRanges.Store(&ranges)
}

// walk pins the struct v points to, adds its memory to ranges, and records
// its fields.
func (p *probe) walk(v reflect.Value, ranges []probeRange) []probeRange {
	probePinner.Pin(v.Interface())
	if size := v.Type().Elem().Size(); size > 0 {
		start := v.Pointer()
		ranges = append(ranges, probeRange{start: start, end: start + size, probe: p})
	}

	return p.walkFields(v.Elem(), ranges)
}

// walkFields records the fields of struct v as db.Fields reads them,
// allocating each nil embedded pointer that db.Fields reads through.
func (p *probe) walkFields(v reflect.Value, ranges []probeRange) []probeRange {
	t := v.Type()
	for i := range t.NumField() {
		sf := t.Field(i)
		fv := v.Field(i)
		tag, _, _ := strings.Cut(sf.Tag.Get("db"), ",")
		modelTag, hasModelTag := sf.Tag.Lookup("model")
		if embedded := sf.Type; sf.Anonymous && tag == "" && !hasModelTag {
			if embedded.Kind() == reflect.Pointer {
				embedded = embedded.Elem()
			}
			if embedded.Kind() == reflect.Struct && embedded != timeType {
				switch {
				case sf.Type.Kind() != reflect.Pointer:
					ranges = p.walkFields(fv, ranges)
					continue
				case sf.IsExported():
					if fv.IsNil() {
						fv.Set(reflect.New(embedded))
					}
					ranges = p.walk(fv, ranges)
					continue
				}
			}
		}
		if !sf.IsExported() {
			continue
		}

		f := probeField{start: fv.UnsafeAddr(), typ: sf.Type, name: sf.Name, model: modelTag}
		f.end = f.start + sf.Type.Size()
		if !hasModelTag && tag != "-" {
			f.column = cmp.Or(tag, db.ColumnName(sf.Name))
		}
		p.fields = append(p.fields, f)
	}

	return ranges
}

func (p *probe) add(key probeKey, column, name string) {
	if _, ok := p.ambiguous[key]; ok {
		return
	}
	if existing, ok := p.columns[key]; ok && existing != column {
		if p.ambiguous == nil {
			p.ambiguous = map[probeKey][2]string{}
		}
		p.ambiguous[key] = [2]string{p.nameOf(key), name}
		delete(p.columns, key)
		return
	}
	p.columns[key] = column
}

func (p *probe) nameOf(key probeKey) string {
	for _, f := range p.fields {
		if f.start == key.addr && f.typ == key.typ {
			return f.name
		}
	}

	return p.columns[key]
}

// relationAddrs returns the addresses of model v's relationship fields.
func (s *schema) relationAddrs(v reflect.Value) map[uintptr]bool {
	addrs := make(map[uintptr]bool, len(s.relations))
	for _, r := range s.relations {
		addrs[v.FieldByIndex(r.index).UnsafeAddr()] = true
	}

	return addrs
}

// notColumn explains why key, a pointer into p, doesn't name a column.
func (p *probe) notColumn(key probeKey) string {
	s := p.schema
	if names, ok := p.ambiguous[key]; ok {
		return fmt.Sprintf("model: %s's %s and %s fields take no space and share an address, so a pointer to one can't tell them apart", s.name, names[0], names[1])
	}
	columns := strings.Join(s.columnNames, ", ")
	for _, f := range p.fields {
		if f.start != key.addr || f.typ != key.typ {
			continue
		}
		switch {
		case f.relation:
			return fmt.Sprintf("model: %s's %s field is a relationship, not a column: its columns are %s", s.name, f.name, columns)
		case f.model != "":
			return fmt.Sprintf("model: %s's %s field is tagged model:%q, so it isn't a column: its columns are %s", s.name, f.name, f.model, columns)
		default:
			return fmt.Sprintf("model: %s's %s field isn't one of its columns: its columns are %s", s.name, f.name, columns)
		}
	}
	for _, f := range p.fields {
		if key.addr >= f.start && key.addr < f.end && f.column != "" {
			return fmt.Sprintf("model: Column was given a *%s inside %s's %s field, the column %s: pass a pointer to %[3]s itself", key.typ, s.name, f.name, f.column)
		}
	}
	for _, f := range p.fields {
		if key.addr >= f.start && key.addr < f.end {
			return fmt.Sprintf("model: Column was given a *%s inside %s's %s field, which isn't one of its columns: its columns are %s", key.typ, s.name, f.name, columns)
		}
	}

	return fmt.Sprintf("model: Column was given a *%s that isn't one of %s's fields: its columns are %s", key.typ, s.name, columns)
}

// probeAt returns the probe whose memory holds addr, or nil.
func probeAt(addr uintptr) *probe {
	ranges := probeRanges.Load()
	if ranges == nil {
		return nil
	}
	i, found := slices.BinarySearchFunc(*ranges, addr, func(r probeRange, addr uintptr) int { return cmp.Compare(r.start, addr) })
	if !found {
		i--
	}
	if i < 0 || addr >= (*ranges)[i].end {
		return nil
	}

	return (*ranges)[i].probe
}
