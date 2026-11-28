package laravel

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"go.laravel.com/config"
	"go.laravel.com/console"
)

func TestReverbStartNeedsAnApplicationWithCredentials(t *testing.T) {
	_, _, err := runCommand(t, application(t, t.TempDir(), nil), "reverb:start")
	if err == nil || err.Error() != "there is no Reverb application to serve; set `REVERB_APP_ID`, `REVERB_APP_KEY`, and `REVERB_APP_SECRET`" {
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

func TestReverbStartServesUntilStopped(t *testing.T) {
	app := application(t, t.TempDir(), func(cfg *config.Config) {
		cfg.Reverb.Apps = []config.ReverbApp{config.NewReverbApp("app", "key", "secret")}
	})
	ctx, cancel := context.WithCancel(t.Context())
	output, written := io.Pipe()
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
