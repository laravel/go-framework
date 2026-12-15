package inertia

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestServerSideRenderingReusesConnections(t *testing.T) {
	// Each wave holds every render until all of them have arrived, so a wave
	// needs one connection per render. The second wave finds them idle.
	const renders = 16
	var connections atomic.Int32
	var arrived sync.WaitGroup
	release := make(chan struct{})
	ssr := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		arrived.Done()
		select {
		case <-release:
		case <-time.After(ssrTimeout):
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"head":[],"body":"<div id=\"app\" data-server-rendered=\"true\"></div>"}`))
	}))
	ssr.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	ssr.Start()
	t.Cleanup(ssr.Close)

	for wave := range 2 {
		release = make(chan struct{})
		arrived.Add(renders)
		var done sync.WaitGroup
		for range renders {
			done.Go(func() {
				if _, err := postPage(context.Background(), ssr.URL+"/render", []byte(`{}`)); err != nil {
					t.Errorf("wave %d: %v", wave, err)
				}
			})
		}
		arrived.Wait()
		close(release)
		done.Wait()
	}

	if got := connections.Load(); got != renders {
		t.Errorf("%d renders at a time, twice, opened %d connections to the SSR server, want %d", renders, got, renders)
	}
}
