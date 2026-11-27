package search

import (
	"cmp"
	"encoding"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/internal/searchengine"
	"go.laravel.com/model"
)

// declare reads the search tags of the model type t into its index, whose
// name is name, or the model's table when name is empty, after prefix.
func declare(t reflect.Type, name, prefix string) (*searchengine.Index, error) {
	keyField, err := model.KeyField(t)
	if err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}

	ix := &searchengine.Index{Model: t, Table: tableOf(t)}
	ix.Name = prefix + cmp.Or(name, ix.Table)

	columns := db.Fields(t)
	var errs []error
	for _, sf := range reflect.VisibleFields(t) {
		at := slices.IndexFunc(columns, func(f db.Field) bool { return slices.Equal(f.Index, sf.Index) })
		if at >= 0 && slices.Equal(sf.Index, keyField.Index) {
			ix.Key = searchengine.Field{Column: columns[at].Column, Index: sf.Index, Type: sf.Type}
		}
		tag, ok := sf.Tag.Lookup("search")
		if !ok {
			continue
		}
		if at < 0 {
			errs = append(errs, fmt.Errorf("search: %s.%s has a search tag, but it isn't one of the model's columns: tag a column, such as a string field", t, sf.Name))
			continue
		}
		f, err := parseTag(t, sf, columns[at].Column, tag, slices.Equal(sf.Index, keyField.Index))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		ix.Fields = append(ix.Fields, f)
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	if !slices.ContainsFunc(ix.Fields, func(f searchengine.Field) bool { return f.Match != searchengine.NoMatch }) {
		return nil, fmt.Errorf(`search: %s has no field that a search matches: tag the fields to search with search:"text", search:"prefix", or search:"fulltext", such as a Title string field`, t)
	}

	return ix, nil
}

// parseTag reads the search tag of the struct field sf of t, whose column
// is column. key reports whether the field is the model's key, which may be
// an integer tagged text, matched when the terms are the key.
func parseTag(t reflect.Type, sf reflect.StructField, column, tag string, key bool) (searchengine.Field, error) {
	f := searchengine.Field{Column: column, Index: sf.Index, Type: sf.Type, Weight: 1}
	name := t.String() + "." + sf.Name
	weighted := false
	for option := range strings.SplitSeq(tag, ",") {
		option = strings.TrimSpace(option)
		match := searchengine.NoMatch
		switch option {
		case "text":
			match = searchengine.Contains
		case "prefix":
			match = searchengine.Prefix
		case "fulltext":
			match = searchengine.FullText
		case "filter":
			f.Filter = true
			continue
		case "sort":
			f.Sort = true
			continue
		default:
			weight, ok := strings.CutPrefix(option, "weight=")
			n, err := strconv.Atoi(weight)
			if !ok || err != nil || n < 1 {
				return f, fmt.Errorf(`search: %s has the search tag option %q, which isn't one of text, prefix, fulltext, weight=N with N at least 1, filter, and sort`, name, option)
			}
			f.Weight, weighted = n, true
			continue
		}
		if f.Match != searchengine.NoMatch {
			return f, fmt.Errorf(`search: %s's search tag has more than one of text, prefix, and fulltext: keep the one that says how the field matches`, name)
		}
		f.Match = match
	}

	switch {
	case weighted && f.Match == searchengine.NoMatch:
		return f, fmt.Errorf(`search: %s's search tag has a weight but no text, prefix, or fulltext: a weight ranks text matches, such as search:"text,weight=3"`, name)
	case key && f.Match == searchengine.Contains && isInteger(sf.Type):
	case f.Match != searchengine.NoMatch && underlying(sf.Type).Kind() != reflect.String:
		return f, fmt.Errorf("search: %s is tagged to match text, but it's a %s: tag a string field", name, sf.Type)
	case !indexable(sf.Type):
		return f, fmt.Errorf("search: %s is a %s, which an index can't hold: tag a string, number, bool, or time.Time field", name, sf.Type)
	}

	return f, nil
}

var (
	textMarshaler = reflect.TypeFor[encoding.TextMarshaler]()
	timeType      = reflect.TypeFor[time.Time]()
)

// underlying returns t without its pointers.
func underlying(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}

	return t
}

// indexable reports whether an index holds values of type t, as
// [searchengine.Value] converts them.
func indexable(t reflect.Type) bool {
	t = underlying(t)
	if t == timeType || t.Implements(textMarshaler) || reflect.PointerTo(t).Implements(textMarshaler) {
		return true
	}
	switch t.Kind() {
	case reflect.String, reflect.Bool, reflect.Float32, reflect.Float64,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return true
	}

	return false
}

// tableOf returns the table of the model type t, as package model names it.
func tableOf(t reflect.Type) string {
	if named, ok := reflect.New(t).Interface().(interface{ TableName() string }); ok {
		return named.TableName()
	}

	return db.TableName(t.Name())
}
