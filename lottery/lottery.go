// Package lottery runs probabilistic operations according to configured odds,
// such as sampling 1 in 100 requests for extra logging or pruning expired
// sessions on a fraction of requests.
//
// Create odds with [Odds] and evaluate them with [Lottery.Draw]:
//
//	if lottery.Odds(1, 20).Draw(r) {
//		// Ask this visitor for feedback...
//	}
//
// In tests, supply a [Results] function such as [AlwaysWin], [AlwaysLose], or
// [Fix] via laravel.Options.Lottery to make draws deterministic.
package lottery

import (
	"context"
	"math/rand/v2"
	"sync"

	"go.laravel.com/internal/scope"
)

// Lottery represents the probability of winning a draw, expressed as wins out
// of outOf chances (for example, 2 in 100). When wins is zero or negative, or
// outOf is zero or negative, draws never win. When wins is greater than or
// equal to outOf and outOf is positive, draws always win.
type Lottery struct {
	wins, outOf int
}

// Odds returns a [Lottery] that wins wins times out of outOf draws.
func Odds(wins, outOf int) Lottery {
	return Lottery{wins: wins, outOf: outOf}
}

// Draw evaluates the lottery and reports whether this draw wins. If the
// application in ctx configures a [Results] override via
// laravel.Options.Lottery and that function decides the outcome, Draw returns
// its decision. Otherwise, Draw picks an outcome at random using the configured
// odds.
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

// Results overrides random lottery draws in tests. Use [AlwaysWin],
// [AlwaysLose], or [Fix] to construct one. Returning decided as false falls
// back to random chance for that draw.
type Results func() (won, decided bool)

// AlwaysWin returns a [Results] outcome that causes every draw to win,
// regardless of its odds.
func AlwaysWin() (won, decided bool) { return true, true }

// AlwaysLose returns a [Results] outcome that causes every draw to lose,
// regardless of its odds.
func AlwaysLose() (won, decided bool) { return false, true }

// Fix returns a [Results] function that yields the given outcomes in order for
// subsequent draws across the application, then falls back to random chance
// once the sequence is exhausted:
//
//	lottery.Fix(true, false) // The next draw wins, and the one after loses.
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
