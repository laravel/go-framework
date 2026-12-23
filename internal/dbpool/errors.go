package dbpool

import "strings"

// UpsertMismatch is the text in the error a MySQL or MariaDB upsert raises when
// an incoming row duplicates a row other than the one its unique columns match.
const UpsertMismatch = "duplicate entry outside the unique columns of the upsert"

// LostConnection checks a server error after the driver has ruled out more
// specific failures. Proxies can report a missing primary or shard with a
// generic error code, so only the server's message identifies the failure.
func LostConnection(state, message string) bool {
	if strings.HasPrefix(state, "08") {
		return true
	}

	for _, fragment := range []string{
		"read-only option so it cannot execute this statement",
		"server is shutting down",
		"vtgate connection error: no healthy endpoints",
		"primary is not serving, there may be a reparent operation in progress",
		"current keyspace is being resharded",
		"no healthy tablet available",
		"transaction pool connection limit exceeded",
		"no primary available for branch",
		"no replica available for branch",
		"no running members available for branch",
		"failed to connect to upstream",
		"failed to send startup message",
		"failed to read startup message",
		"canceling statement due to conflict with recovery",
	} {
		if strings.Contains(message, fragment) {
			return true
		}
	}

	return false
}
