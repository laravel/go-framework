package model

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"go.laravel.com/db"
	"go.laravel.com/event"
	"go.laravel.com/internal/scope"
)

// Find returns the model of type T whose ID is key, as [Builder.Find] does:
//
//	post, err := model.Find[Post](r, r.PathValue("post"))
//	if err != nil {
//		return web.Fail(err) // a 404 when no post has the key
//	}
func Find[T any](ctx context.Context, key any) (T, error) {
	return Query[T]().Find(ctx, key)
}

// Create inserts the model and sets its fields to the row the database
// stored, so they hold the new ID and the database's defaults. It sets
// CreatedAt and UpdatedAt first, to the current time in UTC truncated to the
// second, unless they're already set.
//
// Every column is written, zero values included, except a zero ID and a
// zero field tagged db:",default", which take the column's default. On
// PostgreSQL and SQLite, the insert returns the stored row. On MySQL and
// MariaDB, Create reads it back by its ID in a second query.
//
// A model with a Creating method runs it first, in a transaction with the
// insert, as [CreatingHook] describes. Create then dispatches a [Created]
// event.
func Create[T any](ctx context.Context, m *T) error {
	s := writeSchema[T]("Create")
	create := func(ctx context.Context) error {
		if err := s.create(ctx, reflect.ValueOf(m).Elem()); err != nil {
			return err
		}

		return dispatcher(ctx).Dispatch(ctx, Created[T]{Model: *m})
	}

	hook, ok := any(m).(CreatingHook)
	if !ok {
		return create(ctx)
	}

	return db.Transaction(ctx, func(ctx context.Context) error {
		if err := hook.Creating(ctx); err != nil {
			return err
		}

		return create(ctx)
	})
}

// CreateMany inserts each of the models as [Create] does, in one
// transaction, and sets each to the row the database stored:
//
//	posts := []models.Post{{Title: "One", UserID: user.ID}, {Title: "Two", UserID: user.ID}}
//	err := model.CreateMany(ctx, posts)
//
// Each model runs its Creating hook, and its [Created] event waits for the
// transaction to commit. An error rolls back every insert, dispatches no
// events, and leaves the models as they were.
func CreateMany[T any](ctx context.Context, models []T) error {
	return createAll(ctx, models, Create[T])
}

// CreateRelated creates a model through one of m's relationships, such as a
// comment on a post. It sets the comment's foreign key, post_id, to the
// post's ID, then inserts the comment as [Create] does:
//
//	comment := models.Comment{UserID: user.ID, Body: form.Body}
//	err := model.CreateRelated(ctx, &post, "comments", &comment)
//
// Through a belongs_to_many relationship, it inserts the related model and
// the join row that links it to m, in one transaction:
//
//	tag := models.Tag{Name: "Go"}
//	err := model.CreateRelated(ctx, &post, "tags", &tag)
//
// R is the relationship's model. It runs its Creating hook and dispatches a
// [Created] event, as Create does. A belongs_to relationship panics, since
// its foreign key is m's: create the related model, then set the key.
func CreateRelated[T, R any](ctx context.Context, m *T, relation string, related *R) error {
	create, err := creator[T, R](m, relation, "CreateRelated")
	if err != nil {
		return err
	}

	return create(ctx, related)
}

// CreateManyRelated creates each of the models through one of m's
// relationships, as [CreateRelated] does, in one transaction, and sets each
// to the row the database stored. An error rolls back every insert and
// leaves the models as they were:
//
//	tags := []models.Tag{{Name: "Go"}, {Name: "Laravel"}}
//	err := model.CreateManyRelated(ctx, &post, "tags", tags)
func CreateManyRelated[T, R any](ctx context.Context, m *T, relation string, related []R) error {
	create, err := creator[T, R](m, relation, "CreateManyRelated")
	if err != nil {
		return err
	}

	return createAll(ctx, related, create)
}

// createAll creates copies of the models in a transaction, and copies them
// back once it commits.
func createAll[T any](ctx context.Context, models []T, create func(context.Context, *T) error) error {
	if len(models) == 0 {
		return nil
	}
	created := slices.Clone(models)
	err := db.Transaction(ctx, func(ctx context.Context) error {
		for i := range created {
			if err := create(ctx, &created[i]); err != nil {
				return err
			}
		}

		return nil
	})
	if err == nil {
		copy(models, created)
	}

	return err
}

// creator returns the function that creates an R through m's relationship.
// It panics when the relationship doesn't read R models or is belongs_to,
// and returns an error when m has no ID yet.
func creator[T, R any](m *T, relation, operation string) (func(context.Context, *R) error, error) {
	s := writeSchema[T](operation)
	r := s.relation(relation)
	if r.kind == morphTo {
		panic(fmt.Sprintf("model: %s creates a model whose row refers to the %s, but %s's %s is the %s's own type and key columns: create the parent with model.Create, then set it with model.Associate", operation, s.name, s.name, relation, s.name))
	}
	r.readOnly(s, operation)
	related := schemaFor(r.related)
	if reflect.TypeFor[R]() != related.model {
		panic(fmt.Sprintf("model: %s's %s are %s models, but %s was given a %s", s.name, relation, related.model, operation, reflect.TypeFor[R]()))
	}
	if r.kind == belongsTo {
		panic(fmt.Sprintf("model: %s creates a model whose row refers to the %s, but %s's %s is the %s's foreign key: create the %s with model.Create, then set the key", operation, s.name, s.name, relation, s.name, related.name))
	}
	v := reflect.ValueOf(m).Elem()
	if err := s.requireID(v, operation); err != nil {
		return nil, err
	}

	if r.kind.joined() {
		j := r.joinFor(s, related, s.keyOf(v))
		return func(ctx context.Context, m *R) error {
			return db.Transaction(ctx, func(ctx context.Context) error {
				if err := Create(ctx, m); err != nil {
					return err
				}

				return j.insert(ctx, []any{schemaFor(related.model).keyOf(reflect.ValueOf(m).Elem())}, nil)
			})
		}, nil
	}

	relate, err := relater[R](s, r, related, v, operation)
	if err != nil {
		return nil, err
	}

	return func(ctx context.Context, m *R) error {
		if err := relate(m); err != nil {
			return err
		}

		return Create(ctx, m)
	}, nil
}

// relater returns the function that sets an R's foreign key to the key of
// the model that v holds, through r, a has_one or has_many relationship,
// or a morph_one or morph_many relationship, which sets R's type column to
// the model's morph name too. It returns an error when the model's key is
// null.
func relater[R any](s *schema, r *relation, related *schema, v reflect.Value, operation string) (func(m *R) error, error) {
	k := r.keys(s, related)
	local := s.keyField(k.local, r).Value(v)
	if _, ok := keyValue(local); !ok {
		return nil, fmt.Errorf("model: %s sets the keys of %s's %s, which refer to its %s, but this %s's %s is null", operation, s.name, r.name, k.local, s.name, k.local)
	}
	for local.Kind() == reflect.Pointer {
		local = local.Elem()
	}
	foreign := related.keyField(strings.TrimPrefix(k.remote, related.table+"."), r)
	var morphType *field
	if r.kind == morphOne || r.kind == morphMany {
		f := related.keyField(r.morph+"_type", r)
		morphType = &f
	}

	return func(m *R) error {
		v := reflect.ValueOf(m).Elem()
		if err := assign(foreign.Value(v), local.Interface()); err != nil {
			return fmt.Errorf("model: %s sets %s.%s to the %s's %s: %w", operation, related.name, foreign.Column, s.name, k.local, err)
		}
		if morphType != nil {
			if err := assign(morphType.Value(v), morphNameOf(s.model)); err != nil {
				return fmt.Errorf("model: %s sets %s.%s to the %s's morph name: %w", operation, related.name, morphType.Column, s.name, err)
			}
		}

		return nil
	}, nil
}

// writeSchema returns T's schema for a write. It panics when T is an
// element type such as UserRole: the write takes the model it embeds, so
// that the model's hooks run and its events dispatch.
func writeSchema[T any](operation string) *schema {
	s := schemaOf[T]()
	if s.join != nil {
		panic(fmt.Sprintf("model: %s takes a model, but %s holds a %s with its join row: pass the %[3]s it embeds, such as &x.%[3]s", operation, reflect.TypeFor[T](), s.name))
	}

	return s
}

// create sets the timestamps of the model that v holds and inserts it.
func (s *schema) create(ctx context.Context, v reflect.Value) error {
	at := stampTime(ctx)
	stamp(v, s.createdAt, at, true)
	stamp(v, s.updatedAt, at, true)

	values := db.Values{}
	for _, f := range s.fields {
		value := f.Value(v)
		if value.IsZero() && (f.fallback || f.Column == s.key.Column) {
			continue
		}
		values[f.Column] = value.Interface()
	}

	return s.insert(ctx, v, values)
}

// Save writes every column of a model that exists, sets UpdatedAt, and
// sets its fields to the row the database stored. A model whose row is gone
// is a [*db.NotFoundError]. A model with an Updating method runs it first,
// as [UpdatingHook] describes. Save then dispatches an [Updated] event.
// When the event has a listener, Save reads the row first,
// in a transaction with the update, to know which columns it changes.
func Save[T any](ctx context.Context, m *T) error {
	s := writeSchema[T]("Save")
	v := reflect.ValueOf(m).Elem()
	if err := s.requireID(v, "Save"); err != nil {
		return err
	}
	stamp(v, s.updatedAt, stampTime(ctx), false)

	values := db.Values{}
	for _, f := range s.fields {
		if f.Column != s.key.Column && (s.createdAt == nil || f.Column != s.createdAt.Column) {
			values[f.Column] = f.Value(v).Interface()
		}
	}

	if !dispatcher(ctx).HasListeners(ctx, Updated[T]{}) {
		return updating(ctx, m, values, false, nil)
	}

	return db.Transaction(ctx, func(ctx context.Context) error {
		before, err := Query[T]().Where(s.key.Column, "=", s.keyOf(v)).LockForUpdate().First(ctx)
		if err != nil {
			return err
		}

		return updating(ctx, m, values, false, &before)
	})
}

// Update writes the columns of values whose fields hold other values, and
// updated_at unless values names it, then sets the model's fields for those
// columns to what the database stored. A value may be a [db.Expr], which
// runs in the database and is always written:
//
//	err := model.Update(ctx, &post, db.Values{"title": form.Title, "views": db.Raw("views + 1")})
//
// When every value equals its field, as when a form sends a post back
// unchanged, Update runs no query and no hook, and dispatches no event.
// The model's other fields keep the values they have. A model whose row is
// gone is a [*db.NotFoundError]. A model with an Updating method runs it
// first, as [UpdatingHook] describes. Update then dispatches an [Updated]
// event.
func Update[T any](ctx context.Context, m *T, values db.Values) error {
	s := writeSchema[T]("Update")
	v := reflect.ValueOf(m).Elem()
	if err := s.requireID(v, "Update"); err != nil {
		return err
	}
	values = s.dirty(v, s.expand(values))
	if len(values) == 0 {
		return nil
	}
	values = s.touched(ctx, values)
	before := *m

	return updating(ctx, m, values, true, &before)
}

// Increment adds by to the column of the model's row, in the database, as
// in votes = votes + 1, so two requests that increment at once don't
// overwrite each other. It then sets the field to the value the database
// stored:
//
//	err := model.Increment(ctx, &post, "views", 1)
//
// It writes updated_at too, and runs hooks and dispatches an [Updated]
// event, as [Update] does.
func Increment[T any](ctx context.Context, m *T, column string, by int64) error {
	return Update(ctx, m, db.Values{column: adding(ctx, column, by)})
}

// Decrement subtracts by from the column of the model's row, as
// [Increment] adds to it.
func Decrement[T any](ctx context.Context, m *T, column string, by int64) error {
	return Update(ctx, m, db.Values{column: adding(ctx, column, -by)})
}

// adding returns the expression that adds by to column on ctx's
// connection.
func adding(ctx context.Context, column string, by int64) db.Expr {
	return db.Raw(quote(db.From(ctx), column)+" + ?", by)
}

// updating writes values to the model's row, after its Updating hook when
// it has one, in a transaction with the update. With named, it reads back
// only the columns it writes, and otherwise every column. With before, the
// model as its row was, it then dispatches an [Updated] event.
func updating[T any](ctx context.Context, m *T, values db.Values, named bool, before *T) error {
	s := schemaOf[T]()
	v := reflect.ValueOf(m).Elem()
	write := func(ctx context.Context, values db.Values) error {
		if len(values) == 0 {
			return nil
		}
		var returned []string
		if named {
			for column := range values {
				if column := jsonColumn(column); !slices.Contains(returned, column) {
					returned = append(returned, column)
				}
			}
			slices.Sort(returned)
		}
		if err := s.update(ctx, v, values, returned); err != nil || before == nil {
			return err
		}

		return dispatcher(ctx).Dispatch(ctx, Updated[T]{Model: *m, Changes: s.changes(reflect.ValueOf(before).Elem(), v, values)})
	}

	hook, ok := v.Addr().Interface().(UpdatingHook)
	if !ok {
		return write(ctx, values)
	}

	return db.Transaction(ctx, func(ctx context.Context) error {
		values := maps.Clone(values)
		if err := hook.Updating(ctx, values); err != nil {
			return err
		}
		values = s.expand(values)
		for column := range values {
			s.field(jsonColumn(column))
		}

		return write(ctx, values)
	})
}

// Delete deletes the model's row. A row that's already gone is a
// [*db.NotFoundError]. A model with a Deleting method runs it first, in a
// transaction with the delete, as [DeletingHook] describes. Delete then
// dispatches a [Deleted] event.
func Delete[T any](ctx context.Context, m *T) error {
	s := writeSchema[T]("Delete")
	remove := func(ctx context.Context) error {
		deleted, err := db.Table(s.table).Where(s.key.Column, "=", s.keyOf(reflect.ValueOf(m).Elem())).Delete(ctx)
		if err == nil && deleted == 0 {
			return &db.NotFoundError{Table: s.table}
		}
		if err != nil {
			return err
		}

		return dispatcher(ctx).Dispatch(ctx, Deleted[T]{Model: *m})
	}

	hook, ok := any(m).(DeletingHook)
	if !ok {
		return remove(ctx)
	}

	return db.Transaction(ctx, func(ctx context.Context) error {
		if err := hook.Deleting(ctx); err != nil {
			return err
		}

		return remove(ctx)
	})
}

// Is reports whether a and b are the same row: each has an ID, and the IDs
// are equal. It ignores their other fields, so a model you changed is
// still the row you read. A model doesn't know the connection it was read
// from, so compare models of one database:
//
//	fromAuthor := model.Is(comment.User, post.User)
//
// A nil model is no row, so it is no other model either.
func Is[T any](a, b *T) bool {
	if a == nil || b == nil {
		return false
	}
	s := schemaOf[T]()
	ka, okA := keyValue(s.key.Value(reflect.ValueOf(a).Elem()))
	kb, okB := keyValue(s.key.Value(reflect.ValueOf(b).Elem()))

	return okA && okB && !reflect.ValueOf(ka).IsZero() && keyString(ka) == keyString(kb)
}

// Replicate returns a copy of m to create as a new row, such as a billing
// address that matches the shipping address. The copy has a zero ID and
// zero timestamps, so [Create] gives it its own, and holds none of m's
// relationships or counts, which belong to m's row:
//
//	billing := model.Replicate(shipping)
//	billing.Kind = "billing"
//	err := model.Create(ctx, &billing)
//
// To leave a column out of the copy, set its field to the zero value, and
// the new row takes the column's default or NULL.
func Replicate[T any](m T) T {
	s := writeSchema[T]("Replicate")
	v := WithoutRelations(reflect.ValueOf(m))
	for _, f := range []*field{&s.key, s.createdAt, s.updatedAt} {
		if f != nil {
			unshared(v, f.Index).SetZero()
		}
	}

	return v.Interface().(T)
}

// unshared returns the field of v at index, after pointing each embedded
// pointer on the way to it at a copy, so setting the field leaves the
// struct that v shares the pointer with as it was.
func unshared(v reflect.Value, index []int) reflect.Value {
	for i, x := range index {
		if i > 0 && v.Kind() == reflect.Pointer {
			copied := reflect.New(v.Type().Elem())
			if !v.IsNil() {
				copied.Elem().Set(v.Elem())
			}
			v.Set(copied)
			v = copied.Elem()
		}
		v = v.Field(x)
	}

	return v
}

// Refresh reads the model's row again, such as after a query changed it,
// and reloads the relationships the model holds, so a post that holds its
// comments holds the comments the database has now. A row that's gone is a
// [*db.NotFoundError], and leaves the model as it was.
func Refresh[T any](ctx context.Context, m *T) error {
	s := writeSchema[T]("Refresh")
	var held []string
	v := reflect.ValueOf(m).Elem()
	for _, r := range s.relations {
		if field := v.FieldByIndex(r.index); !field.IsNil() {
			held = append(held, r.name)
		}
	}
	fresh, err := Query[T]().With(held...).Where(s.key.Column, "=", s.keyOf(v)).First(ctx)
	if err == nil {
		*m = fresh
	}

	return err
}

// Fresh reads the model's row again into a new model, and leaves m as it
// is, such as to compare a model with the row that another request
// changed. It loads no relationships. A row that's gone is a
// [*db.NotFoundError].
func Fresh[T any](ctx context.Context, m *T) (T, error) {
	s := writeSchema[T]("Fresh")

	return Query[T]().Where(s.key.Column, "=", s.keyOf(reflect.ValueOf(m).Elem())).First(ctx)
}

// Destroy deletes the models whose IDs are keys, such as the posts that a
// bulk action selects, and returns how many it deleted:
//
//	deleted, err := model.Destroy[Post](ctx, form.PostIDs...)
//
// It reads each model and deletes it with [Delete], in one transaction, so
// each runs its Deleting hook and dispatches its [Deleted] event. A key
// with no row is skipped. To delete rows without reading them, call
// Delete on a query.
func Destroy[T any, K any](ctx context.Context, keys ...K) (int64, error) {
	s := writeSchema[T]("Destroy")
	if len(keys) == 0 {
		return 0, nil
	}

	var deleted int64
	err := db.Transaction(ctx, func(ctx context.Context) error {
		models, err := Query[T]().WhereIn(s.key.Column, keys).Get(ctx)
		if err != nil {
			return err
		}
		for i := range models {
			if err := Delete(ctx, &models[i]); err != nil {
				return err
			}
			deleted++
		}

		return nil
	})
	if err != nil {
		return 0, err
	}

	return deleted, nil
}

// Keys returns the IDs of the models, in order, such as to find the posts
// of a page of users:
//
//	posts, err := model.Query[Post]().WhereIn("user_id", model.Keys(users)).Get(ctx)
func Keys[T any](models []T) []any {
	s := schemaOf[T]()
	keys := make([]any, len(models))
	for i := range models {
		keys[i] = s.keyOf(reflect.ValueOf(&models[i]).Elem())
	}

	return keys
}

// FirstOrCreate returns the first model whose columns equal attributes, or
// creates one from attributes and values when none does, and dispatches a
// [Created] event for it. created reports whether it created the model,
// such as to send a welcome email only to a new user:
//
//	user, created, err := model.FirstOrCreate[User](ctx, db.Values{"email": email}, db.Values{"name": name})
//
// The new row gets the timestamps and the database's defaults. Give the
// attributes' columns a unique index: when two requests both find no row,
// the second insert fails on the index, and FirstOrCreate returns the row
// the first one inserted, with created false.
func FirstOrCreate[T any](ctx context.Context, attributes, values db.Values) (m T, created bool, err error) {
	s := schemaOf[T]()
	query := Query[T]()
	for _, column := range slices.Sorted(maps.Keys(attributes)) {
		query = query.Where(column, "=", attributes[column])
	}
	values = s.expand(values)
	for column := range values {
		s.field(column)
	}

	m, err = query.First(ctx)
	if !errors.Is(err, sql.ErrNoRows) {
		return m, false, err
	}

	row := maps.Clone(s.expand(attributes))
	if row == nil {
		row = db.Values{}
	}
	maps.Copy(row, values)
	at := stampTime(ctx)
	for _, f := range []*field{s.createdAt, s.updatedAt} {
		if f == nil {
			continue
		}
		if _, set := row[f.Column]; !set {
			row[f.Column] = at
		}
	}

	// On PostgreSQL a failed statement ends the transaction it's in, so
	// inside one the insert runs in a savepoint. A Creating hook runs in a
	// transaction with the insert.
	insert := func(ctx context.Context) error {
		v := reflect.ValueOf(&m).Elem()
		row, err := s.creating(ctx, v, row)
		if err != nil {
			return err
		}
		if err := s.insert(ctx, v, row); err != nil {
			return err
		}

		return dispatcher(ctx).Dispatch(ctx, Created[T]{Model: m})
	}
	if _, hooked := any(&m).(CreatingHook); hooked || db.From(ctx).InTransaction() {
		err = db.Transaction(ctx, insert)
	} else {
		err = insert(ctx)
	}
	if db.IsUniqueViolation(err) {
		// MySQL's plain reads in a transaction see the rows as of its first
		// read, so only a locking read sees the row another request committed.
		if existing, findErr := query.SharedLock().First(ctx); findErr == nil {
			return existing, false, nil
		}
	}

	return m, err == nil, err
}

// UpdateOrCreate updates the first model whose columns equal attributes
// with values, as [Update] does, or creates one from attributes and values
// when none does, as [FirstOrCreate] does. created reports whether it
// created the model.
func UpdateOrCreate[T any](ctx context.Context, attributes, values db.Values) (m T, created bool, err error) {
	m, created, err = FirstOrCreate[T](ctx, attributes, values)
	if err != nil || created || len(values) == 0 {
		return m, created, err
	}

	return m, false, Update(ctx, &m, values)
}

// Upsert inserts the models, and updates the rows that already exist
// instead. unique names the columns that identify a row, which need a
// unique index, and update names the columns to set from the model. With
// no update columns, it sets every column but the ID, created_at, and
// unique's. It sets the timestamps that aren't set, and updated_at on the
// rows it updates. It returns the rows affected, as the database counts
// them.
//
// The ID and the db:",default" fields are left out of the insert when
// they're zero in every model.
func Upsert[T any](ctx context.Context, models []T, unique []string, update ...string) (int64, error) {
	s := writeSchema[T]("Upsert")
	for _, column := range slices.Concat(unique, update) {
		s.field(column)
	}
	if len(models) == 0 {
		return 0, nil
	}

	columns, rows := rowsOf(ctx, s, models)
	if len(update) == 0 {
		update = []string{}
		for _, f := range columns {
			if f.Column != s.key.Column && (s.createdAt == nil || f.Column != s.createdAt.Column) && !slices.Contains(unique, f.Column) {
				update = append(update, f.Column)
			}
		}
	}
	if s.updatedAt != nil && !slices.Contains(update, s.updatedAt.Column) {
		update = append(slices.Clip(update), s.updatedAt.Column)
	}

	return db.Table(s.table).Upsert(ctx, rows, unique, update)
}

// InsertMany inserts the models with multi-row inserts, in one
// transaction, for writing many rows fast, such as in a seeder:
//
//	err := model.InsertMany(ctx, comments)
//
// It runs no hooks, dispatches no events, and leaves the models as they
// were, so their IDs stay zero. It sets each row's timestamps to the
// current time, unless the model sets them. The ID and the db:",default"
// fields are left out when they're zero in every model. Each statement
// binds at most 30,000 values, below every supported database's limit.
func InsertMany[T any](ctx context.Context, models []T) error {
	s := writeSchema[T]("InsertMany")
	if len(models) == 0 {
		return nil
	}

	columns, rows := rowsOf(ctx, s, models)
	size := max(1, maxBindings/max(1, len(columns)))

	return db.Transaction(ctx, func(ctx context.Context) error {
		for chunk := range slices.Chunk(rows, size) {
			if err := db.Table(s.table).Insert(ctx, chunk...); err != nil {
				return err
			}
		}

		return nil
	})
}

// maxBindings is the most values InsertMany binds in one statement.
// SQLite allows 32,766, and PostgreSQL and MySQL 65,535.
const maxBindings = 30_000

// rowsOf returns the rows that insert the models, with their timestamps
// set unless they're set, and the columns that every row has. The ID and
// the db:",default" fields are left out when they're zero in every model.
func rowsOf[T any](ctx context.Context, s *schema, models []T) ([]field, []db.Values) {
	at := stampTime(ctx)
	stamped := make([]reflect.Value, len(models))
	for i := range models {
		v := reflect.New(reflect.TypeFor[T]()).Elem()
		v.Set(reflect.ValueOf(models[i]))
		stamp(v, s.createdAt, at, true)
		stamp(v, s.updatedAt, at, true)
		stamped[i] = v
	}

	var columns []field
	for _, f := range s.fields {
		optional := f.fallback || f.Column == s.key.Column
		if !optional || slices.ContainsFunc(stamped, func(v reflect.Value) bool { return !f.Value(v).IsZero() }) {
			columns = append(columns, f)
		}
	}

	rows := make([]db.Values, len(stamped))
	for i, v := range stamped {
		rows[i] = db.Values{}
		for _, f := range columns {
			rows[i][f.Column] = f.Value(v).Interface()
		}
	}

	return columns, rows
}

// requireID returns an error for a model without an ID, which has no row
// to write yet.
func (s *schema) requireID(v reflect.Value, operation string) error {
	if s.key.Value(v).IsZero() {
		return fmt.Errorf("model: %s writes a %s that exists, but this one's ID is zero: insert it with model.Create", operation, s.name)
	}

	return nil
}

// insert inserts values as a row and scans the stored row into v. PostgreSQL
// and SQLite return it from the insert. MySQL and MariaDB read it back by
// its ID.
func (s *schema) insert(ctx context.Context, v reflect.Value, values db.Values) error {
	conn := db.From(ctx)
	values, err := s.encrypting(values)
	if err != nil {
		return err
	}

	columns := slices.Sorted(maps.Keys(values))
	marks := make([]string, len(columns))
	var args []any
	for i, column := range columns {
		marks[i], args = operand(values[column], args)
	}
	statement := "insert into " + quote(conn, s.table) + " (" + quoteAll(conn, columns) + ") values (" + strings.Join(marks, ", ") + ")"
	if len(columns) == 0 && conn.Dialect() != db.MySQL && conn.Dialect() != db.MariaDB {
		statement = "insert into " + quote(conn, s.table) + " default values"
	}

	if returns(conn) {
		return conn.SelectOne(ctx, v.Addr().Interface(), statement+" returning *", args...)
	}

	result, err := conn.Exec(ctx, statement, args...)
	if err != nil {
		return err
	}
	key, ok := values[s.key.Column]
	if !ok {
		if key, err = result.LastInsertId(); err != nil {
			return err
		}
	}

	return db.Table(s.table).Where(s.key.Column, "=", key).First(ctx, v.Addr().Interface())
}

// update sets values on the model's row and scans the returned columns of
// the stored row into v. Nil returned means every column.
func (s *schema) update(ctx context.Context, v reflect.Value, values db.Values, returned []string) error {
	conn := db.From(ctx)
	values, err := s.encrypting(values)
	if err != nil {
		return err
	}

	key := s.keyOf(v)
	if slices.ContainsFunc(slices.Collect(maps.Keys(values)), func(c string) bool { return c != jsonColumn(c) }) {
		// A write to a key of a JSON column, as in options->theme, sets the
		// key in SQL, as a query's update does, so the row is read back.
		changed, err := db.Table(s.table).Where(s.key.Column, "=", key).Update(ctx, values)
		if err == nil && changed == 0 {
			return &db.NotFoundError{Table: s.table}
		}
		if err != nil {
			return err
		}
		query := db.Table(s.table).Where(s.key.Column, "=", key)
		if returned != nil {
			query = query.Select(returned...)
		}

		return query.First(ctx, v.Addr().Interface())
	}

	columns := slices.Sorted(maps.Keys(values))
	sets := make([]string, len(columns))
	var args []any
	for i, column := range columns {
		var mark string
		mark, args = operand(values[column], args)
		sets[i] = quote(conn, column) + " = " + mark
	}
	statement := "update " + quote(conn, s.table) + " set " + strings.Join(sets, ", ") + " where " + quote(conn, s.key.Column) + " = ?"
	args = append(args, key)

	if returns(conn) {
		list := "*"
		if returned != nil {
			list = quoteAll(conn, returned)
		}
		err := conn.SelectOne(ctx, v.Addr().Interface(), statement+" returning "+list, args...)
		if errors.Is(err, sql.ErrNoRows) {
			return &db.NotFoundError{Table: s.table}
		}
		return err
	}

	if _, err := conn.Exec(ctx, statement, args...); err != nil {
		return err
	}
	query := db.Table(s.table).Where(s.key.Column, "=", key)
	if returned != nil {
		query = query.Select(returned...)
	}

	return query.First(ctx, v.Addr().Interface())
}

// returns reports whether the database returns the rows a write changes.
// MariaDB returns inserted rows but not updated ones, so it reads them back
// as MySQL does.
func returns(conn *db.DB) bool {
	return conn.Dialect() == db.Postgres || conn.Dialect() == db.SQLite
}

// operand returns the SQL for a value, a placeholder or a [db.Expr], and
// appends its arguments.
func operand(value any, args []any) (string, []any) {
	if expr, ok := value.(db.Expr); ok {
		return expr.SQL, append(args, expr.Args...)
	}

	return "?", append(args, value)
}

func quote(conn *db.DB, identifier string) string {
	return conn.Dialect().Quote(identifier)
}

func quoteAll(conn *db.DB, identifiers []string) string {
	quoted := make([]string, len(identifiers))
	for i, identifier := range identifiers {
		quoted[i] = quote(conn, identifier)
	}

	return strings.Join(quoted, ", ")
}

// dispatcher returns the event dispatcher of the application that ctx
// carries, or nil, which dispatches to no listener, when ctx carries a
// connection but no application.
func dispatcher(ctx context.Context) *event.Dispatcher {
	if app, ok := scope.Find[interface{ Events() *event.Dispatcher }](ctx); ok {
		return app.Events()
	}

	return nil
}
