package model

import (
	"context"
	"fmt"
	"reflect"

	"go.laravel.com/db"
)

// CreatingHook is implemented by models that run logic before [Create],
// [FirstOrCreate], [UpdateOrCreate], or [CreateRelated] inserts a new row,
// such as deriving a slug from a title:
//
//	func (a *Article) Creating(ctx context.Context) error {
//		a.Slug = slug(a.Title)
//		return nil
//	}
//
// Creating runs inside the insert transaction, so any queries or writes made
// with ctx join and roll back with it. Field changes made by Creating are
// written to the inserted row. Returning an error aborts the insert and
// returns that error to the caller.
type CreatingHook interface {
	Creating(ctx context.Context) error
}

// UpdatingHook is implemented by models that run logic before [Update],
// [Save], or [UpdateOrCreate] modifies an existing row. The hook receives the
// pending column updates in values and may inspect, add, modify, or delete
// entries:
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
// For [Update], the receiver holds the model's fields before the update; for
// [Save], it holds the fields your code modified. Updating runs inside the
// update transaction, and returning an error aborts the update.
type UpdatingHook interface {
	Updating(ctx context.Context, values db.Values) error
}

// DeletingHook is implemented by models that run logic before [Delete] or
// [ForceDelete] removes a row, or before Delete trashes it. Deleting runs
// inside the delete transaction, and returning an error aborts the deletion
// and returns that error to the caller.
type DeletingHook interface {
	Deleting(ctx context.Context) error
}

// ForceDeletingHook is implemented by models that run logic before
// [ForceDelete] removes a row for good, such as removing the rows that a
// trashed model kept:
//
//	func (p *Post) ForceDeleting(ctx context.Context) error {
//		_, err := model.Related[Comment](p, "comments").WithTrashed().ForceDelete(ctx)
//		return err
//	}
//
// ForceDeleting runs inside the delete transaction, before a [DeletingHook],
// and returning an error aborts the deletion and returns that error to the
// caller. [Delete] doesn't run it, even for a model that doesn't soft delete.
type ForceDeletingHook interface {
	ForceDeleting(ctx context.Context) error
}

// RestoringHook is implemented by soft-deleting models that run logic before
// [Restore] brings back a trashed row:
//
//	func (p *Post) Restoring(ctx context.Context) error {
//		if p.Archived {
//			return ErrArchived
//		}
//		return nil
//	}
//
// Restoring runs inside the restore transaction, and returning an error
// aborts the restore and returns that error to the caller.
type RestoringHook interface {
	Restoring(ctx context.Context) error
}

// checkHooks panics when a pointer to t has a method named as a hook whose
// signature isn't the hook's, which would otherwise never run.
func checkHooks(t reflect.Type) {
	ptr := reflect.PointerTo(t)
	for name, hook := range map[string]reflect.Type{
		"Creating":      reflect.TypeFor[CreatingHook](),
		"Updating":      reflect.TypeFor[UpdatingHook](),
		"Deleting":      reflect.TypeFor[DeletingHook](),
		"ForceDeleting": reflect.TypeFor[ForceDeletingHook](),
		"Restoring":     reflect.TypeFor[RestoringHook](),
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
