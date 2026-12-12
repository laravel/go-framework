package vite_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.laravel.com/vite"
)

// build writes a manifest with one entry and the given modification time.
func build(t *testing.T, dir, file string, modified int64) {
	t.Helper()

	path := filepath.Join(dir, "build", ".vite", "manifest.json")
	write(t, path, `{"resources/js/app.tsx": {"file": "assets/`+file+`"}}`)
	if err := os.Chtimes(path, time.Unix(modified, 0), time.Unix(modified, 0)); err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, path, contents string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

func tags(t *testing.T, v *vite.Vite, entries ...string) string {
	t.Helper()

	if len(entries) == 0 {
		entries = []string{"resources/js/app.tsx"}
	}
	tags, err := v.Tags(context.Background(), entries...)
	if err != nil {
		t.Fatal(err)
	}

	return string(tags)
}

func TestAManifestIsReadAgainWhenItChanges(t *testing.T) {
	dir := t.TempDir()
	build(t, dir, "app-1.js", 1)
	v := vite.New(dir)
	first, _ := v.ManifestHash()

	build(t, dir, "app-2.js", 2)

	if got := tags(t, v); !strings.Contains(got, "assets/app-2.js") {
		t.Errorf("tags after a rebuild are %s", got)
	}
	if second, _ := v.ManifestHash(); second == first {
		t.Errorf("the hash stayed %s after a rebuild", first)
	}
}

func TestACachedManifestIsReadOnce(t *testing.T) {
	dir := t.TempDir()
	build(t, dir, "app-1.js", 1)
	v := vite.New(dir)
	v.Cache = true
	first, _ := v.ManifestHash()

	build(t, dir, "app-2.js", 2)

	if got := tags(t, v); !strings.Contains(got, "assets/app-1.js") {
		t.Errorf("tags after a rebuild are %s", got)
	}
	if second, _ := v.ManifestHash(); second != first {
		t.Errorf("the hash changed to %s", second)
	}
}

func TestTheManifestIsFoundWhereTheLaravelPluginWritesIt(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "build", "manifest.json"), `{"resources/js/app.tsx": {"file": "assets/app-plugin.js"}}`)
	v := vite.New(dir)

	if got := tags(t, v); !strings.Contains(got, "assets/app-plugin.js") {
		t.Errorf("tags are %s", got)
	}
}

func TestImportedStylesheetsComeBeforeTheEntrysOwn(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "build", ".vite", "manifest.json"), `{
		"resources/js/app.tsx": {"file": "assets/app.js", "css": ["assets/app.css"], "imports": ["_vendor.js"]},
		"_vendor.js": {"file": "assets/vendor.js", "css": ["assets/vendor.css"], "imports": ["_shared.js"]},
		"_shared.js": {"file": "assets/shared.js", "css": ["assets/shared.css"], "imports": ["_vendor.js"]}
	}`)

	want := strings.Join([]string{
		`<link rel="stylesheet" href="/build/assets/shared.css">`,
		`<link rel="stylesheet" href="/build/assets/vendor.css">`,
		`<link rel="stylesheet" href="/build/assets/app.css">`,
		`<link rel="modulepreload" href="/build/assets/vendor.js">`,
		`<link rel="modulepreload" href="/build/assets/shared.js">`,
		`<script type="module" src="/build/assets/app.js"></script>`,
	}, "\n")
	if got := tags(t, vite.New(dir)); got != want {
		t.Errorf("tags are\n%s\nwant\n%s", got, want)
	}
}

func TestTheBuildDirectory(t *testing.T) {
	dir := t.TempDir()
	build(t, dir, "app.js", 1)
	v := vite.New(dir)
	v.BuildDir = "/build/"

	if got := tags(t, v); got != `<script type="module" src="/build/assets/app.js"></script>` {
		t.Errorf("tags are %s", got)
	}

	root := t.TempDir()
	write(t, filepath.Join(root, ".vite", "manifest.json"), `{"resources/js/app.tsx": {"file": "assets/app.js"}}`)
	v = vite.New(root)
	v.BuildDir = ""
	if got := tags(t, v); got != `<script type="module" src="/assets/app.js"></script>` {
		t.Errorf("tags for a build in the public directory are %s", got)
	}
}

func TestTheDevelopmentServer(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "hot"), "http://localhost:5173/\n")
	v := vite.New(dir)

	want := strings.Join([]string{
		`<script type="module" src="http://localhost:5173/@vite/client"></script>`,
		`<link rel="stylesheet" href="http://localhost:5173/resources/css/app.css">`,
		`<script type="module" src="http://localhost:5173/resources/js/app.tsx"></script>`,
	}, "\n")
	if got := tags(t, v, "resources/css/app.css", "resources/js/app.tsx"); got != want {
		t.Errorf("tags are\n%s\nwant\n%s", got, want)
	}
	if refresh := string(v.ReactRefresh(context.Background())); !strings.Contains(refresh, "import RefreshRuntime from 'http://localhost:5173/@react-refresh'") {
		t.Errorf("ReactRefresh is %s", refresh)
	}

	os.Remove(filepath.Join(dir, "hot"))
	if refresh := v.ReactRefresh(context.Background()); refresh != "" {
		t.Errorf("ReactRefresh without the server is %s", refresh)
	}
}

func TestTagAttributesAreEscaped(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "hot"), "http://localhost:5173")

	got := tags(t, vite.New(dir), `x"></script><script>alert(1)</script>`)
	if strings.Contains(got, "<script>alert") || !strings.Contains(got, "x&#34;&gt;&lt;/script&gt;") {
		t.Errorf("tags are %s", got)
	}
}

func TestTagsCarryTheRequestsNonce(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "build", "manifest.json"), `{
		"resources/js/app.tsx": {"file": "assets/app.js", "css": ["assets/app.css"], "imports": ["_shared.js"]},
		"_shared.js": {"file": "assets/shared.js"}
	}`)
	ctx := vite.WithCSPNonce(context.Background(), "r4nd0m")

	got, err := vite.New(dir).Tags(ctx, "resources/js/app.tsx")
	want := strings.Join([]string{
		`<link rel="stylesheet" href="/build/assets/app.css" nonce="r4nd0m">`,
		`<link rel="modulepreload" href="/build/assets/shared.js" nonce="r4nd0m">`,
		`<script type="module" src="/build/assets/app.js" nonce="r4nd0m"></script>`,
	}, "\n")
	if string(got) != want || err != nil {
		t.Errorf("tags are\n%s\n%v\nwant\n%s", got, err, want)
	}

	write(t, filepath.Join(dir, "hot"), "http://localhost:5173")
	v := vite.New(dir)
	if got, _ := v.Tags(ctx, "resources/css/app.css"); strings.Count(string(got), ` nonce="r4nd0m"`) != 2 {
		t.Errorf("the development server's tags are\n%s\nwant the nonce on the client and the stylesheet", got)
	}
	if refresh := string(v.ReactRefresh(ctx)); !strings.HasPrefix(refresh, `<script type="module" nonce="r4nd0m">`) {
		t.Errorf("ReactRefresh is %s", refresh)
	}
}

func TestTagsCarryTheManifestsIntegrityHashes(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "build", "manifest.json"), `{
		"resources/js/app.tsx": {"file": "assets/app.js", "css": ["assets/app.css"], "imports": ["_shared.js"], "integrity": "sha384-app"},
		"_shared.js": {"file": "assets/shared.js", "integrity": "sha384-shared"},
		"resources/css/app.css": {"file": "assets/app.css", "integrity": "sha384-css"},
		"resources/js/admin.tsx": {"file": "assets/admin.js", "css": ["assets/admin.css"]}
	}`)

	want := strings.Join([]string{
		`<link rel="stylesheet" href="/build/assets/app.css" integrity="sha384-css">`,
		`<link rel="stylesheet" href="/build/assets/admin.css">`,
		`<link rel="modulepreload" href="/build/assets/shared.js" integrity="sha384-shared">`,
		`<script type="module" src="/build/assets/app.js" integrity="sha384-app"></script>`,
		`<script type="module" src="/build/assets/admin.js"></script>`,
	}, "\n")
	if got := tags(t, vite.New(dir), "resources/js/app.tsx", "resources/js/admin.tsx"); got != want {
		t.Errorf("tags are\n%s\nwant\n%s", got, want)
	}
}

func TestMissingBuildsAndEntriesAreErrors(t *testing.T) {
	if _, err := vite.New(t.TempDir()).Tags(context.Background(), "resources/js/app.tsx"); !errors.Is(err, vite.ErrNoManifest) {
		t.Errorf("without a build, Tags returned %v", err)
	}

	dir := t.TempDir()
	build(t, dir, "app.js", 1)
	if _, err := vite.New(dir).Tags(context.Background(), "resources/js/missing.tsx"); err == nil || !strings.Contains(err.Error(), "resources/js/missing.tsx") {
		t.Errorf("for a missing entry, Tags returned %v", err)
	}
}

func TestAnAssetIsTheBuildsCopyOrTheDevelopmentServers(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "build", "manifest.json"), `{"resources/images/logo.png": {"file": "assets/logo-4f2a9c1b.png"}}`)
	v := vite.New(dir)

	if url, err := v.Asset("resources/images/logo.png"); err != nil || url != "/build/assets/logo-4f2a9c1b.png" {
		t.Errorf("Asset returned %q, %v, want the build's copy", url, err)
	}
	if _, err := v.Asset("resources/images/missing.png"); err == nil || !strings.Contains(err.Error(), "resources/images/missing.png") {
		t.Errorf("for a file that isn't in the build, Asset returned %v", err)
	}

	write(t, filepath.Join(dir, "hot"), "http://localhost:5173\n")
	if url, err := v.Asset("resources/images/logo.png"); err != nil || url != "http://localhost:5173/resources/images/logo.png" {
		t.Errorf("while the server runs, Asset returned %q, %v", url, err)
	}
}

func TestAnotherBuildKeepsItsOwnManifest(t *testing.T) {
	dir := t.TempDir()
	build(t, dir, "app.js", 1)
	write(t, filepath.Join(dir, "admin-build", ".vite", "manifest.json"), `{"resources/js/admin.ts": {"file": "assets/admin.js"}}`)
	v := vite.New(dir)

	admin := v.Build("/admin-build/")
	if got := tags(t, admin, "resources/js/admin.ts"); got != `<script type="module" src="/admin-build/assets/admin.js"></script>` {
		t.Errorf("tags for the admin build are %s", got)
	}
	if got := tags(t, v); got != `<script type="module" src="/build/assets/app.js"></script>` {
		t.Errorf("tags for the default build are %s", got)
	}
	if v.Build("admin-build") != admin {
		t.Error("Build made another Vite for a directory it already had")
	}
	if v.Build("build") != v {
		t.Error("Build made another Vite for its own build directory")
	}
}

func TestAnotherBuildUsesTheDevelopmentServer(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "hot"), "http://localhost:5173")
	v := vite.New(dir)

	want := strings.Join([]string{
		`<script type="module" src="http://localhost:5173/@vite/client"></script>`,
		`<script type="module" src="http://localhost:5173/resources/js/admin.ts"></script>`,
	}, "\n")
	if got := tags(t, v.Build("admin-build"), "resources/js/admin.ts"); got != want {
		t.Errorf("while the server runs, tags for the admin build are\n%s\nwant\n%s", got, want)
	}
}

func TestAnotherBuildWithoutAManifestIsAnError(t *testing.T) {
	dir := t.TempDir()
	build(t, dir, "app.js", 1)
	v := vite.New(dir)

	if _, err := v.Build("admin-build").Tags(context.Background(), "resources/js/admin.ts"); !errors.Is(err, vite.ErrNoManifest) {
		t.Errorf("without the admin build, Tags returned %v", err)
	}
	if got := tags(t, v); got != `<script type="module" src="/build/assets/app.js"></script>` {
		t.Errorf("tags for the default build are %s", got)
	}
}

func TestBuildIsSafeForConcurrentUse(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "admin-build", ".vite", "manifest.json"), `{"resources/js/admin.ts": {"file": "assets/admin.js"}}`)
	v := vite.New(dir)

	builds := make([]*vite.Vite, 16)
	var wg sync.WaitGroup
	for i := range builds {
		wg.Go(func() {
			builds[i] = v.Build("admin-build")
			if _, err := builds[i].Tags(context.Background(), "resources/js/admin.ts"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()

	for _, build := range builds {
		if build != builds[0] {
			t.Fatal("concurrent calls to Build made more than one Vite for a directory")
		}
	}
}
