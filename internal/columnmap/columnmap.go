// Package columnmap maps struct field facts to ordered database columns.
package columnmap

import (
	"fmt"
	"slices"
	"strings"

	"go.laravel.com/str"
)

type Field[P any] struct {
	Name        string
	DBTag       string
	HasModelTag bool
	Exported    bool
	Anonymous   bool
	Promotable  bool
	Flattenable bool
	LocalIndex  int
	Nested      []Field[P]
	Payload     P
}

type Column[P any] struct {
	Column  string
	Depth   int
	Index   []int
	Name    string
	Prefix  string
	Payload P
}

type NotFlattenableError[P any] struct {
	Name    string
	Payload P
}

// NestedMode reports whether a field's nested fields are needed.
// A promotable anonymous field takes precedence over flattening.
func NestedMode[P any](f Field[P]) (promote, flatten bool) {
	name, options, _ := strings.Cut(f.DBTag, ",")
	if name == "-" || f.HasModelTag {
		return false, false
	}
	if f.Anonymous && name == "" && f.Promotable {
		return true, false
	}
	return false, f.Exported && slices.Contains(strings.Split(options, ","), "embed")
}

func (e *NotFlattenableError[P]) Error() string {
	return fmt.Sprintf("field %s is not flattenable", e.Name)
}

func Columns[P any](fields []Field[P]) ([]Column[P], error) {
	ranked, err := walk(fields, 0)
	if err != nil {
		return nil, err
	}
	kept := make([]Column[P], 0, len(ranked))
	at := make(map[string]int, len(ranked))
	for _, col := range ranked {
		if i, ok := at[col.Column]; ok {
			if col.Depth < kept[i].Depth {
				kept[i] = col
			}
		} else {
			at[col.Column] = len(kept)
			kept = append(kept, col)
		}
	}
	return kept, nil
}

func walk[P any](fields []Field[P], depth int) ([]Column[P], error) {
	var out []Column[P]
	for _, f := range fields {
		name, _, _ := strings.Cut(f.DBTag, ",")
		if name == "-" || f.HasModelTag {
			continue
		}
		promote, flatten := NestedMode(f)
		if promote {
			nested, err := walk(f.Nested, depth+1)
			if err != nil {
				return nil, err
			}
			for _, col := range nested {
				col.Index = append([]int{f.LocalIndex}, col.Index...)
				out = append(out, col)
			}
			continue
		}
		if !f.Exported {
			continue
		}
		if name == "" {
			name = str.Snake(f.Name)
		}
		if flatten {
			if !f.Flattenable {
				return nil, &NotFlattenableError[P]{Name: f.Name, Payload: f.Payload}
			}
			// Columns applies shadowing inside the embedded value, then this embed resets depth.
			nested, err := Columns(f.Nested)
			if err != nil {
				return nil, err
			}
			for _, col := range nested {
				col.Column = name + "_" + col.Column
				col.Depth = depth
				col.Index = append([]int{f.LocalIndex}, col.Index...)
				col.Prefix = f.Name + col.Prefix
				out = append(out, col)
			}
			continue
		}
		out = append(out, Column[P]{Column: name, Depth: depth, Index: []int{f.LocalIndex}, Name: f.Name, Payload: f.Payload})
	}
	return out, nil
}
