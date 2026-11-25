package model

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"go.laravel.com/db"
)

// Attach links the model to the related models whose keys are given, on a
// belongs_to_many relationship, by inserting a join row for each:
//
//	err := model.Attach(ctx, &post, "tags", tag.ID)
//
// A key that's already linked gets a second join row, or fails on the join
// table's unique index. To link only the keys that aren't linked yet, use
// [Sync]. To set the join rows' other columns, use [AttachWith].
//
// When the relationship's element type holds a join row with CreatedAt or
// UpdatedAt fields, as model:"join" describes, every write of its join rows
// sets those columns to the current time, unless the values set them: an
// insert sets both, and an update sets updated_at.
func Attach[T, K any](ctx context.Context, m *T, relation string, keys ...K) error {
	join, err := joinOf(m, relation, "Attach")
	if err != nil {
		return err
	}

	return join.insert(ctx, keys, nil)
}

// AttachWith links the model to the related models whose keys are given,
// as [Attach] does, and sets the other columns of each key's join row from
// its values, such as the level of a user's role:
//
//	err := model.AttachWith(ctx, &user, "roles", map[int64]db.Values{
//		admin.ID: {"level": "owner", "expires_at": expires},
//	})
func AttachWith[T any, K comparable](ctx context.Context, m *T, relation string, links map[K]db.Values) error {
	join, err := joinOf(m, relation, "AttachWith")
	if err != nil {
		return err
	}

	return join.insert(ctx, sortedKeys(links), func(key K) db.Values { return links[key] })
}

// UpdateJoinRow sets columns of the join row that links the model to the
// related model whose key is given, such as when a user's role changes
// level:
//
//	err := model.UpdateJoinRow(ctx, &user, "roles", admin.ID, db.Values{"level": "member"})
//
// It sets updated_at too, when the relationship's join row has an
// UpdatedAt field and values doesn't name the column. When the model isn't
// linked to the key, it changes nothing.
func UpdateJoinRow[T, K any](ctx context.Context, m *T, relation string, key K, values db.Values) error {
	join, err := joinOf(m, relation, "UpdateJoinRow")
	if err != nil || len(values) == 0 {
		return err
	}

	return join.update(ctx, key, values)
}

// Detach unlinks the model from the related models whose keys are given, by
// deleting their join rows, and returns how many it deleted. To unlink
// every related model, [Sync] an empty list.
func Detach[T, K any](ctx context.Context, m *T, relation string, keys ...K) (int64, error) {
	join, err := joinOf(m, relation, "Detach")
	if err != nil || len(keys) == 0 {
		return 0, err
	}

	rows, err := join.held(ctx)
	if err != nil {
		return 0, err
	}

	return rows.WhereIn(join.relatedColumn, keys).Delete(ctx)
}

// Changes are the keys that [Sync], [SyncWith], or [Toggle] linked and
// unlinked, and the already linked keys whose join rows [SyncWith] wrote.
type Changes[K any] struct {
	Attached []K `json:"attached"`
	Detached []K `json:"detached"`
	Updated  []K `json:"updated"`
}

// Sync links the model to exactly the related models whose keys are given,
// such as the tags a form picked. It attaches the keys that aren't linked
// and detaches the linked keys that aren't given, in a transaction:
//
//	changes, err := model.Sync(ctx, &post, "tags", form.TagIDs)
//
// An empty list unlinks every related model. To set the join rows' other
// columns, use [SyncWith].
func Sync[T, K any](ctx context.Context, m *T, relation string, keys []K) (Changes[K], error) {
	return relink(ctx, m, relation, "Sync", syncing(keys, nil), nil)
}

// SyncWith links the model to exactly the related models whose keys are
// given, as [Sync] does, and sets the other columns of each key's join row
// from its values: on the rows it inserts, and on the rows it keeps:
//
//	changes, err := model.SyncWith(ctx, &user, "roles", map[int64]db.Values{
//		owner.ID:  {"level": "owner"},
//		member.ID: {"level": "member"},
//	})
func SyncWith[T any, K comparable](ctx context.Context, m *T, relation string, links map[K]db.Values) (Changes[K], error) {
	values := func(key K) db.Values { return links[key] }

	return relink(ctx, m, relation, "SyncWith", syncing(sortedKeys(links), values), values)
}

// syncing returns the change that links exactly keys: it detaches the
// linked keys that aren't in keys, attaches the keys that aren't linked,
// and keeps the rest, which it updates when values gives them any.
func syncing[K any](keys []K, values func(K) db.Values) func(linked []K) Changes[K] {
	return func(linked []K) Changes[K] {
		changes := Changes[K]{Attached: []K{}, Detached: []K{}, Updated: []K{}}
		wanted := map[string]bool{}
		for _, key := range keys {
			wanted[keyString(key)] = true
		}
		isLinked := map[string]bool{}
		for _, key := range linked {
			if wanted[keyString(key)] {
				isLinked[keyString(key)] = true
			} else {
				changes.Detached = append(changes.Detached, key)
			}
		}
		handled := map[string]bool{}
		for _, key := range keys {
			switch {
			case handled[keyString(key)]:
			case isLinked[keyString(key)]:
				if values != nil && len(values(key)) > 0 {
					changes.Updated = append(changes.Updated, key)
				}
			default:
				changes.Attached = append(changes.Attached, key)
			}
			handled[keyString(key)] = true
		}

		return changes
	}
}

// Toggle flips whether the model links to each related model whose key is
// given, such as the tags a user clicks on and off. It detaches the keys
// that are linked and attaches the others, in a transaction:
//
//	changes, err := model.Toggle(ctx, &post, "tags", []int64{tag.ID})
func Toggle[T, K any](ctx context.Context, m *T, relation string, keys []K) (Changes[K], error) {
	return relink(ctx, m, relation, "Toggle", func(linked []K) Changes[K] {
		changes := Changes[K]{Attached: []K{}, Detached: []K{}, Updated: []K{}}
		isLinked := map[string]bool{}
		for _, key := range linked {
			isLinked[keyString(key)] = true
		}
		handled := map[string]bool{}
		for _, key := range keys {
			if handled[keyString(key)] {
				continue
			}
			handled[keyString(key)] = true
			if isLinked[keyString(key)] {
				changes.Detached = append(changes.Detached, key)
			} else {
				changes.Attached = append(changes.Attached, key)
			}
		}

		return changes
	}, nil)
}

// relink reads the keys the model links to, and attaches, detaches, and
// updates the keys that change returns for them, in a transaction. The
// rows it inserts and updates get each key's values.
func relink[T, K any](ctx context.Context, m *T, relation, operation string, change func(linked []K) Changes[K], values func(K) db.Values) (Changes[K], error) {
	none := Changes[K]{Attached: []K{}, Detached: []K{}, Updated: []K{}}
	join, err := joinOf(m, relation, operation)
	if err != nil {
		return none, err
	}

	var changes Changes[K]
	err = db.Transaction(ctx, func(ctx context.Context) error {
		rows, err := join.held(ctx)
		if err != nil {
			return err
		}
		linked, err := rows.OrderBy(join.relatedColumn).Pluck[K](ctx, join.relatedColumn)
		if err != nil {
			return err
		}
		changes = change(linked)

		if len(changes.Detached) > 0 {
			if _, err := rows.WhereIn(join.relatedColumn, changes.Detached).Delete(ctx); err != nil {
				return err
			}
		}
		if err := join.insert(ctx, changes.Attached, values); err != nil {
			return err
		}
		for _, key := range changes.Updated {
			if err := join.update(ctx, key, values(key)); err != nil {
				return err
			}
		}

		return nil
	})
	if err != nil {
		return none, err
	}

	return changes, nil
}

// A join is the join table of one model's belongs_to_many, morph_to_many,
// or morphed_by_many relationship.
type join struct {
	table, parentColumn, relatedColumn string
	// key is the model's key, which its join rows hold.
	key any
	// morphColumn is a polymorphic join table's type column, and morph the
	// morph name its rows hold, or empty.
	morphColumn, morph string
	// createdAt and updatedAt are the timestamp columns that the
	// relationship's join row declares, or empty.
	createdAt, updatedAt string
	// scoped is a query of the related models of a relationship with a
	// scope, whose join rows its writes may change, or nil.
	scoped *db.Query
	// relatedKey is the related table's key column.
	relatedKey string
}

// joinFor returns the join table of r, a belongs_to_many relationship of
// the parent model whose key is given. When r's element type holds a join
// row with CreatedAt or UpdatedAt fields, its writes set those columns.
func (r *relation) joinFor(parent, related *schema, key any) join {
	j := join{table: r.joinTable(parent, related), parentColumn: r.parentColumnFor(parent), relatedColumn: r.relatedColumnFor(related), key: key}
	j.morphColumn, j.morph = r.joinMorph(parent, related)
	if related.join == nil {
		return j
	}
	for _, f := range related.join.fields {
		if f.typ != timeType && f.typ != reflect.PointerTo(timeType) {
			continue
		}
		switch f.Column {
		case "created_at":
			j.createdAt = f.Column
		case "updated_at":
			j.updatedAt = f.Column
		}
	}

	return j
}

// insert inserts a join row for each key, with the key's values when
// values isn't nil. Rows with the same columns share one statement.
func (j join) insert[K any](ctx context.Context, keys []K, values func(K) db.Values) error {
	var rows []db.Values
	at := stampTime(ctx)
	for _, key := range keys {
		row := db.Values{}
		if values != nil {
			row = maps.Clone(values(key))
			if row == nil {
				row = db.Values{}
			}
		}
		row[j.parentColumn], row[j.relatedColumn] = j.key, key
		if j.morphColumn != "" {
			row[j.morphColumn] = j.morph
		}
		for _, column := range []string{j.createdAt, j.updatedAt} {
			if _, set := row[column]; column != "" && !set {
				row[column] = at
			}
		}
		if len(rows) > 0 && !sameColumns(rows[0], row) {
			if err := db.Table(j.table).Insert(ctx, rows...); err != nil {
				return err
			}
			rows = nil
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil
	}

	return db.Table(j.table).Insert(ctx, rows...)
}

// update sets values on the join row of key, and its updated_at unless
// values sets it.
func (j join) update(ctx context.Context, key any, values db.Values) error {
	if _, set := values[j.updatedAt]; j.updatedAt != "" && !set {
		values = maps.Clone(values)
		values[j.updatedAt] = stampTime(ctx)
	}
	rows, err := j.held(ctx)
	if err != nil {
		return err
	}
	_, err = rows.Where(j.relatedColumn, "=", key).Update(ctx, values)

	return err
}

// held starts a query of the join rows that the model's relationship
// holds: every join row of the model, or with a scope, the rows of the
// related models it keeps. MySQL can't write a table that a subquery of
// the write reads, so it reads their keys first.
func (j join) held(ctx context.Context) (*db.Query, error) {
	if j.scoped == nil {
		return j.rows(), nil
	}
	keys, err := j.scoped.Pluck[any](ctx, j.relatedKey)
	if err != nil {
		return nil, err
	}

	return j.rows().WhereIn(j.relatedColumn, keys), nil
}

// rows starts a query of the model's join rows.
func (j join) rows() *db.Query {
	q := db.Table(j.table).Where(j.parentColumn, "=", j.key)
	if j.morphColumn != "" {
		q = q.Where(j.morphColumn, "=", j.morph)
	}

	return q
}

func sameColumns(a, b db.Values) bool {
	if len(a) != len(b) {
		return false
	}
	for column := range a {
		if _, ok := b[column]; !ok {
			return false
		}
	}

	return true
}

// sortedKeys returns the map's keys in order: numbers by value, and other
// keys by their text, so the rows and Changes come out the same each time.
func sortedKeys[K comparable](links map[K]db.Values) []K {
	keys := slices.Collect(maps.Keys(links))
	slices.SortFunc(keys, func(a, b K) int {
		va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
		switch {
		case va.CanInt() && vb.CanInt():
			return cmp.Compare(va.Int(), vb.Int())
		case va.CanUint() && vb.CanUint():
			return cmp.Compare(va.Uint(), vb.Uint())
		}

		return cmp.Compare(keyString(a), keyString(b))
	})

	return keys
}

// joinOf returns the join table of m's relationship. It panics when the
// relationship has no join table, and returns an error when m has no ID
// yet.
func joinOf[T any](m *T, relation, operation string) (join, error) {
	s := schemaOf[T]()
	r := s.relation(relation)
	if !r.kind.joined() {
		panic(fmt.Sprintf("model: %s writes a join table, but %s's %s is a %s relationship, not belongs_to_many, morph_to_many, or morphed_by_many", operation, s.name, relation, r.kind))
	}
	v := reflect.ValueOf(m).Elem()
	if err := s.requireID(v, operation); err != nil {
		return join{}, err
	}

	related := schemaFor(r.related)
	j := r.joinFor(s, related, s.keyOf(v))
	if r.scope != "" {
		j.scoped = r.rows(s, related, nil).Where(r.keys(s, related).remote, "=", j.key)
		j.relatedKey = related.table + "." + related.key.Column
	}

	return j, nil
}
