// Package queryarg holds conventions shared by database, model, and search queries.
package queryarg

import (
	"fmt"
	"strings"

	"go.laravel.com/numeric"
)

// Decimal marks a decimal operand, as opposed to a value stored directly.
// End is the byte offset after its numbered PostgreSQL placeholder.
type Decimal struct {
	numeric.Decimal
	End int
}

// Distinct reports whether query, a *db.Query, returns only unique rows.
// Package db sets it.
var Distinct func(query any) bool

// Limited reports whether query, a *db.Query, has a Limit or an Offset.
// Package db sets it.
var Limited func(query any) bool

// Timestamp returns the single ordering column, defaulting to created_at.
func Timestamp(method string, column []string) string {
	switch len(column) {
	case 0:
		return "created_at"
	case 1:
		return column[0]
	default:
		panic(fmt.Sprintf("%s accepts at most one column, got %d; chain calls to break ties", method, len(column)))
	}
}

// Escape is the SQL LIKE escape character used with Literal.
const Escape = `\`

var escaper = strings.NewReplacer(Escape, Escape+Escape, "%", Escape+"%", "_", Escape+"_")

// Literal escapes text for a LIKE pattern with an explicit ESCAPE clause.
func Literal(text string) string { return escaper.Replace(text) }
