package model_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"go.laravel.com/crypt"
	"go.laravel.com/db"
	"go.laravel.com/model"
)

type DeployHook struct {
	URL    string `json:"url"`
	Secret string `json:"secret"`
}

type Vault struct {
	ID        int64
	Token     crypt.Encrypted[string]
	Codes     *crypt.Encrypted[[]string]
	Hook      *crypt.Encrypted[DeployHook]
	UpdatedAt time.Time
}

func (Vault) TableName() string { return "modeltest_vaults" }

// Ciphertext is a vault's row as the database stores it.
type Ciphertext struct {
	Token string
	Codes *string
	Hook  *string
}

// encrypting creates the vaults table and returns conn with an encrypter for
// key, and any previous keys.
func encrypting(t *testing.T, conn *db.DB, key string, previous ...string) (*db.DB, *crypt.Encrypter) {
	t.Helper()

	if err := conn.Schema().DropIfExists(conn.Context(t.Context()), "modeltest_vaults"); err != nil {
		t.Fatal(err)
	}
	err := conn.Schema().Create(conn.Context(t.Context()), "modeltest_vaults", func(table *db.Blueprint) {
		table.ID()
		table.Text("token")
		table.Text("codes").Nullable()
		table.Text("hook").Nullable()
		table.Timestamp("updated_at").Nullable()
	})
	if err != nil {
		t.Fatal(err)
	}

	return conn.WithEncrypter(newEncrypter(t, key, previous...)), newEncrypter(t, key)
}

func newEncrypter(t *testing.T, key string, previous ...string) *crypt.Encrypter {
	t.Helper()

	e, err := crypt.New(key, crypt.AES256CBC, previous...)
	if err != nil {
		t.Fatal(err)
	}

	return e
}

var (
	currentKey  = crypt.GenerateKey(crypt.AES256CBC)
	previousKey = crypt.GenerateKey(crypt.AES256CBC)
)

func stored(t *testing.T, conn *db.DB, e *crypt.Encrypter, id int64) (token string, codes, hook *string) {
	t.Helper()

	row, err := conn.SelectOne[Ciphertext](conn.Context(t.Context()), "select token, codes, hook from modeltest_vaults where id = ?", id)
	if err != nil {
		t.Fatal(err)
	}
	decrypt := func(payload string) string {
		plain, err := e.DecryptString(payload)
		if err != nil {
			t.Fatalf("the column holds %q, which doesn't decrypt: %v", payload, err)
		}
		return plain
	}
	token = decrypt(row.Token)
	if row.Codes != nil {
		codes = new(decrypt(*row.Codes))
	}
	if row.Hook != nil {
		hook = new(decrypt(*row.Hook))
	}

	return token, codes, hook
}

func TestEncryptedColumnsStoreCiphertextAndLoadThePlainValue(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		conn, current := encrypting(t, conn, currentKey)
		ctx := conn.Context(t.Context())

		vault := Vault{Token: crypt.Encrypted[string]{Value: "ghp_secret"}, Codes: &crypt.Encrypted[[]string]{Value: []string{"7f3a", "91c2"}}}
		if err := model.Create(ctx, &vault); err != nil {
			t.Fatal(err)
		}
		if vault.Token.Value != "ghp_secret" || vault.Hook != nil {
			t.Errorf("Create read back %q and %v", vault.Token.Value, vault.Hook)
		}

		token, codes, hook := stored(t, conn, current, vault.ID)
		if token != "ghp_secret" || codes == nil || *codes != `["7f3a","91c2"]` || hook != nil {
			t.Errorf("the row decrypts to %q, %v, and %v", token, codes, hook)
		}

		found, err := model.Find[Vault](ctx, vault.ID)
		if err != nil {
			t.Fatal(err)
		}
		if found.Token.Value != "ghp_secret" || found.Codes == nil || !slices.Equal(found.Codes.Value, []string{"7f3a", "91c2"}) || found.Hook != nil {
			t.Errorf("Find loads %q, %v, and %v", found.Token.Value, found.Codes, found.Hook)
		}

		many := []Vault{{Token: crypt.Encrypted[string]{Value: "ghp_one"}}, {Token: crypt.Encrypted[string]{Value: "ghp_two"}}}
		if err := model.CreateMany(ctx, many); err != nil {
			t.Fatal(err)
		}
		if token, _, _ := stored(t, conn, current, many[1].ID); token != "ghp_two" || many[1].Token.Value != "ghp_two" {
			t.Errorf("CreateMany, in a transaction, stored %q and loaded %q", token, many[1].Token.Value)
		}
	})
}

func TestWritesTakeThePlainValueOfAnEncryptedColumn(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		conn, current := encrypting(t, conn, currentKey)
		ctx := conn.Context(t.Context())

		vault := Vault{Token: crypt.Encrypted[string]{Value: "ghp_old"}, Codes: &crypt.Encrypted[[]string]{Value: []string{"7f3a"}}}
		if err := model.Create(ctx, &vault); err != nil {
			t.Fatal(err)
		}

		hook := DeployHook{URL: "https://example.com/deploy", Secret: "s3"}
		if err := model.Update(ctx, &vault, db.Values{"token": "ghp_new", "codes": nil, "hook": hook}); err != nil {
			t.Fatal(err)
		}
		if vault.Token.Value != "ghp_new" || vault.Codes != nil || vault.Hook == nil || vault.Hook.Value != hook {
			t.Errorf("Update read back %q, %v, and %v", vault.Token.Value, vault.Codes, vault.Hook)
		}
		token, codes, storedHook := stored(t, conn, current, vault.ID)
		if token != "ghp_new" || codes != nil || storedHook == nil || *storedHook != `{"url":"https://example.com/deploy","secret":"s3"}` {
			t.Errorf("after Update, the row decrypts to %q, %v, and %v", token, codes, storedHook)
		}

		if _, err := model.Query[Vault]().Where("id", "=", vault.ID).Update(ctx, db.Values{"token": "ghp_query"}); err != nil {
			t.Fatal(err)
		}
		if token, _, _ := stored(t, conn, current, vault.ID); token != "ghp_query" {
			t.Errorf("after a query update, the token decrypts to %q", token)
		}

		if err := model.Save(ctx, &vault, func(v *Vault) { v.Token.Value = "ghp_saved" }); err != nil {
			t.Fatal(err)
		}
		if token, _, _ := stored(t, conn, current, vault.ID); token != "ghp_saved" || vault.Token.Value != "ghp_saved" {
			t.Errorf("after Save, the token decrypts to %q and the model holds %q", token, vault.Token.Value)
		}

		// Save writes an encrypted column only when its edit changes the
		// plain value, even when the change is inside a slice.
		if err := model.Save(ctx, &vault, func(v *Vault) { v.Codes = &crypt.Encrypted[[]string]{Value: []string{"7f3a", "9c1e"}} }); err != nil {
			t.Fatal(err)
		}
		ciphertext := func() Ciphertext {
			t.Helper()
			row, err := conn.SelectOne[Ciphertext](ctx, "select token, codes, hook from modeltest_vaults where id = ?", vault.ID)
			if err != nil {
				t.Fatal(err)
			}
			return row
		}
		saved := ciphertext()
		if err := model.Save(ctx, &vault, func(v *Vault) { v.Codes.Value[1] = "0b2d" }); err != nil {
			t.Fatal(err)
		}
		if _, codes, _ := stored(t, conn, current, vault.ID); codes == nil || *codes != `["7f3a","0b2d"]` {
			t.Errorf("after an edit inside the codes, they decrypt to %v", codes)
		}
		if after := ciphertext(); after.Token != saved.Token || after.Hook == nil || *after.Hook != *saved.Hook {
			t.Error("a save that changed only the codes wrote the token or the hook again")
		}

		created, _, err := model.FirstOrCreate[Vault](ctx, db.Values{"id": vault.ID + 100}, db.Values{"token": "ghp_created"})
		if err != nil {
			t.Fatal(err)
		}
		if token, _, _ := stored(t, conn, current, created.ID); token != "ghp_created" || created.Token.Value != "ghp_created" {
			t.Errorf("FirstOrCreate stored %q and loaded %q", token, created.Token.Value)
		}

		err = model.Update(ctx, &vault, db.Values{"token": 42})
		if err == nil || !strings.Contains(err.Error(), "token") {
			t.Errorf("Update with an int for the token = %v, want an error naming the column", err)
		}
		if token, _, _ := stored(t, conn, current, vault.ID); token != "ghp_saved" {
			t.Errorf("the failed update left %q", token)
		}
	})
}

func TestEncryptedColumnsMoveToTheCurrentKeyWhenWrittenAgain(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		old, _ := encrypting(t, conn, previousKey)
		ctx := conn.Context(t.Context())
		vault := Vault{Token: crypt.Encrypted[string]{Value: "ghp_secret"}}
		if err := model.Create(old.Context(ctx), &vault); err != nil {
			t.Fatal(err)
		}

		rotated := conn.WithEncrypter(newEncrypter(t, currentKey, previousKey))
		loaded, err := model.Find[Vault](rotated.Context(ctx), vault.ID)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.Token.Value != "ghp_secret" || !loaded.Token.UsesPreviousKey() {
			t.Errorf("the rotated key loads %q, previous key %v", loaded.Token.Value, loaded.Token.UsesPreviousKey())
		}

		// A save whose edit leaves the token alone keeps the previous key's
		// ciphertext, and one that sets it again moves it to the current key.
		if err := model.Save(rotated.Context(ctx), &loaded, func(v *Vault) { v.Hook = &crypt.Encrypted[DeployHook]{Value: DeployHook{URL: "https://example.com"}} }); err != nil {
			t.Fatal(err)
		}
		row, err := conn.SelectOne[Ciphertext](ctx, "select token, codes, hook from modeltest_vaults where id = ?", vault.ID)
		if err != nil {
			t.Fatal(err)
		}
		if token, err := newEncrypter(t, previousKey).DecryptString(row.Token); err != nil || token != "ghp_secret" {
			t.Errorf("after a save that left the token alone, the previous key decrypts it to %q (%v), want ghp_secret", token, err)
		}
		if err := model.Save(rotated.Context(ctx), &loaded, func(v *Vault) { v.Token = crypt.NewEncrypted(v.Token.Value) }); err != nil {
			t.Fatal(err)
		}
		if loaded.Token.UsesPreviousKey() {
			t.Error("the token still uses the previous key after the save")
		}
		if token, _, _ := stored(t, conn, newEncrypter(t, currentKey), vault.ID); token != "ghp_secret" {
			t.Errorf("the current key alone decrypts the token to %q", token)
		}
	})
}

func TestAnEncryptedColumnThatNoKeyDecryptsFailsTheQuery(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		stranger, _ := encrypting(t, conn, crypt.GenerateKey(crypt.AES256CBC))
		vault := Vault{Token: crypt.Encrypted[string]{Value: "ghp_lost"}}
		if err := model.Create(stranger.Context(t.Context()), &vault); err != nil {
			t.Fatal(err)
		}

		_, err := model.Find[Vault](conn.WithEncrypter(newEncrypter(t, currentKey)).Context(t.Context()), vault.ID)
		if !errors.Is(err, crypt.ErrInvalidMAC) || !strings.Contains(err.Error(), `"token"`) {
			t.Errorf("Find = %v, want crypt.ErrInvalidMAC naming the token column", err)
		}
	})
}
