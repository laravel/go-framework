package db

import (
	"context"
	"errors"
	"sync"
)

// A level is a transaction's or a savepoint's hold on the transaction's
// connection, which runs one statement at a time and has one result set open
// at a time. A statement holds its level until its rows are read. A cursor
// holds it until its loop ends, and a savepoint holds its parent's level
// until the savepoint ends, so the parent's other work can't run inside the
// savepoint.
type level struct {
	mu     sync.Mutex
	holder *hold
	// freed closes when the holder lets go.
	freed chan struct{}
}

type hold struct {
	branch *branch
	kind   holdKind
}

type holdKind int

const (
	statementHold holdKind = iota
	cursorHold
	savepointHold
)

func newLevel() *level {
	return &level{freed: make(chan struct{})}
}

// take waits for the level and holds it as kind, and returns the function
// that lets it go. A cursor or a savepoint that ctx's own work holds fails
// instead, since that work would wait for itself.
func (l *level) take(ctx context.Context, kind holdKind) (func(), error) {
	b := branchOf(ctx)
	for {
		l.mu.Lock()
		if l.holder == nil {
			l.holder = &hold{branch: b, kind: kind}
			l.mu.Unlock()
			return sync.OnceFunc(l.release), nil
		}
		holder, freed := *l.holder, l.freed
		l.mu.Unlock()
		if holder.kind != statementHold && holder.branch == b {
			if holder.kind == cursorHold {
				return nil, ErrCursorOpen
			}
			return nil, ErrSavepointOpen
		}

		select {
		case <-freed:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (l *level) release() {
	l.mu.Lock()
	l.holder = nil
	close(l.freed)
	l.freed = make(chan struct{})
	l.mu.Unlock()
}

// ErrSavepointOpen is returned when a query runs on an outer transaction while
// a nested transaction (savepoint) is still open on the same goroutine, such as
// passing the outer ctx inside a nested [Transaction] callback.
var ErrSavepointOpen = errors.New("db: a nested transaction on this transaction is still open, and a query would run inside it: run queries inside db.Transaction with the ctx its function receives, and give goroutines of your own db.Concurrent(ctx)")

// ErrCursorOpen is returned when a query runs on a transaction while a [Cursor]
// is still open on that same transaction, such as querying inside a cursor
// loop.
var ErrCursorOpen = errors.New("db: a cursor holds the transaction's connection until its loop ends: read the rows with Select or Get first when the loop needs to run queries")

type branchKey struct{}

// A branch is a piece of work that runs at the same time as other work in
// a transaction.
type branch struct{ _ byte }

func branchOf(ctx context.Context) *branch {
	b, _ := ctx.Value(branchKey{}).(*branch)

	return b
}

// Concurrent returns a copy of ctx for a goroutine that runs concurrently with
// other work in the same transaction:
//
//	g.Go(func() error { return orders.Ship(db.Concurrent(ctx), id) })
//
// Because a transaction executes one statement at a time, queries using a
// Concurrent context wait their turn behind other goroutines, while a query on
// the same branch that would deadlock against its own open savepoint or cursor
// fails with [ErrSavepointOpen] or [ErrCursorOpen]. Outside a transaction,
// queries already run concurrently on the connection pool.
func Concurrent(ctx context.Context) context.Context {
	return context.WithValue(ctx, branchKey{}, new(branch))
}
