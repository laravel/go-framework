// Package search searches models by the text of their fields.
//
// Tag the fields that a search matches, filters, or sorts with search struct
// tags, and list the model in laravel.Options.Searchable:
//
//	type Post struct {
//		ID        int64     `json:"id"`
//		UserID    int64     `json:"user_id" search:"filter"`
//		Title     string    `json:"title" search:"text,weight=3"`
//		Body      string    `json:"body" search:"fulltext"`
//		Published bool      `json:"published" search:"filter"`
//		CreatedAt time.Time `json:"created_at" search:"filter,sort"`
//		UpdatedAt time.Time `json:"updated_at"`
//	}
//
// Then search with [Query], which takes the same filters and orders as a
// model query:
//
//	posts, err := search.Query[models.Post](r.Query("q")).WhereEq("published", true).Paginate(r, r.Page(15))
//
// The tags are text (matched anywhere in the field), prefix (matched from the
// field's start), and fulltext (matched by words, through the database's
// full-text index), which say how a search matches a string field; weight=N,
// which ranks a text field's matches above lighter fields' on engines that
// rank; filter, for fields a search filters by; and sort, for fields it sorts
// by. Tags combine, as in search:"filter,sort". The model's key is always in
// the index, and searches may filter by it without a tag.
//
// A model may also define these methods:
//
//   - SearchIndex() string names the index, which is otherwise the model's
//     table, after SEARCH_PREFIX.
//   - SearchIndexed(q *model.Builder[Post]) *model.Builder[Post] filters the
//     rows the index holds, such as only published posts. Searches return only
//     these rows.
//   - SearchNeedsReindex(e model.Updated[Post]) bool reports whether an update
//     changes what the index holds. Without it, an update syncs the model when
//     it changes a tagged field, or always when the model has SearchIndexed.
//
// The database engine, the default, searches each model's table directly.
// Other engines keep an index, which Laravel syncs after each model.Create,
// model.Update, model.Save, and model.Delete commits, as [Sync] describes.
package search

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/internal/fake"
	"go.laravel.com/internal/hooks"
	"go.laravel.com/internal/scope"
	"go.laravel.com/internal/searchengine"
	"go.laravel.com/model"
)

// ErrEmptyQuery matches the error of a search whose query is empty or blank,
// with [errors.Is]. List the rows with a model query when the search box is
// empty, and call [Query] only when there's something to search for.
var ErrEmptyQuery = errors.New("search: the search needs search terms, and they're empty")

// emptyQueryError is the error of a search of model whose query is empty or
// blank, which matches [ErrEmptyQuery].
type emptyQueryError struct {
	model reflect.Type
}

func (e emptyQueryError) Error() string {
	return fmt.Sprintf("search: `search.Query[%[1]s]` needs search terms, and they're empty; handle an empty query before calling `search.Query`, such as by listing the rows with `model.Query[%[1]s]()`", e.model)
}

func (emptyQueryError) Is(target error) bool {
	return target == ErrEmptyQuery
}

// chunkSize is how many keys a bulk sync reads, sends, and queues at once.
const chunkSize = 500

// Config configures a [Searcher] created by [New]. The laravel package builds
// it from the application's configuration and options.
type Config struct {
	// Models lists a zero value of each searchable model type, such as
	// models.Post{}.
	Models []any
	// Engine names the engine that answers searches. Only database, the
	// default, ships with Laravel.
	Engine string
	// Prefix is prepended to every index name.
	Prefix string
	// Queue syncs indexes with queued jobs instead of during the write.
	Queue bool
	// DebounceFor and MaxWait debounce the queued sync of each row, as
	// [queue.Options] describes.
	DebounceFor, MaxWait time.Duration
}

// Searcher holds an application's searchable models and syncs their
// indexes. laravel.New builds one from laravel.Options.Searchable.
type Searcher struct {
	cfg     Config
	indexes []*index
	byType  map[reflect.Type]*index
	byModel map[string]*index
	fake    fake.Slot[searchengine.Engine]
}

// An index is a searchable model: its tags' declaration, and the optional
// methods it defines.
type index struct {
	searchengine.Index
	// indexed adds the model's SearchIndexed clauses to a query of its
	// rows, or is nil.
	indexed func(q *db.Query) *db.Query
	// needsReindex reports whether the model defines SearchNeedsReindex.
	needsReindex bool
}

// name is the model's name, such as models.Post, which sync jobs carry.
func (ix *index) name() string {
	return ix.Model.String()
}

// New returns a [Searcher] for cfg's models. It returns an error naming each
// model type that has no search tags, a tag it doesn't know, or an optional
// method with the wrong signature.
func New(cfg Config) (*Searcher, error) {
	s := &Searcher{cfg: cfg, byType: map[reflect.Type]*index{}, byModel: map[string]*index{}}
	var errs []error
	if engine := cfg.Engine; engine != "" && engine != "database" {
		errs = append(errs, fmt.Errorf("search: SEARCH_ENGINE is set to %q, which isn't a search engine: use database", engine))
	}
	names := map[string]reflect.Type{}
	for _, m := range cfg.Models {
		ix, err := s.declare(m)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if other, ok := names[ix.Name]; ok {
			errs = append(errs, fmt.Errorf("search: %s and %s both use the index %s: give one a SearchIndex method that names another index", other, ix.Model, ix.Name))
			continue
		}
		if _, ok := s.byModel[ix.name()]; ok {
			errs = append(errs, fmt.Errorf("search: laravel.Options.Searchable lists %s twice: list it once", ix.Model))
			continue
		}
		names[ix.Name] = ix.Model
		s.indexes = append(s.indexes, ix)
		s.byType[ix.Model] = ix
		s.byModel[ix.name()] = ix
	}

	return s, errors.Join(errs...)
}

// declare reads the searchable model m's tags and optional methods.
func (s *Searcher) declare(m any) (*index, error) {
	t := reflect.TypeOf(m)
	if t == nil || t.Kind() != reflect.Struct {
		return nil, fmt.Errorf("search: laravel.Options.Searchable lists %v, which isn't a model: list a zero value of each model type, such as models.Post{}", t)
	}
	name := ""
	if named, ok := reflect.New(t).Interface().(interface{ SearchIndex() string }); ok {
		name = named.SearchIndex()
	}
	declared, err := declare(t, name, s.cfg.Prefix)
	if err != nil {
		return nil, err
	}

	ix := &index{Index: *declared}
	ptr := reflect.PointerTo(t)
	if _, ok := ptr.MethodByName("SearchIndexed"); ok {
		if ix.indexed, err = hooks.ModelScope(t, "SearchIndexed"); err != nil {
			return nil, fmt.Errorf("search: %s's SearchIndexed has the wrong signature: it's func (%s) SearchIndexed(q *model.Builder[%[2]s]) *model.Builder[%[2]s]", t, t.Name())
		}
	}
	if method, ok := ptr.MethodByName("SearchNeedsReindex"); ok {
		if !takesUpdated(method.Type, t) {
			return nil, fmt.Errorf("search: %s's SearchNeedsReindex has the wrong signature: it's func (%s) SearchNeedsReindex(e model.Updated[%[2]s]) bool", t, t.Name())
		}
		ix.needsReindex = true
	}

	return ix, nil
}

// modelPackage is the path of package model, whose Created, Updated, and
// Deleted events syncing listens to.
var modelPackage = reflect.TypeFor[model.Change]().PkgPath()

// takesUpdated reports whether the method type mt, with its receiver,
// takes a model.Updated[T] for the model type t and returns a bool.
func takesUpdated(mt, t reflect.Type) bool {
	if mt.NumIn() != 2 || mt.NumOut() != 1 || mt.Out(0).Kind() != reflect.Bool {
		return false
	}
	e := mt.In(1)
	m, hasModel := e.FieldByName("Model")
	changes, hasChanges := e.FieldByName("Changes")

	return e.Kind() == reflect.Struct && e.PkgPath() == modelPackage && hasModel && m.Type == t && hasChanges && changes.Type == reflect.TypeFor[[]model.Change]()
}

// from returns the application's searcher, naming function in the panic.
func from(ctx context.Context, function string) *Searcher {
	for _, s := range scope.Get[interface{ Services() []any }](ctx, function).Services() {
		if searcher, ok := s.(*Searcher); ok {
			return searcher
		}
	}
	panic(function + " needs an application with search, but the application has none: build it with laravel.New")
}

func init() {
	searchengine.InstallFake = func(ctx context.Context, engine searchengine.Engine) bool {
		return from(ctx, "searchtest.New").fake.Set(engine)
	}
}

// engine returns the engine that keeps the indexes, or nil for the database
// engine, which searches each model's table and keeps no index.
func (s *Searcher) engine() searchengine.Engine {
	if f, ok := s.fake.Get(); ok {
		return f
	}

	return nil
}

// index returns the index of the model type t.
func (s *Searcher) index(t reflect.Type) (*index, error) {
	if ix, ok := s.byType[t]; ok {
		return ix, nil
	}

	return nil, fmt.Errorf("search: %s isn't searchable: list %[1]s{} in laravel.Options.Searchable", t)
}

// Models returns the name of each searchable model, such as models.Post, in
// the order laravel.Options.Searchable lists them.
func (s *Searcher) Models() []string {
	names := make([]string, len(s.indexes))
	for i, ix := range s.indexes {
		names[i] = ix.name()
	}

	return names
}

// lookup returns the index of the model named name, such as models.Post or
// Post.
func (s *Searcher) lookup(name string) (*index, error) {
	for _, ix := range s.indexes {
		if ix.name() == name || ix.Model.Name() == name {
			return ix, nil
		}
	}
	if len(s.indexes) == 0 {
		return nil, fmt.Errorf("search: the application has no searchable models, so it has no model %s: list each in laravel.Options.Searchable", name)
	}

	return nil, fmt.Errorf("search: %s isn't a searchable model: the searchable models are %s", name, strings.Join(s.Models(), ", "))
}

// Result is what [Searcher.Import] or [Searcher.Flush] did to a model's
// index.
type Result struct {
	// Model is the model's name, such as models.Post.
	Model string
	// Index is the model's index.
	Index string
	// Rows is how many rows Import read from the database.
	Rows int
	// Queued reports whether Import queued the rows' sync instead of
	// sending them to the engine.
	Queued bool
	// Skipped reports whether the engine keeps no index to change, which is
	// true of the database engine.
	Skipped bool
}

// Import sends every row of the model named model, such as models.Post or
// Post, that the model's SearchIndexed returns to its index, 500 rows at a
// time. With fresh, it removes every document from the index first. With
// SEARCH_QUEUE, Import queues a job for each 500 rows instead.
func (s *Searcher) Import(ctx context.Context, model string, fresh bool) (Result, error) {
	ix, err := s.lookup(model)
	if err != nil {
		return Result{}, err
	}
	imported := Result{Model: ix.name(), Index: ix.Name, Queued: s.cfg.Queue}
	engine := s.engine()
	if engine == nil {
		imported.Skipped = true
		return imported, nil
	}
	if fresh {
		if err := engine.Flush(ctx, &ix.Index); err != nil {
			return imported, err
		}
	}

	err = ix.eachChunk(ctx, ix.rows().Reselect(ix.keyColumn()), func(keys []any) error {
		imported.Rows += len(keys)
		return s.syncMany(ctx, ix, keys)
	})

	return imported, err
}

// Flush removes every document from the index of the model named model, such
// as models.Post or Post. It does nothing on the database engine, which keeps
// no index.
func (s *Searcher) Flush(ctx context.Context, model string) (Result, error) {
	ix, err := s.lookup(model)
	if err != nil {
		return Result{}, err
	}
	flushed := Result{Model: ix.name(), Index: ix.Name}
	engine := s.engine()
	if engine == nil {
		flushed.Skipped = true
		return flushed, nil
	}

	return flushed, engine.Flush(ctx, &ix.Index)
}

// mutedKey is the context key of [Muted].
type mutedKey struct{}

// Muted returns a copy of ctx whose model writes don't sync any index, such
// as in a seeder that imports the rows afterward:
//
//	err := model.CreateMany(search.Muted(ctx), posts)
//
// Other listeners still receive the writes' events. To skip every listener,
// use event.Muted, which also skips syncing. [Sync] syncs a muted context's
// rows.
func Muted(ctx context.Context) context.Context {
	return context.WithValue(ctx, mutedKey{}, true)
}
