package wayfinder

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// quote returns s as a double-quoted string, as PHP Wayfinder's
// TypeScript::quote does with json_encode and unescaped slashes and Unicode.
func quote(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\b':
			b.WriteString(`\b`)
		case r == '\f':
			b.WriteString(`\f`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20, r == '\u2028', r == '\u2029':
			writeUnicodeEscape(&b, r)
		default:
			// An invalid byte decodes as U+FFFD, as INVALID_UTF8_SUBSTITUTE does.
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')

	return b.String()
}

// quoteKey quotes an object key unless it's an identifier, one of
// [a-zA-Z_$][a-zA-Z0-9_$]*, or computed.
func quoteKey(key string) string {
	if strings.HasPrefix(key, "[") || isIdentifier(key) {
		return key
	}

	return quote(key)
}

func isIdentifier(key string) bool {
	for i := range len(key) {
		switch c := key[i]; {
		case c == '_' || c == '$' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z':
		case '0' <= c && c <= '9' && i > 0:
		default:
			return false
		}
	}

	return key != ""
}

// indent prefixes every line of s, empty ones included, with four spaces.
func indent(s string) string {
	return "    " + strings.ReplaceAll(s, "\n", "\n    ")
}

// docblock writes meta as a JSDoc comment followed by a newline, or nothing.
func docblock(meta []string) string {
	if len(meta) == 0 {
		return ""
	}

	return strings.ReplaceAll("/**\n * "+strings.Join(meta, "\n * ")+"\n */\n", " * \n", " *\n")
}

// pair is a key and value of an object literal or type.
type pair struct {
	key, value string
	optional   bool
	quoted     bool
	raw        bool
	hasValue   bool
	// doc is the @see lines written above the pair.
	doc []string
}

func (p pair) String(shorthand bool) string {
	return docblock(p.doc) + p.entry(shorthand)
}

func (p pair) entry(shorthand bool) string {
	key := p.key
	if !p.raw {
		key = quoteKey(key)
	}
	if !p.hasValue {
		return key
	}
	value := p.value
	if p.quoted {
		value = quote(value)
	}
	if shorthand && !p.optional && !strings.Contains(key, `"`) && key == value {
		return key
	}
	if p.optional {
		return key + "?: " + value
	}

	return key + ": " + value
}

// object builds an object literal, one key per line, as ObjectBuilder does.
type object struct {
	pairs     []pair
	satisfies string
}

// set adds key, replacing an earlier one of the same name.
func (o *object) set(p pair) {
	for i, existing := range o.pairs {
		if existing.key == p.key {
			o.pairs = append(o.pairs[:i], o.pairs[i+1:]...)

			break
		}
	}
	o.pairs = append(o.pairs, p)
}

func (o *object) value(key, value string) { o.set(pair{key: key, value: value, hasValue: true}) }

func (o *object) String() string {
	var b strings.Builder
	if len(o.pairs) == 0 {
		b.WriteString("{}")
	} else {
		b.WriteString("{\n")
		for _, p := range o.pairs {
			b.WriteString(indent(p.String(true)))
			b.WriteString(",\n")
		}
		b.WriteString("}")
	}
	if o.satisfies != "" {
		b.WriteString(" satisfies " + o.satisfies)
	}

	return b.String()
}

// typeObject builds an inline object type, as TypeObjectBuilder does.
type typeObject []pair

func (t typeObject) String() string {
	parts := make([]string, len(t))
	for i, p := range t {
		parts[i] = p.String(false)
	}

	return "{ " + strings.Join(parts, ", ") + " }"
}

// union joins types with |, dropping blanks and repeats, as
// TypeScript::union does for a list.
func union(types []string) string {
	seen := make(map[string]bool, len(types))
	kept := make([]string, 0, len(types))
	for _, t := range types {
		t = strings.TrimSpace(t)
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		kept = append(kept, t)
	}

	return strings.Join(kept, " | ")
}

// argument is one argument of an arrow function.
type argument struct {
	name     string
	types    []string
	optional bool
}

// arrow builds an arrow function, as ArrowFunctionBuilder does.
type arrow struct {
	name       string
	export     bool
	args       []argument
	returnType string
	body       string
}

func (a *arrow) String() string {
	var b strings.Builder
	if a.name != "" {
		if a.export {
			b.WriteString("export ")
		}
		b.WriteString("const " + a.name + " = ")
	}
	b.WriteByte('(')
	for i, arg := range a.args {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(arg.name)
		if arg.optional {
			b.WriteByte('?')
		}
		b.WriteString(": " + strings.Join(arg.types, " | "))
	}
	b.WriteByte(')')
	if a.returnType != "" {
		b.WriteString(": " + a.returnType)
	}
	b.WriteString(" => ")
	switch {
	case strings.HasPrefix(a.body, "{") && strings.HasSuffix(a.body, "}"):
		b.WriteString("(" + a.body + ")")
	case a.body != "":
		b.WriteString("{\n" + indent(a.body) + "\n}")
	default:
		b.WriteString("{}")
	}

	return b.String()
}

// uniqueNamespace returns name, or a variant of it that existing doesn't
// hold, as TypeScript::uniqueNamespace does.
func uniqueNamespace(name string, existing []string) string {
	taken := func(n string) bool {
		for _, e := range existing {
			if e == n {
				return true
			}
		}

		return false
	}
	if !taken(name) {
		return name
	}
	name += "Namespace"
	for suffix := 2; taken(name); suffix++ {
		name += strconv.Itoa(suffix)
	}

	return name
}
