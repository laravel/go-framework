package httpclienttest

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"go.laravel.com/httpclient"
)

// An Answer is how a fake answers a request: a [Response], a [Sequence],
// [FailedConnection], or an [AnswerFunc].
type Answer interface {
	answer(req *Request) (Response, error)
}

// A Response is a fake response. [Status], [Text], and [JSON] make one.
type Response struct {
	status int
	header http.Header
	body   []byte
}

// Status returns an empty response with this status.
func Status(status int) Response {
	return Response{status: status, header: http.Header{}}
}

// Text returns a 200 with this body.
func Text(body string) Response {
	return Status(http.StatusOK).WithBody([]byte(body))
}

// JSON returns a 200 with body encoded as JSON. It panics when body can't
// be encoded.
func JSON(body any) Response {
	encoded, err := json.Marshal(body)
	if err != nil {
		panic(fmt.Sprintf("httpclienttest: the fake JSON body can't be encoded: %v", err))
	}

	return Status(http.StatusOK).WithHeader("Content-Type", "application/json").WithBody(encoded)
}

// WithStatus returns the response with another status.
func (r Response) WithStatus(status int) Response {
	r.status = status

	return r
}

// WithHeader returns the response with a header, in place of any earlier
// value.
func (r Response) WithHeader(name, value string) Response {
	header := r.header.Clone()
	if header == nil {
		header = http.Header{}
	}
	header.Set(name, value)
	r.header = header

	return r
}

// WithBody returns the response with another body.
func (r Response) WithBody(body []byte) Response {
	r.body = body

	return r
}

func (r Response) answer(*Request) (Response, error) {
	return r, nil
}

// FailedConnection returns an answer that fails to connect, as an
// unreachable host does. The request fails with a
// [*httpclient.ConnectionError].
func FailedConnection() Answer {
	return failedConnection{}
}

type failedConnection struct{}

func (failedConnection) answer(*Request) (Response, error) {
	return Response{}, errors.New("the connection failed (faked)")
}

// AnswerFunc answers each request with the answer it returns, for when
// the answer depends on the request:
//
//	httpclienttest.AnswerFunc(func(req *httpclienttest.Request) httpclienttest.Answer {
//		if req.HasHeader("Authorization", "Bearer secret") {
//			return httpclienttest.Status(200)
//		}
//		return httpclienttest.Status(401)
//	})
type AnswerFunc func(req *Request) Answer

func (f AnswerFunc) answer(req *Request) (Response, error) {
	return f(req).answer(req)
}

// A Sequence answers each request with the next of its answers.
type Sequence struct {
	mu        sync.Mutex
	answers   []Answer
	whenEmpty Answer
}

// NewSequence returns a sequence of these answers, such as one that fails
// twice and then succeeds:
//
//	httpclienttest.NewSequence(httpclienttest.FailedConnection(), httpclienttest.Status(503), httpclienttest.JSON(user))
//
// Once it runs out, its requests fail with [httpclient.ErrNotFaked],
// unless it has an answer for [Sequence.WhenEmpty].
func NewSequence(answers ...Answer) *Sequence {
	return &Sequence{answers: answers}
}

// WhenEmpty answers with answer once every other answer is used, in place
// of failing.
func (s *Sequence) WhenEmpty(answer Answer) *Sequence {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.whenEmpty = answer

	return s
}

func (s *Sequence) answer(req *Request) (Response, error) {
	next := s.next()
	if next == nil {
		return Response{}, fmt.Errorf("%w: the fake sequence for %s %s has no answers left: add more, or one for WhenEmpty", httpclient.ErrNotFaked, req.Method, req.URL)
	}

	return next.answer(req)
}

// next takes the sequence's next answer, which answers without the lock.
func (s *Sequence) next() Answer {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.answers) == 0 {
		return s.whenEmpty
	}
	next := s.answers[0]
	s.answers = s.answers[1:]

	return next
}
