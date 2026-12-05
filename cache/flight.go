package cache

import (
	"context"
	"errors"
	"reflect"
	"sync"

	"go.laravel.com/db"
)

// flightKey names the work of filling one key of one store, so that callers
// that miss the same key at the same time can share it.
type flightKey struct {
	store    Store
	key      string
	flexible bool
}

// flight is one run of a callback that every caller missing the same key
// shares while it runs.
type flight struct {
	done     chan struct{}
	cancel   context.CancelFunc
	callers  int
	raw      []byte
	err      error
	panicked any
}

var (
	flightsMu sync.Mutex
	flights   = map[flightKey]*flight{}
)

// errFlightExited reports that a shared callback ended without returning,
// such as by calling runtime.Goexit.
var errFlightExited = errors.New("cache: the function exited without returning a value")

// coalesce returns the value that fill computes and stores for key, sharing
// one run of fill with every caller in the process that misses the same key
// of the same store while that run is in flight. fill returns its value and
// the value's encoding.
//
// The caller that starts the run gets fill's own value, and each caller that
// joins it decodes its own copy from the encoding, so no two callers share a
// map or slice. fill runs with the first caller's values but without its
// cancellation, so one caller giving up doesn't fail the others: a caller
// whose context ends returns its context's error, and fill's context is
// canceled once no caller is waiting for it. An error reaches every waiting
// caller, and the run is forgotten once it ends, so the next miss runs fill
// again. A caller in a database transaction runs fill itself, since what fill
// reads there may not be committed.
func coalesce[T any](ctx context.Context, c *Cache, key string, flexible bool, fill func(ctx context.Context) (T, []byte, error)) (T, error) {
	if db.InTransaction(ctx) || !reflect.ValueOf(c.store).Comparable() {
		value, _, err := fill(ctx)
		return value, err
	}

	id := flightKey{store: c.store, key: c.prefix + key, flexible: flexible}
	var own T
	flightsMu.Lock()
	f, joined := flights[id]
	if !joined {
		work, cancel := context.WithCancel(context.WithoutCancel(ctx))
		f = &flight{done: make(chan struct{}), cancel: cancel, err: errFlightExited}
		flights[id] = f
		go f.run(id, func() (raw []byte, err error) {
			own, raw, err = fill(work)
			return raw, err
		})
	}
	f.callers++
	flightsMu.Unlock()

	select {
	case <-f.done:
	case <-ctx.Done():
		f.leave(id)
		var zero T
		return zero, ctx.Err()
	}

	if f.panicked != nil {
		panic(f.panicked)
	}
	if !joined {
		return own, f.err
	}
	if f.err != nil {
		var zero T
		return zero, f.err
	}
	value, err := decode[T](key, f.raw)
	if err != nil {
		value, _, err = fill(ctx)
	}

	return value, err
}

// run calls fill, records what it returns or the panic it raises, and then
// forgets f and wakes its callers.
func (f *flight) run(id flightKey, fill func() ([]byte, error)) {
	defer func() {
		if recovered := recover(); recovered != nil {
			f.panicked = recovered
		}
		f.cancel()
		flightsMu.Lock()
		if flights[id] == f {
			delete(flights, id)
		}
		flightsMu.Unlock()
		close(f.done)
	}()

	f.raw, f.err = fill()
}

// leave stops a caller waiting for f, and cancels f's work and forgets it
// when no caller is left waiting.
func (f *flight) leave(id flightKey) {
	flightsMu.Lock()
	defer flightsMu.Unlock()

	f.callers--
	if f.callers > 0 {
		return
	}
	f.cancel()
	if flights[id] == f {
		delete(flights, id)
	}
}
