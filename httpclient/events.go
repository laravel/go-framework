package httpclient

import (
	"bufio"
	"encoding/json/v2"
	"io"
	"iter"
	"strings"
)

// Event represents a single server-sent event decoded by [Events].
type Event struct {
	// Name is the event type from the "event:" field, or empty if omitted.
	Name string
	// Data holds the payload assembled from one or more "data:" fields joined
	// by newlines.
	Data string
	// ID is the most recent event identifier from an "id:" field, or empty if
	// none was sent.
	ID string
}

// JSON unmarshals the event's Data payload as T, returning any decoding error:
//
//	chunk, err := event.JSON[ChatChunk]()
func (e Event) JSON[T any]() (T, error) {
	var value T
	err := json.Unmarshal([]byte(e.Data), &value)

	return value, err
}

// Events returns an iterator that yields each complete server-sent [Event] from
// body, such as from a [Client.Stream] response:
//
//	res, err := httpclient.Token(key).JSON(payload).EnsureSuccessful().Stream(ctx, http.MethodPost, "https://api.openai.com/v1/chat/completions")
//	if err != nil {
//		return web.Fail(err)
//	}
//	defer res.Body.Close()
//
//	for event, err := range httpclient.Events(res.Body) {
//		if err != nil {
//			return web.Fail(err)
//		}
//		if event.Data == "[DONE]" {
//			break
//		}
//		// ...
//	}
//
// Events ignores SSE comments and any incomplete event at EOF. If reading body
// fails, Events yields the error once and stops.
func Events(body io.Reader) iter.Seq2[Event, error] {
	return func(yield func(Event, error) bool) {
		lines := bufio.NewScanner(body)
		lines.Buffer(nil, 1<<20)
		lines.Split(scanLines)

		var event Event
		var data strings.Builder
		for first := true; lines.Scan(); first = false {
			line := lines.Text()
			if first {
				line = strings.TrimPrefix(line, "\uFEFF")
			}
			if line == "" {
				if data.Len() > 0 {
					event.Data = strings.TrimSuffix(data.String(), "\n")
					if !yield(event, nil) {
						return
					}
				}
				event, data = Event{ID: event.ID}, strings.Builder{}
				continue
			}

			field, value, found := strings.Cut(line, ":")
			if found && field == "" {
				continue
			}
			value = strings.TrimPrefix(value, " ")
			switch field {
			case "event":
				event.Name = value
			case "data":
				data.WriteString(value + "\n")
			case "id":
				if !strings.ContainsRune(value, 0) {
					event.ID = value
				}
			}
		}
		if err := lines.Err(); err != nil {
			yield(Event{}, err)
		}
	}
}

// scanLines splits lines that end with \r\n, \n, or \r, as event streams
// may.
func scanLines(data []byte, atEOF bool) (int, []byte, error) {
	for i, b := range data {
		switch b {
		case '\n':
			return i + 1, data[:i], nil
		case '\r':
			// A \r at the end of what's arrived may be the start of \r\n...
			if i+1 == len(data) && !atEOF {
				return 0, nil, nil
			}
			if i+1 < len(data) && data[i+1] == '\n' {
				return i + 2, data[:i], nil
			}
			return i + 1, data[:i], nil
		}
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}

	return 0, nil, nil
}
