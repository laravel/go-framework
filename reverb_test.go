package laravel

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.laravel.com/config"
	"go.laravel.com/console"
	"go.laravel.com/web"
)

func TestReverbStartNeedsAnApplicationWithCredentials(t *testing.T) {
	_, _, err := runCommand(t, application(t, t.TempDir(), nil), "reverb:start")
	if err == nil || err.Error() != "no Reverb application is configured; set `REVERB_APP_ID`, `REVERB_APP_KEY`, and `REVERB_APP_SECRET`" {
		t.Errorf("reverb:start without an application returned %v", err)
	}

	app := application(t, t.TempDir(), func(cfg *config.Config) {
		cfg.Reverb.Apps = []config.ReverbApp{config.NewReverbApp("app", "key", "")}
	})
	if _, _, err := runCommand(t, app, "reverb:start"); err == nil || err.Error() != "each Reverb application needs an ID, a key, and a secret" {
		t.Errorf("reverb:start without a secret returned %v", err)
	}

	app = application(t, t.TempDir(), func(cfg *config.Config) {
		cfg.Reverb.Apps = []config.ReverbApp{config.NewReverbApp("app", "key", "secret")}
		cfg.Reverb.TLSCertificate = "missing.pem"
	})
	if _, _, err := runCommand(t, app, "reverb:start", "--port=0"); err == nil || !strings.Contains(err.Error(), "failed to read the TLS certificate") {
		t.Errorf("reverb:start with a missing certificate returned %v", err)
	}
}

func TestReverbStartScalesOnlyThroughAStandaloneRedisServer(t *testing.T) {
	for _, test := range []struct {
		connection string
		configure  func(*config.Config)
	}{
		{"missing", nil},
		{"default", func(cfg *config.Config) {
			cfg.Redis.Connections["default"] = config.RedisConnection{Cluster: []string{"redis://10.0.0.1:6379"}}
		}},
	} {
		app := application(t, t.TempDir(), func(cfg *config.Config) {
			cfg.Reverb.Apps = []config.ReverbApp{config.NewReverbApp("app", "key", "secret")}
			cfg.Reverb.Scaling = &config.ReverbScaling{Connection: test.connection, Channel: "reverb"}
			if test.configure != nil {
				test.configure(cfg)
			}
		})
		want := "no standalone Redis server named `" + test.connection + "` is configured for scaling Reverb; set `REVERB_SCALING_CONNECTION` to one"
		if _, _, err := runCommand(t, app, "reverb:start", "--port=0"); err == nil || err.Error() != want {
			t.Errorf("reverb:start scaling through %s returned %v", test.connection, err)
		}
	}
}

func TestReverbStartServesUntilStopped(t *testing.T) {
	cfg := config.Default()
	cfg.App.Debug = true
	cfg.Reverb.MaxRequestSize = 4
	cfg.Reverb.Apps = []config.ReverbApp{config.NewReverbApp("app", "key", "secret")}
	app, err := New(Options{
		Config: cfg,
		Middleware: func(m *Middleware, _ *config.Config) {
			m.Global.Append(web.MiddlewareFunc(func(*web.Request, web.Next) *web.Response {
				return web.Abort(503)
			}))
			m.Reverb.Append(web.MiddlewareFunc(func(r *web.Request, next web.Next) *web.Response {
				if r.IP() != "127.0.0.1" || !config.From(r).App.Debug {
					return web.Abort(400)
				}
				if r.Header.Get("X-Proxy-Secret") != "secret" {
					return web.Abort(403)
				}

				return next(r)
			}))
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	output, written := io.Pipe()
	defer output.Close()
	ran := make(chan error, 1)
	go func() {
		ran <- app.run(ctx, "app", []string{"reverb:start", "--host=127.0.0.1", "--port=0", "--path=/ws/", "--debug"}, console.New(nil, written, written))
		written.Close()
	}()

	lines := bufio.NewScanner(output)
	lines.Scan()
	banner := lines.Text()
	if !strings.HasPrefix(banner, "Reverb running at `ws://127.0.0.1:") || !strings.HasSuffix(banner, "/ws`. Press Ctrl+C to stop.") {
		t.Fatalf("reverb:start printed %q", banner)
	}
	_, rest, _ := strings.Cut(banner, "ws://")
	addr, _, _ := strings.Cut(rest, "/")

	client := &http.Client{Timeout: 3 * time.Second}
	for _, tc := range []struct {
		method, path, secret, body string
		want                       int
	}{
		{"GET", "/ws/up", "", "", 403},
		{"POST", "/ws/apps/app/events", "wrong", "{}", 403},
		{"GET", "/outside", "", "", 403},
		{"GET", "/_laravel/reload", "", "", 403},
		{"GET", "/ws/up", "secret", "", 200},
		{"POST", "/ws/apps/app/events", "secret", "null", 401},
		{"POST", "/ws/apps/app/events", "secret", "false", 413},
	} {
		req, _ := http.NewRequest(tc.method, "http://"+addr+tc.path, strings.NewReader(tc.body))
		req.Header.Set("X-Proxy-Secret", tc.secret)
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != tc.want || (tc.want == 403 && len(body) != 0) {
			t.Errorf("%s %s answered %d %q, %v, want %d", tc.method, tc.path, res.StatusCode, body, err, tc.want)
		}
	}

	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	req, _ := http.NewRequest(http.MethodGet, "http://"+addr+"/ws/app/key?protocol=7", nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	refused, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	refused.Body.Close()
	if refused.StatusCode != http.StatusForbidden {
		t.Fatalf("the handshake without a proxy header answered %d, want 403", refused.StatusCode)
	}

	req.Header.Set("X-Proxy-Secret", "secret")
	req.Write(conn)
	res, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil || res.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("the handshake answered %v, %v", res, err)
	}
	if accept := res.Header.Get("Sec-WebSocket-Accept"); accept != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Errorf("Sec-WebSocket-Accept is %q, want RFC 6455's example answer", accept)
	}

	lines.Scan()
	if line := lines.Text(); !strings.HasPrefix(line, "Connection `") || !strings.HasSuffix(line, "` opened.") {
		t.Errorf("--debug printed %q, want the connection opening", line)
	}
	go io.Copy(io.Discard, output)

	cancel()
	select {
	case err := <-ran:
		if err != nil {
			t.Errorf("reverb:start returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reverb:start didn't stop")
	}
}

func TestReverbReportsMiddlewarePanicsWithoutRenderingErrorPages(t *testing.T) {
	var reported error
	app, err := New(Options{
		Config: config.Default(),
		Middleware: func(m *Middleware, _ *config.Config) {
			m.Reverb.Append(web.MiddlewareFunc(func(*web.Request, web.Next) *web.Response {
				panic("proxy unavailable")
			}))
		},
		Errors: web.Errors{
			Report: func(_ context.Context, err error) { reported = err },
			Render: func(*web.Request, error) *web.Response { return web.Text("error page") },
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()

	w := httptest.NewRecorder()
	app.reverbHandler(http.NotFoundHandler()).ServeHTTP(w, httptest.NewRequest("GET", "/up", nil))
	if w.Code != 500 || w.Body.Len() != 0 || reported == nil || !strings.Contains(reported.Error(), "proxy unavailable") {
		t.Errorf("got %d %q, reported %v, want an empty 500 and the panic", w.Code, w.Body, reported)
	}
}
