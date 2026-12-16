package passkeys

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"time"

	"go.laravel.com/db"
	"go.laravel.com/event"
	"go.laravel.com/model"
	"go.laravel.com/schema"
)

// Passkey is a passkey registered to a user's account, stored in the passkeys
// table. Encoding it as JSON leaves out the credential and adds the
// authenticator's name, so a settings page can list a user's passkeys
// directly.
type Passkey struct {
	ID int64 `json:"id"`
	// UserID is the AuthIdentifier of the user who owns the passkey.
	UserID string `json:"-"`
	// Name is the name the user gave the passkey, such as "MacBook".
	Name string `json:"name"`
	// CredentialID is the credential ID the authenticator chose.
	CredentialID []byte `json:"-"`
	// PublicKey is the credential public key in its COSE_Key encoding.
	PublicKey []byte `json:"-"`
	// SignCount is the authenticator's last signature counter, or 0 for
	// authenticators without one, such as synced passkeys.
	SignCount int64 `json:"-"`
	// Transports lists how the browser reached the authenticator, such as
	// internal or hybrid, which browsers use to offer the passkey later.
	Transports db.JSON[[]string] `json:"-"`
	// AAGUID identifies the authenticator's model as a UUID, or is nil when
	// the authenticator didn't reveal it.
	AAGUID *string `json:"-" db:"aaguid"`
	// BackupEligible reports whether the passkey may sync between devices,
	// as passkeys in iCloud Keychain or Google Password Manager do.
	BackupEligible bool `json:"backup_eligible"`
	// BackedUp reports whether the passkey was backed up when it was last
	// used.
	BackedUp bool `json:"backed_up"`
	// LastUsedAt is when the user last logged in or confirmed with the
	// passkey, or nil if they never have.
	LastUsedAt *time.Time `json:"last_used_at"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
}

// TableName returns "passkeys".
func (Passkey) TableName() string { return "passkeys" }

// Authenticator returns the name of the passkey provider or security key
// that holds the passkey, such as "Apple Passwords" or "1Password", or ""
// when it is unknown.
func (p Passkey) Authenticator() string {
	if p.AAGUID == nil {
		return ""
	}

	return authenticators[*p.AAGUID]
}

// MarshalJSON encodes the passkey with its authenticator's name.
func (p Passkey) MarshalJSON() ([]byte, error) {
	type fields Passkey

	return json.Marshal(struct {
		fields
		Authenticator *string `json:"authenticator"`
	}{fields(p), nullable(p.Authenticator())})
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}

	return &s
}

// CreateTable creates the passkeys table. Register it in
// database/migrations/migrations.go after the migration that creates your
// users table:
//
//	{Name: "2026_12_16_000000_create_passkeys_table", Run: passkeys.CreateTable}
//
// Its user_id column is a bigint that references users.id and deletes a
// user's passkeys with the user, so CreateTable assumes the users table's id
// is a bigint, as schema's ID creates it. If your users have UUID or other
// keys, write a migration of your own with the same columns.
func CreateTable(ctx context.Context) error {
	return schema.Create(ctx, "passkeys", func(table *schema.Blueprint) {
		table.ID()
		table.ForeignID("user_id").Constrained().CascadeOnDelete()
		table.String("name")
		table.Binary("credential_id").Length(1023).Unique()
		table.Binary("public_key")
		table.BigInteger("sign_count").Default(0)
		table.JSON("transports")
		table.UUID("aaguid").Nullable()
		table.Boolean("backup_eligible").Default(false)
		table.Boolean("backed_up").Default(false)
		table.Timestamp("last_used_at").Nullable()
		table.Timestamps()

		table.Index("user_id")
	})
}

// For returns the passkeys registered to user, oldest first.
func For[U User](ctx context.Context, user *U) ([]Passkey, error) {
	return model.Query[Passkey]().WhereEq("user_id", (*user).AuthIdentifier()).OrderBy("id").Get(ctx)
}

// Delete removes the passkey with id from user's account and dispatches
// [Deleted]. It returns [ErrNotFound] when user has no passkey with that ID,
// so a route may take the ID from its URL:
//
//	id, err := r.PathInt("passkey")
//	if err != nil {
//		return web.Fail(err)
//	}
//	if err := passkeys.Delete(r, models.CurrentUser(r), id); err != nil {
//		return web.Fail(err)
//	}
func Delete[U User](ctx context.Context, user *U, id int64) error {
	passkey, err := model.Query[Passkey]().WhereEq("user_id", (*user).AuthIdentifier()).WhereEq("id", id).First(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if err := model.Delete(ctx, &passkey); err != nil {
		return err
	}

	return event.Dispatch(ctx, Deleted[U]{User: *user, Passkey: passkey})
}

// formatUUID formats an AAGUID as a UUID, or returns nil for the all-zero
// AAGUID that authenticators send when they don't reveal their model.
func formatUUID(aaguid [16]byte) *string {
	if aaguid == [16]byte{} {
		return nil
	}
	h := hex.EncodeToString(aaguid[:])
	formatted := h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]

	return &formatted
}
