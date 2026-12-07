package db

import (
	"os"
	"strings"
	"testing"
)

func TestMariaDBClientsMatchTheDriversTLS(t *testing.T) {
	for url, want := range map[string]string{
		"mariadb://root@127.0.0.1/app":               "[client-mariadb]\nssl=0\n",
		"mysql://root@127.0.0.1/app?tls=false":       "[client-mariadb]\nssl=0\n",
		"mysql://root@127.0.0.1/app?tls=0":           "[client-mariadb]\nssl=0\n",
		"mysql://root@127.0.0.1/app?tls=skip-verify": "[client-mariadb]\nssl-verify-server-cert=0\n",
		"mariadb://root@127.0.0.1/app?tls=preferred": "[client-mariadb]\nssl-verify-server-cert=0\n",
		"mariadb://root@127.0.0.1/app?tls=true":      "",
		"mysql://root@127.0.0.1/app?tls=custom":      "",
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
		_, got, _ := strings.Cut(string(options), "[client-mariadb]\n")
		if got != "" {
			got = "[client-mariadb]\n" + got
		}
		if got != want {
			t.Errorf("%s: the option file's client-mariadb group is %q, want %q", url, got, want)
		}
	}
}
