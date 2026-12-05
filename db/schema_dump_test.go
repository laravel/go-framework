package db

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// fakeClients installs shell scripts named clients in a directory that
// becomes the whole PATH. Each script records its name in calls. A dump
// client prints dump, and any other client saves its input to loaded.
func fakeClients(t *testing.T, dump string, clients ...string) (calls, loaded string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake clients are shell scripts")
	}

	bin := t.TempDir()
	script := "#!/bin/sh\n" +
		`echo "${0##*/}" >> "${0%/*}/calls"` + "\n" +
		`case "${0##*/}" in` + "\n" +
		`*dump) printf '%s' '` + dump + `' ;;` + "\n" +
		`*) /bin/cat > "${0%/*}/loaded" ;;` + "\n" +
		"esac\n"
	for _, client := range clients {
		if err := os.WriteFile(filepath.Join(bin, client), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)

	return filepath.Join(bin, "calls"), filepath.Join(bin, "loaded")
}

func TestMySQLSchemaDumpsRunTheClientThatTheServerInstalls(t *testing.T) {
	const dump = "CREATE TABLE `posts` (`id` bigint);\n"
	every := []string{"mariadb-dump", "mariadb", "mysqldump", "mysql"}

	for _, tc := range []struct {
		name      string
		dialect   Dialect
		installed []string
		want      []string
	}{
		{"MariaDB runs MariaDB's names", MariaDB, every, []string{"mariadb-dump", "mariadb"}},
		{"MariaDB runs MariaDB's names when only they are installed", MariaDB, []string{"mariadb-dump", "mariadb"}, []string{"mariadb-dump", "mariadb"}},
		{"MariaDB runs the MySQL names when only they are installed", MariaDB, []string{"mysqldump", "mysql"}, []string{"mysqldump", "mysql"}},
		{"MySQL runs the MySQL names", MySQL, every, []string{"mysqldump", "mysql"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls, loaded := fakeClients(t, dump, tc.installed...)
			d := &DB{database: &database{dialect: tc.dialect, url: "mysql://root:secret@127.0.0.1:3306/shop"}}

			path := filepath.Join(t.TempDir(), "schema.sql")
			if err := d.DumpSchema(t.Context(), path, true); err != nil {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != dump {
				t.Errorf("the dump holds %q (%v), want %q", got, err, dump)
			}
			if err := d.loadSchema(t.Context(), SchemaDump{Path: path, Contents: []byte(dump)}); err != nil {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(loaded); err != nil || string(got) != dump {
				t.Errorf("the client loaded %q (%v), want %q", got, err, dump)
			}

			ran, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Fields(string(ran)); !slices.Equal(got, tc.want) {
				t.Errorf("ran %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAMariaDBSchemaDumpWithoutAClientAsksForMariaDBs(t *testing.T) {
	fakeClients(t, "")
	d := &DB{database: &database{dialect: MariaDB, url: "mariadb://root:secret@127.0.0.1:3306/shop"}}

	err := d.DumpSchema(t.Context(), filepath.Join(t.TempDir(), "schema.sql"), true)
	if err == nil || !strings.Contains(err.Error(), "`mariadb-dump`") || !strings.Contains(err.Error(), "`mariadb-client` package") {
		t.Errorf("without a client, DumpSchema returned %v, want it to ask for mariadb-dump from the mariadb-client package", err)
	}
	err = d.loadSchema(t.Context(), SchemaDump{Path: "schema.sql", Contents: []byte("select 1;")})
	if err == nil || !strings.Contains(err.Error(), "`mariadb`") {
		t.Errorf("without a client, loading the schema returned %v, want it to ask for mariadb", err)
	}
}
