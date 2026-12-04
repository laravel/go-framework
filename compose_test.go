package laravel

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"go.laravel.com/config"
	"go.laravel.com/console"
)

// fakeDocker puts a docker command first on PATH that writes its directory
// and arguments to the file it returns, then exits with status.
func fakeDocker(t *testing.T, status string) (calls string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake docker command is a shell script")
	}

	bin := t.TempDir()
	calls = filepath.Join(bin, "calls")
	script := "#!/bin/sh\necho \"$PWD $*\" >> " + calls + "\nexit " + status + "\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)

	return calls
}

func dockerCalls(t *testing.T, calls string) string {
	t.Helper()

	written, err := os.ReadFile(calls)
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}

	return strings.TrimSpace(string(written))
}

func composingApp(t *testing.T, env config.Environment, change func(compose *config.Compose)) (*App, string) {
	t.Helper()

	dir := t.TempDir()
	t.Chdir(dir)
	app := migratingApp(t, dir, "sqlite:"+filepath.Join(dir, "database.sqlite"), env, commandMigrations)
	app.Config().Docker.Compose = config.Compose{Enabled: true, Migrate: true}
	if change != nil {
		change(&app.Config().Docker.Compose)
	}

	return app, dir
}

func TestServeStartsTheComposeServicesAndMigrates(t *testing.T) {
	calls := fakeDocker(t, "0")
	app, _ := composingApp(t, config.Local, nil)

	var out bytes.Buffer
	if err := app.startCompose(t.Context(), console.New(nil, &out, &out)); err != nil {
		t.Fatal(err)
	}

	if got, want := dockerCalls(t, calls), app.root+" compose up --detach --wait"; got != want {
		t.Errorf("docker ran with %q, want %q", got, want)
	}
	if !strings.Contains(out.String(), "2 migrations ran.") {
		t.Errorf("the migrations didn't run:\n%s", out.String())
	}
}

func TestServeStartsTheComposeFileThatIsConfigured(t *testing.T) {
	calls := fakeDocker(t, "0")
	app, _ := composingApp(t, config.Local, func(compose *config.Compose) {
		compose.File = "docker/compose.dev.yaml"
		compose.Migrate = false
	})

	var out bytes.Buffer
	if err := app.startCompose(t.Context(), console.New(nil, &out, &out)); err != nil {
		t.Fatal(err)
	}

	if got := dockerCalls(t, calls); !strings.HasSuffix(got, " compose --file docker/compose.dev.yaml up --detach --wait") {
		t.Errorf("docker ran with %q, want the configured file", got)
	}
	if strings.Contains(out.String(), "migrations ran") {
		t.Errorf("the migrations ran with DOCKER_COMPOSE_MIGRATE off:\n%s", out.String())
	}
}

func TestServeLeavesComposeAloneUnlessItIsEnabledOutsideProduction(t *testing.T) {
	for name, test := range map[string]struct {
		env     config.Environment
		enabled bool
		output  string
	}{
		"disabled":   {env: config.Local},
		"testing":    {env: config.Testing, enabled: true},
		"production": {env: config.Production, enabled: true, output: "DOCKER_COMPOSE_ENABLED is ignored in production."},
	} {
		t.Run(name, func(t *testing.T) {
			calls := fakeDocker(t, "0")
			app, _ := composingApp(t, test.env, func(compose *config.Compose) { compose.Enabled = test.enabled })

			var out bytes.Buffer
			if err := app.startCompose(t.Context(), console.New(nil, &out, &out)); err != nil {
				t.Fatal(err)
			}

			if got := dockerCalls(t, calls); got != "" {
				t.Errorf("docker ran with %q", got)
			}
			if !strings.Contains(out.String(), test.output) || test.output == "" && out.Len() > 0 {
				t.Errorf("startCompose wrote %q, want %q", out.String(), test.output)
			}
		})
	}
}

func TestServeStopsWhenComposeFails(t *testing.T) {
	fakeDocker(t, "1")
	app, _ := composingApp(t, config.Local, nil)

	var out bytes.Buffer
	err := app.startCompose(t.Context(), console.New(nil, &out, &out))

	if err == nil || !strings.Contains(err.Error(), "`docker compose up` failed") {
		t.Errorf("startCompose returned %v, want docker's failure", err)
	}
	if strings.Contains(out.String(), "migrations ran") {
		t.Errorf("the migrations ran after docker failed:\n%s", out.String())
	}
}

func TestServeExplainsThatComposeNeedsDocker(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	app, _ := composingApp(t, config.Local, nil)

	err := app.startCompose(t.Context(), console.New(nil, &bytes.Buffer{}, &bytes.Buffer{}))

	if err == nil || !strings.Contains(err.Error(), "needs `docker`, which isn't installed") {
		t.Errorf("startCompose returned %v, want the missing docker explained", err)
	}
}
