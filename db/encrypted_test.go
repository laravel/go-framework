package db_test

import (
	"slices"
	"strings"
	"testing"

	"go.laravel.com/crypt"
	"go.laravel.com/db"
)

func vaults(t *testing.T, conn *db.DB) {
	create(t, conn, "encryptedtest_vaults", func(table *db.Blueprint) {
		table.ID()
		table.Text("token")
		table.Text("codes").Nullable()
	})
}

type Vault struct {
	ID    int64
	Token crypt.Encrypted[string]
	Codes *crypt.Encrypted[[]string]
}

func TestQueriesBindAndScanEncryptedValues(t *testing.T) {
	encrypter, err := crypt.New(crypt.GenerateKey(crypt.AES256CBC), crypt.AES256CBC)
	if err != nil {
		t.Fatal(err)
	}

	eachDatabase(t, func(t *testing.T, conn *db.DB) {
		vaults(t, conn)
		conn = conn.WithEncrypter(encrypter)
		ctx := conn.Context(t.Context())

		err := db.Table("encryptedtest_vaults").On(conn).Insert(ctx, db.Values{"token": crypt.Encrypted[string]{Value: "ghp_secret"}, "codes": (*crypt.Encrypted[[]string])(nil)})
		if err != nil {
			t.Fatal(err)
		}

		var stored struct {
			Token string
			Codes *string
		}
		if err := conn.SelectOne(ctx, &stored, "select token, codes from encryptedtest_vaults"); err != nil {
			t.Fatal(err)
		}
		if token, err := encrypter.DecryptString(stored.Token); err != nil || token != "ghp_secret" || stored.Codes != nil {
			t.Errorf("the row holds a token that decrypts to %q, %v, and codes %v", token, err, stored.Codes)
		}

		var vault Vault
		if err := db.Table("encryptedtest_vaults").On(conn).First(ctx, &vault); err != nil {
			t.Fatal(err)
		}
		if vault.Token.Value != "ghp_secret" || vault.Codes != nil {
			t.Errorf("the vault scans as %q and %v", vault.Token.Value, vault.Codes)
		}

		codes := &crypt.Encrypted[[]string]{Value: []string{"7f3a", "91c2"}}
		if _, err := conn.Exec(ctx, "update encryptedtest_vaults set codes = ? where id = ?", codes, vault.ID); err != nil {
			t.Fatal(err)
		}
		var scanned []Vault
		if err := conn.Select(ctx, &scanned, "select * from encryptedtest_vaults"); err != nil {
			t.Fatal(err)
		}
		if len(scanned) != 1 || scanned[0].Codes == nil || !slices.Equal(scanned[0].Codes.Value, []string{"7f3a", "91c2"}) {
			t.Errorf("the codes scan as %+v", scanned)
		}

		tokens, err := db.Table("encryptedtest_vaults").On(conn).Pluck[crypt.Encrypted[string]](ctx, "token")
		if err != nil || len(tokens) != 1 || tokens[0].Value != "ghp_secret" {
			t.Errorf("Pluck = %v, %v", tokens, err)
		}
	})
}

func TestEncryptedValuesNeedAnEncrypterAndAPointerForNull(t *testing.T) {
	conn := open(t, "sqlite::memory:")
	vaults(t, conn)
	ctx := conn.Context(t.Context())

	err := db.Table("encryptedtest_vaults").On(conn).Insert(ctx, db.Values{"token": crypt.Encrypted[string]{Value: "ghp_secret"}})
	if err == nil || !strings.Contains(err.Error(), "WithEncrypter") {
		t.Errorf("an insert without an encrypter = %v, want an error that names WithEncrypter", err)
	}
	if n, _ := db.Table("encryptedtest_vaults").On(conn).Count(ctx); n != 0 {
		t.Errorf("the insert wrote %d rows", n)
	}

	encrypter, err := crypt.New(crypt.GenerateKey(crypt.AES256CBC), crypt.AES256CBC)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "insert into encryptedtest_vaults (token, codes) values ('ciphertext', null)"); err != nil {
		t.Fatal(err)
	}
	if err := db.Table("encryptedtest_vaults").On(conn).First(ctx, &Vault{}); err == nil || !strings.Contains(err.Error(), "WithEncrypter") {
		t.Errorf("a read without an encrypter = %v, want an error that names WithEncrypter", err)
	}

	_, err = db.Table("encryptedtest_vaults").On(conn.WithEncrypter(encrypter)).Pluck[crypt.Encrypted[[]string]](ctx, "codes")
	if err == nil || !strings.Contains(err.Error(), `"codes"`) || !strings.Contains(err.Error(), "*crypt.Encrypted[[]string]") {
		t.Errorf("scanning NULL into a crypt.Encrypted = %v, want an error naming the column and the pointer type", err)
	}
}
