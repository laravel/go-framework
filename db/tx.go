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
)

// Transaction runs fn in a transaction on ctx's connection, and gives fn
// a context that's in the transaction. Everything that runs with that
// context joins the transaction: queries, model writes and their hooks,
// factories, ListenAtDispatch listeners, and the functions it calls:
//
//	err := db.Transaction(r, func(ctx context.Context) error {
//		if err := model.Create(ctx, &order); err != nil {
//			return err
//		}
//
//		return orders.ReserveStock(ctx, order)
//	})
//
// It commits when fn returns nil, and rolls back when fn returns an error
// or panics. Inside another transaction, Transaction is a savepoint: when
// fn fails, only its writes roll back, and the outer transaction carries
// on.
//
// Work that outlives fn, such as a goroutine it starts, mustn't use its
// context once Transaction returns: its queries fail with
// [ErrTransactionEnded]. Give such work [Outside], or hold it with
// [AfterCommit].
//
// When work that [AfterCommit] held fails after the commit, such as an
// event's listener or a queued job's push, the data stays committed, so
// Transaction returns nil. It reports the failure as an [*AfterCommitError]
// to the application's report hook, as laravel.Report does, or logs it
// when ctx carries no application.
func Transaction(ctx context.Context, fn func(ctx context.Context) error) error {
	return connection(ctx, "db.Transaction").transaction(ctx, func(tx *DB) error {
		return fn(tx.Context(ctx))
	})
}

// transaction runs fn in a transaction on d, as [Transaction] does.
func (d *DB) transaction(ctx context.Context, fn func(tx *DB) error) (err error) {
	tx, err := d.Begin(ctx)
	if err != nil {
		return err
	}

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

	err = tx.Commit(ctx)
	if held, ok := errors.AsType[*AfterCommitError](err); ok {
		// The data is committed, so the caller has nothing to undo or retry.
		d.report(ctx, held)

		return nil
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

	cmp.Or(d.logger, slog.Default()).ErrorContext(ctx, err.Error())
}

// TransactionWithAttempts runs fn as [Transaction] does, and runs it again
// when the database cancels it to break a deadlock or a lock wait, up to
// attempts times in all. Other errors don't retry. Keep work that can't run
// twice, such as sending an email, out of fn, or hold it with
// [AfterCommit]: a failed attempt discards it, and once the transaction
// commits, an error from the held work doesn't retry.
//
// Inside another transaction, fn runs once, as a savepoint, and a deadlock
// returns to the outer transaction: MySQL rolls back the whole transaction
// on a deadlock, so only the outermost one can run again.
func TransactionWithAttempts(ctx context.Context, attempts int, fn func(ctx context.Context) error) error {
	conn := connection(ctx, "db.TransactionWithAttempts")
	if conn.tx != nil {
		attempts = 1
	}
	var err error
	for range max(attempts, 1) {
		err = conn.transaction(ctx, func(tx *DB) error { return fn(tx.Context(ctx)) })
		if failure := FailureOf(err); failure != Deadlock && failure != LockTimeout {
			return err
		}
		if ctx.Err() != nil {
			return err
		}
	}

	return err
}

// Begin starts a transaction for code that holds a *DB and commits or
// rolls back itself. Most code should use [Transaction], which does both.
// On a transaction, Begin starts a savepoint.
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

		return savepoint, nil
	}

	// A transaction runs on the writer, and may write.
	d.wrote(ctx)
	sqlTx, err := d.pool.BeginTx(ctx, nil)
	if err != nil {
		return nil, d.finish(ctx, "begin", time.Now(), err)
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
	// outside is the connection the outermost transaction began on, which
	// Outside returns to. Nil for a transaction from AsCommitted, which
	// code under test stays in.
	outside *DB
	// statements holds the statements that PrepareContext prepares.
	statements *statements
}

// child returns the transaction or savepoint t, begun from d.
func (d *DB) child(t transaction) *DB {
	t.level = newLevel()
	t.ended = new(atomic.Bool)
	t.statements = new(statements)
	t.outside = d
	if d.tx != nil && d.tx.outside != nil {
		t.outside = d.tx.outside
	}

	return &DB{database: d.database, tx: &t}
}

// ErrTransactionEnded is the error of a query on a transaction that has
// committed or rolled back. The work that ran the query outlived the
// transaction, such as a goroutine started inside [Transaction] that kept
// its context.
var ErrTransactionEnded = errors.New("db: the query ran on a transaction that has ended, so the work that ran it outlived the transaction: give work that outlives a transaction db.Outside(ctx), or run it after the commit with db.AfterCommit")

// usable returns the error that every query on d fails with, if any.
func (d *DB) usable() error {
	if d.err != nil {
		return d.err
	}
	if d.tx != nil && d.tx.ended.Load() {
		return ErrTransactionEnded
	}

	return nil
}

// Commit commits a transaction from [DB.Begin], or releases a savepoint.
// Once the outermost transaction commits, Commit runs the work that
// [AfterCommit] holds, and returns its error as an [*AfterCommitError].
// The transaction ends either way, so its later queries fail with
// [ErrTransactionEnded].
func (d *DB) Commit(ctx context.Context) error {
	if d.tx == nil {
		return errors.New("db: Commit needs a transaction, but this DB is a connection pool")
	}
	if err := d.usable(); err != nil {
		return err
	}

	release, err := d.hold(ctx, statementHold)
	if err != nil {
		return err
	}
	if d.tx.depth > 1 {
		_, err = d.execHeld(ctx, release, "release savepoint "+d.savepoint())
	} else {
		start := time.Now()
		commitErr := d.tx.Commit()
		release()
		err = d.finish(ctx, "commit", start, commitErr)
	}
	d.end()
	if err != nil {
		return err
	}

	return d.tx.frame.commit()
}

// Rollback rolls back a transaction from [DB.Begin], or the writes since a
// savepoint began. Rolling back a transaction that has ended does nothing.
func (d *DB) Rollback(ctx context.Context) error {
	if d.tx == nil {
		return errors.New("db: Rollback needs a transaction, but this DB is a connection pool")
	}
	if d.tx.ended.Load() {
		return nil
	}

	d.tx.frame.rollBack()
	if d.tx.depth > 1 {
		release, err := d.hold(ctx, statementHold)
		if err != nil {
			return err
		}
		_, err = d.execHeld(ctx, release, "rollback to savepoint "+d.savepoint())
		d.end()
		return err
	}

	// database/sql's Rollback cancels the transaction's running statements
	// and waits for them, so it doesn't wait for the level.
	d.end()
	if err := d.tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
		return d.finish(ctx, "rollback", time.Now(), err)
	}

	return nil
}

// end ends the transaction or savepoint, and lets a savepoint's parent run
// its other work again.
func (d *DB) end() {
	d.tx.ended.Store(true)
	d.tx.statements.close()
	if d.tx.releaseParent != nil {
		d.tx.releaseParent()
	}
}

func (d *DB) savepoint() string {
	return fmt.Sprintf("laravel_%d", d.tx.depth)
}

// guard sets the savepoint that keeps a statement's failure to that
// statement, when d has StatementSavepoints. A savepoint fails when the
// transaction is aborted, so the last statement failed: rolling back to the
// savepoint before it ends the aborted state. The last statement's error may
// arrive only as its rows are read, which is why the check runs before the
// next statement rather than after each one.
func (d *DB) guard(ctx context.Context) {
	if !d.statementSavepoints {
		return
	}
	if _, err := d.tx.ExecContext(ctx, "savepoint laravel_statement"); err != nil {
		_, _ = d.tx.ExecContext(ctx, "rollback to savepoint laravel_statement")
	}
}

// AfterCommit runs fn once the transaction that ctx is in commits, such as
// to send an email only for an order that was saved:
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
// Inside a savepoint, fn waits for the outermost transaction, and a
// rollback of the savepoint or the transaction discards it. Outside a
// transaction, AfterCommit runs fn at once and returns its error. Held
// functions run in the order they were registered, once the commit has
// succeeded, with ctx outside the transaction, as [Outside] returns it. The
// first one to fail stops the rest. [Transaction] reports its error in an
// [*AfterCommitError] and returns nil, since the data is committed, and
// [DB.Commit] returns it.
//
// AfterCommit fails in a transaction that has rolled back.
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

// AsCommitted returns a copy of the transaction for which [AfterCommit]
// doesn't wait: it runs functions at once, and those registered in a
// savepoint that the copy begins run when the savepoint is released. The
// copy is for a transaction that a test rolls back, so that the code under
// test, which runs in savepoints of it, sees its own commits.
// laraveltest.RefreshDatabase gives the application its test transaction
// this way, and [Outside] leaves code in it.
func (d *DB) AsCommitted() *DB {
	committed := *d.tx
	committed.frame = nil
	committed.outside = nil

	return &DB{database: d.database, tx: &committed}
}

// An AfterCommitError is the error of a function that [AfterCommit]
// held until a commit. The transaction's data is committed, so running the
// transaction again would write it twice. [Transaction] reports it, and
// [DB.Commit] returns it.
type AfterCommitError struct {
	Err error
}

func (e *AfterCommitError) Error() string {
	return "db: the transaction committed, but work that waited for the commit failed: " + e.Err.Error()
}

func (e *AfterCommitError) Unwrap() error {
	return e.Err
}

// A frame is a transaction's or a savepoint's work waiting for the commit.
// A savepoint's frame hands its work to its parent when it's released.
type frame struct {
	parent *frame

	mu    sync.Mutex
	state frameState
	work  []work
}

type frameState int

const (
	pending frameState = iota
	released
	committed
	rolledBack
)

type work struct {
	ctx context.Context
	fn  func(ctx context.Context) error
}

// hold keeps w until the commit. It reports whether w should run now,
// because no transaction waits, or the transaction has committed.
func (f *frame) hold(w work) (now bool, err error) {
	if f == nil {
		return true, nil
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	switch f.state {
	case pending:
		f.work = append(f.work, w)
		return false, nil
	case released:
		return f.parent.hold(w)
	case committed:
		return true, nil
	}

	return false, errors.New("db: AfterCommit needs a transaction that hasn't rolled back")
}

// commit ends the frame's transaction or savepoint. The outermost one runs
// its work, and a savepoint hands it to its parent.
func (f *frame) commit() error {
	if f == nil {
		return nil
	}

	f.mu.Lock()
	held := f.work
	f.work = nil
	f.state = committed
	if f.parent != nil {
		f.state = released
	}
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

// rollBack discards the frame's work, unless it has already ended.
func (f *frame) rollBack() {
	if f == nil {
		return
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.state == pending {
		f.state = rolledBack
		f.work = nil
	}
}
