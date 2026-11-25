package session

import (
	"context"
	"time"

	"github.com/laravel/go-framework/db"
	"github.com/laravel/go-framework/internal/scope"
)

// DatabaseStore keeps sessions in a database table with Laravel's columns:
// id, user_id, ip_address, user_agent, payload, and last_activity, a
// date-time. Each write records the logged-in user's ID, and the client's
// IP address and user agent, as of the session's latest request, so the
// table shows the devices each user is logged in on.
type DatabaseStore struct {
	conn     *db.DB
	table    string
	lifetime time.Duration
}

// NewDatabaseStore returns a store that keeps sessions in table, such as
// sessions. Sessions expire once they are idle for lifetime.
func NewDatabaseStore(conn *db.DB, table string, lifetime time.Duration) *DatabaseStore {
	return &DatabaseStore{conn: conn, table: table, lifetime: lifetime}
}

func (d *DatabaseStore) Read(ctx context.Context, id string) ([]byte, error) {
	var rows []struct {
		Payload      string
		LastActivity time.Time
	}
	err := db.Table(d.table).On(d.conn).Select("payload", "last_activity").Where("id", "=", id).Get(ctx, &rows)
	if err != nil || len(rows) == 0 || rows[0].LastActivity.Before(d.idleSince(ctx)) {
		return nil, err
	}

	return []byte(rows[0].Payload), nil
}

// Write updates an existing session's row only if the row is still there,
// so a request that overlaps a sign-out can't store the session again.
func (d *DatabaseStore) Write(ctx context.Context, id string, payload []byte, write Write) error {
	row := db.Values{
		"payload":       string(payload),
		"last_activity": scope.Now(ctx),
		"ip_address":    nullable(write.IP),
		"user_agent":    nullable(write.UserAgent),
		"user_id":       nullable(write.UserID),
	}
	if write.Existing {
		_, err := db.Table(d.table).On(d.conn).Where("id", "=", id).Update(ctx, row)
		return err
	}

	row["id"] = id
	_, err := db.Table(d.table).On(d.conn).Upsert(ctx, []db.Values{row}, []string{"id"}, nil)

	return err
}

// nullable returns nil for an empty value, which the column stores as null.
func nullable(value string) any {
	if value == "" {
		return nil
	}

	return value
}

func (d *DatabaseStore) Destroy(ctx context.Context, id string) error {
	_, err := db.Table(d.table).On(d.conn).Where("id", "=", id).Delete(ctx)

	return err
}

// DestroyOthers deletes the sessions of the user whose ID is userID, except
// the one whose ID is except.
func (d *DatabaseStore) DestroyOthers(ctx context.Context, userID, except string) error {
	_, err := db.Table(d.table).On(d.conn).Where("user_id", "=", userID).Where("id", "<>", except).Delete(ctx)

	return err
}

// CollectGarbage deletes the sessions that have been idle for longer than
// the lifetime.
func (d *DatabaseStore) CollectGarbage(ctx context.Context) error {
	_, err := db.Table(d.table).On(d.conn).Where("last_activity", "<", d.idleSince(ctx)).Delete(ctx)

	return err
}

// idleSince returns the time before which a session's last activity means
// it has expired.
func (d *DatabaseStore) idleSince(ctx context.Context) time.Time {
	return scope.Now(ctx).Add(-d.lifetime)
}
