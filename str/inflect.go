package str

import (
	_ "embed"
	"regexp"
	"strings"
	"sync"
)

// Rules and fixtures adapted from Doctrine Inflector 2.1.1 (see LICENSE-Doctrine).
var (
	//go:embed words.txt
	englishWords string
	//go:embed plural.txt
	pluralRules string
	//go:embed singular.txt
	singularRules string

	plurals   = sync.OnceValue(func() inflections { return newInflections(pluralRules, true) })
	singulars = sync.OnceValue(func() inflections { return newInflections(singularRules, false) })
)

type inflections struct {
	plural   bool
	words    map[string]string
	suffixes []suffix
}

type suffix struct {
	pattern     *regexp.Regexp
	replacement string
}

func newInflections(patterns string, plural bool) inflections {
	rules := inflections{plural: plural, words: make(map[string]string)}
	for line := range strings.Lines(englishWords) {
		one, many, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if !ok {
			many = one
		}
		target := one
		if plural {
			target = many
		}
		rules.words[one] = target
		// The first singular wins for ambiguous plurals like axes.
		if _, exists := rules.words[many]; !exists {
			rules.words[many] = target
		}
	}
	for line := range strings.Lines(patterns) {
		pattern, replacement, _ := strings.Cut(strings.TrimSpace(line), " ")
		rules.suffixes = append(rules.suffixes, suffix{regexp.MustCompile(pattern), replacement})
	}
	return rules
}

func (rules inflections) change(word string) string {
	if target, ok := rules.words[word]; ok {
		return target
	}
	for _, rule := range rules.suffixes {
		if rule.pattern.MatchString(word) {
			return rule.pattern.ReplaceAllString(word, rule.replacement)
		}
	}
	return word
}
