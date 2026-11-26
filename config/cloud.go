package config

// LaravelCloud holds the settings Laravel uses to send log lines and events to
// Laravel Cloud. Laravel Cloud sets these environment variables automatically,
// so applications do not configure them by hand.
type LaravelCloud struct {
	// Socket is the address that receives log lines and events, such as
	// unix:///tmp/cloud-init.sock or tcp://127.0.0.1:9000, read from
	// LARAVEL_CLOUD_LOG_SOCKET. The laravel-cloud-socket log channel writes to
	// this address.
	Socket string
}

func cloudFromEnv(env *Env) LaravelCloud {
	return LaravelCloud{
		Socket: env.String("LARAVEL_CLOUD_LOG_SOCKET", "unix:///tmp/cloud-init.sock"),
	}
}
