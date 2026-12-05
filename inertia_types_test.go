package laravel

import (
	"os"
	"testing"

	"go.laravel.com/config"
	"go.laravel.com/crypt"
	"go.laravel.com/inertia"
)

func TestInertiaTypesCommand(t *testing.T) {
	app := inertiaApp(t, Options{
		InertiaPages: []inertia.Page{appPage{}},
		Packages:     []Package{inertiaPagePackage{}},
	})
	out := "custom/pages.d.ts"
	stdout, stderr, err := runCommand(t, app, "inertia:types", "--output="+out)
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := os.ReadFile(out)
	want := inertia.TypeScript(pkgPage{}, appPage{})
	if readErr != nil || string(body) != want {
		t.Fatalf("file %q (err %v):\n%s\nwant:\n%s", out, readErr, body, want)
	}
	if stdout != "" || stderr != "Wrote 2 Inertia page types to `custom/pages.d.ts`.\n" {
		t.Fatalf("stdout %q stderr %q", stdout, stderr)
	}

	t.Run("no pages", func(t *testing.T) {
		app := inertiaApp(t, Options{})
		stdout, stderr, err := runCommand(t, app, "inertia:types")
		if err != nil {
			t.Fatal(err)
		}
		path := "resources/js/types/pages.d.ts"
		body, readErr := os.ReadFile(path)
		if readErr != nil || string(body) != inertia.TypeScript() {
			t.Fatalf("file %q (err %v):\n%s", path, readErr, body)
		}
		wantErr := "Wrote 0 Inertia page types to `resources/js/types/pages.d.ts`.\n" +
			"No Inertia pages are registered. Register them with `Options.InertiaPages`.\n"
		if stdout != "" || stderr != wantErr {
			t.Fatalf("stdout %q stderr %q", stdout, stderr)
		}
	})
}

func inertiaApp(t *testing.T, opts Options) *App {
	t.Helper()

	t.Chdir(t.TempDir())
	cfg := config.Default()
	cfg.App.Env = config.Testing
	cfg.App.Key = crypt.GenerateKey(cfg.App.Cipher)
	opts.Config = cfg
	app, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}

	return app
}

type inertiaPagePackage struct{}

func (inertiaPagePackage) Register(app *Registrar) error {
	app.InertiaPages(pkgPage{})

	return nil
}

type pkgPage struct {
	Name string `json:"name"`
}

func (pkgPage) Component() string { return "Pkg/Show" }

type appPage struct {
	ID int `json:"id"`
}

func (appPage) Component() string { return "App/Show" }
