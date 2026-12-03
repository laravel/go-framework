package laravel

import (
	"context"
	"errors"
	"fmt"
	"os/exec"

	"go.laravel.com/config"
	"go.laravel.com/console"
)

// startCompose starts the services in the application's Docker Compose file
// when DOCKER_COMPOSE_ENABLED is set, waits until they're running and
// healthy, then runs the pending migrations unless DOCKER_COMPOSE_MIGRATE
// is false. The services keep running after the application stops, so a
// restart, as on every save during development, finds them ready.
func (a *App) startCompose(ctx context.Context, c *console.Console) error {
	compose := a.Config().Docker.Compose
	switch env := a.Config().App.Env; {
	case !compose.Enabled || env == config.Testing:
		return nil
	case env == config.Production:
		c.Warn("DOCKER_COMPOSE_ENABLED is ignored in production.")

		return nil
	}

	docker, err := exec.LookPath("docker")
	if err != nil {
		return errors.New("laravel: DOCKER_COMPOSE_ENABLED needs `docker`, which isn't installed; install Docker Desktop, or Docker Engine with its Compose plugin")
	}
	args := []string{"compose"}
	if compose.File != "" {
		args = append(args, "--file", compose.File)
	}
	args = append(args, "up", "--detach", "--wait")

	c.Step("Starting the Docker Compose services...")
	cmd := exec.CommandContext(ctx, docker, args...)
	cmd.Dir = a.root
	cmd.Stdout, cmd.Stderr = c.Stdout(), c.Stderr()
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		return fmt.Errorf("laravel: `docker compose up` failed: %w", err)
	}

	if !compose.Migrate {
		return nil
	}

	return (&migrateCommand{app: a, force: true}).Run(ctx, c)
}
