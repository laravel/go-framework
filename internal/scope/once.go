package scope

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

type unitKey struct{}

// computingKey carries the values that the calls that led to ctx are
// computing, innermost first.
type computingKey struct{}

// A computing is one value being computed, and the value whose computation
// called it.
type computing struct {
	memo   *memo
	parent *computing
}

// A unit is the values that one unit of work remembers, by key.
type unit struct {
	mu     sync.Mutex
	values map[any]*memo
	// waits counts, for each value being computed, the waits of its calls
	// for other values, so a wait that would close a cycle panics instead
	// of hanging.
	waits map[*memo]map[*memo]int
}

// A memo is one remembered value. done closes once value and err are set,
// or once forgotten is, when the call that computed them stopped without a
// result to keep.
type memo struct {
	done      chan struct{}
	value     any
	err       error
	forgotten bool
}

// Once returns what compute returns for key, calling compute only for the
// first call in ctx's unit of work. Calls at the same time wait for the
// first, and a waiter whose ctx ends returns its error without stopping the
// first. A compute that panics, or that fails because its own ctx ended, is
// forgotten, so the next call computes the value again. compute receives
// ctx with key marked as computing, so it passes that ctx on. Once panics,
// naming function, when ctx carries no unit of work, and when computing
// key needs key's own value, directly or through values that other
// goroutines are computing, which would wait for itself forever.
func Once(ctx context.Context, function string, key any, compute func(ctx context.Context) (any, error)) (any, error) {
	u, ok := ctx.Value(unitKey{}).(*unit)
	if !ok {
		missing(function)
	}
	chain, _ := ctx.Value(computingKey{}).(*computing)

	for {
		u.mu.Lock()
		m, found := u.values[key]
		switch {
		case !found:
			m = &memo{done: make(chan struct{})}
			if u.values == nil {
				u.values = map[any]*memo{}
			}
			u.values[key] = m
		case !isDone(m) && u.cycles(m, chain):
			u.mu.Unlock()
			//nolint:perfsprint // concatenating here trips a staticcheck SA4023 crash on Go 1.27.
			panic(fmt.Sprintf("%s: the function calls itself with the same key while it computes the value, directly or through another value it needs, so it would wait for itself forever; compute the inner value with another function or key", function))
		default:
			u.count(chain, m, 1)
		}
		u.mu.Unlock()

		if !found {
			u.compute(context.WithValue(ctx, computingKey{}, &computing{m, chain}), key, m, compute)

			return m.value, m.err
		}

		ended := false
		select {
		case <-m.done:
		case <-ctx.Done():
			ended = true
		}
		u.mu.Lock()
		u.count(chain, m, -1)
		u.mu.Unlock()
		switch {
		case ended:
			return nil, ctx.Err()
		case !m.forgotten:
			return m.value, m.err
		}
	}
}

func isDone(m *memo) bool {
	select {
	case <-m.done:
		return true
	default:
		return false
	}
}

// cycles reports whether waiting for m from a call that computes chain's
// values would wait forever: m is one of them, or m's computation waits,
// through other values, for one of them. u.mu is held.
func (u *unit) cycles(m *memo, chain *computing) bool {
	for c := chain; c != nil; c = c.parent {
		if c.memo == m {
			return true
		}
	}
	for waited := range u.waits[m] {
		if u.cycles(waited, chain) {
			return true
		}
	}

	return false
}

// count adds delta to the waits for m of each value that chain computes,
// since each of them waits for m too. u.mu is held.
func (u *unit) count(chain *computing, m *memo, delta int) {
	for c := chain; c != nil; c = c.parent {
		waits := u.waits[c.memo]
		if waits == nil {
			waits = map[*memo]int{}
			if u.waits == nil {
				u.waits = map[*memo]map[*memo]int{}
			}
			u.waits[c.memo] = waits
		}
		if waits[m] += delta; waits[m] == 0 {
			delete(waits, m)
		}
		if len(waits) == 0 {
			delete(u.waits, c.memo)
		}
	}
}

func (u *unit) compute(ctx context.Context, key any, m *memo, compute func(ctx context.Context) (any, error)) {
	finished := false
	defer func() {
		stopped := ctx.Err() != nil && (errors.Is(m.err, context.Canceled) || errors.Is(m.err, context.DeadlineExceeded))
		if !finished || stopped {
			u.mu.Lock()
			delete(u.values, key)
			m.forgotten = true
			u.mu.Unlock()
		}
		close(m.done)
	}()

	m.value, m.err = compute(ctx)
	finished = true
}
