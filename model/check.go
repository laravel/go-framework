package model

import (
	"errors"
	"fmt"
	"reflect"

	"go.laravel.com/db"
)

// Check reads each of models, and every model that their relationships hold,
// and returns an error for each model that's written wrongly, such as one with
// a belongs_to field that isn't a pointer, and for each morph_to relationship
// that none of conn's [db.DB.WithMorphs] models implement. It names the first
// mistake in each model. Pass a zero value of each model, such as
// models.Post{}.
//
// Laravel calls Check when an application starts, with the models in
// laravel.Options.Morphs, laravel.Options.Searchable, and laravel.Options.Users.
// Call it from a test to check a model that none of them reach.
func Check(conn *db.DB, models ...any) error {
	var errs []error
	var queue []reflect.Type
	for _, m := range models {
		t := reflect.TypeOf(m)
		for t != nil && t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if t == nil || t.Kind() != reflect.Struct {
			errs = append(errs, fmt.Errorf("model: Check was given %T, which isn't a model: pass a zero value of each model type, such as models.Post{}", m))
			continue
		}
		queue = append(queue, t)
	}

	seen := map[reflect.Type]bool{}
	for len(queue) > 0 {
		t := queue[0]
		queue = queue[1:]
		if seen[t] {
			continue
		}
		seen[t] = true

		var s *schema
		if err := mistake(func() { s = readSchema(t) }); err != nil {
			errs = append(errs, err)
			continue
		}
		for _, r := range s.relations {
			if r.kind != morphTo {
				queue = append(queue, r.related)
				continue
			}
			var morphs []morphModel
			if err := mistake(func() { morphs = morphModels(conn, r.related, t.Name()+"'s "+r.name) }); err != nil {
				errs = append(errs, err)
			}
			for _, m := range morphs {
				queue = append(queue, m.typ)
			}
		}
	}

	return errors.Join(errs...)
}

// mistake returns the message that fn panics with when it reads a model
// that's written wrongly. It doesn't catch any other panic.
func mistake(fn func()) (err error) {
	defer func() {
		if p := recover(); p != nil {
			msg, ok := p.(string)
			if !ok {
				panic(p)
			}
			err = errors.New(msg)
		}
	}()
	fn()

	return nil
}
