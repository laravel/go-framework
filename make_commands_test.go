package laravel

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.laravel.com/laraveltest"
)

func TestMakeMiddleware(t *testing.T) {
	t.Run("creates middleware file", func(t *testing.T) {
		dir := t.TempDir()
		app := laraveltest.App(t, laraveltest.BasePath(dir))
		c := laraveltest.Console()

		if err := app.makeMiddleware(c, "EnsureAdmin"); err != nil {
			t.Fatal(err)
		}

		file := filepath.Join(dir, "middleware", "ensure_admin.go")
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}

		want := []string{
			"package middleware",
			"type EnsureAdmin struct",
			"func (m EnsureAdmin) Handle",
		}
		for _, needle := range want {
			if !strings.Contains(string(source), needle) {
				t.Errorf("middleware source doesn't contain %q", needle)
			}
		}

		list := filepath.Join(dir, "middleware", "middleware.go")
		source, err = os.ReadFile(list)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(source), "EnsureAdmin{},") {
			t.Error("middleware.go doesn't add EnsureAdmin to All")
		}
	})

	t.Run("converts names", func(t *testing.T) {
		tests := []struct {
			name     string
			typeName string
			file     string
		}{
			{"log-requests", "LogRequests", "log_requests"},
			{"ensure_admin", "EnsureAdmin", "ensure_admin"},
			{"CheckPermissions", "CheckPermissions", "check_permissions"},
		}

		for _, tt := range tests {
			typeName, file, err := parseMiddlewareName(tt.name)
			if err != nil {
				t.Errorf("parseMiddlewareName(%q) error = %v", tt.name, err)
				continue
			}
			if typeName != tt.typeName {
				t.Errorf("parseMiddlewareName(%q) typeName = %q, want %q", tt.name, typeName, tt.typeName)
			}
			if file != tt.file {
				t.Errorf("parseMiddlewareName(%q) file = %q, want %q", tt.name, file, tt.file)
			}
		}
	})

	t.Run("rejects invalid names", func(t *testing.T) {
		dir := t.TempDir()
		app := laraveltest.App(t, laraveltest.BasePath(dir))
		c := laraveltest.Console()

		if err := app.makeMiddleware(c, "Invalid Name"); err == nil {
			t.Error("makeMiddleware with space: got nil, want error")
		}

		if err := app.makeMiddleware(c, "123Invalid"); err == nil {
			t.Error("makeMiddleware starting with number: got nil, want error")
		}
	})

	t.Run("refuses to overwrite", func(t *testing.T) {
		dir := t.TempDir()
		app := laraveltest.App(t, laraveltest.BasePath(dir))
		c := laraveltest.Console()

		if err := app.makeMiddleware(c, "LogRequests"); err != nil {
			t.Fatal(err)
		}
		if err := app.makeMiddleware(c, "LogRequests"); err == nil {
			t.Error("makeMiddleware existing file: got nil, want error")
		}
	})
}

func TestMakePolicy(t *testing.T) {
	t.Run("creates policy file", func(t *testing.T) {
		dir := t.TempDir()
		app := laraveltest.App(t, laraveltest.BasePath(dir))
		c := laraveltest.Console()

		if err := app.makePolicy(c, "PostPolicy"); err != nil {
			t.Fatal(err)
		}

		file := filepath.Join(dir, "policies", "post_policy.go")
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}

		want := []string{
			"package policies",
			"type PostPolicy struct",
			"func (p PostPolicy) View",
			"func (p PostPolicy) Create",
		}
		for _, needle := range want {
			if !strings.Contains(string(source), needle) {
				t.Errorf("policy source doesn't contain %q", needle)
			}
		}

		list := filepath.Join(dir, "policies", "policies.go")
		source, err = os.ReadFile(list)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(source), "PostPolicy{},") {
			t.Error("policies.go doesn't add PostPolicy to All")
		}
	})
}

func TestMakeNotification(t *testing.T) {
	t.Run("creates notification file", func(t *testing.T) {
		dir := t.TempDir()
		app := laraveltest.App(t, laraveltest.BasePath(dir))
		c := laraveltest.Console()

		if err := app.makeNotification(c, "InvoicePaid"); err != nil {
			t.Fatal(err)
		}

		file := filepath.Join(dir, "notifications", "invoice_paid.go")
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}

		want := []string{
			"package notifications",
			"type InvoicePaid struct",
			"func (n InvoicePaid) Messages",
		}
		for _, needle := range want {
			if !strings.Contains(string(source), needle) {
				t.Errorf("notification source doesn't contain %q", needle)
			}
		}

		list := filepath.Join(dir, "notifications", "notifications.go")
		source, err = os.ReadFile(list)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(source), "InvoicePaid{},") {
			t.Error("notifications.go doesn't add InvoicePaid to All")
		}
	})
}

func TestMakeRule(t *testing.T) {
	t.Run("creates rule file", func(t *testing.T) {
		dir := t.TempDir()
		app := laraveltest.App(t, laraveltest.BasePath(dir))
		c := laraveltest.Console()

		if err := app.makeRule(c, "Uppercase"); err != nil {
			t.Fatal(err)
		}

		file := filepath.Join(dir, "rules", "uppercase.go")
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}

		want := []string{
			"package rules",
			"type Uppercase struct",
			"func (r Uppercase) Validate",
		}
		for _, needle := range want {
			if !strings.Contains(string(source), needle) {
				t.Errorf("rule source doesn't contain %q", needle)
			}
		}

		list := filepath.Join(dir, "rules", "rules.go")
		source, err = os.ReadFile(list)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(source), "Uppercase{},") {
			t.Error("rules.go doesn't add Uppercase to All")
		}
	})
}
