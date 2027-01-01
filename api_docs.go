package laravel

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"go.laravel.com/api"
	"go.laravel.com/console"
	"go.laravel.com/internal/apispec"
	"go.laravel.com/internal/scope"
)

func init() {
	apispec.AppContext = func(ctx context.Context) (apispec.AppInfo, bool) {
		scoped, found := scope.Find[interface{ apiSource() *App }](ctx)
		if !found {
			return apispec.AppInfo{}, false
		}
		app := scoped.apiSource()
		c := app.Config()
		return apispec.AppInfo{
			Router:        app.router,
			Config:        app.apiConfig,
			BaseURL:       c.App.URL,
			AppName:       c.App.Name,
			SessionCookie: c.Session.Cookie,
		}, true
	}
}

func (a *appScope) apiSource() *App {
	return a.app
}

// OpenAPI builds and validates the OpenAPI 3.1.2 [api.Document] for every API
// endpoint registered on a through package api.
func (a *App) OpenAPI() (*api.Document, error) {
	c := a.Config()
	if apispec.BuildDocument != nil {
		doc, err := apispec.BuildDocument(apispec.AppInfo{
			Router:        a.router,
			Config:        a.apiConfig,
			BaseURL:       c.App.URL,
			AppName:       c.App.Name,
			SessionCookie: c.Session.Cookie,
		})
		if err != nil {
			return nil, err
		}
		return doc.(*api.Document), nil
	}
	return api.Build(a.router, a.apiConfig, c.App.URL, c.App.Name)
}

type apiExportCommand struct {
	app    *App
	output string
}

func (*apiExportCommand) Name() string { return "api:export" }
func (*apiExportCommand) Description() string {
	return "Export the OpenAPI 3.1.2 specification for API endpoints"
}

func (e *apiExportCommand) Flags(flags *flag.FlagSet) {
	flags.StringVar(&e.output, "output", "", "Write the OpenAPI JSON to this `path` instead of stdout")
	flags.StringVar(&e.output, "o", "", "Alias for --output")
}

func (e *apiExportCommand) Run(_ context.Context, c *console.Console) error {
	doc, err := e.app.OpenAPI()
	if err != nil {
		return err
	}
	raw, err := doc.JSON()
	if err != nil {
		return err
	}
	raw = append(raw, '\n')

	if e.output == "" {
		_, err = c.Stdout().Write(raw)
		return err
	}

	path := e.output
	if !filepath.IsAbs(path) {
		path = filepath.Join(e.app.Config().App.BasePath, path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		return err
	}
	c.Success(fmt.Sprintf("Wrote OpenAPI 3.1.2 specification to %s.", e.output))
	return nil
}

type apiDocsCommand struct {
	app  *App
	host string
	port *int
}

func (*apiDocsCommand) Name() string { return "api:docs" }
func (*apiDocsCommand) Description() string {
	return "Serve local interactive API documentation with Scalar"
}
func (*apiDocsCommand) LongRunning() bool { return true }

func (d *apiDocsCommand) Flags(flags *flag.FlagSet) {
	flags.StringVar(&d.host, "host", "127.0.0.1", "Listen on this `address`")
	portFlag(flags, &d.port, "Listen on this `port` (default 8081)")
}

func (d *apiDocsCommand) Run(ctx context.Context, c *console.Console) error {
	doc, err := d.app.OpenAPI()
	if err != nil {
		return err
	}
	raw, err := doc.JSON()
	if err != nil {
		return err
	}

	port := 8081
	if d.port != nil {
		port = *d.port
	}
	addr := net.JoinHostPort(cmp.Or(d.host, "127.0.0.1"), strconv.Itoa(port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer ln.Close()

	title := cmp.Or(d.app.apiConfig.Title, d.app.Config().App.Name, "API") + " Reference"
	page := []byte(api.DocsHTML(title, "/openapi.json"))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(page)
	})
	mux.HandleFunc("GET /openapi.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write(raw)
	})

	server := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	url := "http://" + strings.Replace(ln.Addr().String(), "0.0.0.0", "127.0.0.1", 1)
	c.Info(fmt.Sprintf("Serving API documentation at %s (spec at %s/openapi.json).", url, url))

	errCh := make(chan error, 1)
	go func() {
		err := server.Serve(ln)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		errCh <- err
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutCtx)
		return <-errCh
	}
}
