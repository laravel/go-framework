package laravel

import (
	"context"
	"flag"
	"math"
	"time"

	"go.laravel.com/console"
	"go.laravel.com/db"
	"go.laravel.com/internal/scope"
	"go.laravel.com/str"
)

type pruneTokensCommand struct {
	app   *App
	hours int64
}

func (*pruneTokensCommand) Name() string        { return "auth:prune-tokens" }
func (*pruneTokensCommand) Description() string { return "Delete expired personal access tokens" }

func (p *pruneTokensCommand) Flags(flags *flag.FlagSet) {
	flags.Int64Var(&p.hours, "hours", 24, "Delete tokens that expired more than this many `hours` ago")
}

func (p *pruneTokensCommand) Run(ctx context.Context, c *console.Console) error {
	const maxHours = math.MaxInt64 / int64(time.Hour)
	if p.hours < 0 || p.hours > maxHours {
		return console.Usagef("`--hours` must be between 0 and %d", maxHours)
	}
	if p.app.tokenOwner == nil {
		c.Warn("Personal access tokens aren't enabled.")
		return nil
	}
	before := scope.Now(ctx).Add(-time.Duration(p.hours) * time.Hour)
	deleted, err := db.Table("personal_access_tokens").WhereLt("expires_at", before).Delete(ctx)
	if err != nil {
		return err
	}
	if deleted == 0 {
		c.Info("No expired personal access tokens found.")
	} else {
		c.Successf("%d expired personal access %s deleted.", deleted, str.Plural("token", int(deleted)))
	}
	return nil
}
