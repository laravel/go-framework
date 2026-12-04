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

// policiesDir is where make:policy writes policies, relative to the
// application's base path.
const policiesDir = "policies"

type makePolicyCommand struct{ app *App }

func (*makePolicyCommand) Name() string        { return "make:policy" }
func (*makePolicyCommand) Description() string { return "Create an authorization policy" }

func (*makePolicyCommand) Arguments() []Argument {
	return []Argument{{
		Name:        "NAME",
		Description: "The policy's type, such as PostPolicy or CommentPolicy",
		Required:    true,
	}}
}

func (m *makePolicyCommand) Run(_ context.Context, c *console.Console) error {
	return m.app.makePolicy(c, c.Args[0])
}

// makePolicy writes a policy to the policies directory and adds it to the
// All list in policies/policies.go.
func (a *App) makePolicy(c *console.Console, name string) error {
	typeName, file, err := parsePolicyName(name)
	if err != nil {
		return err
	}

	dir := filepath.Join(a.Config().App.BasePath, policiesDir)
	display := func(file string) string { return filepath.ToSlash(filepath.Join(policiesDir, file)) }

	list, err := addToAll(filepath.Join(dir, "policies.go"), display("policies.go"), typeName+"{},", policiesFile)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	err = createFile(filepath.Join(dir, file+".go"), policyStub(list.pkg, typeName))
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("a policy already exists in `%s`", display(file+".go"))
	}
	if err != nil {
		return err
	}
	if err := os.WriteFile(list.path, list.contents, 0o644); err != nil {
		return err
	}

	c.Success("Policy created at `" + display(file+".go") + "`.")
	if list.created {
		c.Info("Use policies with `auth.Can` and `auth.Authorize` to control access to resources.")
	}

	return nil
}

// parsePolicyName reads make:policy's NAME as the policy's type name and its
// file name without .go.
func parsePolicyName(name string) (typeName, file string, err error) {
	typeName = strings.TrimSpace(name)
	typeName = str.UpperFirst(typeName)
	if strings.ContainsAny(typeName, "-_ ") {
		typeName = str.Studly(typeName)
	}
	if !regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`).MatchString(typeName) || token.IsKeyword(typeName) {
		return "", "", fmt.Errorf("policy name `%s` needs to start with a letter and have only letters, digits, dashes, and underscores", name)
	}
	file = str.Snake(typeName)
	if strings.HasSuffix(file, "_test") {
		return "", "", fmt.Errorf("policy name `%s` can't end in `test`, since Go builds a file whose name ends in `_test.go` only for tests", name)
	}

	return typeName, file, nil
}

// policiesFile is a new policies.go, with %s for its first entry.
const policiesFile = `// Package policies holds the application's authorization policies.
package policies

// All are the application's authorization policies.
var All = []any{
	%s
}
`

// policyStub returns a new policy's source.
func policyStub(pkg, typeName string) []byte {
	source := fmt.Sprintf(`package %s

import "go.laravel.com/auth"

// %[2]s defines authorization rules for a resource.
type %[2]s struct {
	// Add fields for the resource being authorized, e.g., post *models.Post
}

// ViewAny determines whether the user can view any models.
func (p %[2]s) ViewAny(user any) error {
	// Return nil to allow, auth.Deny() to forbid
	return nil
}

// View determines whether the user can view the model.
func (p %[2]s) View(user any) error {
	return nil
}

// Create determines whether the user can create models.
func (p %[2]s) Create(user any) error {
	return nil
}

// Update determines whether the user can update the model.
func (p %[2]s) Update(user any) error {
	return nil
}

// Delete determines whether the user can delete the model.
func (p %[2]s) Delete(user any) error {
	return nil
}
`, pkg, typeName)

	formatted, err := format.Source([]byte(source))
	if err != nil {
		panic("laravel: the policy stub doesn't parse: " + err.Error())
	}

	return formatted
}
