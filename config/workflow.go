package config

import "strings"

// Workflow holds durable workflow storage settings.
type Workflow struct {
	// Store names where Laravel stores workflow run state, read from
	// WORKFLOW_STORE. Built-in stores are database and memory, and packages
	// may register additional stores. When empty, Laravel uses memory in tests
	// and database otherwise.
	Store string
	// Connection names the database connection in [Database.Connections] for
	// the database store, read from DB_WORKFLOW_CONNECTION. When empty, Laravel
	// uses the default database.
	Connection string
}

func workflowFromEnv(env *Env) Workflow {
	return Workflow{
		Store:      strings.ToLower(env.String("WORKFLOW_STORE", "")),
		Connection: env.String("DB_WORKFLOW_CONNECTION", ""),
	}
}
