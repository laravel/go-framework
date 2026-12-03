package web

import "testing"

// BenchmarkResponseHook compares a public hook, which captures a stack for a
// failure location, with the internal hook that built-in builders use when
// they cannot fail.
func BenchmarkResponseHook(b *testing.B) {
	hook := func(*Request, *Response) error { return nil }

	b.Run("Then", func(b *testing.B) {
		res := newResponse("", nil)
		b.ReportAllocs()
		for b.Loop() {
			res.pending = nil
			res.origin = [4]uintptr{}
			res.Then(hook)
		}
	})
	b.Run("then", func(b *testing.B) {
		res := newResponse("", nil)
		b.ReportAllocs()
		for b.Loop() {
			res.pending = nil
			res.then(hook)
		}
	})
}
