package bladec

import (
	"fmt"
	gotoken "go/token"
	"strings"
)

type tokenKind int

const (
	tokText tokenKind = iota
	tokEcho
	tokRawEcho
	tokDirective
	tokTagOpen
	tokTagClose
)

// A token is a piece of a Blade view.
type token struct {
	kind tokenKind
	line int
	// text is the text, the echo's expression, the directive's name, or the
	// tag's component name.
	text string
	// raw is the directive as the view wrote it, for a name that turns out
	// not to be a directive, such as a CSS @media rule.
	raw     string
	args    string
	hasArgs bool
	// newline reports whether a newline followed the directive, which the
	// compiled view leaves out, as Blade does.
	newline     bool
	attrs       []attr
	selfClosing bool
}

// An attr is an attribute of a component tag.
type attr struct {
	name string
	// value is the attribute's text, or its expression when bound.
	value string
	// bound attributes are written :name="expression".
	bound bool
	// bare attributes have no value, as in disabled.
	bare bool
	// spread is an {{ Attributes }} written inside the tag.
	spread bool
}

// lexer splits a Blade view into tokens.
type lexer struct {
	src    string
	pos    int
	line   int
	tokens []token
	text   strings.Builder
	start  int
}

func lex(src string) ([]token, error) {
	l := &lexer{src: src, line: 1, start: 1}
	if err := l.run(); err != nil {
		return nil, err
	}

	return l.tokens, nil
}

func (l *lexer) errorf(line int, format string, args ...any) error {
	return &Error{Line: line, Message: fmt.Sprintf(format, args...)}
}

func (l *lexer) flush() {
	if l.text.Len() > 0 {
		l.tokens = append(l.tokens, token{kind: tokText, line: l.start, text: l.text.String()})
		l.text.Reset()
	}
}

func (l *lexer) emit(t token) {
	l.flush()
	l.tokens = append(l.tokens, t)
	l.start = l.line
}

// advance moves past n bytes, counting their lines.
func (l *lexer) advance(n int) string {
	s := l.src[l.pos : l.pos+n]
	l.line += strings.Count(s, "\n")
	l.pos += n

	return s
}

func (l *lexer) writeText(s string) {
	if l.text.Len() == 0 {
		l.start = l.line
	}
	l.text.WriteString(s)
	l.line += strings.Count(s, "\n")
}

func (l *lexer) rest() string {
	return l.src[l.pos:]
}

func (l *lexer) run() error {
	for l.pos < len(l.src) {
		rest := l.rest()
		var err error
		switch {
		case strings.HasPrefix(rest, "{{--"):
			err = l.comment()
		case strings.HasPrefix(rest, "@{{"):
			l.pos++
			l.writeText("{{")
			l.pos += 2
		case strings.HasPrefix(rest, "{{"):
			err = l.echo("{{", "}}", tokEcho)
		case strings.HasPrefix(rest, "{!!"):
			err = l.echo("{!!", "!!}", tokRawEcho)
		case strings.HasPrefix(rest, "@@") && len(rest) > 2 && isIdentStart(rest[2]):
			l.pos++
			l.writeText("@")
			l.pos++
		case rest[0] == '@' && len(rest) > 1 && isIdentStart(rest[1]) && !l.afterWord():
			err = l.directive()
		case l.isTag(rest):
			err = l.tag()
		default:
			l.writeText(rest[:1])
			l.pos++
		}
		if err != nil {
			return err
		}
	}
	l.flush()

	return nil
}

// afterWord reports whether the character before the @ is part of a word,
// as in an email address, which isn't a directive.
func (l *lexer) afterWord() bool {
	if l.pos == 0 {
		return false
	}
	c := l.src[l.pos-1]

	return isIdentPart(c)
}

func (l *lexer) comment() error {
	end := strings.Index(l.src[l.pos+4:], "--}}")
	if end < 0 {
		return l.errorf(l.line, "the comment {{-- is never closed with --}}")
	}
	l.flush()
	l.advance(4 + end + 4)
	l.start = l.line

	return nil
}

func (l *lexer) echo(open, closing string, kind tokenKind) error {
	line := l.line
	end := echoEnd(l.src[l.pos+len(open):], closing)
	if end < 0 {
		return l.errorf(line, "%s is never closed with %s", open, closing)
	}
	expr := l.src[l.pos+len(open) : l.pos+len(open)+end]
	l.flush()
	l.advance(len(open) + end + len(closing))
	l.emit(token{kind: kind, line: line, text: strings.TrimSpace(expr)})

	return nil
}

func (l *lexer) directive() error {
	line := l.line
	start := l.pos
	i := l.pos + 1
	for i < len(l.src) && isIdentPart(l.src[i]) {
		i++
	}
	if strings.HasPrefix(l.src[i:], "::") && i+2 < len(l.src) && isIdentStart(l.src[i+2]) {
		i += 2
		for i < len(l.src) && isIdentPart(l.src[i]) {
			i++
		}
	}
	name := l.src[l.pos+1 : i]

	switch name {
	case "verbatim":
		return l.block(start, i, "@endverbatim", func(body string) { l.writeText(body) })
	case "go":
		j := i
		for j < len(l.src) && (l.src[j] == ' ' || l.src[j] == '\t') {
			j++
		}
		if j >= len(l.src) || l.src[j] != '(' {
			return l.block(start, i, "@endgo", func(body string) {
				l.emit(token{kind: tokDirective, line: line, text: "go", args: body, hasArgs: true, raw: "@go"})
			})
		}
	}

	t := token{kind: tokDirective, line: line, text: name}
	j := i
	for j < len(l.src) && (l.src[j] == ' ' || l.src[j] == '\t') {
		j++
	}
	if j < len(l.src) && l.src[j] == '(' {
		end, err := matchParen(l.src, j)
		if err != nil {
			return l.errorf(line, "@%s's ( is never closed", name)
		}
		t.args = l.src[j+1 : end]
		t.hasArgs = true
		i = end + 1
	}
	t.raw = l.src[start:i]
	l.flush()
	l.advance(i - start)
	if strings.HasPrefix(l.rest(), "\r\n") {
		t.newline = true
		l.advance(2)
	} else if strings.HasPrefix(l.rest(), "\n") {
		t.newline = true
		l.advance(1)
	}
	l.emit(t)

	return nil
}

// block reads the raw body of a directive up to its end directive.
func (l *lexer) block(start, bodyStart int, end string, body func(string)) error {
	line := l.line
	stop := strings.Index(l.src[bodyStart:], end)
	if stop < 0 {
		return l.errorf(line, "%s is never closed with %s", l.src[start:bodyStart], end)
	}
	l.flush()
	l.advance(bodyStart - start)
	content := l.src[l.pos : l.pos+stop]
	l.start = l.line
	body(content)
	if l.text.Len() == 0 {
		l.line += strings.Count(content, "\n")
	}
	l.pos += stop + len(end)
	l.flush()
	l.start = l.line

	return nil
}

// matchParen returns the index of the parenthesis that closes the one at
// open, skipping parentheses inside strings.
func matchParen(src string, open int) (int, error) {
	depth := 0
	for i := open; i < len(src); i++ {
		switch src[i] {
		case '\'', '"', '`':
			end, err := scanString(src, i)
			if err != nil {
				return 0, err
			}
			i = end - 1
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i, nil
			}
		}
	}

	return 0, fmt.Errorf("unclosed (")
}

func (l *lexer) isTag(rest string) bool {
	rest = strings.TrimPrefix(rest, "</")
	if len(rest) == len(l.rest()) {
		rest = strings.TrimPrefix(rest, "<")
		if len(rest) == len(l.rest()) {
			return false
		}
	}

	return len(rest) > 2 && rest[0] == 'x' && (rest[1] == '-' || rest[1] == ':') && isTagNameChar(rest[2])
}

func isTagNameChar(c byte) bool {
	return isIdentPart(c) || c == '-' || c == ':' || c == '.'
}

func (l *lexer) tag() error {
	line := l.line
	start := l.pos
	closing := strings.HasPrefix(l.rest(), "</")
	i := start + 3
	if closing {
		i++
	}
	nameStart := i
	for i < len(l.src) && isTagNameChar(l.src[i]) {
		i++
	}
	t := token{kind: tokTagOpen, line: line, text: l.src[nameStart:i]}
	if closing {
		t.kind = tokTagClose
		for i < len(l.src) && isSpace(l.src[i]) {
			i++
		}
		if i >= len(l.src) || l.src[i] != '>' {
			return l.errorf(line, "</x-%s is never closed with >", t.text)
		}
		l.flush()
		l.advance(i + 1 - start)
		l.emit(t)

		return nil
	}

	attrs, end, selfClosing, err := lexAttrs(l.src, i)
	if err != nil {
		return l.errorf(line, "<x-%s: %v", t.text, err)
	}
	t.attrs = attrs
	t.selfClosing = selfClosing
	l.flush()
	l.advance(end - start)
	l.emit(t)

	return nil
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

// lexAttrs reads a component tag's attributes from src[i], up to its > or
// />, and returns them with the index after the tag.
func lexAttrs(src string, i int) ([]attr, int, bool, error) {
	var attrs []attr
	for {
		for i < len(src) && isSpace(src[i]) {
			i++
		}
		if i >= len(src) {
			return nil, 0, false, fmt.Errorf("the tag is never closed")
		}
		switch {
		case strings.HasPrefix(src[i:], "/>"):
			return attrs, i + 2, true, nil
		case src[i] == '>':
			return attrs, i + 1, false, nil
		case strings.HasPrefix(src[i:], "{{"):
			end := strings.Index(src[i+2:], "}}")
			if end < 0 {
				return nil, 0, false, fmt.Errorf("{{ is never closed with }}")
			}
			attrs = append(attrs, attr{value: strings.TrimSpace(src[i+2 : i+2+end]), spread: true})
			i += 2 + end + 2

			continue
		}

		nameStart := i
		for i < len(src) && !isSpace(src[i]) && src[i] != '=' && src[i] != '>' && !strings.HasPrefix(src[i:], "/>") {
			i++
		}
		a := attr{name: src[nameStart:i]}
		if a.name == "" {
			return nil, 0, false, fmt.Errorf("unexpected %q", string(src[i]))
		}
		switch {
		case strings.HasPrefix(a.name, "::"):
			a.name = a.name[1:]
		case strings.HasPrefix(a.name, ":"):
			a.bound = true
			a.name = a.name[1:]
		}
		switch {
		case i < len(src) && src[i] == '=':
			i++
			if i >= len(src) || src[i] != '"' && src[i] != '\'' {
				return nil, 0, false, fmt.Errorf("%s's value must be quoted", a.name)
			}
			end, ok := attrEnd(src, i, a.bound)
			if !ok {
				return nil, 0, false, fmt.Errorf("%s's value is never closed", a.name)
			}
			a.value = src[i+1 : end]
			i = end + 1
		case a.bound:
			// :order passes the variable order as the order attribute.
			if !gotoken.IsIdentifier(a.name) {
				return nil, 0, false, fmt.Errorf(":%s needs a value, or the name of a variable", a.name)
			}
			a.value = a.name
		default:
			a.bare = true
		}
		attrs = append(attrs, a)
	}
}

// attrEnd returns the index of the quote that closes the attribute value
// opening at src[open]. The quote doesn't close the value inside a {{ }}
// echo, or inside a bound value's parentheses, brackets, or braces, so
// those may hold Go strings.
func attrEnd(src string, open int, bound bool) (int, bool) {
	depth := 0
	for i := open + 1; i < len(src); i++ {
		switch c := src[i]; {
		case c == src[open] && depth == 0:
			return i, true
		case !bound && strings.HasPrefix(src[i:], "{{"):
			end := echoEnd(src[i+2:], "}}")
			if end < 0 {
				return 0, false
			}
			i += 2 + end + 1
		case bound && (c == '"' || c == '\'' || c == '`'):
			end, err := scanString(src, i)
			if err != nil {
				return 0, false
			}
			i = end - 1
		case bound && (c == '(' || c == '[' || c == '{'):
			depth++
		case bound && (c == ')' || c == ']' || c == '}'):
			depth--
		}
	}

	return 0, false
}

// scanString returns the index after the Go string or rune literal that
// starts at src[start].
// echoEnd returns the index of closing in src outside Go strings and
// braces, so an echo may hold a literal such as []M{{"a": 1}}, or -1.
func echoEnd(src, closing string) int {
	depth := 0
	for i := 0; i < len(src); i++ {
		if depth <= 0 && strings.HasPrefix(src[i:], closing) {
			return i
		}
		switch src[i] {
		case '"', '\'', '`':
			end, err := scanString(src, i)
			if err != nil {
				return -1
			}
			i = end - 1
		case '{':
			depth++
		case '}':
			depth--
		}
	}

	return -1
}

func scanString(src string, start int) (int, error) {
	quote := src[start]
	for i := start + 1; i < len(src); i++ {
		switch src[i] {
		case quote:
			return i + 1, nil
		case '\\':
			if quote != '`' {
				i++
			}
		}
	}

	return 0, fmt.Errorf("the string is never closed")
}

func isIdentStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

func isIdentPart(c byte) bool {
	return isIdentStart(c) || c >= '0' && c <= '9'
}
