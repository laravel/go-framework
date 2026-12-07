package db_test

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.laravel.com/db"
	"go.laravel.com/pagination"
)

// memorySource keeps tables in memory and runs plans whose conditions compare
// columns with = or in, as a Source for an HTTP API might.
type memorySource struct {
	mu     sync.Mutex
	tables map[string][]map[string]any
	nextID int64
	plans  []db.Plan
	counts int
}

func (s *memorySource) record(plan db.Plan) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.plans = append(s.plans, plan)
}

func (s *memorySource) matching(plan db.Plan) ([]map[string]any, error) {
	if len(plan.Unplanned) > 0 {
		return nil, errors.New("memory source: can't run " + strings.Join(plan.Unplanned, ", "))
	}
	var out []map[string]any
	for _, row := range s.tables[plan.Table] {
		ok, err := matches(row, plan.Where)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, row)
		}
	}
	for i := len(plan.Orders) - 1; i >= 0; i-- {
		o := plan.Orders[i]
		slices.SortStableFunc(out, func(a, b map[string]any) int {
			c := cmp.Compare(toString(a[bare(o.Column)]), toString(b[bare(o.Column)]))
			if o.Desc {
				return -c
			}
			return c
		})
	}
	out = out[min(plan.Offset, len(out)):]
	if plan.Limit != nil {
		out = out[:min(*plan.Limit, len(out))]
	}

	return out, nil
}

func matches(row map[string]any, conditions []db.Condition) (bool, error) {
	result := true
	for i, c := range conditions {
		var ok bool
		switch c.Kind {
		case db.ConditionCompare:
			if c.Operator != "=" {
				return false, errors.New("memory source: can't compare with " + c.Operator)
			}
			ok = toString(row[bare(c.Column)]) == toString(c.Value)
		case db.ConditionIn:
			ok = slices.ContainsFunc(c.Values, func(v any) bool { return toString(row[bare(c.Column)]) == toString(v) })
			if c.Operator == "not in" {
				ok = !ok
			}
		case db.ConditionNull:
			ok = row[bare(c.Column)] == nil
			if c.Operator == "is not null" {
				ok = !ok
			}
		case db.ConditionGroup:
			var err error
			if ok, err = matches(row, c.Group); err != nil {
				return false, err
			}
		default:
			return false, errors.New("memory source: can't run a raw condition")
		}
		switch {
		case i == 0:
			result = ok
		case c.Or:
			result = result || ok
		default:
			result = result && ok
		}
	}

	return result, nil
}

func bare(column string) string {
	if _, after, ok := strings.Cut(column, "."); ok {
		return after
	}

	return column
}

func toString(v any) string {
	if v == nil {
		return ""
	}

	return fmt.Sprint(v)
}

func (s *memorySource) Select(_ context.Context, plan db.Plan) (driver.Rows, error) {
	if plan.Aggregate != nil {
		if plan.Aggregate.Function != "sum" {
			return nil, errors.New("memory source: can't compute " + plan.Aggregate.Function)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		rows, err := s.matching(db.Plan{Table: plan.Table, Where: plan.Where})
		if err != nil {
			return nil, err
		}
		var sum int64
		for _, row := range rows {
			v, _ := row[plan.Aggregate.Column].(int64)
			sum += v
		}
		s.plans = append(s.plans, plan)
		return &memoryRows{columns: []string{"aggregate"}, rows: []map[string]any{{"aggregate": sum}}}, nil
	}
	s.record(plan)
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.matching(plan)
	if err != nil {
		return nil, err
	}
	columns := plan.Columns
	if columns == nil {
		columns = []string{"id", "title", "votes"}
	}

	return &memoryRows{columns: columns, rows: rows}, nil
}

func (s *memorySource) Insert(_ context.Context, table string, rows []db.Values) (driver.Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, values := range rows {
		s.nextID++
		row := map[string]any{"id": s.nextID}
		maps.Copy(row, values)
		s.tables[table] = append(s.tables[table], row)
	}

	return insertResult{id: s.nextID, n: int64(len(rows))}, nil
}

func (s *memorySource) Update(_ context.Context, plan db.Plan, values db.Values) (driver.Result, error) {
	s.record(plan)
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.matching(plan)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		maps.Copy(row, values)
	}

	return driver.RowsAffected(len(rows)), nil
}

func (s *memorySource) Delete(_ context.Context, plan db.Plan) (driver.Result, error) {
	s.record(plan)
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.matching(plan)
	if err != nil {
		return nil, err
	}
	s.tables[plan.Table] = slices.DeleteFunc(s.tables[plan.Table], func(row map[string]any) bool {
		return slices.ContainsFunc(rows, func(r map[string]any) bool { return r["id"] == row["id"] })
	})

	return driver.RowsAffected(len(rows)), nil
}

// countingSource is a memorySource that counts without reading rows.
type countingSource struct{ *memorySource }

func (s countingSource) Count(_ context.Context, plan db.Plan) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.counts++
	rows, err := s.matching(plan)

	return int64(len(rows)), err
}

type insertResult struct{ id, n int64 }

func (r insertResult) LastInsertId() (int64, error) { return r.id, nil }
func (r insertResult) RowsAffected() (int64, error) { return r.n, nil }

type memoryRows struct {
	columns []string
	rows    []map[string]any
	i       int
}

func (r *memoryRows) Columns() []string {
	out := make([]string, len(r.columns))
	for i, c := range r.columns {
		out[i] = bare(c)
	}

	return out
}

func (r *memoryRows) Close() error { return nil }

func (r *memoryRows) Next(dest []driver.Value) error {
	if r.i >= len(r.rows) {
		return io.EOF
	}
	for i, c := range r.Columns() {
		dest[i] = r.rows[r.i][c]
	}
	r.i++

	return nil
}

type sourceDriver struct{ src db.Source }

func (d sourceDriver) Schemes() []string { return []string{"memory"} }

func (d sourceDriver) Open(db.Config) (*sql.DB, db.Dialect, error) {
	return db.OpenSource(d.src), db.SQLite, nil
}

func (sourceDriver) Failure(error) db.Failure { return db.OtherFailure }
func (sourceDriver) Code(error) string        { return "" }

type sourcePost struct {
	ID    int64  `db:"id"`
	Title string `db:"title"`
	Votes int64  `db:"votes"`
}

func openMemory(t *testing.T, src db.Source, listener db.Listener) (*db.DB, context.Context) {
	t.Helper()

	conn, err := db.Open(db.Config{URL: "memory:", Listener: listener}, sourceDriver{src})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	return conn, conn.Context(t.Context())
}

func newMemory() *memorySource {
	return &memorySource{tables: map[string][]map[string]any{
		"posts": {
			{"id": int64(1), "title": "Hello", "votes": int64(3)},
			{"id": int64(2), "title": "World", "votes": int64(5)},
			{"id": int64(3), "title": "Draft", "votes": int64(0)},
		},
	}, nextID: 3}
}

func TestSourceReadsRowsThroughPlans(t *testing.T) {
	src := newMemory()
	_, ctx := openMemory(t, src, nil)

	posts, err := db.Table("posts").WhereIn("id", []int{1, 2}).OrderByDesc("title").Get[sourcePost](ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := []sourcePost{{2, "World", 5}, {1, "Hello", 3}}; !slices.Equal(posts, want) {
		t.Errorf("Get() = %v, want %v", posts, want)
	}

	first, err := db.Table("posts").WhereEq("title", "Draft").First[sourcePost](ctx)
	if err != nil || first.ID != 3 {
		t.Errorf("First() = %v, %v, want the draft", first, err)
	}
	if got := src.plans[len(src.plans)-1].Limit; got == nil || *got != 1 {
		t.Errorf("First's plan has the limit %v, want 1", got)
	}

	titles, err := db.Table("posts").OrderBy("id").Pluck[string](ctx, "title")
	if err != nil || !slices.Equal(titles, []string{"Hello", "World", "Draft"}) {
		t.Errorf("Pluck() = %v, %v", titles, err)
	}

	if _, err := db.Table("posts").WhereEq("id", 99).First[sourcePost](ctx); !errors.As(err, new(*db.NotFoundError)) {
		t.Errorf("First() of no row returned %v, want a NotFoundError", err)
	}
}

func TestSourceCountsAndChecksExistence(t *testing.T) {
	for _, tc := range []struct {
		name    string
		src     func(*memorySource) db.Source
		counted bool
	}{
		{"by reading rows", func(m *memorySource) db.Source { return m }, false},
		{"with a Counter", func(m *memorySource) db.Source { return countingSource{m} }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mem := newMemory()
			_, ctx := openMemory(t, tc.src(mem), nil)

			n, err := db.Table("posts").WhereIn("id", []int{1, 3}).Count(ctx)
			if err != nil || n != 2 {
				t.Errorf("Count() = %d, %v, want 2", n, err)
			}
			if got := mem.counts > 0; got != tc.counted {
				t.Errorf("Count() used the Counter: %v, want %v", got, tc.counted)
			}

			exists, err := db.Table("posts").WhereEq("title", "World").Exists(ctx)
			if err != nil || !exists {
				t.Errorf("Exists() = %v, %v, want true", exists, err)
			}
			sum, err := db.Table("posts").WhereIn("id", []int{1, 2}).Sum[int64](ctx, "votes")
			if err != nil || sum != 8 {
				t.Errorf("Sum() = %d, %v, want 8", sum, err)
			}
			if got := mem.plans[len(mem.plans)-1]; got.Aggregate == nil || *got.Aggregate != (db.Aggregate{Function: "sum", Column: "votes"}) || !strings.Contains(got.SQL, "sum(") {
				t.Errorf("Sum's plan = %+v, want the sum aggregate and its SQL", got)
			}
			if _, err := db.Table("posts").Max[int64](ctx, "votes"); err == nil {
				t.Error("Max() returned no error from a source that can't compute it")
			}
		})
	}
}

func TestSourcePaginates(t *testing.T) {
	_, ctx := openMemory(t, countingSource{newMemory()}, nil)

	page, err := db.Table("posts").OrderBy("id").Paginate[sourcePost](ctx, pagination.Page{Number: 2, Size: 2})
	if err != nil {
		t.Fatal(err)
	}
	if items := page.Items(); page.Total() != 3 || len(items) != 1 || items[0].ID != 3 {
		t.Errorf("Paginate() = total %d, items %v, want total 3 and the third post", page.Total(), items)
	}
}

func TestSourceWrites(t *testing.T) {
	src := newMemory()
	_, ctx := openMemory(t, src, nil)

	id, err := db.Table("posts").InsertGetID(ctx, db.Values{"title": "New", "votes": int64(1)})
	if err != nil || id != 4 {
		t.Fatalf("InsertGetID() = %d, %v, want 4", id, err)
	}
	if err := db.Table("posts").Insert(ctx, db.Values{"title": "A"}, db.Values{"title": "B"}); err != nil {
		t.Fatal(err)
	}

	n, err := db.Table("posts").WhereEq("id", id).Update(ctx, db.Values{"title": "Renamed"})
	if err != nil || n != 1 {
		t.Errorf("Update() = %d, %v, want 1", n, err)
	}
	if got, _ := db.Table("posts").WhereEq("id", id).Value[string](ctx, "title"); got != "Renamed" {
		t.Errorf("the updated title is %q, want Renamed", got)
	}

	n, err = db.Table("posts").WhereIn("title", []string{"A", "B"}).Delete(ctx)
	if err != nil || n != 2 {
		t.Errorf("Delete() = %d, %v, want 2", n, err)
	}
	if count, _ := db.Table("posts").Count(ctx); count != 4 {
		t.Errorf("Count() after the writes = %d, want 4", count)
	}
}

func TestSourceRunsTransactionsAndRefusesSQL(t *testing.T) {
	_, ctx := openMemory(t, newMemory(), nil)

	err := db.Transaction(ctx, func(ctx context.Context) error {
		return db.Transaction(ctx, func(ctx context.Context) error {
			return db.Table("posts").Insert(ctx, db.Values{"title": "In a transaction"})
		})
	})
	if err != nil {
		t.Errorf("Transaction() = %v", err)
	}

	if _, err := db.Exec(ctx, "delete from posts"); err == nil || !strings.Contains(err.Error(), "db.Source") {
		t.Errorf("Exec() of SQL returned %v, want an error naming db.Source", err)
	}
	if _, err := db.Table("posts").WhereRaw("votes > ?", 1).Get[sourcePost](ctx); err == nil {
		t.Error("Get() of a raw condition returned no error from a source that can't run it")
	}
}

func TestSourceQueriesReachListenersAsSQL(t *testing.T) {
	var mu sync.Mutex
	var queries []string
	_, ctx := openMemory(t, newMemory(), func(_ context.Context, q db.ExecutedQuery) {
		mu.Lock()
		defer mu.Unlock()
		queries = append(queries, q.SQL)
	})

	if _, err := db.Table("posts").WhereEq("id", 1).Get[sourcePost](ctx); err != nil {
		t.Fatal(err)
	}
	if want := []string{`select * from "posts" where "id" = ?`}; !slices.Equal(queries, want) {
		t.Errorf("the listener saw %q, want %q", queries, want)
	}
}

// returningSource is a memorySource whose writes return the rows they wrote.
type returningSource struct{ *memorySource }

func (s returningSource) InsertReturning(ctx context.Context, plan db.Plan, rows []db.Values) (driver.Rows, error) {
	first := s.nextID + 1
	if _, err := s.Insert(ctx, plan.Table, rows); err != nil {
		return nil, err
	}
	ids := make([]any, 0, len(rows))
	for id := first; id <= s.nextID; id++ {
		ids = append(ids, id)
	}
	plan.Where = []db.Condition{{Kind: db.ConditionIn, Column: "id", Operator: "in", Values: ids}}

	return s.Select(ctx, plan)
}

func (s returningSource) UpdateReturning(ctx context.Context, plan db.Plan, values db.Values) (driver.Rows, error) {
	if _, err := s.Update(ctx, plan, values); err != nil {
		return nil, err
	}

	return s.Select(ctx, plan)
}

func (s returningSource) DeleteReturning(ctx context.Context, plan db.Plan) (driver.Rows, error) {
	rows, err := s.Select(ctx, plan)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	matched, _ := s.matching(plan)
	s.mu.Unlock()
	kept := &memoryRows{columns: rows.Columns(), rows: slices.Clone(matched)}
	if _, err := s.Delete(ctx, plan); err != nil {
		return nil, err
	}

	return kept, nil
}

func TestSourceWritesReturnTheirRows(t *testing.T) {
	_, ctx := openMemory(t, returningSource{newMemory()}, nil)

	created, err := db.Table("posts").InsertReturning[sourcePost](ctx, db.Values{"title": "Fresh", "votes": int64(2)})
	if err != nil || created.ID != 4 || created.Title != "Fresh" {
		t.Fatalf("InsertReturning() = %v, %v, want post 4", created, err)
	}

	updated, err := db.Table("posts").WhereEq("id", 4).UpdateReturning[sourcePost](ctx, db.Values{"votes": int64(9)})
	if err != nil || updated.Votes != 9 {
		t.Errorf("UpdateReturning() = %v, %v, want 9 votes", updated, err)
	}

	deleted, err := db.Table("posts").WhereEq("id", 4).DeleteReturning[[]sourcePost](ctx)
	if err != nil || len(deleted) != 1 || deleted[0].Title != "Fresh" {
		t.Errorf("DeleteReturning() = %v, %v, want the fresh post", deleted, err)
	}
}

func TestSourceWithoutReturnerSaysSo(t *testing.T) {
	_, ctx := openMemory(t, newMemory(), nil)

	_, err := db.Table("posts").InsertReturning[sourcePost](ctx, db.Values{"title": "Fresh"})
	if err == nil || !strings.Contains(err.Error(), "db.Returner") {
		t.Errorf("InsertReturning() returned %v, want an error naming db.Returner", err)
	}
}

// sqlSource is a memorySource that runs SQL statements, as a SQLRunner.
type sqlSource struct {
	*memorySource
	ran []string
}

func (s *sqlSource) QuerySQL(_ context.Context, query string, args []any) (driver.Rows, error) {
	s.ran = append(s.ran, query)
	return &valueRowsT{value: int64(len(args))}, nil
}

func (s *sqlSource) ExecSQL(_ context.Context, query string, _ []any) (driver.Result, error) {
	s.ran = append(s.ran, query)
	return driver.RowsAffected(7), nil
}

type valueRowsT struct {
	value int64
	read  bool
}

func (r *valueRowsT) Columns() []string { return []string{"n"} }
func (r *valueRowsT) Close() error      { return nil }
func (r *valueRowsT) Next(dest []driver.Value) error {
	if r.read {
		return io.EOF
	}
	r.read, dest[0] = true, r.value
	return nil
}

func TestSourceRunsSQLThroughASQLRunner(t *testing.T) {
	src := &sqlSource{memorySource: newMemory()}
	_, ctx := openMemory(t, src, nil)

	n, err := db.SelectOne[int64](ctx, "select count(*) as n from posts where votes > ? and id < ?", 1, 9)
	if err != nil || n != 2 {
		t.Errorf("SelectOne() = %d, %v, want the runner's row", n, err)
	}
	if _, err := db.Exec(ctx, "create table tags (id integer primary key)"); err != nil {
		t.Errorf("Exec() = %v", err)
	}
	if _, err := db.Table("posts").InsertOrIgnore(ctx, db.Values{"title": "Dup"}); err != nil {
		t.Errorf("InsertOrIgnore() = %v", err)
	}
	if len(src.ran) != 3 || !strings.HasPrefix(src.ran[1], "create table") || !strings.HasPrefix(src.ran[2], "insert or ignore") {
		t.Errorf("the runner ran %q", src.ran)
	}
}

func TestSourceReceivesTheStatementWithThePlan(t *testing.T) {
	src := newMemory()
	_, ctx := openMemory(t, src, nil)

	if _, err := db.Table("posts").WhereEq("title", "Hello").Get[sourcePost](ctx); err != nil {
		t.Fatal(err)
	}
	got := src.plans[len(src.plans)-1]
	if got.SQL != `select * from "posts" where "title" = ?` || !slices.Equal(got.Args, []any{"Hello"}) {
		t.Errorf("the plan's statement = %q %v", got.SQL, got.Args)
	}
}
