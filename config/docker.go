package config

// Docker holds the settings for running the application's local services
// with Docker.
type Docker struct {
	Compose Compose
}

// Compose holds the settings for starting the services in the application's
// Docker Compose file, such as its database, before serve or a worker runs.
type Compose struct {
	// Enabled starts the Compose file's services with docker compose up
	// before serve and the long-running commands, read from
	// DOCKER_COMPOSE_ENABLED. Laravel never starts them in production or in
	// tests.
	Enabled bool
	// File is the path of the Compose file, read from DOCKER_COMPOSE_FILE.
	// When empty, Docker Compose looks for compose.yaml in the application's
	// root directory.
	File string
	// Migrate runs the pending migrations once serve has started the
	// services, read from DOCKER_COMPOSE_MIGRATE.
	Migrate bool
}

func dockerFromEnv(env *Env) Docker {
	return Docker{
		Compose: Compose{
			Enabled: env.Bool("DOCKER_COMPOSE_ENABLED", false),
			File:    env.String("DOCKER_COMPOSE_FILE", ""),
			Migrate: env.Bool("DOCKER_COMPOSE_MIGRATE", true),
		},
	}
}
