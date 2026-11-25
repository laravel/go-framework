package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"go.laravel.com/db"
)

const (
	// chunk is how many runs one prune statement deletes, within every
	// database's limit on placeholders.
	chunk = 200
	// numberTries is how many times a resume, or a unique start, tries again
	// while others take the number or the key it read.
	numberTries = 10
)

// A DatabaseStore keeps runs in five tables: workflow_runs,
// workflow_steps, workflow_waits, workflow_resumes, and
// workflow_attributes. Times are Unix milliseconds. Every statement commits
// by itself, which Wait and Resume depend on: each writes its own row and
// then reads the other's, so at least one of them sees the other.
type DatabaseStore struct {
	conn   *db.DB
	prefix string
}

// NewDatabaseStore returns a store that keeps runs in conn's workflow
// tables.
func NewDatabaseStore(conn *db.DB) *DatabaseStore {
	return &DatabaseStore{conn: conn}
}

// WithPrefix returns a copy of the store whose tables' names start with
// prefix, such as app_ for app_workflow_runs.
func (s *DatabaseStore) WithPrefix(prefix string) *DatabaseStore {
	return &DatabaseStore{conn: s.conn, prefix: prefix}
}

const (
	runsTable       = "workflow_runs"
	stepsTable      = "workflow_steps"
	waitsTable      = "workflow_waits"
	resumesTable    = "workflow_resumes"
	attributesTable = "workflow_attributes"
)

func (s *DatabaseStore) table(name string) *db.Query {
	return db.Table(s.prefix + name).On(s.conn.Writer())
}

func (s *DatabaseStore) run(id RunID) *db.Query {
	return s.table(runsTable).Where("id", "=", string(id))
}

func (s *DatabaseStore) running(id RunID) *db.Query {
	return s.run(id).Where("status", "=", string(Running))
}

func (s *DatabaseStore) values(token string) *db.Query {
	return s.table(resumesTable).Where("token", "=", token)
}

// remembered is the tokens some run remembers, as a subquery.
func (s *DatabaseStore) remembered() *db.Query {
	return db.Table(s.prefix + waitsTable).Select("token")
}

type runRow struct {
	ID         string  `db:"id"`
	Workflow   string  `db:"workflow"`
	Input      string  `db:"input"`
	Context    string  `db:"context"`
	Connection string  `db:"connection"`
	Queue      string  `db:"queue"`
	Status     string  `db:"status"`
	Output     *string `db:"output"`
	Error      *string `db:"error"`
	WakeAt     *int64  `db:"wake_at"`
	CreatedAt  int64   `db:"created_at"`
	FinishedAt *int64  `db:"finished_at"`
	PurgeData  bool    `db:"purge_data"`
}

var runColumns = []string{"id", "workflow", "input", "context", "connection", "queue", "status", "output", "error", "wake_at", "created_at", "finished_at", "purge_data"}

type entryRow struct {
	Kind       string  `db:"kind"`
	Name       string  `db:"name"`
	Status     string  `db:"status"`
	Tries      int     `db:"tries"`
	Output     *string `db:"output"`
	Error      *string `db:"error"`
	WakeAt     *int64  `db:"wake_at"`
	StartedAt  int64   `db:"started_at"`
	FinishedAt *int64  `db:"finished_at"`
}

type attributeRow struct {
	RunID string `db:"run_id"`
	Name  string `db:"name"`
	Value string `db:"value"`
}

// millis returns t in Unix milliseconds, or nil for the zero time.
func millis(t time.Time) any {
	if t.IsZero() {
		return nil
	}

	return t.UnixMilli()
}

func fromMillis(ms *int64) time.Time {
	if ms == nil {
		return time.Time{}
	}

	return time.UnixMilli(*ms)
}

// nullable returns s, or nil when it's empty.
func nullable(s string) any {
	if s == "" {
		return nil
	}

	return s
}

func deref(s *string) string {
	if s == nil {
		return ""
	}

	return *s
}

func (row runRow) record() (RunRecord, error) {
	status, err := ParseStatus(row.Status)
	if err != nil {
		return RunRecord{}, fmt.Errorf("workflow: the run %s has an invalid status: %w", row.ID, err)
	}

	return RunRecord{
		ID:         RunID(row.ID),
		Workflow:   row.Workflow,
		Input:      row.Input,
		Context:    row.Context,
		Connection: row.Connection,
		Queue:      row.Queue,
		Status:     status,
		Output:     deref(row.Output),
		Error:      deref(row.Error),
		WakeAt:     fromMillis(row.WakeAt),
		CreatedAt:  time.UnixMilli(row.CreatedAt),
		FinishedAt: fromMillis(row.FinishedAt),
		Attributes: map[string]string{},
		Purge:      row.PurgeData,
	}, nil
}

func (s *DatabaseStore) selectRuns(ctx context.Context, q *db.Query) ([]RunRecord, error) {
	var rows []runRow
	if err := q.Select(runColumns...).Get(ctx, &rows); err != nil {
		return nil, err
	}
	runs := make([]RunRecord, len(rows))
	byID := make(map[RunID]int, len(rows))
	ids := make([]string, len(rows))
	for i, row := range rows {
		run, err := row.record()
		if err != nil {
			return nil, err
		}
		runs[i], byID[run.ID], ids[i] = run, i, row.ID
	}

	for chunked := range slices.Chunk(ids, chunk) {
		var attributes []attributeRow
		if err := s.table(attributesTable).WhereIn("run_id", chunked).Select("run_id", "name", "value").Get(ctx, &attributes); err != nil {
			return nil, err
		}
		for _, a := range attributes {
			runs[byID[RunID(a.RunID)]].Attributes[a.Name] = a.Value
		}
	}

	return runs, nil
}

func (s *DatabaseStore) writeAttributes(ctx context.Context, id RunID, attributes map[string]string) error {
	if len(attributes) == 0 {
		return nil
	}
	rows := make([]db.Values, 0, len(attributes))
	for _, name := range slices.Sorted(maps.Keys(attributes)) {
		rows = append(rows, db.Values{"run_id": string(id), "name": name, "value": attributes[name]})
	}

	return s.table(attributesTable).Insert(ctx, rows...)
}

// forget forgets the tokens the runs waited for, with the values of those
// no other run remembers.
func (s *DatabaseStore) forget(ctx context.Context, ids []string) error {
	tokens, err := s.table(waitsTable).WhereIn("run_id", ids).Pluck[string](ctx, "token")
	if err != nil {
		return err
	}
	if _, err := s.table(waitsTable).WhereIn("run_id", ids).Delete(ctx); err != nil {
		return err
	}
	for chunked := range slices.Chunk(tokens, chunk) {
		if _, err := s.table(resumesTable).WhereIn("token", chunked).WhereNotIn("token", s.remembered()).Delete(ctx); err != nil {
			return err
		}
	}

	return nil
}

// finish saves a finished run's fields, as record holds them, while its
// status is one of from, and gives up its unique key.
func (s *DatabaseStore) finish(ctx context.Context, record RunRecord, from ...Status) (bool, error) {
	statuses := make([]string, len(from))
	for i, status := range from {
		statuses[i] = string(status)
	}
	finished, err := s.run(record.ID).WhereIn("status", statuses).Update(ctx, db.Values{
		"status":       string(record.Status),
		"output":       nullable(record.Output),
		"error":        nullable(record.Error),
		"wake_at":      nil,
		"finished_at":  millis(record.FinishedAt),
		"leased_until": nil,
		"unique_key":   nil,
	})
	if err != nil || finished == 0 {
		return false, err
	}

	id := string(record.ID)
	if record.Purge {
		if _, err := s.run(record.ID).Update(ctx, db.Values{"input": record.Input, "context": record.Context}); err != nil {
			return false, err
		}
		if _, err := s.table(stepsTable).Where("run_id", "=", id).Update(ctx, db.Values{"output": nil, "error": nil}); err != nil {
			return false, err
		}
	}
	if record.Status == Failed && !record.Purge {
		_, err := s.table(waitsTable).Where("run_id", "=", id).Update(ctx, db.Values{"number": nil, "resumed_at": nil})
		return err == nil, err
	}

	return err == nil, s.forget(ctx, []string{id})
}

func (s *DatabaseStore) Create(ctx context.Context, run NewRun) (RunID, error) {
	record := NewRecord(run)
	row := db.Values{
		"id":         string(record.ID),
		"workflow":   record.Workflow,
		"input":      record.Input,
		"context":    record.Context,
		"connection": record.Connection,
		"queue":      record.Queue,
		"status":     string(record.Status),
		"wake_at":    millis(record.WakeAt),
		"created_at": record.CreatedAt.UnixMilli(),
		"unique_key": nullable(run.Unique),
		"purge_data": record.Purge,
	}
	if run.Unique == "" {
		if err := s.table(runsTable).Insert(ctx, row); err != nil {
			return "", err
		}
		return "", s.writeAttributes(ctx, record.ID, record.Attributes)
	}

	for range numberTries {
		created, err := s.table(runsTable).InsertOrIgnore(ctx, row)
		if err != nil {
			return "", err
		}
		if created == 1 {
			return "", s.writeAttributes(ctx, record.ID, record.Attributes)
		}
		// The run holding the key may finish before it's read, so try again
		// then.
		holders, err := s.table(runsTable).Where("unique_key", "=", run.Unique).Pluck[string](ctx, "id")
		if err != nil {
			return "", err
		}
		if len(holders) > 0 {
			return RunID(holders[0]), nil
		}
	}

	return "", fmt.Errorf("workflow: the run with the unique key `%s` couldn't be saved", run.Unique)
}

func (s *DatabaseStore) Claim(ctx context.Context, id RunID, lease time.Duration) (Claim, error) {
	now := time.Now()
	claimed, err := s.run(id).
		WhereIn("status", []string{string(Pending), string(Waiting), string(Running)}).
		WhereGroup(func(q *db.Query) *db.Query {
			return q.WhereNull("leased_until").OrWhere("leased_until", "<=", now.UnixMilli())
		}).
		Update(ctx, db.Values{"status": string(Running), "leased_until": now.Add(lease).UnixMilli()})
	if err != nil {
		return Claim{}, err
	}
	if claimed == 0 {
		statuses, err := s.run(id).Pluck[string](ctx, "status")
		if err != nil {
			return Claim{}, err
		}
		if len(statuses) == 0 || Status(statuses[0]).Ended() {
			return Claim{State: Ended}, nil
		}
		return Claim{State: Held}, nil
	}

	run, found, err := s.Find(ctx, id)
	if err != nil || !found {
		return Claim{State: Ended}, err
	}
	entries, err := s.Entries(ctx, id)
	if err != nil {
		return Claim{}, err
	}

	return Claim{State: Claimed, Run: run, Entries: entries}, nil
}

func (s *DatabaseStore) Record(ctx context.Context, id RunID, entry Entry) (bool, error) {
	running, err := s.running(id).Exists(ctx)
	if err != nil || !running {
		return false, err
	}
	_, err = s.table(stepsTable).Upsert(ctx, []db.Values{{
		"run_id":      string(id),
		"kind":        string(entry.Kind),
		"name":        entry.Name,
		"status":      string(entry.Status),
		"tries":       entry.Tries,
		"output":      nullable(entry.Output),
		"error":       nullable(entry.Error),
		"wake_at":     millis(entry.WakeAt),
		"started_at":  entry.StartedAt.UnixMilli(),
		"finished_at": millis(entry.FinishedAt),
	}}, []string{"run_id", "kind", "name"}, []string{"status", "tries", "output", "error", "wake_at", "finished_at"})

	return err == nil, err
}

func (s *DatabaseStore) Wait(ctx context.Context, id RunID, token string, number int) (string, bool, error) {
	_, err := s.table(waitsTable).Upsert(ctx, []db.Values{{
		"token": token, "run_id": string(id), "number": number, "resumed_at": nil,
	}}, []string{"token", "run_id"}, []string{"number", "resumed_at"})
	if err != nil {
		return "", false, err
	}

	values, err := s.values(token).OrderBy("number").Offset(max(number-1, 0)).Limit(1).Pluck[string](ctx, "value")
	if err != nil {
		return "", false, err
	}
	if len(values) == 0 {
		return "", false, nil
	}

	return values[0], true, s.StopWaiting(ctx, id, token)
}

func (s *DatabaseStore) StopWaiting(ctx context.Context, id RunID, token string) error {
	_, err := s.table(waitsTable).Where("token", "=", token).Where("run_id", "=", string(id)).Update(ctx, db.Values{"number": nil, "resumed_at": nil})

	return err
}

func (s *DatabaseStore) Resume(ctx context.Context, token, value string) ([]RunID, error) {
	numbered := false
	var next int64
	for range numberTries {
		last, err := s.values(token).Max[*int64](ctx, "number")
		if err != nil {
			return nil, err
		}
		next = 1
		if last != nil {
			next = *last + 1
		}
		inserted, err := s.table(resumesTable).InsertOrIgnore(ctx, db.Values{"token": token, "number": next, "value": value, "created_at": time.Now().UnixMilli()})
		if err != nil {
			return nil, err
		}
		if inserted == 1 {
			numbered = true
			break
		}
	}
	if !numbered {
		return nil, fmt.Errorf("workflow: the token `%s` got too many resumes at once to number its value", token)
	}

	// A wait's number is always past the values that had arrived when it
	// began, so this value answers only the waits for its own number. A
	// wait that an earlier value answered isn't answered again.
	answered := func() *db.Query {
		return s.table(waitsTable).Where("token", "=", token).Where("number", "=", next)
	}
	if _, err := answered().Update(ctx, db.Values{"resumed_at": time.Now().UnixMilli()}); err != nil {
		return nil, err
	}
	runs, err := answered().OrderBy("run_id").Pluck[string](ctx, "run_id")
	if err != nil {
		return nil, err
	}

	return runIDs(runs), nil
}

func (s *DatabaseStore) Waiting(ctx context.Context, token string) ([]RunID, error) {
	runs, err := s.table(waitsTable).Where("token", "=", token).WhereNotNull("number").OrderBy("run_id").Pluck[string](ctx, "run_id")

	return runIDs(runs), err
}

func runIDs(ids []string) []RunID {
	runs := make([]RunID, len(ids))
	for i, id := range ids {
		runs[i] = RunID(id)
	}

	return runs
}

func (s *DatabaseStore) SetAttributes(ctx context.Context, id RunID, attributes map[string]string) error {
	if _, err := s.table(attributesTable).Where("run_id", "=", string(id)).Delete(ctx); err != nil {
		return err
	}

	return s.writeAttributes(ctx, id, attributes)
}

func (s *DatabaseStore) Renew(ctx context.Context, id RunID, lease time.Duration) (bool, error) {
	renewed, err := s.running(id).Update(ctx, db.Values{"leased_until": time.Now().Add(lease).UnixMilli()})

	return renewed > 0, err
}

func (s *DatabaseStore) Release(ctx context.Context, id RunID, outcome Outcome, now time.Time) (bool, error) {
	if outcome.Status != Completed && outcome.Status != Failed {
		released, err := s.running(id).Update(ctx, db.Values{"status": string(Waiting), "wake_at": millis(outcome.WakeAt), "leased_until": nil})
		return released > 0, err
	}

	record, found, err := s.Find(ctx, id)
	if err != nil || !found || record.Status != Running {
		return false, err
	}
	record.End(outcome, now)

	return s.finish(ctx, record, Running)
}

func (s *DatabaseStore) Find(ctx context.Context, id RunID) (RunRecord, bool, error) {
	runs, err := s.selectRuns(ctx, s.run(id))
	if err != nil || len(runs) == 0 {
		return RunRecord{}, false, err
	}

	return runs[0], true, nil
}

func (s *DatabaseStore) Entries(ctx context.Context, id RunID) ([]Entry, error) {
	var rows []entryRow
	err := s.table(stepsTable).Where("run_id", "=", string(id)).
		Select("kind", "name", "status", "tries", "output", "error", "wake_at", "started_at", "finished_at").
		OrderBy("id").Get(ctx, &rows)
	if err != nil {
		return nil, err
	}
	entries := make([]Entry, len(rows))
	for i, row := range rows {
		entries[i] = Entry{
			Kind:       Kind(row.Kind),
			Name:       row.Name,
			Status:     Status(row.Status),
			Tries:      row.Tries,
			Output:     deref(row.Output),
			Error:      deref(row.Error),
			WakeAt:     fromMillis(row.WakeAt),
			StartedAt:  time.UnixMilli(row.StartedAt),
			FinishedAt: fromMillis(row.FinishedAt),
		}
	}

	return entries, nil
}

func (s *DatabaseStore) List(ctx context.Context, filter Filter) ([]RunRecord, error) {
	q := s.table(runsTable)
	if filter.Status != "" {
		q = q.Where("status", "=", string(filter.Status))
	}
	if filter.Workflow != "" {
		q = q.Where("workflow", "=", filter.Workflow)
	}
	for _, name := range slices.Sorted(maps.Keys(filter.Attributes)) {
		labelled := db.Table(s.prefix+attributesTable).Where("name", "=", name).Where("value", "=", filter.Attributes[name]).Select("run_id")
		q = q.WhereIn("id", labelled)
	}
	q = q.OrderByDesc("id")
	if filter.Limit > 0 {
		q = q.Limit(filter.Limit)
	}

	return s.selectRuns(ctx, q)
}

func (s *DatabaseStore) Cancel(ctx context.Context, id RunID, reason string, now time.Time) (bool, error) {
	record, found, err := s.Find(ctx, id)
	if err != nil || !found || record.Status.Ended() {
		return false, err
	}
	record.Cancel(reason, now)

	return s.finish(ctx, record, Pending, Waiting, Running)
}

func (s *DatabaseStore) Retry(ctx context.Context, id RunID, now time.Time) (bool, error) {
	retried, err := s.run(id).Where("status", "=", string(Failed)).Where("purge_data", "=", false).Update(ctx, db.Values{
		"status": string(Pending), "error": nil, "wake_at": now.UnixMilli(), "finished_at": nil,
	})
	if err != nil || retried == 0 {
		return false, err
	}
	_, err = s.table(stepsTable).Where("run_id", "=", string(id)).Where("status", "=", string(Failed)).Delete(ctx)

	return err == nil, err
}

func (s *DatabaseStore) Overdue(ctx context.Context, now time.Time) ([]RunRecord, error) {
	resumed, err := s.table(waitsTable).WhereNotNull("number").WhereNotNull("resumed_at").Pluck[string](ctx, "run_id")
	if err != nil {
		return nil, err
	}
	system := time.Now().UnixMilli()
	q := s.table(runsTable).WhereGroup(func(q *db.Query) *db.Query {
		q = q.WhereGroup(func(q *db.Query) *db.Query {
			return q.WhereIn("status", []string{string(Pending), string(Waiting)}).Where("wake_at", "<=", now.UnixMilli())
		}).OrWhereGroup(func(q *db.Query) *db.Query {
			return q.Where("status", "=", string(Running)).WhereGroup(func(q *db.Query) *db.Query {
				return q.WhereNull("leased_until").OrWhere("leased_until", "<=", system)
			})
		})
		if len(resumed) > 0 {
			q = q.OrWhereGroup(func(q *db.Query) *db.Query {
				return q.Where("status", "=", string(Waiting)).WhereIn("id", resumed)
			})
		}
		return q
	})

	return s.selectRuns(ctx, q.OrderBy("id"))
}

func (s *DatabaseStore) Prune(ctx context.Context, before time.Time) (int64, error) {
	var deleted int64
	for {
		ids, err := s.table(runsTable).Where("finished_at", "<", before.UnixMilli()).OrderBy("finished_at").Limit(chunk).Pluck[string](ctx, "id")
		if err != nil || len(ids) == 0 {
			return deleted, err
		}
		if _, err := s.table(stepsTable).WhereIn("run_id", ids).Delete(ctx); err != nil {
			return deleted, err
		}
		if _, err := s.table(attributesTable).WhereIn("run_id", ids).Delete(ctx); err != nil {
			return deleted, err
		}
		if err := s.forget(ctx, ids); err != nil {
			return deleted, err
		}
		n, err := s.table(runsTable).WhereIn("id", ids).Delete(ctx)
		deleted += n
		if err != nil {
			return deleted, err
		}
	}
}

func (s *DatabaseStore) PruneResumes(ctx context.Context, before time.Time) (int64, error) {
	return s.table(resumesTable).Where("created_at", "<", before.UnixMilli()).WhereNotIn("token", s.remembered()).Delete(ctx)
}
