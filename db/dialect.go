package db

import (
	"strconv"
	"strings"
)

// rebind rewrites ? placeholders for the dialect: PostgreSQL numbers them
// $1, $2, and so on. On every dialect, ?? is a literal question mark, such
// as PostgreSQL's jsonb ? operator. Question marks inside quotes are left
// alone.
func (d *DB) rebind(query string) string {
	if !strings.Contains(query, "?") {
		return query
	}

	var out strings.Builder
	n := 0
	var quote byte
	for i := 0; i < len(query); i++ {
		c := query[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"' || c == '`':
			quote = c
		case c == '?' && i+1 < len(query) && query[i+1] == '?':
			out.WriteByte('?')
			i++
			continue
		case c == '?' && d.dialect == Postgres:
			n++
			out.WriteString("$" + strconv.Itoa(n))
			continue
		}
		out.WriteByte(c)
	}

	return out.String()
}

// Quote quotes a SQL identifier for the dialect, turning "posts.user_id" into
// "posts"."user_id" on PostgreSQL and SQLite and `posts`.`user_id` on MySQL
// and MariaDB. Wildcards (*) remain unquoted, and aliases such as "users as u"
// are quoted on both sides.
func (d Dialect) Quote(identifier string) string {
	if name, alias, ok := cutAlias(identifier); ok {
		return d.Quote(name) + " as " + d.quotePart(alias)
	}

	parts := strings.Split(strings.TrimSpace(identifier), ".")
	for i, part := range parts {
		parts[i] = d.quotePart(part)
	}

	return strings.Join(parts, ".")
}

func (d Dialect) quotePart(part string) string {
	if part == "*" {
		return part
	}
	if d == MySQL || d == MariaDB {
		return "`" + strings.ReplaceAll(part, "`", "``") + "`"
	}

	return `"` + strings.ReplaceAll(part, `"`, `""`) + `"`
}

// cutAlias splits "users as u" into users and u, in any case.
func cutAlias(identifier string) (name, alias string, ok bool) {
	lower := strings.ToLower(identifier)
	i := strings.LastIndex(lower, " as ")
	if i < 0 {
		return "", "", false
	}

	return strings.TrimSpace(identifier[:i]), strings.TrimSpace(identifier[i+4:]), true
}

func (d *DB) quote(identifier string) string {
	return d.dialect.Quote(identifier)
}

func (d *DB) quoteAll(identifiers []string) string {
	return quoteAll(d.dialect, identifiers)
}

func quoteAll(d Dialect, identifiers []string) string {
	quoted := make([]string, len(identifiers))
	for i, identifier := range identifiers {
		quoted[i] = d.Quote(identifier)
	}

	return strings.Join(quoted, ", ")
}
