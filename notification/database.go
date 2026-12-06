package notification

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"reflect"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/internal/scope"
	"go.laravel.com/model"
	"go.laravel.com/schema"
	"go.laravel.com/str"
)

const (
	databaseChannel = "database"
	databaseTable   = "notifications"
)

// CreateTable creates the notifications table that the database channel
// stores notifications in. Register it in database/migrations/migrations.go:
//
//	{Name: "2026_01_01_000000_create_notifications_table", Run: notification.CreateTable}
//
// The notifiable_id column holds integer keys. If your notifiables have UUID
// or ULID keys, create the table yourself with [schema.Blueprint.UUIDMorphs]
// or [schema.Blueprint.ULIDMorphs] in place of Morphs.
func CreateTable(ctx context.Context) error {
	return schema.Create(ctx, databaseTable, func(table *schema.Blueprint) {
		table.UUID("id").Primary()
		table.String("type")
		table.Morphs("notifiable")
		table.Text("data")
		table.Timestamp("read_at").Nullable()
		table.Timestamps()
	})
}

// DatabaseMessage is a notification's row for one notifiable, which Laravel
// builds from the [Messages.Database] data. The message gets its ID when it's
// built, so a queued delivery that runs again doesn't store the notification
// twice.
type DatabaseMessage struct {
	// ID is the UUIDv7 the notification is stored under.
	ID string `json:"id"`
	// Type is the notification's type name in snake case, such as
	// invoice_paid.
	Type string `json:"type"`
	// Data is the JSON encoding of [Messages.Database].
	Data jsontext.Value `json:"data"`
}

// databaseRoute is where a notifiable's database notifications are stored:
// its morph name and its key.
type databaseRoute struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

func databaseRouteOf(notifiable any) databaseRoute {
	v := reflect.ValueOf(notifiable)
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			panic(fmt.Sprintf("notification: the database channel needs a model, but the %T is nil", notifiable))
		}
		v = v.Elem()
	}
	key, err := model.KeyField(v.Type())
	if err != nil {
		panic(fmt.Sprintf("notification: %T can't receive the database channel: %v", notifiable, err))
	}

	return databaseRoute{Type: model.MorphNameOf(v.Type()), ID: fmt.Sprint(v.FieldByIndex(key.Index).Interface())}
}

func (r databaseRoute) where(q *db.Query) *db.Query {
	return q.WhereEq("notifiable_type", r.Type).WhereEq("notifiable_id", r.ID)
}

// newDatabaseChannel returns the channel that stores notifications in the
// notifications table. Every model receives it under its morph name and key.
func newDatabaseChannel() Channel {
	return NewChannel(databaseChannel, databaseRouteOf, func(ctx context.Context, route databaseRoute, message DatabaseMessage) error {
		now := databaseNow(ctx)
		_, err := db.Table(databaseTable).InsertOrIgnore(ctx, db.Values{
			"id":              message.ID,
			"type":            message.Type,
			"notifiable_type": route.Type,
			"notifiable_id":   route.ID,
			"data":            string(message.Data),
			"created_at":      now,
			"updated_at":      now,
		})

		return err
	})
}

// databaseMessage encodes data as the message notification stores.
func databaseMessage(notification, data any) (DatabaseMessage, error) {
	encoded, err := json.Marshal(data)
	if err != nil {
		return DatabaseMessage{}, fmt.Errorf("the database message: %w", err)
	}
	t := reflect.TypeOf(notification)
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}

	return DatabaseMessage{ID: str.UUID7(), Type: db.ColumnName(t.Name()), Data: encoded}, nil
}

func databaseNow(ctx context.Context) time.Time {
	return scope.Now(ctx).UTC().Truncate(db.From(ctx).TimePrecision())
}

// DatabaseNotification is a notification that the database channel stored,
// as [Stored] reads it.
type DatabaseNotification struct {
	// ID is the notification's ID.
	ID string `json:"id"`
	// Type is the notification's type name, such as invoice_paid.
	Type string `json:"type"`
	// Data is the JSON encoding of the notification's [Messages.Database].
	Data jsontext.Value `json:"data"`
	// ReadAt is when the notifiable read the notification, or nil while
	// it's unread.
	ReadAt *time.Time `json:"read_at"`
	// CreatedAt is when the notification was stored.
	CreatedAt time.Time `json:"created_at"`
}

// databaseRow is a row of the notifications table, before its data is
// parsed.
type databaseRow struct {
	ID        string
	Type      string
	Data      string
	ReadAt    *time.Time
	CreatedAt time.Time
}

func (row databaseRow) notification() DatabaseNotification {
	return DatabaseNotification{ID: row.ID, Type: row.Type, Data: jsontext.Value(row.Data), ReadAt: row.ReadAt, CreatedAt: row.CreatedAt}
}

// MarkAsRead marks the notification as read now, unless it's read already.
func (n *DatabaseNotification) MarkAsRead(ctx context.Context) error {
	if n.ReadAt != nil {
		return nil
	}
	now := databaseNow(ctx)
	if _, err := db.Table(databaseTable).WhereEq("id", n.ID).Update(ctx, db.Values{"read_at": now, "updated_at": now}); err != nil {
		return err
	}
	n.ReadAt = &now

	return nil
}

// MarkAsUnread marks the notification as unread.
func (n *DatabaseNotification) MarkAsUnread(ctx context.Context) error {
	if n.ReadAt == nil {
		return nil
	}
	if _, err := db.Table(databaseTable).WhereEq("id", n.ID).Update(ctx, db.Values{"read_at": nil, "updated_at": databaseNow(ctx)}); err != nil {
		return err
	}
	n.ReadAt = nil

	return nil
}

// Delete deletes the notification.
func (n *DatabaseNotification) Delete(ctx context.Context) error {
	_, err := db.Table(databaseTable).WhereEq("id", n.ID).Delete(ctx)

	return err
}

// DatabaseNotifications are the stored notifications of one notifiable, from
// [Stored]. Narrow them with [DatabaseNotifications.Unread] or
// [DatabaseNotifications.Read], then read them with Get, Count, or Find, or
// change them all at once with MarkAsRead, MarkAsUnread, or Delete. For
// pagination or other clauses, start from [DatabaseNotifications.Query].
type DatabaseNotifications struct {
	route databaseRoute
	read  *bool
}

// Stored returns the notifications that the database channel stored for
// notifiable, a model:
//
//	unread, err := notification.Stored(user).Unread().Get(r)
//
// Stored panics if T isn't a model or notifiable is nil.
func Stored[T any](notifiable *T) DatabaseNotifications {
	return DatabaseNotifications{route: databaseRouteOf(notifiable)}
}

// Unread narrows s to the notifications the notifiable hasn't read.
func (s DatabaseNotifications) Unread() DatabaseNotifications {
	read := false
	s.read = &read

	return s
}

// Read narrows s to the notifications the notifiable has read.
func (s DatabaseNotifications) Read() DatabaseNotifications {
	read := true
	s.read = &read

	return s
}

// Query returns a query for the notifications' rows, without an order, for
// clauses such as Limit and pagination. Its rows hold [DatabaseNotification]
// fields, apart from data, which the table stores as JSON text.
func (s DatabaseNotifications) Query() *db.Query {
	q := s.route.where(db.Table(databaseTable))
	switch {
	case s.read == nil:
		return q
	case *s.read:
		return q.WhereNotNull("read_at")
	default:
		return q.WhereNull("read_at")
	}
}

// Get returns the notifications, newest first.
func (s DatabaseNotifications) Get(ctx context.Context) ([]DatabaseNotification, error) {
	rows, err := s.selected().OrderByDesc("created_at").OrderByDesc("id").Get[databaseRow](ctx)
	if err != nil {
		return nil, err
	}
	notifications := make([]DatabaseNotification, len(rows))
	for i, row := range rows {
		notifications[i] = row.notification()
	}

	return notifications, nil
}

// Find returns the notification with id. It only finds the notifiable's own
// notifications, so an ID from a request can't reach someone else's. If none
// matches, Find returns a [*db.NotFoundError], which maps to HTTP 404.
func (s DatabaseNotifications) Find(ctx context.Context, id string) (DatabaseNotification, error) {
	row, err := s.selected().WhereEq("id", id).First[databaseRow](ctx)

	return row.notification(), err
}

// Count returns how many notifications there are.
func (s DatabaseNotifications) Count(ctx context.Context) (int, error) {
	return s.Query().Count(ctx)
}

// MarkAsRead marks the notifications as read now, and returns how many were
// unread.
func (s DatabaseNotifications) MarkAsRead(ctx context.Context) (int64, error) {
	now := databaseNow(ctx)

	return s.Query().WhereNull("read_at").Update(ctx, db.Values{"read_at": now, "updated_at": now})
}

// MarkAsUnread marks the notifications as unread, and returns how many were
// read.
func (s DatabaseNotifications) MarkAsUnread(ctx context.Context) (int64, error) {
	return s.Query().WhereNotNull("read_at").Update(ctx, db.Values{"read_at": nil, "updated_at": databaseNow(ctx)})
}

// Delete deletes the notifications, and returns how many it deleted.
func (s DatabaseNotifications) Delete(ctx context.Context) (int64, error) {
	return s.Query().Delete(ctx)
}

func (s DatabaseNotifications) selected() *db.Query {
	return s.Query().Select("id", "type", "data", "read_at", "created_at")
}
