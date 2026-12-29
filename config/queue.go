package config

import (
	"cmp"
	"encoding/json/v2"
	"errors"
	"time"
)

// Queue holds the queue configuration, including its connections and where
// Laravel records failed jobs and job batches.
type Queue struct {
	// Default names the queue connection in [Queue.Connections] that jobs use
	// unless a dispatch names another, read from QUEUE_CONNECTION. [FromEnv]
	// defaults to database when DATABASE_URL is set, and to sync otherwise.
	Default string
	// CacheStore names the cache store for worker signals, job error counts,
	// unique locks, and debounce state, read from QUEUE_CACHE_STORE. When
	// empty, Laravel uses the application's default cache store.
	CacheStore string
	// Connections maps queue connection names to their settings. [FromEnv]
	// defines database, redis, sqs, sync, and discard, plus cloud on Laravel
	// Cloud when managed queues are attached. Add entries to configure extra
	// connections or alternate settings for the same driver:
	//
	//	cfg.Queue.Connections["reports"] = config.QueueConnection{
	//		Driver: "database", Connection: "reporting", Table: "report_jobs", Queue: "reports",
	//	}
	Connections map[string]QueueConnection
	// Failed configures where Laravel records jobs that exhaust their retries.
	Failed FailedJobs
	// Batches configures where Laravel tracks job batch progress.
	Batches JobBatches
}

// QueueConnection configures a queue backend and the default queue name for
// jobs dispatched through it.
type QueueConnection struct {
	// Driver selects the queue backend: database, redis, sqs, cloud, sync, or
	// discard. A connection with the same name in
	// laravel.Options.QueueConnections replaces this entry with a custom
	// driver.
	Driver string
	// Connection names the database connection in [Database.Connections] for
	// the database driver (empty uses the default database), or the Redis
	// connection in [Redis.Connections] for the redis driver.
	Connection string
	// Table names the database table for the database driver.
	Table string
	// Queue is the default queue name for jobs dispatched without an explicit
	// queue.
	Queue string
	// BlockFor sets how long a redis queue worker blocks waiting for a job
	// before polling again. Zero disables blocking and sleeps between polls
	// instead.
	BlockFor time.Duration
	// SQS holds Amazon SQS settings for the sqs and cloud drivers.
	SQS SQS
	// Cloud holds Laravel Cloud agent and event socket settings for the cloud
	// driver.
	Cloud Cloud
}

// SQS configures Amazon SQS queues for an sqs or cloud connection. Laravel
// builds each queue URL by joining [SQS.Prefix], the queue name, and
// [SQS.Suffix]. When Prefix is empty, Laravel looks up the URL by queue name
// through SQS. A queue name that is already a URL is used verbatim.
type SQS struct {
	// Region is the AWS region for the queue. The sqs connection reads
	// SQS_REGION, then AWS_DEFAULT_REGION. If both are empty, the driver uses
	// the standard AWS chain (AWS_REGION, the AWS profile, or EC2 instance
	// metadata) and falls back to us-east-1.
	Region string
	// Prefix is the URL prefix up to the queue name, such as
	// https://sqs.us-east-1.amazonaws.com/123456789012, read from SQS_PREFIX.
	// When empty, Laravel looks up each queue URL by name.
	Prefix string
	// Suffix is appended to each queue name (before .fifo on FIFO queues),
	// such as -production, read from SQS_SUFFIX.
	Suffix string
	// Endpoint overrides the regional SQS endpoint, read from
	// AWS_ENDPOINT_URL_SQS, such as for a local SQS emulator. When empty,
	// Laravel uses the standard AWS endpoint for [SQS.Region].
	Endpoint string
	// Credentials holds explicit AWS keys for signing requests. When empty,
	// Laravel resolves credentials using the standard AWS chain, such as an
	// IAM role.
	Credentials AWSCredentials
	// Overflow stores job payloads that exceed the SQS size limit in the
	// application cache, read from SQS_OVERFLOW_ENABLED. When false,
	// dispatching an oversized job returns an error. The cloud connection
	// reads this from Laravel Cloud's managed queue config or
	// CLOUD_QUEUE_OVERFLOW_ENABLED.
	Overflow bool
	// OverflowAlways stores every job payload in the cache rather than only
	// payloads that exceed the SQS size limit.
	OverflowAlways bool
	// OverflowStore names the cache store that holds overflow payloads, read
	// from SQS_OVERFLOW_STORE, or CLOUD_QUEUE_OVERFLOW_STORE on the cloud
	// connection. When empty, Laravel uses the default cache store.
	OverflowStore string
}

// Cloud configures Laravel Cloud's queue agent and event socket for a cloud
// queue connection.
type Cloud struct {
	// Agent is the Unix socket path of Laravel Cloud's queue agent, which
	// delivers jobs to a single-queue worker. When empty, the worker polls SQS
	// directly.
	Agent string
	// Events is the socket address where workers report job progress and
	// permanent failures, such as unix:///tmp/cloud-init.sock or
	// tcp://127.0.0.1:9000, read from LARAVEL_CLOUD_LOG_SOCKET.
	Events string
}

// FailedJobs configures where Laravel stores jobs that exhaust their retries
// so queue:retry can run them again.
type FailedJobs struct {
	// Discard disables recording failed jobs.
	Discard bool
	// Connection names the database connection in [Database.Connections], read
	// from DB_QUEUE_FAILED_CONNECTION. When empty, Laravel uses the default
	// database.
	Connection string
	// Table names the database table for failed jobs, read from
	// DB_QUEUE_FAILED_TABLE.
	Table string
}

// JobBatches configures where Laravel stores job batch progress.
type JobBatches struct {
	// Connection names the database connection in [Database.Connections]. When
	// empty, Laravel uses the default database.
	Connection string
	// Table names the database table that stores batch records, and JobsTable
	// names the table that stores individual jobs belonging to each batch.
	Table, JobsTable string
}

func queueFromEnv(env *Env) Queue {
	fallback := "sync"
	if env.String("DATABASE_URL", "") != "" {
		fallback = "database"
	}

	queue := Queue{
		Default:    env.String("QUEUE_CONNECTION", fallback),
		CacheStore: env.String("QUEUE_CACHE_STORE"),
		Connections: map[string]QueueConnection{
			"database": {
				Driver:     "database",
				Connection: env.String("DB_QUEUE_CONNECTION", ""),
				Table:      env.String("DB_QUEUE_TABLE", "jobs"),
				Queue:      env.String("DB_QUEUE", "default"),
			},
			"sqs": {Driver: "sqs", Queue: env.String("SQS_QUEUE", "default"), SQS: sqsFromEnv(env)},
			"redis": {
				Driver:     "redis",
				Connection: env.String("REDIS_QUEUE_CONNECTION", "default"),
				Queue:      env.String("REDIS_QUEUE", "default"),
			},
			"sync":    {Driver: "sync", Queue: "default"},
			"discard": {Driver: "discard", Queue: "default"},
		},
		Failed: FailedJobs{
			Connection: env.String("DB_QUEUE_FAILED_CONNECTION", ""),
			Table:      env.String("DB_QUEUE_FAILED_TABLE", "failed_jobs"),
		},
		Batches: JobBatches{Table: "job_batches", JobsTable: "job_batch_jobs"},
	}

	managed, ok := env.Lookup("LARAVEL_CLOUD_MANAGED_QUEUES_CONFIG")
	if !ok {
		return queue
	}
	connection, err := cloudFromJSON(managed)
	if err != nil {
		// The description holds credentials, so the problem doesn't quote it.
		env.record("LARAVEL_CLOUD_MANAGED_QUEUES_CONFIG", errors.New("config: LARAVEL_CLOUD_MANAGED_QUEUES_CONFIG isn't Laravel Cloud's JSON description of managed queues"))
		return queue
	}

	connection.Cloud.Events = cloudFromEnv(env).Socket
	if !connection.SQS.Overflow && env.Bool("CLOUD_QUEUE_OVERFLOW_ENABLED", false) {
		connection.SQS.Overflow = true
		connection.SQS.OverflowAlways = env.Bool("CLOUD_QUEUE_OVERFLOW_ALWAYS", false)
		connection.SQS.OverflowStore = env.String("CLOUD_QUEUE_OVERFLOW_STORE", "")
	}
	queue.Connections["cloud"] = connection

	return queue
}

func sqsFromEnv(env *Env) SQS {
	return SQS{
		Region:        env.String("SQS_REGION", env.String("AWS_DEFAULT_REGION")),
		Prefix:        env.String("SQS_PREFIX", ""),
		Suffix:        env.String("SQS_SUFFIX", ""),
		Endpoint:      env.String("AWS_ENDPOINT_URL_SQS", ""),
		Credentials:   awsCredentialsFromEnv(env),
		Overflow:      env.Bool("SQS_OVERFLOW_ENABLED", false),
		OverflowStore: env.String("SQS_OVERFLOW_STORE", ""),
	}
}

// cloudFromJSON reads Laravel Cloud's description of an application's
// managed queues into the cloud connection.
func cloudFromJSON(managed string) (QueueConnection, error) {
	var described struct {
		Connection struct {
			Region   string `json:"region"`
			Prefix   string `json:"prefix"`
			Suffix   string `json:"suffix"`
			Queue    string `json:"queue"`
			Key      string `json:"key"`
			Secret   string `json:"secret"`
			Token    string `json:"token"`
			Overflow struct {
				Enabled bool   `json:"enabled"`
				Always  bool   `json:"always"`
				Store   string `json:"store"`
			} `json:"overflow"`
		} `json:"connection"`
		Agent struct {
			Enabled bool   `json:"enabled"`
			Socket  string `json:"socket"`
		} `json:"agent"`
	}
	if err := json.Unmarshal([]byte(managed), &described); err != nil {
		return QueueConnection{}, err
	}
	c := described.Connection
	cloud := QueueConnection{
		Driver: "cloud",
		Queue:  cmp.Or(c.Queue, "default"),
		SQS: SQS{
			Region:         cmp.Or(c.Region, "us-east-1"),
			Prefix:         c.Prefix,
			Suffix:         c.Suffix,
			Overflow:       c.Overflow.Enabled,
			OverflowAlways: c.Overflow.Enabled && c.Overflow.Always,
			OverflowStore:  c.Overflow.Store,
		},
	}
	if c.Key != "" && c.Secret != "" {
		cloud.SQS.Credentials = AWSCredentials{AccessKeyID: c.Key, SecretAccessKey: c.Secret, SessionToken: c.Token}
	}
	if described.Agent.Enabled {
		cloud.Cloud.Agent = cmp.Or(described.Agent.Socket, "/tmp/cloud-agent.sock")
	}

	return cloud, nil
}
