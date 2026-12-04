package db

// Busy is dispatched by the db:monitor command for each database whose server
// has at least --max open connections.
type Busy struct {
	// Connection is the configured name of the connection, such as "default"
	// or "reporting".
	Connection string
	// OpenConnections is how many connections the database server has open,
	// from every client, not only the application's. On PostgreSQL, it also
	// counts the server's own background processes.
	OpenConnections int
}
