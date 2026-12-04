package laravel

import (
	"context"
	"errors"
	"fmt"
	"go/format"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"go.laravel.com/console"
	"go.laravel.com/str"
)

// rulesDir is where make:rule writes validation rules, relative to the
// application's base path.
const rulesDir = "rules"

type makeRuleCommand struct{ app *App }

func (*makeRuleCommand) Name() string        { return "make:rule" }
func (*makeRuleCommand) Description() string { return "Create a validation rule" }

func (*makeRuleCommand) Arguments() []Argument {
	return []Argument{{
		Name:        "NAME",
		Description: "The rule's type, such as Uppercase or ValidCoupon",
		Required:    true,
	}}
}

func (m *makeRuleCommand) Run(_ context.Context, c *console.Console) error {
	return m.app.makeRule(c, c.Args[0])
}

// makeRule writes a validation rule to the rules directory and adds it to the
// All list in rules/rules.go.
func (a *App) makeRule(c *console.Console, name string) error {
	typeName, file, err := parseRuleName(name)
	if err != nil {
		return err
	}

	dir := filepath.Join(a.Config().App.BasePath, rulesDir)
	display := func(file string) string { return filepath.ToSlash(filepath.Join(rulesDir, file)) }

	list, err := addToAll(filepath.Join(dir, "rules.go"), display("rules.go"), typeName+"{},", rulesFile)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	err = createFile(filepath.Join(dir, file+".go"), ruleStub(list.pkg, typeName))
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("a validation rule already exists in `%s`", display(file+".go"))
	}
	if err != nil {
		return err
	}
	if err := os.WriteFile(list.path, list.contents, 0o644); err != nil {
		return err
	}

	c.Success("Validation rule created at `" + display(file+".go") + "`.")
	if list.created {
		c.Info("Use custom rules with `rule.Field(&f.Field, rules.YourRule())` in validation.")
	}

	return nil
}

// parseRuleName reads make:rule's NAME as the rule's type name and its file
// name without .go.
func parseRuleName(name string) (typeName, file string, err error) {
	typeName = strings.TrimSpace(name)
	typeName = str.UpperFirst(typeName)
	if strings.ContainsAny(typeName, "-_ ") {
		typeName = str.Studly(typeName)
	}
	if !regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`).MatchString(typeName) || token.IsKeyword(typeName) {
		return "", "", fmt.Errorf("rule name `%s` needs to start with a letter and have only letters, digits, dashes, and underscores", name)
	}
	file = str.Snake(typeName)
	if strings.HasSuffix(file, "_test") {
		return "", "", fmt.Errorf("rule name `%s` can't end in `test`, since Go builds a file whose name ends in `_test.go` only for tests", name)
	}

	return typeName, file, nil
}

// rulesFile is a new rules.go, with %s for its first entry.
const rulesFile = `// Package rules holds the application's custom validation rules.
package rules

import "go.laravel.com/validation"

// All are the application's custom validation rules.
var All = []validation.Rule{
	%s
}
`

// ruleStub returns a new validation rule's source.
func ruleStub(pkg, typeName string) []byte {
	source := fmt.Sprintf(`package %s

import (
	"context"

	"go.laravel.com/validation"
)

// %[2]s is a custom validation rule.
type %[2]s struct {
	// Add configuration fields here if needed
}

// Validate checks if the field value passes the validation rule.
func (r %[2]s) Validate(ctx context.Context, f validation.Field) error {
	// Get the field value
	value := f.Value()

	// Add your validation logic here
	// Return nil if validation passes
	// Return a *validation.Failure if validation fails

	_ = value // Remove this line after implementing your validation logic

	return nil
}
`, pkg, typeName)

	formatted, err := format.Source([]byte(source))
	if err != nil {
		panic("laravel: the rule stub doesn't parse: " + err.Error())
	}

	return formatted
}
