// Package str transforms, inspects, and generates strings for display,
// identifiers, and formatting.
//
// Common transformations include URL slugs, headings, case conversions,
// truncation, pluralization, slicing, and masking with [Slug], [Headline],
// [Limit], [Plural], [AfterLast], and [Mask]:
//
//	str.Slug("My First Post")              // "my-first-post"
//	str.Headline("first_name")             // "First Name"
//	str.Limit("The quick brown fox", 9)    // "The quick..."
//	str.Plural("comment", len(comments))   // "comment" or "comments"
//	str.AfterLast("app/Http/Kernel", "/")  // "Kernel"
//	str.Mask("taylor@example.com", '*', 3) // "tay***************"
//
// For tokens, passwords, and unique identifiers, use [Random], [Password],
// [UUID], [UUID7], and [ULID].
//
// For case folding and prefix or suffix removal, use the standard library's
// [strings.ToUpper], [strings.ToLower], [strings.TrimPrefix], and
// [strings.TrimSuffix]. All lengths, positions, and widths in this package
// count Unicode characters (runes), not UTF-8 bytes.
package str

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Title capitalizes the first letter of each word in s. For example,
// Title("a nice title") returns "A Nice Title".
func Title(s string) string {
	runes := []rune(s)
	for i, r := range runes {
		if i == 0 || !isWordRune(runes[i-1]) && runes[i-1] != '\'' && runes[i-1] != '’' {
			runes[i] = unicode.ToTitle(r)
		}
	}

	return string(runes)
}

// UpperFirst converts the first character of s to uppercase. For example,
// UpperFirst("taylor otwell") returns "Taylor otwell".
func UpperFirst(s string) string {
	return mapFirst(s, unicode.ToTitle)
}

// mapFirst returns s with its first character changed by change.
func mapFirst(s string, change func(rune) rune) string {
	r, size := utf8.DecodeRuneInString(s)
	if size == 0 {
		return s
	}

	return string(change(r)) + s[size:]
}

// Headline converts a string in any casing style into space-separated title
// words suitable for a heading. For example, both "EmailNotificationSent" and
// "email_notification_sent" become "Email Notification Sent".
func Headline(s string) string {
	words := split(s)
	for i, word := range words {
		words[i] = UpperFirst(strings.ToLower(word))
	}

	return strings.Join(words, " ")
}

// Snake converts s to snake_case. For example, Snake("BlogPost") returns
// "blog_post".
func Snake(s string) string {
	return joinLower(split(s), "_")
}

// Kebab converts s to kebab-case. For example, Kebab("BlogPost") returns
// "blog-post".
func Kebab(s string) string {
	return joinLower(split(s), "-")
}

// Studly converts s to StudlyCase (PascalCase). For example,
// Studly("blog_post") returns "BlogPost".
func Studly(s string) string {
	var b strings.Builder
	for _, word := range split(s) {
		b.WriteString(UpperFirst(strings.ToLower(word)))
	}

	return b.String()
}

// Camel converts s to camelCase. For example, Camel("blog_post") returns
// "blogPost".
func Camel(s string) string {
	return LowerFirst(Studly(s))
}

// LowerFirst converts the first character of s to lowercase. For example,
// LowerFirst("Taylor") returns "taylor".
func LowerFirst(s string) string {
	return mapFirst(s, unicode.ToLower)
}

// SplitUpper splits s before each uppercase letter. For example,
// SplitUpper("laravelFramework") returns ["laravel", "Framework"], and
// SplitUpper("LaravelAPI") returns ["Laravel", "A", "P", "I"].
func SplitUpper(s string) []string {
	var pieces []string
	start := 0
	for i, r := range s {
		if unicode.IsUpper(r) && i > start {
			pieces = append(pieces, s[start:i])
			start = i
		}
	}
	if start < len(s) {
		pieces = append(pieces, s[start:])
	}

	return pieces
}

// Slug converts s into a lowercase, hyphen-separated URL slug. For example,
// Slug("Hello World!") returns "hello-world". Accented Unicode letters are
// preserved, so "Café" becomes "café". For an ASCII-only slug, pass s through
// [ASCII] first. To use a custom separator, call [SlugWith].
func Slug(s string) string {
	return SlugWith(s, "-")
}

// SlugWith converts s into a lowercase URL slug whose words are joined by
// separator. For example, SlugWith("Hello World", "_") returns "hello_world".
func SlugWith(s, separator string) string {
	var words []string
	for word := range strings.FieldsFuncSeq(s, func(r rune) bool { return !isWordRune(r) }) {
		words = append(words, strings.ToLower(word))
	}

	return strings.Join(words, separator)
}

// Limit truncates s to at most n characters and appends "..." when characters
// are removed. For example, Limit("The quick brown fox", 9) returns
// "The quick...". To use a custom suffix, call [LimitWith].
func Limit(s string, n int) string {
	return LimitWith(s, n, "...")
}

// Words truncates s to at most n whitespace-separated words and appends "..."
// when words are removed. For example,
// Words("Perfectly balanced, as all things should be.", 3) returns
// "Perfectly balanced, as...". To use a custom suffix, call [WordsWith].
func Words(s string, n int) string {
	return WordsWith(s, n, "...")
}

// Squish trims leading and trailing whitespace from s and collapses every
// interior run of whitespace into a single space. For example,
// Squish("  laravel    framework  ") returns "laravel framework".
func Squish(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// Plural returns the English plural form of word, such as "categories" for
// "category" or "children" for "child". When an optional count is provided,
// Plural returns word unchanged if count is 1 or -1 and its plural otherwise:
//
//	fmt.Sprintf("%d %s", len(comments), str.Plural("comment", len(comments)))
//
// For compound identifiers, only the final word is inflected, so "BlogPost"
// becomes "BlogPosts".
func Plural(word string, count ...int) string {
	if len(count) > 0 && (count[0] == 1 || count[0] == -1) {
		return word
	}

	return inflect(word, pluralOf)
}

// Singular returns the English singular form of word. For example,
// Singular("people") returns "person", and Singular("blog_posts") returns
// "blog_post".
func Singular(word string) string {
	return inflect(word, singularOf)
}

// inflect changes the last word of a name, and keeps its case.
func inflect(name string, change func(word string) string) string {
	words := split(name)
	if len(words) == 0 {
		return name
	}
	last := words[len(words)-1]
	i := strings.LastIndex(name, last)
	changed := change(strings.ToLower(last))

	return name[:i] + matchCase(changed, last) + name[i+len(last):]
}

var irregular = [][2]string{
	{"person", "people"}, {"child", "children"}, {"man", "men"}, {"woman", "women"},
	{"mouse", "mice"}, {"foot", "feet"}, {"tooth", "teeth"}, {"goose", "geese"},
	{"status", "statuses"}, {"alias", "aliases"}, {"bus", "buses"},
}

var uncountable = []string{"data", "equipment", "fish", "information", "media", "metadata", "news", "series", "sheep", "species", "staff"}

func pluralOf(word string) string {
	if slices.Contains(uncountable, word) {
		return word
	}
	for _, pair := range irregular {
		if word == pair[0] || len(pair[0]) > 3 && strings.HasSuffix(word, pair[0]) {
			return strings.TrimSuffix(word, pair[0]) + pair[1]
		}
	}

	switch {
	case strings.HasSuffix(word, "sis"):
		return strings.TrimSuffix(word, "is") + "es"
	case strings.HasSuffix(word, "y") && len(word) > 1 && !strings.ContainsRune("aeiou", rune(word[len(word)-2])):
		return strings.TrimSuffix(word, "y") + "ies"
	case strings.HasSuffix(word, "s"), strings.HasSuffix(word, "x"), strings.HasSuffix(word, "z"),
		strings.HasSuffix(word, "ch"), strings.HasSuffix(word, "sh"):
		return word + "es"
	}

	return word + "s"
}

func singularOf(word string) string {
	if slices.Contains(uncountable, word) {
		return word
	}
	for _, pair := range irregular {
		if word == pair[1] || len(pair[1]) > 3 && strings.HasSuffix(word, pair[1]) {
			return strings.TrimSuffix(word, pair[1]) + pair[0]
		}
	}
	for _, rule := range [][2]string{
		{"ies", "y"}, {"yses", "ysis"}, {"sses", "ss"}, {"ches", "ch"}, {"shes", "sh"}, {"xes", "x"}, {"ss", "ss"}, {"us", "us"}, {"is", "is"}, {"s", ""},
	} {
		if stem, ok := strings.CutSuffix(word, rule[0]); ok && stem != "" {
			return stem + rule[1]
		}
	}

	return word
}

// matchCase gives word the case of like: all capitals, a capital first, or
// lower case.
func matchCase(word, like string) string {
	switch {
	case like == strings.ToUpper(like) && len(like) > 1:
		return strings.ToUpper(word)
	case unicode.IsUpper([]rune(like)[0]):
		return UpperFirst(word)
	}

	return word
}

// split breaks a name into its words, at spaces, underscores, dashes, and
// where a capital starts a word: "BlogPost", "blog_post", and "blog post"
// are all "blog" and "post". Capitals in a row stay together, so "UserID"
// is "User" and "ID".
func split(s string) []string {
	var words []string
	var word []rune
	runes := []rune(s)
	for i, r := range runes {
		if !isWordRune(r) {
			words, word = flush(words, word), nil
			continue
		}
		startsWord := unicode.IsUpper(r) && i > 0 && len(word) > 0 &&
			(unicode.IsLower(runes[i-1]) || unicode.IsDigit(runes[i-1]) || i+1 < len(runes) && unicode.IsLower(runes[i+1]))
		if startsWord {
			words, word = flush(words, word), nil
		}
		word = append(word, r)
	}

	return flush(words, word)
}

func flush(words []string, word []rune) []string {
	if len(word) == 0 {
		return words
	}

	return append(words, string(word))
}

func joinLower(words []string, separator string) string {
	for i, word := range words {
		words[i] = strings.ToLower(word)
	}

	return strings.Join(words, separator)
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r)
}
