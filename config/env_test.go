package config_test

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.laravel.com/config"
)

func TestRootIsTheDirectoryOfTheNearestGoMod(t *testing.T) {
	app := t.TempDir()
	if err := os.WriteFile(filepath.Join(app, "go.mod"), []byte("module app\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	handlers := filepath.Join(app, "handlers", "billing")
	if err := os.MkdirAll(handlers, 0o700); err != nil {
		t.Fatal(err)
	}

	t.Chdir(handlers)
	if got := config.Root(); got != app {
		t.Errorf("Root() in a subdirectory = %q, want %q", got, app)
	}

	server := t.TempDir()
	t.Chdir(server)
	if got := config.Root(); got != server {
		t.Errorf("Root() without a go.mod = %q, want the working directory %q", got, server)
	}
}

func TestEnvFallbacksAreOptional(t *testing.T) {
	env := config.NewEnv(map[string]string{"NAME": "Taylor", "COUNT": "7", "DEBUG": "yes", "EMPTY": "", "BAD": "oops"})
	if env.String("NAME") != "Taylor" || env.Int("COUNT") != 7 || !env.Bool("DEBUG") {
		t.Error("reading a variable without a fallback lost its value")
	}
	for _, name := range []string{"EMPTY", "MISSING"} {
		if env.String(name) != "" || env.Int(name) != 0 || env.Bool(name) {
			t.Errorf("%s should use the type's zero value", name)
		}
		if env.String(name, "app") != "app" || env.Int(name, 5) != 5 || !env.Bool(name, true) {
			t.Errorf("%s should use the supplied fallback", name)
		}
	}
	if err := env.Err(); err != nil {
		t.Fatal(err)
	}
	if env.Int("BAD") != 0 || env.Err() == nil {
		t.Error("an invalid integer should return zero and record an error")
	}
}

func TestEnvRequireRecordsMissingVariables(t *testing.T) {
	env := config.NewEnv(map[string]string{"STRIPE_KEY": "sk_test_123", "EMPTY": ""})

	if got := env.Require("STRIPE_KEY"); got != "sk_test_123" {
		t.Errorf("Require(STRIPE_KEY) = %q, want sk_test_123", got)
	}
	if got := env.Require("MISSING"); got != "" {
		t.Errorf("Require(MISSING) = %q, want empty", got)
	}
	if got := env.Require("EMPTY"); got != "" {
		t.Errorf("Require(EMPTY) = %q, want empty", got)
	}
	err := env.Err()
	if err == nil {
		t.Fatal("Err() = nil, want missing variable errors")
	}
	for _, want := range []string{"config: MISSING is required", "config: EMPTY is required"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Err() = %v, want %q", err, want)
		}
	}
}

func TestLogLevelParsesPackageOverrides(t *testing.T) {
	env := config.NewEnv(map[string]string{"LOG_LEVEL": "warning,sms=debug,app/orders=info"})
	cfg := config.FromEnv(env)
	if err := env.Err(); err != nil {
		t.Fatalf("FromEnv returned unexpected error: %v", err)
	}
	if cfg.Log.Level != slog.LevelWarn {
		t.Errorf("Level = %v, want warn", cfg.Log.Level)
	}
	if cfg.Log.Levels["sms"] != slog.LevelDebug || cfg.Log.Levels["app/orders"] != slog.LevelInfo {
		t.Errorf("Levels = %v, want sms=debug and app/orders=info", cfg.Log.Levels)
	}

	onlyPkg := config.NewEnv(map[string]string{"LOG_LEVEL": "sms=debug"})
	cfgOnly := config.FromEnv(onlyPkg)
	if err := onlyPkg.Err(); err != nil {
		t.Fatalf("FromEnv returned unexpected error: %v", err)
	}
	if cfgOnly.Log.Level != slog.LevelInfo || cfgOnly.Log.Levels["sms"] != slog.LevelDebug {
		t.Errorf("Level = %v, Levels = %v", cfgOnly.Log.Level, cfgOnly.Log.Levels)
	}
}

func TestReadTestingEnvPrefersEnvTestingOverDotenv(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("FROM_DOTENV=yes\nSHARED=dotenv\nPROCESS_WINS=dotenv\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PROCESS_WINS", "shell")

	fromDotenv := config.ReadTestingEnv(dir)
	if err := fromDotenv.Err(); err != nil {
		t.Fatalf("ReadTestingEnv(.env) returned %v", err)
	}
	if got := fromDotenv.String("FROM_DOTENV", ""); got != "yes" {
		t.Errorf("FROM_DOTENV = %q, want yes", got)
	}
	if got := fromDotenv.String("SHARED", ""); got != "dotenv" {
		t.Errorf("SHARED = %q, want dotenv", got)
	}
	if got := fromDotenv.String("PROCESS_WINS", ""); got != "shell" {
		t.Errorf("PROCESS_WINS = %q, want shell", got)
	}

	if err := os.WriteFile(filepath.Join(dir, ".env.testing"), []byte("SHARED=testing\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fromTesting := config.ReadTestingEnv(dir)
	if err := fromTesting.Err(); err != nil {
		t.Fatalf("ReadTestingEnv(.env.testing) returned %v", err)
	}
	if got := fromTesting.String("SHARED", ""); got != "testing" {
		t.Errorf("SHARED = %q, want testing", got)
	}
	if _, ok := fromTesting.Lookup("FROM_DOTENV"); ok {
		t.Error("FROM_DOTENV was loaded from .env even though .env.testing exists")
	}

	if err := os.WriteFile(filepath.Join(dir, ".env.testing"), []byte("BROKEN=\"unterminated\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	broken := config.ReadTestingEnv(dir)
	if err := broken.Err(); err == nil || !strings.Contains(err.Error(), ".env.testing") {
		t.Errorf("Err() = %v, want an error naming .env.testing", err)
	}
	if _, ok := broken.Lookup("FROM_DOTENV"); ok {
		t.Error("malformed .env.testing fell back to .env")
	}
}

func TestEnvWithOverlaysWithoutMutatingOriginal(t *testing.T) {
	base := config.NewEnv(map[string]string{"APP_NAME": "Acme", "STRIPE_KEY": "sk_test"})
	overlaid := base.With(map[string]string{"APP_NAME": "Bookings", "STRIPE_KEY": ""})

	if got := base.String("APP_NAME", ""); got != "Acme" {
		t.Errorf("base APP_NAME = %q, want Acme", got)
	}
	if got := base.String("STRIPE_KEY", ""); got != "sk_test" {
		t.Errorf("base STRIPE_KEY = %q, want sk_test", got)
	}
	if got := overlaid.String("APP_NAME", ""); got != "Bookings" {
		t.Errorf("overlaid APP_NAME = %q, want Bookings", got)
	}
	if _, ok := overlaid.Lookup("STRIPE_KEY"); ok {
		t.Error("overlaid STRIPE_KEY should be cleared")
	}
}

func TestEnvValueParsesAndRecordsErrors(t *testing.T) {
	env := config.NewEnv(map[string]string{
		"TIMEOUT": "30s",
		"BROKEN":  "not-a-duration",
	})

	if got := env.Value("TIMEOUT", 5*time.Second, time.ParseDuration); got != 30*time.Second {
		t.Errorf("TIMEOUT = %v, want 30s", got)
	}
	if got := env.Value("MISSING", 5*time.Second, time.ParseDuration); got != 5*time.Second {
		t.Errorf("MISSING = %v, want 5s", got)
	}
	if err := env.Err(); err != nil {
		t.Fatalf("unexpected error before bad key: %v", err)
	}

	if got := env.Value("BROKEN", 5*time.Second, time.ParseDuration); got != 5*time.Second {
		t.Errorf("BROKEN = %v, want fallback 5s", got)
	}
	if err := env.Err(); err == nil || !strings.Contains(err.Error(), "BROKEN") {
		t.Errorf("Err() = %v, want error naming BROKEN", err)
	}
}
