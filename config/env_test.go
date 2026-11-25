package config_test

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
