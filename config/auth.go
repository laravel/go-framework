package config

import "time"

// Auth holds the authentication configuration.
type Auth struct {
	// PasswordTimeout is how long a password confirmation lasts before the
	// auth.RequirePassword middleware asks for the password again, read from
	// AUTH_PASSWORD_TIMEOUT in seconds.
	PasswordTimeout time.Duration
}

func authFromEnv(env *Env) Auth {
	return Auth{PasswordTimeout: time.Duration(env.Value("AUTH_PASSWORD_TIMEOUT", 10800, parseSeconds)) * time.Second}
}
