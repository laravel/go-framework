package web

import (
	"net/http"
	"testing"
)

func BenchmarkEventEncode(b *testing.B) {
	r := newBenchmarkRequest(http.MethodGet, "/events", nil)

	for _, tc := range []struct {
		name  string
		event Event
	}{
		{"single", Event{Name: "task-updated", ID: "42", Data: "ready"}},
		{"multiline", Event{Name: "task-updated", ID: "42", Data: "line one\nline two\nline three"}},
		{"crlf", Event{Name: "task-updated", ID: "42", Data: "line one\r\nline two\rline three"}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := tc.event.encode(r); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
