package db

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"go.laravel.com/internal/scope"
	"go.laravel.com/internal/telemetry"
)

// Transaction executes fn inside a database transaction on ctx's connection,
// passing fn a context bound to that transaction. Queries, model writes, hooks,
// factories, and synchronous event listeners using that context all join the
// transaction:
//
//	err := db.Transaction(r, func(ctx context.Context) error {
//		if err := model.Create(ctx, &order); err != nil {
//			return err
//		}
//
//		return orders.ReserveStock(ctx, order)
//	})
//
// Transaction commits when fn returns nil, and rolls back when fn returns an
// error or panics (re-panicking after rollback). Inside an existing
// transaction, Transaction creates a savepoint so a failure in fn rolls back
// only its own writes and lets the outer transaction continue. MySQL and
// MariaDB roll back the whole transaction on a deadlock, even in a savepoint,
// so after one, every later query in the transaction fails, and the outermost
// transaction rolls back and returns the deadlock even when its fn returns
// nil.
//
// Work that outlives fn, such as a goroutine started inside fn, must not use
// the transaction context after Transaction returns because queries on an ended
// transaction fail with [ErrTransactionEnded]. Pass [Outside] for work that
// must run independently, or schedule post-commit work with [AfterCommit].
//
// If a callback registered with [AfterCommit] fails after the commit succeeds,
// Transaction still returns nil because the database changes are already
// committed. It reports the failure as an [*AfterCommitError] to the
// application's error reporter, or logs it when ctx carries no application.
// Transaction panics if ctx carries no database connection.
func Transaction(ctx context.Context, fn func(ctx context.Context) error) error {
	return connection(ctx, "db.Transaction").attempt(ctx, 1, fn)
}

// TransactionValue executes fn inside a database transaction on ctx's
// connection like [Transaction] and returns fn's value when the transaction
// commits:
//
//	order, err := db.TransactionValue(r, func(ctx context.Context) (models.Order, error) {
//		return createOrder(ctx, input)
//	})
//
// If fn returns an error or committing fails, TransactionValue returns the zero
// value of T and that error. TransactionValue panics if ctx carries no database
// connection.
func TransactionValue[T any](ctx context.Context, fn func(ctx context.Context) (T, error)) (T, error) {
	return attemptValue(ctx, connection(ctx, "db.TransactionValue"), 1, fn)
}

// transaction runs fn in a transaction on d, as [Transaction] does.
func (d *DB) transaction(ctx context.Context, fn func(tx *DB) error) error {
	tx, err := d.Begin(ctx)
	if err != nil {
		return err
	}

	return d.complete(ctx, tx, fn)
}

// complete runs fn in tx, then commits tx, or rolls it back when fn fails
// or panics.
func (d *DB) complete(ctx context.Context, tx *DB, fn func(tx *DB) error) error {
	defer func() {
		if recovered := recover(); recovered != nil {
			_ = tx.Rollback(ctx)
			panic(recovered)
		}
	}()

	if err := fn(tx); err != nil {
		if rollbackErr := tx.Rollback(ctx); rollbackErr != nil {
			return errors.Join(err, rollbackErr)
		}
		return err
	}

	err := tx.Commit(ctx)
	if held, ok := errors.AsType[*AfterCommitError](err); ok {
		// The data is committed, so the caller has nothing to undo or retry.
		d.report(ctx, held)

		return nil
	}
	if err != nil && !tx.tx.ended.Load() {
		if rollbackErr := tx.Rollback(ctx); rollbackErr != nil {
			return errors.Join(err, rollbackErr)
		}
	}

	return err
}

// report reports work that failed after a commit to the application that
// ctx carries, or logs it.
func (d *DB) report(ctx context.Context, err error) {
	if app, ok := scope.Find[interface {
		Report(ctx context.Context, err error)
	}](ctx); ok {
		app.Report(ctx, err)

		return
	}

	cmp.Or(d.logger, slog.Default()).ErrorContext(telemetry.LoggingError(ctx, err), err.Error())
}

// TransactionWithAttempts runs fn in a transaction like [Transaction] and
// retries it up to attempts times when the database returns a [Deadlock] or
// [LockTimeout] failure. Other errors and canceled contexts are not retried.
// Keep side effects that cannot safely repeat, such as sending emails, out of
// fn or defer them with [AfterCommit], which discards callbacks from failed
// attempts and does not retry after commit.
//
// Inside an existing transaction, fn runs once as a savepoint so any deadlock
// propagates to the outermost transaction, because MySQL rolls back the entire
// transaction on a deadlock. TransactionWithAttempts panics if ctx carries no
// database connection.
func TransactionWithAttempts(ctx context.Context, attempts int, fn func(ctx context.Context) error) error {
	return connection(ctx, "db.TransactionWithAttempts").attempt(ctx, attempts, fn)
}

// TransactionValueWithAttempts runs fn in a transaction like [TransactionValue]
// and retries it up to attempts times when the database returns a [Deadlock] or
// [LockTimeout] failure, matching [TransactionWithAttempts]. If every attempt
// fails, it returns the zero value of T and the final error.
// TransactionValueWithAttempts panics if ctx carries no database connection.
func TransactionValueWithAttempts[T any](ctx context.Context, attempts int, fn func(ctx context.Context) (T, error)) (T, error) {
	return attemptValue(ctx, connection(ctx, "db.TransactionValueWithAttempts"), attempts, fn)
}

// attempt runs fn in a transaction on d up to attempts times, while it
// fails with a deadlock or lock timeout. Inside a transaction, fn runs once,
// as a savepoint.
func (d *DB) attempt(ctx context.Context, attempts int, fn func(ctx context.Context) error) error {
	if d.tx != nil {
		attempts = 1
	}
	var err error
	for range max(attempts, 1) {
		err = d.transaction(ctx, func(tx *DB) error { return fn(tx.Context(ctx)) })
		if failure := FailureOf(err); failure != Deadlock && failure != LockTimeout || ctx.Err() != nil {
			return err
		}
	}

	return err
}

// attemptValue runs fn as [DB.attempt] does, and returns the value of the
// attempt that commits.
func attemptValue[T any](ctx context.Context, conn *DB, attempts int, fn func(ctx context.Context) (T, error)) (T, error) {
	var result T
	err := conn.attempt(ctx, attempts, func(ctx context.Context) error {
		var err error
		result, err = fn(ctx)
		return err
	})
	if err != nil {
		var zero T
		return zero, err
	}

	return result, nil
}

// Begin starts a transaction on d for callers that manage [DB.Commit] and
// [DB.Rollback] manually. Most application code should use [Transaction],
// which handles committing and rolling back on errors or panics. Calling Begin
// on an active transaction starts a savepoint.
func (d *DB) Begin(ctx context.Context) (*DB, error) {
	if err := d.usable(); err != nil {
		return nil, err
	}

	if d.tx != nil {
		// The savepoint holds this level while it's open, so this level's
		// other work waits rather than run inside the savepoint.
		release, err := d.hold(ctx, savepointHold)
		if err != nil {
			return nil, err
		}
		// The savepoint's statements don't guard this level, so a failed
		// statement on this level ends its aborted state here.
		d.guard(ctx)
		savepoint := d.child(transaction{Tx: d.tx.Tx, depth: d.tx.depth + 1, frame: &frame{parent: d.tx.frame}, releaseParent: release})
		hold, err := savepoint.tx.level.take(ctx, statementHold)
		if err != nil {
			release()
			return nil, err
		}
		if _, err := savepoint.execHeld(ctx, hold, "savepoint "+savepoint.savepoint()); err != nil {
			release()
			return nil, err
		}
		d.tx.frame.nest(savepoint.tx.frame)

		return savepoint, nil
	}

	// A transaction runs on the writer, and may write.
	d.wrote(ctx)
	start := time.Now()
	sqlTx, err := d.pool.BeginTx(ctx, nil)
	if err := d.finish(ctx, "begin", start, err); err != nil {
		return nil, err
	}

	return d.child(transaction{Tx: sqlTx, depth: 1, frame: &frame{}}), nil
}

// A transaction is a transaction, or a savepoint that shares the *sql.Tx
// of the transaction it's in.
type transaction struct {
	*sql.Tx
	// depth is 1 for a transaction and more for a savepoint.
	depth int
	// level is the transaction's or savepoint's hold on the connection,
	// and releaseParent lets go of the parent's level that a savepoint
	// holds while it's open.
	level         *level
	releaseParent func()
	// frame holds the work waiting for the transaction to commit. A
	// transaction without one runs that work at once.
	frame *frame
	// ended is set once the transaction or savepoint commits or rolls
	// back.
	ended *atomic.Bool
	// aborted is set once the database rolls back the whole transaction
	// while the transaction goes on, such as MySQL after a deadlock in a
	// savepoint. A transaction shares it with its savepoints, and every
	// later query on them fails with it.
	aborted *atomic.Pointer[abortedError]
	// outside is the connection the outermost transaction began on, which
	// Outside returns to. Nil for a transaction from AsCommitted, which
	// code under test stays in.
	outside *DB
	// statements holds the statements that PrepareContext prepares.
	statements *statements
	// guarding is set once guard's savepoint is open.
	guarding *bool
}

// child returns the transaction or savepoint t, begun from d.
func (d *DB) child(t transaction) *DB {
	t.level = newLevel()
	t.ended = new(atomic.Bool)
	t.guarding = new(bool)
	t.statements = new(statements)
	t.aborted = new(atomic.Pointer[abortedError])
	if d.tx != nil {
		// A savepoint is rolled back with the transaction it's in.
		t.aborted = d.tx.aborted
	}
	t.outside = d
	if d.tx != nil && d.tx.outside != nil {
		t.outside = d.tx.outside
	}

	return &DB{database: d.database, tx: &t}
}

// ErrTransactionEnded is returned when a query runs on a transaction that has
// already committed or rolled back, typically because a goroutine outlived a
// [Transaction] callback while retaining its context.
var ErrTransactionEnded = errors.New("db: the query ran on a transaction that has ended, so the work that ran it outlived the transaction: give work that outlives a transaction db.Outside(ctx), or run it after the commit with db.AfterCommit")

// usable returns the error that every query on d fails with, if any.
func (d *DB) usable() error {
	if d.err != nil {
		return d.err
	}
	if d.tx == nil {
		return nil
	}
	if d.tx.ended.Load() {
		return ErrTransactionEnded
	}
	if aborted := d.tx.aborted.Load(); aborted != nil {
		return aborted
	}

	return nil
}

// Commit commits a transaction started with [DB.Begin], or releases a
// savepoint. When the outermost transaction commits, Commit notifies any
// [TransactionObserver] values watching it and then runs callbacks registered
// with [AfterCommit] in registration order, returning the first failure wrapped
// in an [*AfterCommitError]. If the database has already rolled back the whole
// transaction, such as MySQL after a deadlock, Commit rolls it back instead and
// returns an error wrapping the failure that rolled it back. Calling Commit on
// a connection pool or an already-ended transaction returns an error. Once
// Commit finishes, any further queries on d fail with [ErrTransactionEnded].
func (d *DB) Commit(ctx context.Context) error {
	if d.tx == nil {
		return errors.New("db: Commit needs a transaction, but this DB is a connection pool")
	}
	if err := d.usable(); err != nil {
		if _, aborted := errors.AsType[*abortedError](err); aborted {
			// There's nothing left to commit, so the transaction ends as
			// rolled back.
			_ = d.Rollback(ctx)
		}
		return err
	}

	release, err := d.hold(ctx, statementHold)
	if err != nil {
		return err
	}
	if d.tx.depth > 1 {
		_, err = d.execHeld(ctx, release, "release savepoint "+d.savepoint())
		if err != nil {
			return errors.Join(err, d.Rollback(ctx))
		}
		d.tx.frame.publishWrites()
		if d.tx.frame != nil && d.tx.frame.parent != nil {
			err = d.tx.frame.release()
			d.end()
			return err
		}
		d.end()
		return d.tx.frame.commit()
	}

	d.guard(ctx)
	start := time.Now()
	commitErr := d.tx.Commit()
	release()
	err = d.finish(ctx, "commit", start, commitErr)
	if err == nil {
		d.tx.frame.publishWrites()
	}
	d.end()
	if err != nil {
		outcome := TransactionUnknown
		if d.commitRejected(commitErr) {
			outcome = TransactionRolledBack
		}
		d.tx.frame.finish(outcome)
		return err
	}

	return d.tx.frame.commit()
}

// Rollback rolls back a transaction started with [DB.Begin], or rolls back
// writes made since a savepoint began, discarding any [AfterCommit] callbacks
// registered at that level and notifying any [TransactionObserver] values once
// the rollback completes. Calling Rollback on an already-ended transaction is a
// no-op; calling it on a connection pool returns an error.
func (d *DB) Rollback(ctx context.Context) error {
	if d.tx == nil {
		return errors.New("db: Rollback needs a transaction, but this DB is a connection pool")
	}
	if d.tx.ended.Load() {
		return nil
	}

	if d.tx.depth > 1 {
		// The outer transaction can still commit after the child context is canceled.
		rollbackCtx := context.WithoutCancel(ctx)
		release, err := d.hold(rollbackCtx, statementHold)
		if _, aborted := errors.AsType[*abortedError](err); aborted {
			// The database has rolled back the savepoint with the whole
			// transaction.
			d.end()
			d.tx.frame.finish(TransactionRolledBack)
			return nil
		}
		if err != nil {
			return err
		}
		_, err = d.execHeld(rollbackCtx, func() {}, "rollback to savepoint "+d.savepoint())
		if err == nil {
			_, err = d.execHeld(rollbackCtx, func() {}, "release savepoint "+d.savepoint())
		} else {
			// The savepoint's writes didn't roll back, or the database has
			// rolled back the whole transaction, as MySQL does on a lock
			// wait timeout with innodb_rollback_on_timeout and SQLite does
			// for insert or rollback. Either way, going on would commit
			// those writes or run outside the transaction.
			d.tx.abort(err)
		}
		release()
		d.end()
		d.tx.frame.finish(TransactionRolledBack)
		return err
	}

	// database/sql's Rollback cancels the transaction's running statements
	// and waits for them, so it doesn't wait for the level.
	d.end()
	// A transaction whose context ended has already rolled back.
	start := time.Now()
	err := d.tx.Rollback()
	if errors.Is(err, sql.ErrTxDone) {
		err = nil
	} else {
		err = d.finish(ctx, "rollback", start, err)
	}
	d.tx.frame.finish(TransactionRolledBack)

	return err
}

type commitClassifier interface {
	CommitRejected(err error) bool
}

// commitRejected reports whether a failed root Commit definitely did not commit
// in the database.
func (d *DB) commitRejected(err error) bool {
	if errors.Is(err, sql.ErrTxDone) {
		return true
	}
	if classifier, ok := d.driver.(commitClassifier); ok {
		return classifier.CommitRejected(err)
	}

	return false
}

type abortClassifier interface {
	AbortsTransaction(err error) bool
}

// recordAbort records that the database rolled back d's whole transaction
// when err, from a statement on it, is a failure that does, such as MySQL's
// deadlock in a savepoint. A statement records it before it lets go of the
// transaction's level, so the next statement can't run outside the
// transaction.
func (d *DB) recordAbort(query string, err error) {
	if err == nil || d.tx == nil {
		return
	}
	if classifier, ok := d.driver.(abortClassifier); ok && classifier.AbortsTransaction(err) {
		d.tx.abort(d.wrap(query, err))
	}
}

// abort records that the database rolled back the whole transaction after
// err, unless an earlier failure has.
func (t *transaction) abort(err error) {
	t.aborted.CompareAndSwap(nil, &abortedError{err: err})
}

// An abortedError is what queries and the commit fail with once the database
// has rolled back the whole transaction. It wraps the failure that rolled the
// transaction back, so [FailureOf] classifies it as that failure, and
// [TransactionWithAttempts] retries the whole transaction after a deadlock.
type abortedError struct{ err error }

func (e *abortedError) Error() string {
	return "db: the database rolled back the whole transaction, so it can't run more queries or commit: " + e.err.Error()
}

func (e *abortedError) Unwrap() error { return e.err }

// end ends the transaction or savepoint, and lets a savepoint's parent run
// its other work again.
func (d *DB) end() {
	d.tx.ended.Store(true)
	d.tx.statements.close()
	if d.tx.releaseParent != nil {
		d.tx.releaseParent()
	}
}

// guarded reports whether a failed statement on d leaves d usable, because d
// is a transaction with StatementSavepoints. A statement in a savepoint
// aborts it, as a statement in a transaction does without StatementSavepoints.
func (d *DB) guarded() bool {
	return d.statementSavepoints && d.tx != nil && d.tx.depth == 1
}

func (d *DB) savepoint() string {
	return fmt.Sprintf("laravel_%d", d.tx.depth)
}

// guard sets the savepoint that keeps a statement's failure to that
// statement, when d is a transaction, not a savepoint, with
// StatementSavepoints. A savepoint fails when the transaction is aborted, so
// the last statement failed: rolling back to the savepoint before it ends the
// aborted state. The last statement's error may arrive only as its rows are
// read, which is why the check runs before the next statement rather than
// after each one.
func (d *DB) guard(ctx context.Context) {
	if !d.guarded() {
		return
	}
	if !*d.tx.guarding {
		_, err := d.tx.ExecContext(ctx, "savepoint laravel_statement")
		*d.tx.guarding = err == nil
		return
	}
	if _, err := d.tx.ExecContext(ctx, "release savepoint laravel_statement; savepoint laravel_statement"); err != nil {
		_, _ = d.tx.ExecContext(ctx, "rollback to savepoint laravel_statement")
	}
}

// AfterCommit registers fn to run once ctx's outermost transaction commits, so
// side effects such as sending emails happen only after the database write is
// durable:
//
//	err := db.Transaction(r, func(ctx context.Context) error {
//		if err := model.Create(ctx, &order); err != nil {
//			return err
//		}
//
//		return db.AfterCommit(ctx, func(ctx context.Context) error {
//			return receipts.Send(ctx, order)
//		})
//	})
//
// Inside a savepoint, fn waits for the outermost transaction to commit, and
// rolling back either the savepoint or the outer transaction discards it.
// Outside a transaction, AfterCommit invokes fn immediately and returns its
// error. Registered callbacks run in registration order with ctx bound outside
// the transaction (see [Outside]), stopping at the first error. [Transaction]
// reports that error as an [*AfterCommitError] and returns nil, whereas
// [DB.Commit] returns it directly.
//
// AfterCommit returns an error if called on a transaction that has already
// rolled back.
func AfterCommit(ctx context.Context, fn func(ctx context.Context) error) error {
	ctx, conn := Outside(ctx), inside(ctx)
	if conn == nil || conn.tx == nil {
		return fn(ctx)
	}
	now, err := conn.tx.frame.hold(work{ctx: ctx, fn: fn})
	if err != nil || !now {
		return err
	}

	return fn(ctx)
}

// AsCommitted returns a shallow copy of the transaction d where [AfterCommit]
// callbacks run immediately instead of waiting for d to commit, and callbacks
// registered inside nested savepoints run when their savepoint is released.
// Test harnesses such as laraveltest.RefreshDatabase use AsCommitted so code
// under test sees its own post-commit hooks while running inside a test
// transaction that rolls back at the end of the test.
func (d *DB) AsCommitted() *DB {
	committed := *d.tx
	committed.frame = nil
	committed.outside = nil

	return &DB{database: d.database, tx: &committed}
}

// AfterCommitError wraps an error returned by an [AfterCommit] callback after
// the database transaction has already committed. Because the writes are
// durable, callers must not retry the transaction. [Transaction] reports this
// error to the application's error reporter, and [DB.Commit] returns it.
type AfterCommitError struct {
	// Err is the error returned by the failing callback.
	Err error
}

// Error returns a message indicating that the transaction committed before the
// callback failed.
func (e *AfterCommitError) Error() string {
	return "db: the transaction committed, but work that waited for the commit failed: " + e.Err.Error()
}

// Unwrap returns the underlying callback error.
func (e *AfterCommitError) Unwrap() error {
	return e.Err
}

// TransactionOutcome describes how a database transaction ended.
type TransactionOutcome int

const (
	// TransactionCommitted indicates that the outermost transaction committed
	// in the database.
	TransactionCommitted TransactionOutcome = iota + 1
	// TransactionRolledBack indicates that the transaction, the observed
	// savepoint, or an enclosing transaction rolled back.
	TransactionRolledBack
	// TransactionUnknown indicates that the commit outcome could not be
	// confirmed, such as when the connection dropped before the database
	// replied to COMMIT.
	TransactionUnknown
)

// String returns "committed", "rolled back", or "unknown", or "" for an unset
// outcome.
func (o TransactionOutcome) String() string {
	switch o {
	case TransactionCommitted:
		return "committed"
	case TransactionRolledBack:
		return "rolled back"
	case TransactionUnknown:
		return "unknown"
	default:
		return ""
	}
}

// TransactionObserver watches a database transaction and reports its final
// [TransactionOutcome] once the transaction ends and its connection returns to
// the pool. Obtain one inside a transaction with [ObserveTransaction] or
// [DB.Observe].
type TransactionObserver struct {
	frame *frame
	done  <-chan struct{}
}

// Outcome returns the transaction's final outcome if it has already finished,
// or (0, false) while the transaction (or an enclosing transaction after a
// savepoint release) is still open.
func (o *TransactionObserver) Outcome() (TransactionOutcome, bool) {
	if o == nil || o.frame == nil {
		return 0, false
	}

	o.frame.mu.Lock()
	defer o.frame.mu.Unlock()
	if o.frame.state != finished {
		return 0, false
	}

	return o.frame.outcome, true
}

// Done returns a channel that closes once the observed transaction reaches a
// final outcome and its connection has returned to the pool. Once Done is
// closed, [TransactionObserver.Outcome] returns the final outcome.
func (o *TransactionObserver) Done() <-chan struct{} {
	if o == nil {
		return nil
	}

	return o.done
}

// Wait blocks until the observed transaction reaches a final outcome and its
// connection returns to the pool, or until ctx is canceled. If the transaction
// has already finished, Wait returns its outcome immediately.
//
// Do not call Wait inside the transaction being observed, because the
// transaction cannot finish while its callback is still running.
func (o *TransactionObserver) Wait(ctx context.Context) (TransactionOutcome, error) {
	if outcome, ok := o.Outcome(); ok {
		return outcome, nil
	}

	select {
	case <-o.Done():
		outcome, _ := o.Outcome()
		return outcome, nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// ObserveTransaction returns a [*TransactionObserver] for the transaction
// carried by ctx, or (nil, false) when ctx is not inside a transaction:
//
//	observer, ok := db.ObserveTransaction(ctx)
//	if !ok {
//		return
//	}
//
//	laravel.Background(db.Outside(ctx), func(ctx context.Context) error {
//		outcome, err := observer.Wait(ctx)
//		if err != nil {
//			return err
//		}
//		// React to TransactionCommitted, TransactionRolledBack, or TransactionUnknown.
//		return nil
//	})
//
// Inside a savepoint, rolling back the savepoint resolves its observer to
// [TransactionRolledBack] immediately, while releasing the savepoint keeps the
// observer pending until the outermost transaction finishes.
func ObserveTransaction(ctx context.Context) (*TransactionObserver, bool) {
	conn := inside(ctx)
	if conn == nil {
		return nil, false
	}

	return conn.Observe()
}

// Observe returns a [*TransactionObserver] for the transaction d, or
// (nil, false) when d is a connection pool or a copy from [DB.AsCommitted].
func (d *DB) Observe() (*TransactionObserver, bool) {
	if d == nil || d.tx == nil || d.tx.frame == nil {
		return nil, false
	}

	return d.tx.frame.observe(), true
}

// A frame is a transaction's or a savepoint's work and observers waiting for
// the transaction to finish. A savepoint's frame hands its AfterCommit work to
// its parent when it's released and receives its final outcome from its parent.
type frame struct {
	parent *frame
	writes atomic.Pointer[scope.DatabaseWrites]

	mu       sync.Mutex
	state    frameState
	outcome  TransactionOutcome
	done     chan struct{}
	work     []work
	children []*frame
}

type frameState int

const (
	pending frameState = iota
	released
	finished
)

type work struct {
	ctx context.Context
	fn  func(ctx context.Context) error
}

func (f *frame) observe() *TransactionObserver {
	f.mu.Lock()
	if f.done == nil {
		f.done = make(chan struct{})
		if f.state == finished {
			close(f.done)
		}
	}
	done := f.done
	f.mu.Unlock()

	return &TransactionObserver{frame: f, done: done}
}

func (f *frame) nest(child *frame) {
	if f == nil {
		return
	}

	f.mu.Lock()
	if f.state == finished {
		outcome := f.outcome
		f.mu.Unlock()
		child.finish(outcome)
		return
	}
	f.children = append(f.children, child)
	f.mu.Unlock()
}

// hold keeps w until the commit. It reports whether w should run now,
// because no transaction waits, or the transaction has committed.
func (f *frame) hold(w work) (now bool, err error) {
	if f == nil {
		return true, nil
	}

	f.mu.Lock()
	switch f.state {
	case pending:
		f.work = append(f.work, w)
		f.mu.Unlock()
		return false, nil
	case released:
		parent := f.parent
		f.mu.Unlock()
		return parent.hold(w)
	case finished:
		outcome := f.outcome
		f.mu.Unlock()
		switch outcome {
		case TransactionCommitted:
			return true, nil
		case TransactionUnknown:
			return false, errors.New("db: AfterCommit can't run because the transaction's commit outcome is unknown")
		default:
			return false, errors.New("db: AfterCommit needs a transaction that hasn't rolled back")
		}
	}
	f.mu.Unlock()

	return false, errors.New("db: AfterCommit needs a transaction that hasn't rolled back")
}

// publishWrites passes a savepoint's write to its parent before the parent
// can resume. Only the outermost commit publishes it to the request.
func (f *frame) publishWrites() {
	if f == nil {
		return
	}
	if writes := f.writes.Load(); writes != nil {
		if f.parent != nil {
			f.parent.writes.Store(writes)
		} else {
			writes.Written.Store(true)
		}
	}
}

// release marks a savepoint frame as released and hands its AfterCommit work to
// its parent. Observers remain pending until an enclosing transaction finishes.
func (f *frame) release() error {
	if f == nil {
		return nil
	}

	f.mu.Lock()
	held := f.work
	f.work = nil
	f.state = released
	f.mu.Unlock()

	for _, w := range held {
		now, err := f.parent.hold(w)
		if err == nil && now {
			err = w.fn(w.ctx)
		}
		if err != nil {
			return &AfterCommitError{Err: err}
		}
	}

	return nil
}

// commit ends the outermost frame as committed, notifies observers, and runs
// its AfterCommit work.
func (f *frame) commit() error {
	if f == nil {
		return nil
	}

	f.mu.Lock()
	if f.state == finished {
		f.mu.Unlock()
		return nil
	}
	held := f.work
	f.work = nil
	f.state = finished
	f.outcome = TransactionCommitted
	children := f.children
	f.children = nil
	done := f.done
	f.mu.Unlock()

	if done != nil {
		close(done)
	}
	for _, child := range children {
		child.finish(TransactionCommitted)
	}

	for _, w := range held {
		if err := w.fn(w.ctx); err != nil {
			return &AfterCommitError{Err: err}
		}
	}

	return nil
}

// finish resolves the frame and its released descendants with outcome and
// discards any held AfterCommit work, unless the frame has already finished.
func (f *frame) finish(outcome TransactionOutcome) {
	if f == nil {
		return
	}

	f.mu.Lock()
	if f.state == finished {
		f.mu.Unlock()
		return
	}
	effective := outcome
	if effective == TransactionCommitted && f.parent != nil && f.state != released {
		effective = TransactionRolledBack
	}
	f.state = finished
	f.outcome = effective
	f.work = nil
	children := f.children
	f.children = nil
	done := f.done
	f.mu.Unlock()

	if done != nil {
		close(done)
	}
	for _, child := range children {
		child.finish(effective)
	}
}
