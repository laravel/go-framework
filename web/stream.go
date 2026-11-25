package web

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Stream returns a response that is sent as it's made, such as an AI model's
// answer as it arrives. The kernel calls produce once the handler has
// returned, and sends each write to the client right away:
//
//	return web.Stream(func(w io.Writer) error {
//		for _, step := range steps {
//			if _, err := fmt.Fprintln(w, step); err != nil {
//				return err
//			}
//		}
//
//		return nil
//	})
//
// A write fails once the client has gone, so returning the write's error
// stops the work. Any other error is reported, and the response ends
// abruptly, so the client can tell it was cut short.
//
// The response is text/plain unless you set the Content-Type header. The
// session is saved before the body is sent, so change it in the handler, not
// in produce.
func Stream(produce func(w io.Writer) error) *Response {
	res := newResponse("text/plain; charset=utf-8", nil)
	res.stream = func(w http.ResponseWriter, r *Request) {
		r.state.kernel.produce(w, r, res.status(), produce)
	}

	return unbuffered(res)
}

// StreamJSON returns a JSON array that is sent item by item, so a long list
// needn't fit in memory, such as a model query's LazyByID:
//
//	return web.StreamJSON(model.Query[models.User]().LazyByID(r, 500))
//
// An error from items is reported, as [Stream] reports one, and the
// response ends abruptly, so the client can tell the list was cut short.
// To wrap the array in an object, use a [JSONStream].
func StreamJSON[T any](items iter.Seq2[T, error]) *Response {
	return JSONStream[T]{Items: items}.Response()
}

// A JSONStream describes a JSON array that is sent item by item. For the
// defaults, [StreamJSON] is shorter.
type JSONStream[T any] struct {
	// Items yields the array's items. It runs once the handler has
	// returned.
	Items iter.Seq2[T, error]
	// Key wraps the array in an object under this key, as in
	// {"users":[...]}. Empty sends the array alone.
	Key string
}

// Response returns the stream as a response.
func (s JSONStream[T]) Response() *Response {
	open, end := "[", "]"
	if s.Key != "" {
		key, err := json.Marshal(s.Key)
		if err != nil {
			return Fail(fmt.Errorf("web: encoding a JSON stream's key: %w", err))
		}
		open, end = "{"+string(key)+":[", "]}"
	}

	res := Stream(func(w io.Writer) error {
		if _, err := io.WriteString(w, open); err != nil {
			return err
		}
		separator := ""
		for item, err := range s.Items {
			if err != nil {
				return err
			}
			encoded, err := json.Marshal(item)
			if err != nil {
				return fmt.Errorf("web: encoding a JSON stream's item: %w", err)
			}
			if _, err := fmt.Fprintf(w, "%s%s", separator, encoded); err != nil {
				return err
			}
			separator = ","
		}
		_, err := io.WriteString(w, end)

		return err
	})
	res.Header.Set("Content-Type", "application/json")

	return res
}

// unbuffered tells proxies such as nginx to pass each chunk on as it comes.
func unbuffered(res *Response) *Response {
	res.Header.Set("X-Accel-Buffering", "no")

	return res
}

// errClientGone marks a write that failed because the client left.
var errClientGone = errors.New("web: the client is no longer receiving the response")

// flusher sends each write to the client as it is made.
type flusher struct {
	mu      sync.Mutex
	w       http.ResponseWriter
	control *http.ResponseController
	wrote   time.Time
}

func (f *flusher) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	n, err := f.w.Write(p)
	if err == nil {
		err = f.control.Flush()
	}
	if err != nil {
		return n, fmt.Errorf("%w: %w", errClientGone, err)
	}
	f.wrote = time.Now()

	return n, nil
}

// produce sends a body that is made as it's sent. A failure part way can't
// become an error page, since the status has gone out, so it is reported
// and the connection is cut.
func (k *Kernel) produce(w http.ResponseWriter, r *Request, status int, produce func(w io.Writer) error) {
	defer func() {
		if value := recover(); value != nil {
			k.report(r, recovered(value), false, nil)
			panic(http.ErrAbortHandler)
		}
	}()

	w.WriteHeader(status)
	out := &flusher{w: w, control: http.NewResponseController(w)}
	out.control.Flush()

	err := produce(out)
	if err == nil || errors.Is(err, errClientGone) || r.Context().Err() != nil {
		return
	}

	k.report(r, err, false, nil)
	panic(http.ErrAbortHandler)
}

// An Event is one server-sent event.
type Event struct {
	// Name is the event the page listens for. When it is empty, the event
	// is named update, which the @laravel/stream hooks listen for.
	Name string
	// Data is the event's payload. A string or a []byte is sent as it is,
	// a [Partial] is rendered as HTML with the request's view functions,
	// and anything else is sent as JSON.
	Data any
	// ID sets the browser's last event ID, which it sends back when it
	// reconnects.
	ID string
}

// An EventStream describes a response of server-sent events. For the
// defaults, [Events] is shorter.
type EventStream struct {
	// Events yields the events to send. It runs once the handler has
	// returned, and should stop when the request's context is done.
	Events iter.Seq[Event]
	// KeepAlive is how often a comment is sent while no event is, so that
	// proxies keep the connection open. Zero means 15 seconds.
	KeepAlive time.Duration
	// End is sent once the events run out. Nil means an update event of
	// </stream>, which tells the @laravel/stream hooks the stream is done.
	End *Event
}

// Events returns a response that sends server-sent events over one
// long-lived connection, which the browser reads with EventSource:
//
//	return web.Events(func(yield func(web.Event) bool) {
//		for task := range tasks {
//			if !yield(web.Event{Name: "task-added", Data: task}) {
//				return
//			}
//		}
//	})
//
// The stream ends when the events run out, the client leaves, or the server
// shuts down.
func Events(events iter.Seq[Event]) *Response {
	return EventStream{Events: events}.Response()
}

// Response returns the stream as a response.
func (s EventStream) Response() *Response {
	res := newResponse("text/event-stream", nil)
	res.Header.Set("Cache-Control", "no-cache")
	res.stream = func(w http.ResponseWriter, r *Request) {
		r.state.kernel.produce(w, r, res.status(), func(w io.Writer) error {
			return s.send(w.(*flusher), r)
		})
	}

	return unbuffered(res)
}

func (s EventStream) send(out *flusher, r *Request) error {
	// A producer that waits for its next event can't see the server stop,
	// so stopping cancels the request, which the producer can see.
	if stop := r.state.kernel.Stop; stop != nil {
		ctx, done := context.WithCancel(r.Context())
		defer done()
		go func() {
			select {
			case <-stop:
				r.state.cancel()
			case <-ctx.Done():
			}
		}()
	}

	defer s.keepAlive(out)()

	for event := range s.Events {
		if r.Context().Err() != nil {
			return nil
		}
		if err := writeEvent(out, r, event); err != nil {
			return err
		}
	}

	switch {
	case r.Context().Err() != nil:
		return nil
	case s.End != nil:
		return writeEvent(out, r, *s.End)
	}

	return writeEvent(out, r, Event{Data: "</stream>"})
}

// keepAlive sends a comment whenever the stream has been quiet for the
// keep-alive interval. It returns a function that stops it.
func (s EventStream) keepAlive(out *flusher) (stop func()) {
	every := s.KeepAlive
	if every <= 0 {
		every = 15 * time.Second
	}

	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		ticker := time.NewTicker(every)
		defer ticker.Stop()

		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				out.mu.Lock()
				quiet := time.Since(out.wrote) >= every
				out.mu.Unlock()
				if quiet {
					if _, err := io.WriteString(out, ":\n\n"); err != nil {
						return
					}
				}
			}
		}
	}()

	return func() {
		close(done)
		<-finished
	}
}

// writeEvent sends one event. An event that can't be sent is reported and
// skipped, so one bad event doesn't end the stream.
func writeEvent(w io.Writer, r *Request, event Event) error {
	text, err := event.encode(r)
	if err != nil {
		r.Report(err)
		return nil
	}

	_, err = io.WriteString(w, text)

	return err
}

func (e Event) encode(r *Request) (string, error) {
	name := e.Name
	if name == "" {
		name = "update"
	}
	for field, value := range map[string]string{"name": name, "ID": e.ID} {
		if strings.ContainsAny(value, "\r\n\x00") {
			return "", fmt.Errorf("web: an event's %s can't contain line breaks: %q", field, value)
		}
	}

	var data string
	switch value := e.Data.(type) {
	case string:
		data = value
	case []byte:
		data = string(value)
	case Partial:
		html, err := r.renderView(value.View, value.Data)
		if err != nil {
			return "", fmt.Errorf("web: rendering an event's view: %w", err)
		}
		data = string(html)
	default:
		encoded, err := json.Marshal(value)
		if err != nil {
			return "", fmt.Errorf("web: encoding an event's data: %w", err)
		}
		data = string(encoded)
	}

	var text strings.Builder
	fmt.Fprintf(&text, "event: %s\n", name)
	// Browsers drop an event without data, so an empty one still gets a
	// data line.
	for line := range strings.SplitSeq(strings.ReplaceAll(strings.ReplaceAll(data, "\r\n", "\n"), "\r", "\n"), "\n") {
		fmt.Fprintf(&text, "data: %s\n", line)
	}
	if e.ID != "" {
		fmt.Fprintf(&text, "id: %s\n", e.ID)
	}
	text.WriteByte('\n')

	return text.String(), nil
}
