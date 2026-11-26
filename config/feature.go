package config

import "strings"

// Features holds the feature flag storage settings.
type Features struct {
	// Store names where Laravel stores resolved feature flag values, read from
	// FEATURE_STORE. Built-in stores are database and memory, and packages may
	// register additional stores. When empty, Laravel uses database if the
	// application has a database configured, and memory otherwise.
	Store string
	// Connection names the database connection in [Database.Connections] for
	// the database store, read from DB_FEATURE_CONNECTION. When empty, Laravel
	// uses the default database.
	Connection string
	// Table names the database table for the database store, read from
	// DB_FEATURE_TABLE.
	Table string
}

func featuresFromEnv(env *Env) Features {
	return Features{
		Store:      strings.ToLower(env.String("FEATURE_STORE", "")),
		Connection: env.String("DB_FEATURE_CONNECTION", ""),
		Table:      env.String("DB_FEATURE_TABLE", "features"),
	}
}
