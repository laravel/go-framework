package db

import (
	"os"
	"strings"
	"testing"
)

func TestMariaDBClientsMatchTheDriversTLS(t *testing.T) {
	for url, plain := range map[string]bool{
		"mariadb://root@127.0.0.1/app":               true,
		"mysql://root@127.0.0.1/app?tls=false":       true,
		"mariadb://root@127.0.0.1/app?tls=true":      false,
		"mysql://root@127.0.0.1/app?tls=skip-verify": false,
	} {
		path, _, err := (&DB{database: &database{url: url}}).mysqlOptions()
		if err != nil {
			t.Fatal(err)
		}
		options, err := os.ReadFile(path)
		_ = os.Remove(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(options), "[client-mariadb]\nssl=0\n"); got != plain {
			t.Errorf("%s: the option file turns TLS off for MariaDB's clients = %v, want %v:\n%s", url, got, plain, options)
		}
	}
}
