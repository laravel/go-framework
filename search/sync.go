package search

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"time"

	"go.laravel.com/cache"
	"go.laravel.com/db"
	"go.laravel.com/event"
	"go.laravel.com/internal/hooks"
	"go.laravel.com/internal/scope"
	"go.laravel.com/model"
	"go.laravel.com/queue"
)

const (
	// lockTTL is how long a row's sync may hold the row's lock.
	lockTTL = time.Minute
	// lockWait is how long an inline sync waits for another sync of the
	// row to finish.
	lockWait = 10 * time.Second
)

// backoff is how long a failed queued sync waits before each retry, so it
// outlasts an engine that's down for a moment. The last delay repeats.
var backoff = []time.Duration{time.Second, 5 * time.Second, 30 * time.Second}

// A write is what a model event says about the model it carries.
type write int

const (
	created write = iota
	updated
	deleted
)

// eventOf returns the index of the model whose model.Created, model.Updated,
// or model.Deleted event has the type t, and which of them it is.
func (s *Searcher) eventOf(t reflect.Type) (*index, write, bool) {
	if t.Kind() != reflect.Struct || t.PkgPath() != modelPackage {
		return nil, 0, false
	}
	m, ok := t.FieldByName("Model")
	if !ok {
		return nil, 0, false
	}
	ix, ok := s.byType[m.Type]
	if !ok {
		return nil, 0, false
	}
	for prefix, w := range map[string]write{"Created[": created, "Updated[": updated, "Deleted[": deleted} {
		if strings.HasPrefix(t.Name(), prefix) {
			return ix, w, true
		}
	}

	return nil, 0, false
}

// Listener returns the listener that syncs each searchable model's index
// after model.Create, model.Update, model.Save, and model.Delete commit.
// laravel.New registers it. A failed sync doesn't fail the write, whose row
// is already saved: the listener reports the error to the application that
// the context carries, or logs it, and the event's other listeners run.
func (s *Searcher) Listener() event.Listener {
	listener := event.Listen(s.written).ContinueOnError()

	return hooks.OnlyEvents(listener, func(t reflect.Type) bool {
		_, _, ok := s.eventOf(t)
		return ok
	}).(event.Listener)
}

// syncs reports whether a sync of ix does anything: it doesn't on the
// discard engine, which keeps nothing, so a sync there embeds nothing, nor on
// the database engine, unless the model has an embedding field to fill.
func (s *Searcher) syncs(ix *index) bool {
	switch s.engine().(type) {
	case Discard:
		return false
	case nil:
		return ix.embeds()
	}

	return true
}

// written syncs the model that a model event carries.
func (s *Searcher) written(ctx context.Context, e any) error {
	if ctx.Value(mutedKey{}) != nil {
		return nil
	}
	ix, w, _ := s.eventOf(reflect.TypeOf(e))
	if !s.syncs(ix) {
		return nil
	}
	m := reflect.ValueOf(e).FieldByName("Model")
	if w == updated && !ix.changed(e) {
		return nil
	}

	key := m.FieldByIndex(ix.Key.path).Interface()
	if err := s.syncOne(ctx, ix, key); err != nil {
		// --fresh empties the index and embeds every row again, so only a
		// model that embeds needs it...
		fresh := ""
		if _, embeds := ix.Embedding(); embeds {
			fresh = fmt.Sprintf(", or `search:import --fresh %s` to embed every row again", ix.Model.Name())
		}
		report(ctx, fmt.Errorf("search: the write of %s %v is saved, but syncing it failed, so the index may not have it; sync the row again with search.Sync, or run `search:import %s`%s: %w", ix.Model, key, ix.Model.Name(), fresh, err))
	}

	return nil
}

// report reports err to the application that ctx carries, or logs it.
func report(ctx context.Context, err error) {
	if app, ok := scope.Find[interface{ Report(context.Context, error) }](ctx); ok {
		app.Report(ctx, err)

		return
	}
	slog.ErrorContext(ctx, err.Error())
}

// changed reports whether the model.Updated event e changes what the index
// holds for its model.
func (ix *index) changed(e any) bool {
	if ix.needsReindex {
		return ix.callNeedsReindex(e)
	}
	// Go's query conditions are closures, so the columns SearchIndexed reads
	// are unknown, and any update may move the row in or out of the index.
	// A document and an embedding input read columns Laravel can't see
	// either...
	if ix.indexed != nil || ix.doc != nil || ix.embeddingInput {
		return true
	}
	changes := reflect.ValueOf(e).FieldByName("Changes").Interface().([]model.Change)

	return slices.ContainsFunc(changes, func(c model.Change) bool {
		_, tagged := ix.Field(c.Column)
		return tagged
	})
}

// callNeedsReindex calls the model's SearchNeedsReindex with e.
func (ix *index) callNeedsReindex(e any) bool {
	m := reflect.New(ix.Model)
	m.Elem().Set(reflect.ValueOf(e).FieldByName("Model"))

	return m.MethodByName("SearchNeedsReindex").Call([]reflect.Value{reflect.ValueOf(e)})[0].Bool()
}

// syncOne makes the index match the database for the row with key: queued
// and debounced with SEARCH_QUEUE, or now under the row's lock.
func (s *Searcher) syncOne(ctx context.Context, ix *index, key any) error {
	if s.cfg.Queue {
		job, err := newSyncJob(ix, []any{key})
		if err != nil {
			return err
		}
		job.Options = queue.Options{DebounceFor: s.cfg.DebounceFor, MaxWait: s.cfg.MaxWait, RetryFor: 10 * time.Minute, Backoff: backoff}
		job.RetryUntil = scope.Now(ctx).Add(job.Options.RetryFor)
		_, err = queue.Dispatch(ctx, job)

		return err
	}

	return cache.Lock(ctx, ix.lockName(key), lockTTL).BlockRun(ctx, lockWait, func() error {
		return s.apply(ctx, ix, []any{key}, false)
	})
}

// syncMany makes the index match the database for the rows with keys, at
// most chunkSize of them, without the rows' locks or debouncing: queued as
// one job with SEARCH_QUEUE, or now. With keep, it embeds only the rows
// without an embedding.
func (s *Searcher) syncMany(ctx context.Context, ix *index, keys []any, keep bool) error {
	if !s.cfg.Queue {
		return s.apply(ctx, ix, keys, keep)
	}
	job, err := newSyncJob(ix, keys)
	if err != nil {
		return err
	}
	job.KeepEmbeddings = keep
	job.Options = queue.Options{Tries: 10, Backoff: backoff}
	_, err = queue.Dispatch(ctx, job)

	return err
}

// lockName names the lock that a sync of the row with key holds.
func (ix *index) lockName(key any) string {
	return fmt.Sprintf("laravel:search:%s:%v", ix.Name, key)
}

// apply reads the rows with keys through the model's SearchIndexed, sends
// the rows it finds to the engine, and removes the keys it doesn't find
// from the index. For a model with an embedding field, it embeds the rows it
// finds first, in batches of 100, and stores their embeddings: with keep,
// only the rows without one. On the database engine, that's all it does.
func (s *Searcher) apply(ctx context.Context, ix *index, keys []any, keep bool) error {
	engine := s.engine()
	if !s.syncs(ix) || len(keys) == 0 {
		return nil
	}
	// The row was just written, so a replica may not have it yet...
	ctx = db.From(ctx).Writer().Context(ctx)
	rows, err := ix.read(ctx, keys)
	if err != nil {
		return err
	}

	var documents []Document
	found := map[string]bool{}
	for i := range rows.Len() {
		document, err := ix.documentFor(ctx, rows.Index(i))
		if err != nil {
			return err
		}
		documents = append(documents, document)
		found[keyString(document.Key)] = true
	}
	if ix.embeds() {
		if err := s.embedRows(ctx, ix, rows, documents, keep); err != nil {
			return err
		}
	}
	if engine == nil {
		return nil
	}
	var missing []any
	for _, key := range keys {
		if !found[keyString(key)] {
			missing = append(missing, value(key))
		}
	}
	if len(documents) > 0 {
		if err := engine.Upsert(ctx, &ix.Index, documents); err != nil {
			return err
		}
	}
	if len(missing) > 0 {
		return engine.Delete(ctx, &ix.Index, missing)
	}

	return nil
}

// read returns the rows with keys that the index holds, as a []T: through
// the model's SearchIndexed, with its eager loads, when it has one.
func (ix *index) read(ctx context.Context, keys []any) (reflect.Value, error) {
	if ix.indexed != nil {
		return hooks.ModelRows(ctx, ix.Model, "SearchIndexed", ix.keyColumn(), keys)
	}

	return model.FindAll(ctx, ix.Model, keys)
}

// documentFor returns the document that the index holds for the model m:
// its tagged fields, or those of the document its SearchDocument returns.
func (ix *index) documentFor(ctx context.Context, m reflect.Value) (Document, error) {
	if ix.doc == nil {
		return ix.document(m, m), nil
	}
	receiver := reflect.New(ix.Model)
	receiver.Elem().Set(m)
	out := receiver.MethodByName("SearchDocument").Call([]reflect.Value{reflect.ValueOf(ctx)})
	if err, _ := out[1].Interface().(error); err != nil {
		return Document{}, fmt.Errorf("search: %s's SearchDocument for the key %v: %w", ix.Model, m.FieldByIndex(ix.Key.path).Interface(), err)
	}

	return ix.document(m, out[0]), nil
}

// keyString returns a key as text, so keys of different Go types that an
// index holds alike, such as int and int64, compare equal.
func keyString(key any) string {
	return fmt.Sprint(value(key))
}

// rows returns a query of the rows the index holds: the model's rows that
// its SearchIndexed keeps.
func (ix *index) rows() *db.Query {
	q := db.Table(ix.table).Select(ix.table + ".*")
	if ix.indexed != nil {
		q = ix.indexed(q)
	}

	return q
}

// keyColumn returns the key's column, with the model's table.
func (ix *index) keyColumn() string {
	return ix.table + "." + ix.Key.Column
}

// eachChunk calls fn with the keys that q, a query selecting the key
// column, reads, at most chunkSize at a time, in key order.
func (ix *index) eachChunk(ctx context.Context, q *db.Query, fn func(keys []any) error) error {
	q = q.Reorder().OrderBy(ix.keyColumn()).Limit(chunkSize)
	var last any
	for {
		page := q
		if last != nil {
			page = page.Where(ix.keyColumn(), ">", last)
		}
		keys := reflect.New(reflect.SliceOf(ix.Key.goType))
		if err := page.GetInto(ctx, keys.Interface()); err != nil {
			return err
		}
		n := keys.Elem().Len()
		if n == 0 {
			return nil
		}
		chunk := make([]any, n)
		for i := range n {
			chunk[i] = keys.Elem().Index(i).Interface()
		}
		if err := fn(chunk); err != nil {
			return err
		}
		if n < chunkSize {
			return nil
		}
		last = chunk[n-1]
	}
}

// Sync makes the index match the database for the rows of models: a model
// or a pointer to one, a slice of models, or a model query. Use it after
// writes that dispatch no model events, such as a query's Update or Insert:
//
//	err := search.Sync(ctx, model.Query[models.Post]().WhereEq("user_id", user.ID))
//
// Sync reads each row through the model's SearchIndexed when it runs, so it
// sends the rows SearchIndexed returns and removes the others from the index.
// A query reads only the rows that still exist, so after a query's Delete,
// pass the deleted models, or their keys to [SyncKeys]. Sync handles 500 rows
// at a time, and with SEARCH_QUEUE it queues a job for each 500 rows instead.
// For a model with an embedding field, Sync embeds the rows again and stores
// their embeddings, which is all it does on the database engine. On the
// database engine, Sync does nothing for other models, because it keeps no
// index.
//
// Sync panics if ctx doesn't carry an application scope, and returns an
// error when models isn't a searchable model, a slice of one, or a query of
// one.
func Sync(ctx context.Context, models any) error {
	s := from(ctx, "search.Sync")
	v := reflect.ValueOf(models)
	if q, ok := models.(interface {
		Select(columns ...string) *db.Query
	}); ok {
		// A *model.Builder[T]'s Get returns a []T...
		ix, err := s.index(v.MethodByName("Get").Type().Out(0).Elem())
		if err != nil || !s.syncs(ix) {
			return err
		}

		return ix.eachChunk(ctx, q.Select(ix.Key.Column), func(keys []any) error {
			return s.syncMany(ctx, ix, keys, false)
		})
	}
	for v.Kind() == reflect.Pointer {
		v = v.Elem()
	}
	var list []reflect.Value
	t := v.Type()
	if v.Kind() == reflect.Slice || v.Kind() == reflect.Array {
		t = t.Elem()
		for i := range v.Len() {
			list = append(list, v.Index(i))
		}
	} else {
		list = []reflect.Value{v}
	}
	ix, err := s.index(t)
	if err != nil || !s.syncs(ix) {
		return err
	}
	keys := make([]any, len(list))
	for i, m := range list {
		keys[i] = m.FieldByIndex(ix.Key.path).Interface()
	}

	return s.syncKeys(ctx, ix, keys)
}

// SyncKeys makes the index of T match the database for the rows with keys, a
// slice of T's key type, such as the keys of rows a query deleted:
//
//	ids, err := model.Query[models.Post]().WhereEq("user_id", user.ID).Pluck[int64](ctx, "id")
//	// Delete the posts...
//	err = search.SyncKeys[models.Post](ctx, ids)
//
// It syncs the rows as [Sync] does, and removes the keys whose rows are gone.
func SyncKeys[T any](ctx context.Context, keys any) error {
	s := from(ctx, "search.SyncKeys")
	ix, err := s.index(reflect.TypeFor[T]())
	if err != nil || !s.syncs(ix) {
		return err
	}
	v := reflect.ValueOf(keys)
	if v.Kind() != reflect.Slice && v.Kind() != reflect.Array {
		return fmt.Errorf("search: SyncKeys takes a slice of %s's keys, such as []%s, but got %s", ix.Model, ix.Key.goType, describe(keys))
	}
	all := make([]any, v.Len())
	for i := range v.Len() {
		key := reflect.ValueOf(v.Index(i).Interface())
		if !key.IsValid() || !key.Type().ConvertibleTo(ix.Key.goType) || isInteger(ix.Key.goType) != isInteger(key.Type()) {
			return fmt.Errorf("search: SyncKeys takes a slice of %s's keys, which are %s, but got %s", ix.Model, article(ix.Key.goType.String()), describe(v.Index(i).Interface()))
		}
		all[i] = key.Convert(ix.Key.goType).Interface()
	}

	return s.syncKeys(ctx, ix, all)
}

// syncKeys syncs the rows with keys: one row as a model write's sync, and
// more 500 at a time.
func (s *Searcher) syncKeys(ctx context.Context, ix *index, keys []any) error {
	if len(keys) == 1 {
		return s.syncOne(ctx, ix, keys[0])
	}
	for chunk := range slices.Chunk(keys, chunkSize) {
		if err := s.syncMany(ctx, ix, chunk, false); err != nil {
			return err
		}
	}

	return nil
}

// syncJob syncs an index with the rows of keys. A job with one key is a
// model write's sync, debounced and locked by its row. A job with more is a
// chunk of a bulk sync.
type syncJob struct {
	Model string `json:"model"`
	// Index is the model's index, with the application's prefix, which
	// keeps two applications' syncs of a row from replacing each other.
	Index string           `json:"index"`
	Keys  []jsontext.Value `json:"keys"`
	// KeepEmbeddings embeds only the rows without an embedding, as
	// search:import does.
	KeepEmbeddings bool `json:"keep_embeddings,omitzero"`
	// RetryUntil is when a model write's sync stops retrying, its
	// Options.RetryFor after it was dispatched.
	RetryUntil time.Time     `json:"retry_until,omitzero"`
	Options    queue.Options `json:"options,omitzero"`
}

// Jobs returns a value of each job type that searching queues, which
// laravel.New registers.
func Jobs() []any {
	return []any{syncJob{}}
}

func newSyncJob(ix *index, keys []any) (syncJob, error) {
	job := syncJob{Model: ix.name(), Index: ix.Name, Keys: make([]jsontext.Value, len(keys))}
	for i, key := range keys {
		encoded, err := json.Marshal(key)
		if err != nil {
			return job, fmt.Errorf("search: the key %v of %s couldn't be encoded: %w", key, ix.Model, err)
		}
		job.Keys[i] = encoded
	}

	return job, nil
}

func (syncJob) JobName() string { return "laravel.search.sync" }

func (j syncJob) JobOptions() queue.Options { return j.Options }

// DebounceID debounces a model write's sync by its index and key, as the
// row's lock is named. Only a write's sync, which has one key, sets
// DebounceFor.
func (j syncJob) DebounceID() string {
	keys := make([]string, len(j.Keys))
	for i, key := range j.Keys {
		keys[i] = string(key)
	}

	return j.Index + ":" + strings.Join(keys, ",")
}

func (j syncJob) Handle(ctx context.Context) error {
	s := from(ctx, "search.Sync")
	ix, err := s.lookup(j.Model)
	if err != nil {
		return queue.Fail(err)
	}
	keys := make([]any, len(j.Keys))
	for i, raw := range j.Keys {
		key := reflect.New(ix.Key.goType)
		if err := json.Unmarshal(raw, key.Interface()); err != nil {
			return queue.Fail(fmt.Errorf("search: the key %s of %s couldn't be decoded: %w", raw, ix.Model, err))
		}
		keys[i] = key.Elem().Interface()
	}
	if len(keys) != 1 {
		return j.retry(ctx, ix, s.apply(ctx, ix, keys, j.KeepEmbeddings))
	}

	// Another worker syncs the row, so this job tries again once it's
	// done, and reads the row as that sync left it...
	ran, err := cache.Lock(ctx, ix.lockName(keys[0]), lockTTL).Run(ctx, func() error {
		return s.apply(ctx, ix, keys, j.KeepEmbeddings)
	})
	if err == nil && !ran {
		return queue.Release(time.Second)
	}

	return j.retry(ctx, ix, err)
}

// retry returns how an attempt that failed with err ends: on the job's last
// try, a failure for good, which the worker reports, and before it, a
// release after the backoff, logged as a warning. An engine that's down
// fails every attempt, so reporting each would report one outage many
// times.
func (j syncJob) retry(ctx context.Context, ix *index, err error) error {
	if err == nil {
		return nil
	}
	attempt := queue.AttemptOf(ctx).Number()
	wait := j.Options.Backoff[min(attempt, len(j.Options.Backoff))-1]
	last := j.Options.Tries > 0 && attempt >= j.Options.Tries
	if !j.RetryUntil.IsZero() && !scope.Now(ctx).Add(wait).Before(j.RetryUntil) {
		last = true
	}
	if last {
		rows := fmt.Sprintf("%d rows of %s", len(j.Keys), ix.Model)
		if len(j.Keys) == 1 {
			rows = fmt.Sprintf("%s %s", ix.Model, j.Keys[0])
		}
		return queue.Fail(fmt.Errorf("search: syncing %s failed on each of its %d attempts, so the index may not match the database; run `search:import %s` once the engine answers: %w", rows, attempt, ix.Model.Name(), err))
	}
	scope.Logger(ctx).WarnContext(ctx, "search: syncing the index failed, so the sync will try again", "model", ix.Model.String(), "rows", len(j.Keys), "attempt", attempt, "retry_in", wait.String(), "error", err)

	return queue.Release(wait)
}
