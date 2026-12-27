package db

import (
	"cmp"
	"encoding/json/v2"
	"fmt"
	"reflect"
	"strconv"
	"strings"
)

// A jsonPath is a column, and a path into the JSON document it holds, as
// in options->languages[0]. A column without -> has no steps.
type jsonPath struct {
	column string
	steps  []jsonStep
}

// A jsonStep is an object's key, or "" for the array element at index.
type jsonStep struct {
	key   string
	index int
}

// Keep object keys before array indexes because the first step determines
// which container jsonDocument creates for a missing parent.
func compareJSONSteps(a, b jsonStep) int {
	switch {
	case a.key == "" && b.key == "":
		return cmp.Compare(a.index, b.index)
	case a.key == "":
		return 1
	case b.key == "":
		return -1
	default:
		return strings.Compare(a.key, b.key)
	}
}

// parseColumn splits a name such as options->languages[0] into its column
// and its path.
func parseColumn(name string) (jsonPath, error) {
	parts := strings.Split(name, "->")
	path := jsonPath{column: strings.TrimSpace(parts[0])}
	for _, part := range parts[1:] {
		key, rest, _ := strings.Cut(strings.TrimSpace(part), "[")
		if !validKey(key) {
			return path, fmt.Errorf("db: the JSON path %s has the key %q: a key may hold only letters, digits, _, and -", name, key)
		}
		path.steps = append(path.steps, jsonStep{key: key})
		for rest != "" {
			digits, after, closed := strings.Cut(rest, "]")
			index, err := strconv.Atoi(digits)
			if !closed || err != nil || index < 0 || after != "" && after[0] != '[' {
				return path, fmt.Errorf("db: the JSON path %s has an array index that isn't a number in brackets, such as [0]", name)
			}
			path.steps = append(path.steps, jsonStep{index: index})
			rest = strings.TrimPrefix(after, "[")
		}
	}

	return path, nil
}

// validKey reports whether a key needs no escaping in any dialect's path,
// which a string literal holds.
func validKey(key string) bool {
	return key != "" && strings.IndexFunc(key, func(r rune) bool {
		return !('a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || r == '_' || r == '-')
	}) < 0
}

// column returns the SQL that reads a column, which may have a JSON path
// and an alias, as in "options->language as language". A JSON path reads
// text on PostgreSQL and MySQL, and SQLite's own value on SQLite.
func (d Dialect) column(name string) (string, error) {
	if !strings.Contains(name, "->") {
		return d.Quote(name), nil
	}
	if name, alias, ok := cutAlias(name); ok {
		sql, err := d.column(name)
		return sql + " as " + d.quotePart(alias), err
	}

	path, err := parseColumn(name)

	return d.jsonText(path), err
}

// PostgreSQL and MySQL sort by the JSON value so numbers sort numerically.
// A grouped path must sort by the same text expression used in GROUP BY.
func (d Dialect) orderedJSON(column string, grouped bool) (string, error) {
	if grouped || d != Postgres && d != MySQL {
		return d.column(column)
	}
	path, err := parseColumn(column)
	if d == MySQL {
		return "json_extract(" + d.document(path) + ")", err
	}

	return d.jsonb(path), err
}

func (d Dialect) jsonText(p jsonPath) string {
	switch {
	case len(p.steps) == 0:
		return d.Quote(p.column)
	case d == Postgres:
		return d.Quote(p.column) + arrows(p.steps, true)
	case d == SQLite:
		return "json_extract(" + d.Quote(p.column) + ", " + pathLiteral(p.steps) + ")"
	}

	// json_unquote reads a JSON null as the text null, where PostgreSQL's ->>
	// and SQLite's json_extract read NULL.
	value := "json_extract(" + d.Quote(p.column) + ", " + pathLiteral(p.steps) + ")"

	// Compare two json_type results so the connection's collation doesn't affect the comparison.
	return "(case when json_type(" + value + ") = json_type('null') then null else json_unquote(" + value + ") end)"
}

// jsonb reads a PostgreSQL column's path as jsonb, to compare it with a
// JSON value.
func (d Dialect) jsonb(p jsonPath) string {
	return "(" + d.Quote(p.column) + "::jsonb" + arrows(p.steps, false) + ")"
}

// document returns the SQL for the JSON document at p's path, for a
// function that takes one, such as json_length.
func (d Dialect) document(p jsonPath) string {
	switch {
	case d == Postgres:
		return d.jsonb(p)
	case len(p.steps) == 0:
		return d.Quote(p.column)
	}

	return d.Quote(p.column) + ", " + pathLiteral(p.steps)
}

// arrows writes a PostgreSQL path, such as ->'languages'->0. With text,
// the last step reads text with ->>.
func arrows(steps []jsonStep, text bool) string {
	var sb strings.Builder
	for i, step := range steps {
		sb.WriteString("->")
		if text && i == len(steps)-1 {
			sb.WriteString(">")
		}
		if step.key == "" {
			sb.WriteString(strconv.Itoa(step.index))
		} else {
			sb.WriteString("'" + step.key + "'")
		}
	}

	return sb.String()
}

// pathLiteral writes a MySQL and SQLite path, such as '$."languages"[0]'.
func pathLiteral(steps []jsonStep) string {
	var sb strings.Builder
	sb.WriteString("'$")
	for _, step := range steps {
		if step.key == "" {
			sb.WriteString("[" + strconv.Itoa(step.index) + "]")
		} else {
			sb.WriteString(`."` + step.key + `"`)
		}
	}
	sb.WriteString("'")

	return sb.String()
}

// compared returns the SQL that reads a column for a comparison with
// values, and the function that binds each value. A JSON path compares
// numbers and booleans as JSON on PostgreSQL, whose ->> reads text, and
// booleans as true and false on MySQL, whose JSON functions return text.
func (d Dialect) compared(column string, values ...any) (string, func(any) any, error) {
	if !strings.Contains(column, "->") {
		left, bind := d.comparedWhole(d.Quote(column), values...)
		return left, bind, nil
	}
	same := func(value any) any { return value }
	path, err := parseColumn(column)
	if err != nil {
		return "", nil, err
	}

	switch d {
	case Postgres:
		for _, value := range values {
			if !jsonScalar(value) {
				return d.jsonText(path), same, nil
			}
		}
		// -> reads a JSON null as the jsonb value null, which compares like
		// any other value, so nullif reads it as NULL, as ->> does.
		return "nullif(" + d.Quote(path.column) + "::jsonb" + arrows(path.steps, false) + ", 'null'::jsonb)", func(value any) any {
			encoded, _ := json.Marshal(value)
			return string(encoded)
		}, nil
	case MySQL, MariaDB:
		return d.jsonText(path), func(value any) any {
			if b, ok := value.(bool); ok {
				return strconv.FormatBool(b)
			}
			return value
		}, nil
	}

	return d.jsonText(path), same, nil
}

// comparedWhole returns left as it compares with values, and the function
// that binds each value. MariaDB stores JSON as text, so two equal documents
// match only once both are normalized.
func (d Dialect) comparedWhole(left string, values ...any) (string, func(any) any) {
	if !d.normalizesJSON(values) {
		return left, d.castJSON
	}

	return "json_normalize(" + left + ")", func(value any) any {
		if isNilValue(value) {
			return value
		}
		return Expr{SQL: "json_normalize(?)", Args: []any{value}}
	}
}

// normalizesJSON reports whether a comparison with values normalizes JSON:
// on MariaDB, when every value that isn't nil is a [JSON].
func (d Dialect) normalizesJSON(values []any) bool {
	if d != MariaDB {
		return false
	}
	found := false
	for _, value := range values {
		if isNilValue(value) {
			continue
		}
		if _, ok := value.(jsonDocument); !ok {
			return false
		}
		found = true
	}

	return found
}

// castJSON returns value as it compares with a whole column. MySQL compares a
// JSON column with bound text as a JSON string, so a [JSON] value needs a cast.
func (d Dialect) castJSON(value any) any {
	if _, ok := value.(jsonDocument); ok && d == MySQL && !isNilValue(value) {
		return Expr{SQL: "cast(? as json)", Args: []any{value}}
	}

	return value
}

// jsonScalar reports whether value is a number or a boolean.
func jsonScalar(value any) bool {
	switch reflect.ValueOf(value).Kind() {
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		return true
	}

	return false
}

// WhereJSONContains filters rows whose JSON column or JSON path contains value.
// Passing a slice requires the document to contain every element:
//
//	db.Table("users").WhereJSONContains("options->languages", "en")
//	db.Table("users").WhereJSONContains("options->languages", []string{"en", "de"})
//
// On SQLite, object containment is unsupported and returns an error when the
// query runs; compare object keys with [Query.Where] instead.
func (q *Query) WhereJSONContains(column string, value any) *Query {
	return q.jsonContains(column, value, false)
}

// WhereJSONDoesntContain filters rows whose JSON column or JSON path does not
// contain value. Rows where the path is missing also match.
func (q *Query) WhereJSONDoesntContain(column string, value any) *Query {
	return q.jsonContains(column, value, true)
}

func (q *Query) jsonContains(column string, value any, negated bool) *Query {
	path, err := parseColumn(column)
	if err != nil {
		return q.fail(err)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return q.fail(fmt.Errorf("db: the value a JSON document should contain can't be JSON: %w", err))
	}
	var decoded any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		return q.fail(err)
	}

	not := ""
	if negated {
		not = "not "
	}

	return q.add("and", func(conn *DB) (Expr, error) {
		d := conn.dialect
		switch d {
		case Postgres:
			// A missing path makes the containment null, which not keeps null.
			// Checking is not null alongside the containment turns null into
			// false without wrapping the operator in coalesce, so PostgreSQL
			// can still use a GIN index.
			target := d.jsonb(path)
			return Expr{SQL: not + "(" + target + " @> ? and " + target + " is not null)", Args: []any{string(encoded)}}, nil
		case MySQL, MariaDB:
			document := d.Quote(path.column)
			if len(path.steps) > 0 {
				document = "json_extract(" + d.document(path) + ")"
			}
			return Expr{SQL: not + "(json_contains(" + document + ", ?) and " + document + " is not null)", Args: []any{string(encoded)}}, nil
		}

		// SQLite has no containment, so an array needs each of its elements.
		elements, ok := decoded.([]any)
		if !ok {
			elements = []any{decoded}
		}
		var conditions []string
		var args []any
		for _, element := range elements {
			if _, ok := element.(map[string]any); ok {
				return Expr{}, fmt.Errorf("db: SQLite can't check that a JSON document at %s contains an object: compare its keys with Where instead", column)
			}
			conditions = append(conditions, "exists (select 1 from json_each("+d.document(path)+") where \"json_each\".\"value\" is ?)")
			args = append(args, eachValue(element))
		}
		if len(conditions) == 0 {
			// Every array contains no values, as on the other databases.
			conditions = []string{"json_type(" + d.document(path) + ") is 'array'"}
		}

		return Expr{SQL: not + "(" + strings.Join(conditions, " and ") + ")", Args: args}, nil
	})
}

// eachValue returns an element as SQLite's json_each reports it: a scalar
// as an SQL value, and an array or an object as JSON text.
func eachValue(element any) any {
	switch element.(type) {
	case []any, map[string]any:
		encoded, _ := json.Marshal(element)
		return string(encoded)
	}

	return element
}

// WhereJSONContainsKey filters rows whose JSON column contains the final key
// in the -> path, even when that key's value is JSON null. An array index such
// as "options->languages[1]" checks that the array has an element at that
// position:
//
//	db.Table("users").WhereJSONContainsKey("options->theme")
//
// Passing a column without a -> path causes the query to return an error.
func (q *Query) WhereJSONContainsKey(column string) *Query {
	return q.jsonContainsKey(column, false)
}

// WhereJSONDoesntContainKey filters rows whose JSON column does not contain
// the final key in the -> path, including rows where the column is NULL.
func (q *Query) WhereJSONDoesntContainKey(column string) *Query {
	return q.jsonContainsKey(column, true)
}

func (q *Query) jsonContainsKey(column string, negated bool) *Query {
	path, err := parseColumn(column)
	if err != nil {
		return q.fail(err)
	}
	if len(path.steps) == 0 {
		return q.fail(fmt.Errorf("db: WhereJSONContainsKey needs a column with a JSON path, such as options->theme, but it was given %s", column))
	}
	not := ""
	if negated {
		not = "not "
	}

	return q.add("and", func(conn *DB) (Expr, error) {
		d := conn.dialect
		switch d {
		case Postgres:
			last := path.steps[len(path.steps)-1]
			parent := d.jsonb(jsonPath{column: path.column, steps: path.steps[:len(path.steps)-1]})
			if last.key == "" {
				return Expr{SQL: not + "(case when jsonb_typeof(" + parent + ") = 'array' then jsonb_array_length(" + parent + ") > " + strconv.Itoa(last.index) + " else false end)"}, nil
			}
			return Expr{SQL: not + "(case when jsonb_typeof(" + parent + ") = 'object' then jsonb_exists(" + parent + ", '" + last.key + "') else false end)"}, nil
		case MySQL, MariaDB:
			return Expr{SQL: not + "coalesce(json_contains_path(" + d.Quote(path.column) + ", 'one', " + pathLiteral(path.steps) + "), 0)"}, nil
		}

		return Expr{SQL: not + "(json_type(" + d.document(path) + ") is not null)"}, nil
	})
}

// WhereJSONLength filters rows by comparing the length of the JSON array in
// column or at its -> path against length using operator:
//
//	db.Table("users").WhereJSONLength("options->languages", ">", 1)
func (q *Query) WhereJSONLength(column, operator string, length int) *Query {
	op, err := checkOperator(operator)
	if err != nil {
		return q.fail(err)
	}
	path, err := parseColumn(column)
	if err != nil {
		return q.fail(err)
	}

	return q.add("and", func(conn *DB) (Expr, error) {
		d := conn.dialect
		function := "json_length"
		switch d {
		case Postgres:
			function = "jsonb_array_length"
		case SQLite:
			function = "json_array_length"
		}
		return Expr{SQL: function + "(" + d.document(path) + ") " + op + " ?", Args: []any{length}}, nil
	})
}

// jsonDocument returns the SQL for the document that the first depth steps of
// every write lead to, with the writes in it, and the values it binds. The
// writes are sorted by path, so the writes under one parent are adjacent. It
// sets each nested document whole, because the databases' JSON functions don't
// create a missing parent.
func (d Dialect) jsonDocument(column string, depth int, writes []jsonWrite) (string, []any, error) {
	var document string
	var args []any
	for len(writes) > 0 && len(writes[0].steps) == depth {
		var err error
		if document, args, err = d.jsonWritten(writes[0].value); err != nil {
			return "", nil, err
		}
		writes = writes[1:]
	}
	if document == "" {
		document = d.jsonContainer(column, writes[0].steps[:depth], writes[0].steps[depth])
	}

	for len(writes) > 0 {
		step := writes[0].steps[depth : depth+1]
		siblings := 1
		for siblings < len(writes) && writes[siblings].steps[depth] == step[0] {
			siblings++
		}
		value, more, err := d.jsonDocument(column, depth+1, writes[:siblings])
		if err != nil {
			return "", nil, err
		}
		if d == Postgres {
			document = "jsonb_set(" + document + ", " + postgresPath(step) + ", " + value + ")"
		} else {
			document = "json_set(" + document + ", " + pathLiteral(step) + ", " + value + ")"
		}
		args = append(args, more...)
		writes = writes[siblings:]
	}

	return document, args, nil
}

// jsonContainer returns the SQL for the object or array at path that holds
// next, or for an empty one when path is missing or holds a JSON null.
func (d Dialect) jsonContainer(column string, path []jsonStep, next jsonStep) string {
	empty := "'{}'"
	if next.key == "" {
		empty = "'[]'"
	}

	switch d {
	case Postgres:
		return "coalesce(nullif(" + d.Quote(column) + "::jsonb #> " + postgresPath(path) + ", 'null'::jsonb), " + empty + "::jsonb)"
	case SQLite:
		return "coalesce(nullif(" + d.Quote(column) + " -> " + pathLiteral(path) + ", 'null'), " + empty + ")"
	}
	value := "json_extract(" + d.Quote(column) + ", " + pathLiteral(path) + ")"

	return "case when json_type(" + value + ") <> json_type('null') then " + value + " else json_extract(" + empty + ", '$') end"
}

// postgresPath writes the path that PostgreSQL's jsonb_set and #> take, such
// as '{"languages",0}'.
func postgresPath(steps []jsonStep) string {
	parts := make([]string, len(steps))
	for i, step := range steps {
		if step.key == "" {
			parts[i] = strconv.Itoa(step.index)
		} else {
			parts[i] = `"` + step.key + `"`
		}
	}

	return "'{" + strings.Join(parts, ",") + "}'"
}

// A jsonWrite is a value an update writes at a path in a JSON column.
type jsonWrite struct {
	steps []jsonStep
	value any
}

// jsonWritten returns the SQL for a value an update writes into a JSON
// document, and the values it binds.
func (d Dialect) jsonWritten(value any) (string, []any, error) {
	switch d {
	case Postgres:
		return jsonValue(value, "?", "coalesce(to_jsonb(", "), 'null'::jsonb)")
	case SQLite:
		return jsonValue(value, "json(?)", "", "")
	}

	return jsonValue(value, "json_extract(?, '$')", "", "")
}

// jsonValue returns the SQL for a value written into a JSON document: an
// [Expr] as written, between before and after, or the value as JSON,
// bound to placeholder.
func jsonValue(value any, placeholder, before, after string) (string, []any, error) {
	if expr, ok := value.(Expr); ok {
		return before + expr.SQL + after, expr.Args, expr.err
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", nil, fmt.Errorf("db: a value written into a JSON column can't be JSON: %w", err)
	}

	return placeholder, []any{string(encoded)}, nil
}
