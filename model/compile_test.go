package model_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestTypedFieldsCompileTimeSafety(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	mod := "module example.test/typed\n\ngo 1.27\n\nrequire go.laravel.com v0.0.0\nreplace go.laravel.com => " + strconv.Quote(root) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(mod), 0o644); err != nil {
		t.Fatal(err)
	}
	const source = `package typed
import (
	"time"
	"go.laravel.com/model"
)
type Post struct { ID int64 }
type User struct { ID int64 }
var p = struct {
	Votes model.NumericField[Post, int64]
	Title model.Field[Post, string]
	PublishedAt model.NullableField[Post, time.Time]
	CreatedAt model.DateTimeField[Post]
}{
	Votes: model.NewNumericField[Post, int64]("votes"),
	Title: model.NewField[Post, string]("title"),
	PublishedAt: model.NewNullableField[Post, time.Time]("published_at"),
	CreatedAt: model.NewDateTimeField[Post]("created_at"),
}
var email = model.NewField[User, string]("email")
func check() {
	%s
}
`
	for _, test := range []struct {
		name, expression, diagnostic string
	}{
		{"valid", `model.Query[Post]().WhereExpr(p.Votes.Ge(100), p.Title.Eq("Hello"), p.PublishedAt.IsNotNull(), p.CreatedAt.After(time.Now())).LatestBy(p.PublishedAt)`, ""},
		{"wrong_value", `p.Votes.Ge("100")`, "cannot use"},
		{"unknown_field", `p.PublishAt.IsNotNull()`, "p.PublishAt undefined"},
		{"unsupported_operation", `p.CreatedAt.Contains("Hello")`, "p.CreatedAt.Contains undefined"},
		{"wrong_predicate_owner", `model.Query[Post]().WhereExpr(email.Eq("test"))`, "cannot use"},
		{"wrong_order_owner", `model.Query[Post]().LatestBy(email)`, "cannot use"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(dir, "typed.go"), []byte(fmt.Sprintf(source, test.expression)), 0o644); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("go", "test", "-mod=mod", ".")
			cmd.Dir = dir
			output, err := cmd.CombinedOutput()
			if test.diagnostic == "" {
				if err != nil {
					t.Fatalf("valid query failed to compile: %v\n%s", err, output)
				}
				return
			}
			if err == nil || !strings.Contains(string(output), test.diagnostic) {
				t.Fatalf("expected compilation error containing %q, got %v:\n%s", test.diagnostic, err, output)
			}
		})
	}
}
