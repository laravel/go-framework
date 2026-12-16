package config

import "time"

// Auth holds the authentication configuration.
type Auth struct {
	// Passwords configures password reset links.
	Passwords Passwords
}

// Passwords holds the password reset configuration. Laravel refuses to start
// when Expire is shorter than one minute or Throttle is longer than Expire.
type Passwords struct {
	// Expire sets how long a password reset link remains valid. It defaults
	// to 60 minutes.
	Expire time.Duration
	// Throttle sets how long a user must wait before requesting another reset
	// link. It defaults to 60 seconds. A non-positive duration disables
	// throttling.
	Throttle time.Duration
}

func defaultAuth() Auth {
	return Auth{Passwords: Passwords{Expire: time.Hour, Throttle: time.Minute}}
}
