package model

import (
	"context"
	"fmt"
	"reflect"

	"go.laravel.com/db"
)

// CreatingHook is a model with a Creating method, which [Create],
// [FirstOrCreate], and [UpdateOrCreate] call before they insert the model's
// row, such as to set a slug from a title:
//
//	func (a *Article) Creating(ctx context.Context) error {
//		a.Slug = slug(a.Title)
//		return nil
//	}
//
// The method runs in the insert's transaction, and ctx is in it, so the
// hook's queries and writes through ctx join it and roll back with it.
// Changes the hook makes to the model's fields are inserted. An error
// stops the insert, and the write returns it.
type CreatingHook interface {
	Creating(ctx context.Context) error
}

// UpdatingHook is a model with an Updating method, which [Update], [Save],
// and [UpdateOrCreate] call before they update the model's row. values are
// the columns the update writes and their new values, and the hook may add,
// change, or delete entries, such as to set a slug when the title changes:
//
//	func (a *Article) Updating(ctx context.Context, values db.Values) error {
//		if a.Locked {
//			return ErrLocked
//		}
//		if title, ok := values["title"].(string); ok {
//			values["slug"] = slug(title)
//		}
//		return nil
//	}
//
// The model holds its fields as they were before the call: for Update, its
// values before the update, and for Save, the fields your code changed. The
// method runs in the update's transaction, as [CreatingHook] does.
type UpdatingHook interface {
	Updating(ctx context.Context, values db.Values) error
}

// DeletingHook is a model with a Deleting method, which [Delete] calls
// before it deletes the model's row, in the delete's transaction. An error
// stops the delete, and Delete returns it.
type DeletingHook interface {
	Deleting(ctx context.Context) error
}

// checkHooks panics when a pointer to t has a method named as a hook whose
// signature isn't the hook's, which would otherwise never run.
func checkHooks(t reflect.Type) {
	ptr := reflect.PointerTo(t)
	for name, hook := range map[string]reflect.Type{
		"Creating": reflect.TypeFor[CreatingHook](),
		"Updating": reflect.TypeFor[UpdatingHook](),
		"Deleting": reflect.TypeFor[DeletingHook](),
	} {
		if m, ok := ptr.MethodByName(name); ok && !ptr.Implements(hook) {
			want, _ := hook.MethodByName(name)
			panic(fmt.Sprintf("model: %s's %s method is %s, but a hook is %s, so it would never run", t, name, m.Type, want.Type))
		}
	}
}

// creating runs the Creating hook of the model that v holds, when it has
// one, on a model filled from row, and returns row with the columns whose
// fields the hook changed. Without a hook, it returns row as it is.
func (s *schema) creating(ctx context.Context, v reflect.Value, row db.Values) (db.Values, error) {
	hook, ok := v.Addr().Interface().(CreatingHook)
	if !ok {
		return row, nil
	}

	for column, value := range row {
		f := s.field(column)
		if err := assign(f.Value(v), value); err != nil {
			return nil, fmt.Errorf("model: %s's Creating hook needs a %s, but the value for %s can't fill it: %w", s.name, s.name, column, err)
		}
	}
	before := make([]any, len(s.fields))
	for i, f := range s.fields {
		before[i] = f.Value(v).Interface()
	}

	if err := hook.Creating(ctx); err != nil {
		return nil, err
	}

	changed := db.Values{}
	for column, value := range row {
		changed[column] = value
	}
	for i, f := range s.fields {
		if after := f.Value(v).Interface(); !reflect.DeepEqual(before[i], after) {
			changed[f.Column] = after
		}
	}

	return changed, nil
}

// assign sets the field to value: a value of its type, a value its pointer
// type points to, or a number or a string that converts to it. Nil leaves
// the field at its zero value.
func assign(field reflect.Value, value any) error {
	if value == nil {
		return nil
	}
	v := reflect.ValueOf(value)
	t := field.Type()

	switch {
	case v.Type().AssignableTo(t):
		field.Set(v)
	case t.Kind() == reflect.Pointer && v.Type().AssignableTo(t.Elem()):
		p := reflect.New(t.Elem())
		p.Elem().Set(v)
		field.Set(p)
	case (isNumber(v.Kind()) && isNumber(t.Kind())) || (v.Kind() == reflect.String && t.Kind() == reflect.String):
		field.Set(v.Convert(t))
	default:
		if encrypted, err := fillEncrypted(field, value); encrypted {
			return err
		}
		return fmt.Errorf("a %s isn't a %s", v.Type(), t)
	}

	return nil
}

func isNumber(kind reflect.Kind) bool {
	switch kind {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	}

	return false
}
