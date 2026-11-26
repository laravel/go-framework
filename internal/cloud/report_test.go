package cloud

import (
	"context"
	"testing"

	"github.com/google/go-cmp/cmp"

	"go.laravel.com/config"
	"go.laravel.com/internal/scope"
)

func TestATracesFramesStartWhereTheApplicationPanicked(t *testing.T) {
	// A binary built with -trimpath names the standard library's files as it
	// names a module's, and the application's files by its module, app...
	defer func(all func() []string) { modules = all }(modules)
	modules = func() []string { return []string{"app", "go.laravel.com"} }
	stack := `goroutine 7 [running]:
runtime/debug.Stack()
	runtime/debug/stack.go:26 +0x5e
go.laravel.com/web.newPanicError(...)
	go.laravel.com@v0.1.0/web/error.go:210
go.laravel.com/web.(*Kernel).recover.func1()
	go.laravel.com@v0.1.0/web/kernel.go:280 +0x45
panic({0x55baf8?, 0x4a5930?})
	runtime/panic.go:859 +0x125
app/routes.ShipOrder(0xc000123456)
	app/routes/orders.go:12 +0x3f
go%2elaravel%2ecom.runRecovered({0x5c1d40, 0xc000})
	/root/go/pkg/mod/go.laravel.com@v0.1.0/background.go:60 +0x6b
go.laravel.com/web.(*Kernel).serve.func2(0xc000)
	/root/go/pkg/mod/go.laravel.com@v0.1.0/web/kernel.go:300 +0x3f
net/http.(*conn).serve(0xc000)
	net/http/server.go:2000 +0x10
created by net/http.(*Server).Serve in goroutine 1
	net/http/server.go:3000 +0x20
`
	reporter := &Reporter{basePath: "/srv"}

	got := reporter.trace(context.Background(), Report{Stack: []byte(stack)})

	// Laravel Cloud labels each line with the next frame's function, as a PHP
	// frame names the function called at its line...
	want := []map[string]any{
		{"file": "routes/orders.go", "line": 12},
		{"file": "vendor/go.laravel.com@v0.1.0/background.go", "line": 60, "class": "app/routes", "type": ".", "function": "ShipOrder"},
		{"file": "vendor/go.laravel.com@v0.1.0/web/kernel.go", "line": 300, "class": "go.laravel.com", "type": ".", "function": "runRecovered"},
		{"class": "go.laravel.com/web.Kernel", "type": ".", "function": "serve"},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("trace mismatch (-want +got):\n%s", diff)
	}
}

func TestRedactedValuesKeepTheirLengthAndThePartsCloudShows(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{redact("s"), "[1 byte redacted]"},
		{redactAuthorization("Bearer abc123"), "Bearer [6 bytes redacted]"},
		{redactAuthorization("Token abc123"), "[12 bytes redacted]"},
		{redactCookies("laravel_session=abcd; XSRF-TOKEN=xy"), "laravel_session=[4 bytes redacted]; XSRF-TOKEN=[2 bytes redacted]"},
		{redactCookies("not a cookie"), "[12 bytes redacted]"},
		{
			CommandLine(&config.CloudExceptions{RedactCommandInputFields: []string{"password"}}, "orders:import",
				[]Option{{Name: "password", Value: "hunter2"}, {Name: "force", Value: "true", Switch: true}, {Name: "note", Value: "it's late"}},
				[]string{"Taylor"}),
			"orders:import --password=[7 bytes redacted] --force --note='it'\\''s late' Taylor",
		},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}

type configured struct{ cfg *config.Config }

func (a configured) Config() *config.Config { return a.cfg }

func TestFailuresHaveAReportIDOnlyWhenLaravelCloudReceivesThem(t *testing.T) {
	off := config.Default()
	on := config.Default()
	on.Cloud.Exceptions = &config.CloudExceptions{}

	if id := ReportID(WithReportID(scope.With(t.Context(), configured{off}))); id != "" {
		t.Errorf("without Laravel Cloud's exceptions page, the failure has the report ID %q, which no report has", id)
	}
	if id := ReportID(WithReportID(scope.With(t.Context(), configured{on}))); len(id) != 36 {
		t.Errorf("the failure's report ID is %q, want a UUID", id)
	}
}
