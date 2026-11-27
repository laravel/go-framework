// Package schemadump finds the schema dump of a database connection, for
// migrate and for laraveltest.RefreshDatabase.
package schemadump

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"go.laravel.com/db"
)

// Dir is where schema:dump writes dumps, relative to the application's base
// path.
var Dir = filepath.Join("database", "schema")

// Find returns the dump of the connection called name, such as
// default-schema.sql: from embedded when it has one, or else from Dir in
// basePath. A .dump file takes the place of a .sql file. It returns nil when
// the connection has no dump.
func Find(embedded fs.FS, basePath, name string) (*db.SchemaDump, error) {
	files := []string{name + "-schema.dump", name + "-schema.sql"}
	read := func(open func(file string) ([]byte, error)) (*db.SchemaDump, error) {
		for _, file := range files {
			contents, err := open(file)
			if err == nil {
				return &db.SchemaDump{Path: filepath.ToSlash(filepath.Join(Dir, file)), Contents: contents}, nil
			}
			if !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
		}

		return nil, nil
	}

	if embedded != nil {
		if dump, err := read(func(file string) ([]byte, error) { return fs.ReadFile(embedded, file) }); dump != nil || err != nil {
			return dump, err
		}
	}

	return read(func(file string) ([]byte, error) { return os.ReadFile(filepath.Join(basePath, Dir, file)) })
}
