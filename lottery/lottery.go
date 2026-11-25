// Package lottery runs code on a share of the times it's reached, such as
// logging extra detail for 1 request in 100, with odds that a test can
// decide:
//
//	if lottery.Odds(1, 20).Draw(r) {
//		// Ask this visitor for feedback...
//	}
//
// Laravel draws one itself to clean up expired sessions.
package lottery

import (
	"context"
	"math/rand/v2"
	"sync"

	"go.laravel.com/internal/scope"
)

// A Lottery is odds of winning a draw, such as 2 in 100. Odds of no wins,
// or out of none, never win, and odds whose wins are at least their total
// always do.
type Lottery struct {
	wins, outOf int
}

// Odds returns odds of wins in outOf.
func Odds(wins, outOf int) Lottery {
	return Lottery{wins: wins, outOf: outOf}
}

// Draw reports whether this draw wins. In an application whose
// laravel.Options.Lottery decides the results, as a test's may, the
// Results decides it. Otherwise it's chance.
func (l Lottery) Draw(ctx context.Context) bool {
	if app, ok := scope.Find[interface{ Lottery() Results }](ctx); ok {
		if results := app.Lottery(); results != nil {
			if won, decided := results(); decided {
				return won
			}
		}
	}

	return l.outOf > 0 && rand.IntN(l.outOf) < l.wins
}

// Results decides draws in place of chance, in tests: [AlwaysWin],
// [AlwaysLose], or [Fix]. It returns the next draw's result, and false
// when chance should decide the draw.
type Results func() (won, decided bool)

// AlwaysWin makes every draw win, whatever its odds.
func AlwaysWin() (won, decided bool) { return true, true }

// AlwaysLose makes every draw lose, whatever its odds.
func AlwaysLose() (won, decided bool) { return false, true }

// Fix gives its results to the next draws in order, whichever code makes
// them, and then leaves draws to chance:
//
//	lottery.Fix(true, false) // The next draw wins, the one after loses.
func Fix(results ...bool) Results {
	var mu sync.Mutex

	return func() (bool, bool) {
		mu.Lock()
		defer mu.Unlock()
		if len(results) == 0 {
			return false, false
		}
		won := results[0]
		results = results[1:]

		return won, true
	}
}
