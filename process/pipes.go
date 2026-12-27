package process

import (
	"os"
	"os/exec"
	"sync"
	"time"
)

// A background program can keep a pipe open or keep filling it. Allow a
// full pipe of buffered output on each stream, even with a slow writer.
const (
	drain      = 100 * time.Millisecond
	drainBytes = 1 << 20
)

type pipes [2]*os.File

func startPiped(process *exec.Cmd) (pipes, error) {
	var readers, writers pipes
	for kind := range readers {
		r, w, err := os.Pipe()
		if err != nil {
			readers.close()
			return pipes{}, err
		}
		defer w.Close()
		readers[kind], writers[kind] = r, w
	}

	process.Stdout, process.Stderr = writers[stdout], writers[stderr]
	if err := process.Start(); err != nil {
		readers.close()
		return pipes{}, err
	}

	return readers, nil
}

func (p pipes) close() {
	for _, r := range p {
		if r != nil {
			r.Close()
		}
	}
}

type chunk struct {
	kind    int
	data    []byte
	written chan struct{}
}

func (c chunk) writeTo(out *output) {
	out.push(c.kind, c.data)
	c.written <- struct{}{}
}

func (p pipes) wait(process *exec.Cmd, out *output) error {
	defer p.close()
	chunks := make(chan chunk)
	exited := make(chan struct{})
	var readers sync.WaitGroup
	for kind, r := range p {
		readers.Go(func() { readPipe(r, kind, chunks, exited) })
	}

	var waitErr error
	go func() {
		waitErr = process.Wait()
		close(exited)
		readers.Wait()
		close(chunks)
	}()

	for {
		select {
		case c, ok := <-chunks:
			if !ok {
				return waitErr
			}
			c.writeTo(out)
		case <-exited:
			p.drain(chunks, out)
			return waitErr
		}
	}
}

func (p pipes) drain(chunks <-chan chunk, out *output) {
	left := drain
	for left > 0 {
		started := time.Now()
		select {
		case c, ok := <-chunks:
			if !ok {
				return
			}
			left -= time.Since(started)
			c.writeTo(out)
		case <-time.After(left):
			left = 0
		}
	}

	// Interrupt blocked reads, then deliver any bytes already read.
	p.close()
	for c := range chunks {
		c.writeTo(out)
	}
}

func readPipe(r *os.File, kind int, chunks chan<- chunk, exited <-chan struct{}) {
	buf := make([]byte, 32<<10)
	written := make(chan struct{})
	remaining := drainBytes
	for remaining > 0 {
		n, err := r.Read(buf[:min(len(buf), remaining)])
		if n > 0 {
			select {
			case <-exited:
				remaining -= n
			default:
			}
			chunks <- chunk{kind, buf[:n], written}
			<-written
		}
		if err != nil {
			return
		}
	}
}
