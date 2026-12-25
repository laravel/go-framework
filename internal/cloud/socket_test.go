package cloud

import (
	"bufio"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSocketReconnectsOnceAfterPeerDisconnect(t *testing.T) {
	dir, err := os.MkdirTemp("", "cloud-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socketPath := filepath.Join(dir, "cloud.sock")

	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socketPath, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	sock := NewSocket("unix://" + socketPath)
	t.Cleanup(func() { _ = sock.Close() })

	for _, want := range []string{"first\n", "second\n"} {
		if err := sock.Send([]byte(want)); err != nil {
			t.Fatalf("Send(%q): %v", want, err)
		}

		deadline := time.Now().Add(5 * time.Second)
		listener.SetDeadline(deadline)
		peer, err := listener.Accept()
		if err != nil {
			t.Fatal(err)
		}
		peer.SetReadDeadline(deadline)
		got, err := bufio.NewReader(peer).ReadString('\n')
		peer.Close() // The next Send must reconnect.
		if err != nil || got != want {
			t.Fatalf("received %q, %v; want %q", got, err, want)
		}
	}
}
