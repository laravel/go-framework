package httpclient

import (
	"fmt"
	"io"

	"go.laravel.com/storage"
)

// limitedResponseBody returns a reader that fails with [storage.ErrTooLarge]
// once more than limit bytes are read. A limit of 0 or less returns body
// unchanged, so clients without [Client.MaxResponseSize] keep reading whole
// bodies.
func limitedResponseBody(body io.ReadCloser, limit int64) io.ReadCloser {
	if limit <= 0 {
		return body
	}

	return &limitedBody{ReadCloser: body, limit: limit}
}

// limitedBody caps the bytes read from an HTTP response body.
type limitedBody struct {
	io.ReadCloser
	limit int64
	read  int64
}

func (b *limitedBody) Read(p []byte) (int, error) {
	if b.read > b.limit {
		return 0, responseTooLarge(b.limit)
	}
	// Read at most one byte past the limit, so an over-limit body is detected
	// without buffering all of it.
	if room := b.limit - b.read + 1; int64(len(p)) > room {
		p = p[:room]
	}

	n, err := b.ReadCloser.Read(p)
	b.read += int64(n)
	if b.read > b.limit {
		return n, responseTooLarge(b.limit)
	}

	return n, err
}

// responseTooLarge wraps the shared [storage.ErrTooLarge] sentinel, so callers
// detect both this and [storage.Disk.GetWithLimit] failures with errors.Is.
func responseTooLarge(limit int64) error {
	return fmt.Errorf("%w: the response is larger than %d bytes", storage.ErrTooLarge, limit)
}
