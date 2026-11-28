package db

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
)

// FullText describes a full-text search that matches words rather than exact
// substrings. Pass it to [Query.WhereFullText] to filter matching rows and to
// [Query.OrderByRelevance] to sort the closest matches first:
//
//	search := db.FullText{Columns: []string{"title", "body"}, Terms: "query builder"}
//
//	err := db.Table("articles").WhereFullText(search).OrderByRelevance(search).Limit(10).Get(ctx, &articles)
//
// Full-text search runs on PostgreSQL, MySQL, and MariaDB over columns covered
// by a full-text index on the exact same columns (see [Blueprint.FullText]).
type FullText struct {
	// Columns lists the columns to search. At least one column is required.
	Columns []string
	// Terms contains the search query text.
	Terms string
	// Mode controls how the database parses Terms. The zero value
	// ([NaturalLanguage]) works on every supported database.
	Mode SearchMode
	// Language sets PostgreSQL's text search configuration, defaulting to
	// "english" when empty. Match the language used on the full-text index so
	// PostgreSQL can use that index. Other dialects ignore Language.
	Language string
}

// SearchMode controls how a [FullText] search interprets its terms.
type SearchMode int

const (
	// NaturalLanguage parses Terms as ordinary search words on every supported
	// database.
	NaturalLanguage SearchMode = iota
	// Phrase matches words appearing adjacent and in order on PostgreSQL.
	Phrase
	// WebSearch parses Terms with web search syntax on PostgreSQL, supporting
	// quoted phrases, "or" alternatives, and "-" to exclude words.
	WebSearch
	// Boolean parses MySQL and MariaDB boolean search operators: "+" for
	// required words, "-" for excluded words, and "*" for prefixes. Because
	// characters like "@" in email addresses cause syntax errors in this mode,
	// use Boolean only for application-controlled terms.
	Boolean
	// Expanded searches for Terms and related words from the top matches on
	// MySQL and MariaDB.
	Expanded
	// AllWords matches the rows whose columns contain every word of Terms,
	// in any order, on PostgreSQL, MySQL, and MariaDB. A word the database's
	// full-text index leaves out, such as the stopword "the" or, on MySQL
	// and MariaDB, a word shorter than three letters, must appear in one of
	// the columns as text instead, ignoring case. Any input is safe, unlike
	// [Boolean]'s.
	AllWords
)

// innodbStopwords are the words InnoDB's full-text indexes leave out by
// default on MySQL and MariaDB, at least three letters long. Reading the
// server's list needs the PROCESS privilege, which applications rarely
// have.
var innodbStopwords = []string{"about", "are", "com", "for", "from", "how", "that", "the", "this", "was", "what", "when", "where", "who", "will", "with", "und", "www"}

// requiredWords returns MySQL's boolean-mode terms that require each word of
// terms its full-text index holds: the runs of letters, digits, _, and ',
// at least three letters long and not a stopword, each with a +, or "" when
// the index holds none of them.
func requiredWords(terms string) string {
	var required []string
	for _, word := range strings.FieldsFunc(strings.ToLower(terms), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '\''
	}) {
		word = strings.Trim(word, "'")
		if len([]rune(word)) >= 3 && !slices.Contains(innodbStopwords, word) {
			required = append(required, "+"+word)
		}
	}

	return strings.Join(required, " ")
}

// WhereFullText filters rows whose columns match search. It returns an error
// when the query runs on SQLite, when search.Columns is empty, or when
// search.Mode is not supported by the connection's dialect.
func (q *Query) WhereFullText(search FullText) *Query {
	return q.add("and", func(conn *DB) (Expr, error) {
		return conn.dialect.search(search, false)
	})
}

// OrderByRelevance orders rows by descending full-text relevance score for
// search, placing the best matches first.
func (q *Query) OrderByRelevance(search FullText) *Query {
	return q.order(order{sql: func(conn *DB) (Expr, error) {
		search, err := conn.dialect.search(search, true)
		search.SQL += " desc"
		return search, err
	}})
}

// search returns the search as a condition, or as its relevance score. On
// MySQL, match is both: a score, which is true when it isn't zero.
func (d Dialect) search(search FullText, relevance bool) (Expr, error) {
	if len(search.Columns) == 0 {
		return Expr{}, errors.New("db: a full-text search needs at least one column")
	}

	switch d {
	case Postgres:
		function := map[SearchMode]string{NaturalLanguage: "plainto_tsquery", Phrase: "phraseto_tsquery", WebSearch: "websearch_to_tsquery", AllWords: "plainto_tsquery"}[search.Mode]
		if function == "" {
			return Expr{}, modeError(search.Mode, d)
		}
		language, err := searchLanguage(search.Language)
		if err != nil {
			return Expr{}, err
		}
		vector := tsvector(d, language, search.Columns)
		query := function + "('" + language + "', ?)"
		if relevance {
			return Expr{SQL: "ts_rank(" + vector + ", " + query + ")", Args: []any{search.Terms}}, nil
		}
		if search.Mode == AllWords {
			// A stopword's query has no node, and a word of stopwords
			// matches as text...
			return d.eachWord(search, func(word string) Expr {
				text := d.containing(search.Columns, word)
				return Expr{SQL: "((" + vector + ") @@ " + query + " or numnode(" + query + ") = 0 and " + text.SQL + ")", Args: append([]any{word, word}, text.Args...)}
			}), nil
		}

		return Expr{SQL: "(" + vector + ") @@ " + query, Args: []any{search.Terms}}, nil
	case MySQL, MariaDB:
		mode := map[SearchMode]string{NaturalLanguage: " in natural language mode", Boolean: " in boolean mode", Expanded: " in natural language mode with query expansion", AllWords: " in boolean mode"}[search.Mode]
		if mode == "" {
			return Expr{}, modeError(search.Mode, d)
		}
		columns := make([]string, len(search.Columns))
		for i, column := range search.Columns {
			columns[i] = d.Quote(column)
		}
		match := "match (" + strings.Join(columns, ", ") + ") against (?" + mode + ")"
		if search.Mode == AllWords && !relevance {
			// A required word the index leaves out matches no row, so such
			// a word matches as text...
			return d.eachWord(search, func(word string) Expr {
				if required := requiredWords(word); required != "" {
					return Expr{SQL: match, Args: []any{required}}
				}
				return d.containing(search.Columns, word)
			}), nil
		}

		return Expr{SQL: match, Args: []any{search.Terms}}, nil
	}

	return Expr{}, errors.New("db: full-text search runs on PostgreSQL, MySQL, and MariaDB, not SQLite")
}

// eachWord returns the condition that each word of the search's terms meets
// condition.
func (d Dialect) eachWord(search FullText, condition func(word string) Expr) Expr {
	all := Expr{SQL: "(1 = 1"}
	for _, word := range strings.Fields(search.Terms) {
		c := condition(word)
		all.SQL += " and " + c.SQL
		all.Args = append(all.Args, c.Args...)
	}
	all.SQL += ")"

	return all
}

// containing returns the condition that one of columns contains word,
// ignoring case, with like's %, _, and \ matching as typed.
func (d Dialect) containing(columns []string, word string) Expr {
	pattern := "%" + likeEscaper.Replace(word) + "%"
	var matches Expr
	for i, column := range columns {
		if i > 0 {
			matches.SQL += " or "
		}
		if d == Postgres {
			matches.SQL += d.Quote(column) + " ilike ? escape ?"
		} else {
			matches.SQL += "lower(" + d.Quote(column) + ") like lower(?) escape ?"
		}
		matches.Args = append(matches.Args, pattern, `\`)
	}
	matches.SQL = "(" + matches.SQL + ")"

	return matches
}

// likeEscaper escapes the characters a like pattern gives a meaning to.
var likeEscaper = strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`)

// tsvector returns PostgreSQL's text search vector of the columns, which a
// full-text index indexes and a search matches.
func tsvector(d Dialect, language string, columns []string) string {
	vectors := make([]string, len(columns))
	for i, column := range columns {
		// A null column would make the whole vector null.
		vectors[i] = "to_tsvector('" + language + "', coalesce(" + d.Quote(column) + ", ''))"
	}

	return strings.Join(vectors, " || ")
}

func searchLanguage(language string) (string, error) {
	if language == "" {
		return "english", nil
	}
	if !validKey(language) || strings.Contains(language, "-") {
		return "", fmt.Errorf("db: %q isn't a text search configuration's name: use letters, digits, and _", language)
	}

	return language, nil
}

func modeError(mode SearchMode, d Dialect) error {
	name := [...]string{"NaturalLanguage", "Phrase", "WebSearch", "Boolean", "Expanded", "AllWords"}[mode]
	runs := "PostgreSQL"
	if mode == Boolean || mode == Expanded {
		runs = "MySQL and MariaDB"
	}

	return fmt.Errorf("db: the %s search mode runs on %s, not %s", name, runs, d)
}
