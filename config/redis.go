package config

// Redis holds the named Redis connections shared by your application code and
// the Redis cache, session, and queue drivers.
type Redis struct {
	// Connections maps Redis connection names to their settings. [FromEnv]
	// defines default (from REDIS_URL and REDIS_DB) and cache (from REDIS_URL
	// and REDIS_CACHE_DB). Add entries to configure additional servers:
	//
	//	cfg.Redis.Connections["queues"] = config.RedisConnection{URL: "redis://queues.internal:6379"}
	Connections map[string]RedisConnection
}

// RedisConnection configures a single Redis server or a Redis Cluster.
type RedisConnection struct {
	// URL is the server address, such as redis://user:secret@redis.internal:6379,
	// rediss:// for TLS, or unix:///run/redis.sock. Query parameters configure
	// client options such as ?read_timeout=10s&pool_size=20.
	URL string
	// DB selects the Redis database number. A database number in
	// [RedisConnection.URL], such as /2 in redis://redis.internal:6379/2,
	// overrides this field.
	DB int
	// Cluster lists seed node URLs for a Redis Cluster instead of
	// [RedisConnection.URL], such as redis://10.0.0.1:6379 and
	// redis://10.0.0.2:6379. The client discovers the remaining nodes and
	// applies the first node's credentials and query options to every node.
	// Redis Cluster supports only database 0, so leave [RedisConnection.DB] at
	// zero.
	Cluster []string
}

func redisFromEnv(env *Env) Redis {
	url := env.String("REDIS_URL", "redis://127.0.0.1:6379")

	return Redis{
		Connections: map[string]RedisConnection{
			"default": {URL: url, DB: env.Int("REDIS_DB", 0)},
			"cache":   {URL: url, DB: env.Int("REDIS_CACHE_DB", 1)},
		},
	}
}
