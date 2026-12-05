//go:build unix

package laravel

import (
	"bufio"
	"context"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"go.laravel.com/config"
	"go.laravel.com/console"
	"go.laravel.com/crypt"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

// socketDir returns a new directory in /tmp for sockets, since macOS's
// temporary directory is too long for a socket path.
func socketDir(t *testing.T) string {
	t.Helper()

	dir, err := os.MkdirTemp("/tmp", "laravel-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })

	return dir
}

// leftBehind creates a socket at path that no server listens on, as a server
// that crashed leaves behind.
func leftBehind(t *testing.T, path string) {
	t.Helper()

	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	listener.Close()
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("the closed listener didn't leave its socket behind: %v", err)
	}
}

func dialable(path string) bool {
	conn, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		return false
	}
	conn.Close()

	return true
}

func TestListenUnixReplacesASocketLeftBehind(t *testing.T) {
	path := filepath.Join(socketDir(t), "server.sock")
	leftBehind(t, path)

	listener, err := listenUnix(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	if !dialable(path) {
		t.Error("the new socket can't be connected to")
	}
}

func TestListenUnixLeavesAnotherServersSocketAlone(t *testing.T) {
	path := filepath.Join(socketDir(t), "server.sock")
	other, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()

	_, err = listenUnix(path, 0)

	if !errors.Is(err, syscall.EADDRINUSE) || !strings.Contains(err.Error(), "another server is already listening on") {
		t.Errorf("listenUnix returned %v, want another server listening", err)
	}
	if !dialable(path) {
		t.Error("the other server's socket was removed")
	}
}

func TestListenUnixLeavesAFileThatIsntASocketAlone(t *testing.T) {
	path := filepath.Join(socketDir(t), "server.sock")
	if err := os.WriteFile(path, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := listenUnix(path, 0)

	if !errors.Is(err, fs.ErrExist) || !strings.Contains(err.Error(), "isn't a socket") {
		t.Errorf("listenUnix returned %v, want a file that isn't a socket", err)
	}
	if contents, _ := os.ReadFile(path); string(contents) != "keep me" {
		t.Errorf("the file holds %q, want it untouched", contents)
	}
}

func TestListenUnixGivesTheSocketItsMode(t *testing.T) {
	dir := socketDir(t)

	for _, mode := range []fs.FileMode{0o600, 0o660, 0o666} {
		path := filepath.Join(dir, mode.String()+".sock")
		listener, err := listenUnix(path, mode)
		if err != nil {
			t.Fatal(err)
		}

		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != mode {
			t.Errorf("the socket's permissions are %v, want %v", got, mode)
		}
		listener.Close()
	}
}

func TestListenUnixExplainsAPathTooLong(t *testing.T) {
	path := filepath.Join(socketDir(t), strings.Repeat("a", 120)+".sock")

	_, err := listenUnix(path, 0)

	if !errors.Is(err, syscall.EINVAL) || !strings.Contains(err.Error(), "socket paths are limited to 103") {
		t.Errorf("listenUnix returned %v, want the path's length explained", err)
	}
}

func TestListenUnixDoesntCreateAMissingDirectory(t *testing.T) {
	dir := filepath.Join(socketDir(t), "missing")

	_, err := listenUnix(filepath.Join(dir, "server.sock"), 0)

	if !errors.Is(err, fs.ErrNotExist) || err.Error() != "the directory `"+dir+"` doesn't exist" {
		t.Errorf("listenUnix returned %v, want the missing directory named", err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the directory was created: %v", err)
	}
}

func TestListenUnixRefusesAnAbstractSocket(t *testing.T) {
	_, err := listenUnix("@laravel", 0)

	if err == nil || !strings.Contains(err.Error(), "abstract socket") {
		t.Errorf("listenUnix returned %v, want an abstract socket refused", err)
	}
}

func TestClosingTheListenerRemovesItsSocket(t *testing.T) {
	path := filepath.Join(socketDir(t), "server.sock")
	listener, err := listenUnix(path, 0)
	if err != nil {
		t.Fatal(err)
	}

	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the socket is still there: %v", err)
	}
	if err := listener.Close(); err != nil {
		t.Errorf("closing the listener again returned %v", err)
	}
}

func TestClosingTheListenerLeavesANewerServersSocketAlone(t *testing.T) {
	path := filepath.Join(socketDir(t), "server.sock")
	old, err := listenUnix(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	newer, err := listenUnix(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer newer.Close()

	old.Close()

	if !dialable(path) {
		t.Error("closing the old listener removed the newer server's socket")
	}
}

func TestClosingTheListenerRemovesARelativeSocketAfterAChangeOfDirectory(t *testing.T) {
	dir := socketDir(t)
	t.Chdir(dir)
	listener, err := listenUnix("server.sock", 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(socketDir(t))

	listener.Close()

	if _, err := os.Lstat(filepath.Join(dir, "server.sock")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the socket is still there: %v", err)
	}
}

func TestServeAnswersOnAUnixSocketAndRemovesItWhenItStops(t *testing.T) {
	for _, test := range []struct {
		proxies []string
		want    string
	}{
		{nil, "127.0.0.1"},
		{[]string{"127.0.0.1"}, "203.0.113.7"},
	} {
		t.Run(strings.Join(test.proxies, ","), func(t *testing.T) {
			path := filepath.Join(socketDir(t), "server.sock")
			cfg := config.Default()
			cfg.App.Env = config.Testing
			cfg.App.Key = crypt.GenerateKey(cfg.App.Cipher)
			cfg.Server.SocketMode = 0o660
			cfg.Server.ShutdownTimeout = time.Second
			app, err := New(Options{
				Config: cfg,
				Routes: Routes{Web: func(route *routing.Router, _ *config.Config) {
					route.Get("/ip", func(r *web.Request) *web.Response { return web.Text(r.IP()) })
				}},
				Middleware: func(m *Middleware, _ *config.Config) { m.Proxies = test.proxies },
			})
			if err != nil {
				t.Fatal(err)
			}
			defer app.Close()

			ctx, cancel := context.WithCancel(t.Context())
			output, written := io.Pipe()
			served := make(chan error, 1)
			go func() { served <- app.serve(ctx, app.listenUnix(path), console.New(nil, written, written)) }()
			defer func() {
				cancel()
				if err := <-served; err != nil {
					t.Errorf("serve returned %v", err)
				}
				if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("the server didn't remove its socket: %v", err)
				}
			}()

			banner, err := bufio.NewReader(output).ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			go io.Copy(io.Discard, output)
			if !strings.Contains(banner, "`unix:"+path+"`") {
				t.Errorf("the banner %q doesn't show the socket", banner)
			}
			if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o660 {
				t.Errorf("the socket is %v, %v; want permissions 0660", info, err)
			}

			client := &http.Client{Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, "unix", path)
				},
			}}
			request, _ := http.NewRequest(http.MethodGet, "http://localhost/ip", nil)
			request.Header.Set("X-Forwarded-For", "203.0.113.7")
			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(response.Body)
			response.Body.Close()
			if response.StatusCode != http.StatusOK || string(body) != test.want {
				t.Errorf("the request saw %d %q, want 200 %q", response.StatusCode, body, test.want)
			}
		})
	}
}

func TestServeCommandListensOnTheSocketUnlessAHostOrPortIsGiven(t *testing.T) {
	port := 9000

	for _, test := range []struct {
		name       string
		command    serveCommand
		configured string
		want       string
	}{
		{"configured", serveCommand{}, "/run/app.sock", "/run/app.sock"},
		{"unconfigured", serveCommand{}, "", ""},
		{"flag over configured", serveCommand{socket: "/tmp/cli.sock"}, "/run/app.sock", "/tmp/cli.sock"},
		{"flag without configured", serveCommand{socket: "/tmp/cli.sock"}, "", "/tmp/cli.sock"},
		{"host chooses TCP", serveCommand{host: "0.0.0.0"}, "/run/app.sock", ""},
		{"port chooses TCP", serveCommand{port: &port}, "/run/app.sock", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			test.command.app = application(t, t.TempDir(), func(cfg *config.Config) { cfg.Server.Socket = test.configured })

			if got := test.command.socketPath(); got != test.want {
				t.Errorf("socketPath() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestServeCommandServesOnTheConfiguredSocket(t *testing.T) {
	path := filepath.Join(socketDir(t), "server.sock")
	app := application(t, t.TempDir(), func(cfg *config.Config) { cfg.Server.Socket = path })
	ctx, cancel := context.WithCancel(t.Context())
	output, written := io.Pipe()
	finished := make(chan error, 1)
	go func() { finished <- app.run(ctx, "app", []string{"serve"}, console.New(nil, written, written)) }()

	banner, err := bufio.NewReader(output).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	go io.Copy(io.Discard, output)
	cancel()
	if err := <-finished; err != nil {
		t.Errorf("serve returned %v", err)
	}

	if !strings.Contains(banner, "`unix:"+path+"`") {
		t.Errorf("the banner %q doesn't show the socket", banner)
	}
}
