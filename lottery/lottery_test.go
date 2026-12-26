package lottery_test

import (
	"context"
	"slices"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"
	"go.laravel.com/lottery"
)

func draws(ctx context.Context, odds lottery.Lottery, n int) int {
	wins := 0
	for range n {
		if odds.Draw(ctx) {
			wins++
		}
	}

	return wins
}

func TestOddsDecideHowOftenADrawWins(t *testing.T) {
	ctx := context.Background()
	for _, test := range []struct {
		name        string
		odds        lottery.Lottery
		least, most int
	}{
		{"no wins", lottery.Odds(0, 10), 0, 0},
		{"out of none", lottery.Odds(1, 0), 0, 0},
		{"every win", lottery.Odds(10, 10), 1000, 1000},
		{"more wins than draws", lottery.Odds(3, 2), 1000, 1000},
		{"1 in 2", lottery.Odds(1, 2), 400, 600},
		{"1 in 4", lottery.Odds(1, 4), 150, 350},
	} {
		if wins := draws(ctx, test.odds, 1000); wins < test.least || wins > test.most {
			t.Errorf("%s won %d of 1000 draws, want %d to %d", test.name, wins, test.least, test.most)
		}
	}
}

func TestDrawsUseTheApplicationsResults(t *testing.T) {
	never, always := lottery.Odds(0, 1), lottery.Odds(1, 1)
	won := laraveltest.New(t, laravel.Options{}, laraveltest.Lottery(lottery.AlwaysWin)).Context()
	lost := laraveltest.New(t, laravel.Options{}, laraveltest.Lottery(lottery.AlwaysLose)).Context()

	if !never.Draw(won) {
		t.Error("AlwaysWin lost a draw")
	}
	if always.Draw(lost) {
		t.Error("AlwaysLose won a draw")
	}

	fixed := laraveltest.New(t, laravel.Options{}, laraveltest.Lottery(lottery.Fix(false, true, true))).Context()
	got := []bool{always.Draw(fixed), never.Draw(fixed), never.Draw(fixed), always.Draw(fixed), never.Draw(fixed)}
	want := []bool{false, true, true, true, false}
	if !slices.Equal(got, want) {
		t.Errorf("Fix(false, true, true) then chance gave %v, want %v", got, want)
	}
}
