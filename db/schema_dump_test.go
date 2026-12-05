package db

import (
	"os"
	"strings"
	"testing"
)

func TestMySQLClientsConnectThroughTheURLsUnixSocket(t *testing.T) {
	d := &DB{database: &database{url: "mysql://app:secret@localhost/app?unix_socket=/var/run/mysqld/mysqld.sock"}}
	path, name, err := d.mysqlOptions()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })
	options, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if name != "app" || !strings.Contains(string(options), "protocol=socket\nsocket=\"/var/run/mysqld/mysqld.sock\"\n") || strings.Contains(string(options), "host=") {
		t.Errorf("mysqlOptions wrote %q for database %q, want the socket and no host", options, name)
	}
}
