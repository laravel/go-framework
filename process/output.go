package process

import (
	"io"
	"strings"
	"sync"
	"time"
)

const (
	stdout = iota
	stderr
)

// output collects what a process writes, passes it to the runner's
// writers, and buffers unread chunks for [Running.Chunks].
type output struct {
	quietly bool
	writers [2]io.Writer

	buffers  [2]strings.Builder
	writeErr error
	idle     *time.Timer
	idleFor  time.Duration

	mu      sync.Mutex
	chunks  []string
	arrived chan struct{}
	keep    bool
}

func (o *output) push(kind int, p []byte) {
	if o.idle != nil {
		o.idle.Reset(o.idleFor)
	}
	if !o.quietly {
		o.buffers[kind].Write(p)
	}
	if w := o.writers[kind]; w != nil && o.writeErr == nil {
		_, o.writeErr = w.Write(p)
	}

	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.keep {
		return
	}

	o.chunks = append(o.chunks, string(p))
	if o.arrived != nil {
		close(o.arrived)
		o.arrived = nil
	}
}

// replay pushes a fake's output a line at a time, standard output first,
// so tests see the same chunks every run.
func (o *output) replay(out, errOut string) {
	for kind, text := range [2]string{out, errOut} {
		for line := range strings.Lines(text) {
			o.push(kind, []byte(line))
		}
	}
}

// next takes the oldest unread chunk. If the queue is empty, it returns a
// channel that closes when a chunk arrives or the queue closes, or nil if
// the queue is already closed.
func (o *output) next() (chunk string, ok bool, arrived <-chan struct{}) {
	o.mu.Lock()
	defer o.mu.Unlock()

	if len(o.chunks) > 0 {
		chunk = o.chunks[0]
		o.chunks[0] = ""
		o.chunks = o.chunks[1:]
		return chunk, true, nil
	}
	if !o.keep {
		return "", false, nil
	}
	if o.arrived == nil {
		o.arrived = make(chan struct{})
	}

	return "", false, o.arrived
}

func (o *output) closeChunks(discard bool) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.keep = false
	if discard {
		o.chunks = nil
	}
	if o.arrived != nil {
		close(o.arrived)
		o.arrived = nil
	}
}

func (o *output) result(command string, exitCode int) (*Result, error) {
	return &Result{
		Command:     command,
		ExitCode:    exitCode,
		Output:      o.buffers[stdout].String(),
		ErrorOutput: o.buffers[stderr].String(),
	}, o.writeErr
}
