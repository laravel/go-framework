package db

import (
	"cmp"
	"context"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"go.laravel.com/internal/telemetry"
)

// startSpan starts a database client span that began at start as a child of
// ctx's span. It returns ctx unchanged and a nil span when ctx has no span.
// The span carries the query's SQL with its literals replaced by ?, never
// bound values, and leaves it out when it can't read it.
func (d *DB) startSpan(ctx context.Context, query string, start time.Time) (context.Context, trace.Span) {
	tracer := telemetry.Child(ctx)
	if tracer == nil {
		return ctx, nil
	}
	operation, collection := statementTarget(query)
	name := spanName(operation, collection, d.dialect.system())
	attrs := make([]attribute.KeyValue, 0, 4)
	attrs = append(attrs, attribute.String("db.system.name", d.dialect.system()))
	if operation != "" {
		attrs = append(attrs, attribute.String("db.operation.name", operation))
	}
	if collection != "" {
		attrs = append(attrs, attribute.String("db.collection.name", collection))
	}
	if text, ok := telemetry.SanitizeSQL(query, d.dialect.doubleQuotedStrings()); ok {
		attrs = append(attrs, attribute.String("db.query.text", text))
	}

	return tracer.Start(ctx, name, trace.WithTimestamp(start), trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(attrs...))
}

func spanName(operation, collection, system string) string {
	if operation != "" && collection != "" {
		return operation + " " + collection
	}

	return cmp.Or(operation, system)
}

// statementTarget extracts the SQL operation (such as SELECT) and primary
// target table name (such as orders) from query. Collection is empty when the
// statement has no single table target (such as SELECT 1, COMMIT, or a
// subquery in FROM).
func statementTarget(query string) (operation, collection string) {
	s := sqlScanner{src: query}
	tok := s.next()
	for tok.kind == sqlLParen {
		tok = s.next()
	}
	if tok.kind != sqlWord || !isASCIIAlpha(tok.text) {
		return "", ""
	}
	op := strings.ToUpper(tok.text)
	if op == "WITH" {
		if mainOp, mainTable, ok := parseCTE(&s); ok {
			return mainOp, mainTable
		}

		return "WITH", ""
	}

	return op, parseTableForOp(op, &s)
}

func parseCTE(s *sqlScanner) (string, string, bool) {
	saved := s.pos
	tok := s.next()
	if tok.isKeyword("RECURSIVE") {
		tok = s.next()
	}
	for {
		if tok.kind != sqlWord && tok.kind != sqlIdent {
			s.pos = saved
			return "", "", false
		}
		tok = s.next()
		if tok.kind == sqlLParen {
			if !s.skipBalancedParens() {
				s.pos = saved
				return "", "", false
			}
			tok = s.next()
		}
		if !tok.isKeyword("AS") {
			s.pos = saved
			return "", "", false
		}
		tok = s.next()
		if tok.isKeyword("NOT") {
			tok = s.next()
		}
		if tok.isKeyword("MATERIALIZED") {
			tok = s.next()
		}
		if tok.kind != sqlLParen || !s.skipBalancedParens() {
			s.pos = saved
			return "", "", false
		}
		tok = s.next()
		if tok.kind == sqlComma {
			tok = s.next()
			continue
		}
		break
	}
	if tok.kind != sqlWord || !isASCIIAlpha(tok.text) {
		s.pos = saved
		return "", "", false
	}
	op := strings.ToUpper(tok.text)

	return op, parseTableForOp(op, s), true
}

func parseTableForOp(op string, s *sqlScanner) string {
	switch op {
	case "SELECT":
		return s.findTableAfterFrom()
	case "DELETE":
		return s.findTableAfterFrom()
	case "INSERT", "REPLACE":
		for {
			tok := s.next()
			switch {
			case tok.kind == sqlEOF || tok.kind == sqlSemicolon:
				return ""
			case tok.isKeyword("INTO"):
				return s.readTable(s.next())
			case tok.isKeyword("OR"):
				_ = s.next() // conflict clause such as IGNORE or REPLACE
			case tok.isKeyword("IGNORE"), tok.isKeyword("LOW_PRIORITY"), tok.isKeyword("DELAYED"), tok.isKeyword("HIGH_PRIORITY"):
				continue
			default:
				return s.readTable(tok)
			}
		}
	case "UPDATE":
		for {
			tok := s.next()
			switch {
			case tok.kind == sqlEOF || tok.kind == sqlSemicolon:
				return ""
			case tok.isKeyword("OR"):
				_ = s.next()
			case tok.isKeyword("LOW_PRIORITY"), tok.isKeyword("IGNORE"), tok.isKeyword("ONLY"):
				continue
			default:
				return s.readTable(tok)
			}
		}
	case "MERGE":
		tok := s.next()
		if tok.isKeyword("INTO") {
			tok = s.next()
		}
		if tok.isKeyword("ONLY") {
			tok = s.next()
		}

		return s.readTable(tok)
	case "TRUNCATE":
		tok := s.next()
		if tok.isKeyword("TABLE") {
			tok = s.next()
		}
		if tok.isKeyword("ONLY") {
			tok = s.next()
		}

		return s.readTable(tok)
	case "CREATE", "ALTER", "DROP":
		tok := s.next()
		for op == "CREATE" && (tok.isKeyword("TEMP") || tok.isKeyword("TEMPORARY") || tok.isKeyword("UNLOGGED") || tok.isKeyword("GLOBAL") || tok.isKeyword("LOCAL")) {
			tok = s.next()
		}
		if !tok.isKeyword("TABLE") {
			return ""
		}
		tok = s.next()
		if tok.isKeyword("IF") {
			tok = s.next()
			if tok.isKeyword("NOT") {
				tok = s.next()
			}
			if !tok.isKeyword("EXISTS") {
				return ""
			}
			tok = s.next()
		}
		if tok.isKeyword("ONLY") {
			tok = s.next()
		}

		return s.readTable(tok)
	default:
		return ""
	}
}

type sqlTokenKind int

const (
	sqlEOF sqlTokenKind = iota
	sqlWord
	sqlIdent
	sqlLParen
	sqlRParen
	sqlDot
	sqlComma
	sqlSemicolon
	sqlOther
)

type sqlToken struct {
	kind sqlTokenKind
	text string
}

func (t sqlToken) isKeyword(kw string) bool {
	return t.kind == sqlWord && strings.EqualFold(t.text, kw)
}

type sqlScanner struct {
	src string
	pos int
}

func (s *sqlScanner) findTableAfterFrom() string {
	depth := 0
	for {
		tok := s.next()
		switch tok.kind {
		case sqlEOF:
			return ""
		case sqlSemicolon:
			if depth == 0 {
				return ""
			}
		case sqlLParen:
			depth++
		case sqlRParen:
			if depth > 0 {
				depth--
			}
		case sqlWord:
			if depth == 0 && strings.EqualFold(tok.text, "FROM") {
				next := s.next()
				if next.isKeyword("ONLY") {
					next = s.next()
				}
				table := s.readTable(next)
				if table != "" && s.next().kind == sqlLParen {
					return ""
				}

				return table
			}
		}
	}
}

func (s *sqlScanner) readTable(first sqlToken) string {
	if first.kind != sqlWord && first.kind != sqlIdent {
		return ""
	}
	if first.text == "" {
		return ""
	}
	if first.kind == sqlWord && (strings.EqualFold(first.text, "LATERAL") || strings.EqualFold(first.text, "SELECT") || strings.EqualFold(first.text, "VALUES") || strings.EqualFold(first.text, "WHERE") || strings.EqualFold(first.text, "SET")) {
		return ""
	}
	name := first.text
	for {
		saved := s.pos
		if s.next().kind != sqlDot {
			s.pos = saved
			return name
		}
		part := s.next()
		if (part.kind != sqlWord && part.kind != sqlIdent) || part.text == "" {
			s.pos = saved
			return name
		}
		name += "." + part.text
	}
}

func (s *sqlScanner) skipBalancedParens() bool {
	depth := 1
	for depth > 0 {
		tok := s.next()
		switch tok.kind {
		case sqlEOF:
			return false
		case sqlLParen:
			depth++
		case sqlRParen:
			depth--
		}
	}

	return true
}

func (s *sqlScanner) next() sqlToken {
	for s.pos < len(s.src) {
		c := s.src[s.pos]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			s.pos++
			continue
		}
		if c == '-' && s.pos+1 < len(s.src) && s.src[s.pos+1] == '-' {
			s.pos += 2
			for s.pos < len(s.src) && s.src[s.pos] != '\n' {
				s.pos++
			}
			continue
		}
		if c == '/' && s.pos+1 < len(s.src) && s.src[s.pos+1] == '*' {
			s.pos += 2
			for s.pos+1 < len(s.src) && !(s.src[s.pos] == '*' && s.src[s.pos+1] == '/') {
				s.pos++
			}
			if s.pos+1 < len(s.src) {
				s.pos += 2
			} else {
				s.pos = len(s.src)
			}
			continue
		}
		switch c {
		case '(':
			s.pos++
			return sqlToken{kind: sqlLParen}
		case ')':
			s.pos++
			return sqlToken{kind: sqlRParen}
		case '.':
			s.pos++
			return sqlToken{kind: sqlDot}
		case ',':
			s.pos++
			return sqlToken{kind: sqlComma}
		case ';':
			s.pos++
			return sqlToken{kind: sqlSemicolon}
		case '\'':
			s.skipQuoted('\'')
			return sqlToken{kind: sqlOther}
		case '"', '`':
			text, ok := s.readQuoted(c)
			if !ok {
				return sqlToken{kind: sqlOther}
			}
			return sqlToken{kind: sqlIdent, text: text}
		case '[':
			text, ok := s.readQuoted(']')
			if !ok {
				return sqlToken{kind: sqlOther}
			}
			return sqlToken{kind: sqlIdent, text: text}
		}
		if isWordStart(c) {
			start := s.pos
			s.pos++
			for s.pos < len(s.src) && isWordContinue(s.src[s.pos]) {
				s.pos++
			}
			return sqlToken{kind: sqlWord, text: s.src[start:s.pos]}
		}
		s.pos++
		return sqlToken{kind: sqlOther}
	}

	return sqlToken{kind: sqlEOF}
}

func (s *sqlScanner) skipQuoted(close byte) {
	s.pos++
	for s.pos < len(s.src) {
		if s.src[s.pos] == close {
			s.pos++
			if s.pos < len(s.src) && s.src[s.pos] == close {
				s.pos++
				continue
			}
			return
		}
		s.pos++
	}
}

func (s *sqlScanner) readQuoted(close byte) (string, bool) {
	s.pos++
	start := s.pos
	var b strings.Builder
	escaped := false
	for s.pos < len(s.src) {
		if s.src[s.pos] == close {
			end := s.pos
			s.pos++
			if s.pos < len(s.src) && s.src[s.pos] == close {
				if !escaped {
					b.WriteString(s.src[start:end])
					escaped = true
				}
				b.WriteByte(close)
				s.pos++
				start = s.pos
				continue
			}
			if escaped {
				b.WriteString(s.src[start:end])
				return b.String(), true
			}
			return s.src[start:end], true
		}
		s.pos++
	}

	return "", false
}

func isASCIIAlpha(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z') {
			return false
		}
	}

	return true
}

func isWordStart(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || c == '_'
}

func isWordContinue(c byte) bool {
	return isWordStart(c) || '0' <= c && c <= '9' || c == '$'
}

// system returns the database's name in OpenTelemetry's db.system.name.
func (d Dialect) system() string {
	if d == Postgres {
		return "postgresql"
	}

	return d.String()
}

// doubleQuotedStrings reports whether the dialect reads "..." as a string,
// as MySQL and MariaDB do, rather than an identifier.
func (d Dialect) doubleQuotedStrings() bool {
	return d == MySQL || d == MariaDB
}
