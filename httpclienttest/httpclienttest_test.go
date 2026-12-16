package httpclienttest_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/date"
	"go.laravel.com/httpclient"
	"go.laravel.com/httpclienttest"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

// recorder is a testing.TB that keeps the failures reported to it.
type recorder struct {
	testing.TB
	failures []string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

// profile is a handler that shows a GitHub user's name.
func profile(r *web.Request) *web.Response {
	res, err := httpclient.Token("secret").EnsureSuccessful().Get(r, "https://api.github.com/users/"+r.URL.Query().Get("login"))
	if err != nil {
		return web.Fail(err)
	}
	type githubUser struct {
		Name string `json:"name"`
	}
	user, err := res.JSON[githubUser]()
	if err != nil {
		return web.Fail(err)
	}

	return web.Text(user.Name)
}

// syncProfile is a job that fetches a GitHub user with the application's
// client.
type syncProfile struct {
	Login string
}

func (j syncProfile) Handle(ctx context.Context) error {
	_, err := httpclient.BaseURL("https://api.github.com").AcceptJSON().EnsureSuccessful().Get(ctx, "/users/"+j.Login)

	return err
}

func app(t testing.TB) *laraveltest.Client {
	return laraveltest.New(t, laravel.Options{Jobs: []any{syncProfile{}}, Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
		route.Get("/profile", profile)
	}}})
}

func TestEachApplicationHasItsOwnFake(t *testing.T) {
	for _, name := range []string{"Taylor Otwell", "Abigail Otwell", "Jess Archer"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := app(t)
			github := httpclienttest.New(client).Respond("api.github.com/users/*", httpclienttest.JSON(map[string]string{"name": name}))

			for range 5 {
				client.Get("/profile?login=x").AssertOK().AssertSee(name)
			}

			github.AssertSentCount(5)
			github.AssertSent(func(req *httpclienttest.Request) bool {
				return req.Method == http.MethodGet && req.URL == "https://api.github.com/users/x" && req.HasHeader("Authorization", "Bearer secret")
			})
		})
	}
}

func TestTheFirstMatchingPatternAnswers(t *testing.T) {
	client := app(t)
	fake := httpclienttest.New(client).
		Respond("api.stripe.com/*", httpclienttest.JSON(map[string]string{"error": "card_declined"}).WithStatus(402).WithHeader("X-Request-Id", "abc")).
		Respond("example.com/health", httpclienttest.Status(503)).
		Respond("example.com/users/*/posts", httpclienttest.Text("posts")).
		Respond("*", httpclienttest.Text("Hello World"))

	tests := []struct {
		url    string
		status int
		body   string
	}{
		{"https://api.stripe.com/v1/charges", 402, `{"error":"card_declined"}`},
		{"https://example.com/health/", 503, ""},
		{"https://example.com/users/1/posts", 200, "posts"},
		{"https://example.com/users/1/posts/2", 200, "Hello World"},
	}
	for _, test := range tests {
		res, err := httpclient.Get(client.Context(), test.url)
		if err != nil || res.Status != test.status || res.Text() != test.body {
			t.Errorf("%s: got %v %q, %v; want %d %q", test.url, res.Status, res.Text(), err, test.status, test.body)
		}
	}

	records := fake.Recorded()
	if records[0].Response.Header.Get("X-Request-Id") != "abc" || records[0].Response.Status != 402 {
		t.Errorf("recorded %+v", records[0].Response)
	}
}

func TestPatternsMatchTheURLWithItsEscapesDecoded(t *testing.T) {
	client := app(t)
	httpclienttest.New(client).
		Respond("example.com/customers/vip@example.com", httpclienttest.Text("vip")).
		Respond("example.com/customers/*", httpclienttest.Status(404))

	res, err := httpclient.URLParameters("email", "vip@example.com").Get(client.Context(), "https://example.com/customers/{email}")

	if err != nil || res.Status != 200 || res.Text() != "vip" {
		t.Errorf("got %v %q, %v; want 200 \"vip\"", res.Status, res.Text(), err)
	}
}

func TestUnmatchedRequestsGetAnEmptyOKUnlessPrevented(t *testing.T) {
	client := app(t)
	httpclienttest.New(client)
	res, err := httpclient.Get(client.Context(), "https://example.com")
	if err != nil || res.Status != 200 || len(res.Body) != 0 {
		t.Errorf("got %v, %v, want an empty 200", res, err)
	}

	other := app(t)
	prevented := httpclienttest.New(other).PreventStrayRequests()
	_, err = httpclient.Retry(3).Post(other.Context(), "https://example.com/users")

	if !errors.Is(err, httpclient.ErrNotFaked) || !strings.Contains(err.Error(), "no fake matches POST https://example.com/users") {
		t.Errorf("err = %v, want a stray request error", err)
	}
	prevented.AssertNothingSent()
}

func TestAllowedStrayRequestsReachTheNetwork(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Write(append([]byte("real "), body...))
	}))
	t.Cleanup(server.Close)
	client := app(t)
	fake := httpclienttest.New(client).PreventStrayRequests().AllowStrayRequests(server.URL + "/*")

	res, err := httpclient.JSON("hi").Post(client.Context(), server.URL+"/echo")

	if err != nil || res.Text() != `real "hi"` {
		t.Errorf("got %q, %v", res.Text(), err)
	}
	fake.AssertSent(func(req *httpclienttest.Request) bool { return string(req.Body) == `"hi"` })
}

func TestSequencesAnswerInTurnAndRetriesDontWait(t *testing.T) {
	client := app(t)
	fake := httpclienttest.New(client).Respond("api.github.com/*", httpclienttest.NewSequence(
		httpclienttest.FailedConnection(),
		httpclienttest.Status(503),
		httpclienttest.JSON(map[string]string{"login": "taylorotwell"}),
	))

	started := time.Now()
	res, err := httpclient.Retry(3, time.Minute).Get(client.Context(), "https://api.github.com/user")
	if err != nil || res.Text() != `{"login":"taylorotwell"}` {
		t.Fatalf("got %v, %v", res, err)
	}
	if elapsed := time.Since(started); elapsed > 10*time.Second {
		t.Errorf("the faked retries waited %s", elapsed)
	}
	fake.AssertSentCount(3)
	if records := fake.Recorded(); records[0].Response != nil || records[1].Response.Status != 503 {
		t.Errorf("recorded %+v", records)
	}

	_, err = httpclient.Get(client.Context(), "https://api.github.com/user")
	if !errors.Is(err, httpclient.ErrNotFaked) || !strings.Contains(err.Error(), "has no answers left") {
		t.Errorf("err = %v, want the sequence to run out", err)
	}
}

func TestEmptySequencesMayKeepAnswering(t *testing.T) {
	client := app(t)
	httpclienttest.New(client).Respond("*", httpclienttest.NewSequence(httpclienttest.Text("first")).WhenEmpty(httpclienttest.Status(404)))

	var statuses []int
	for range 3 {
		res, err := httpclient.Get(client.Context(), "https://example.com")
		if err != nil {
			t.Fatal(err)
		}
		statuses = append(statuses, res.Status)
	}

	if diff := cmp.Diff([]int{200, 404, 404}, statuses); diff != "" {
		t.Errorf("statuses (-want +got):\n%s", diff)
	}
}

func TestFailedConnectionsAreConnectionErrors(t *testing.T) {
	client := app(t)
	httpclienttest.New(client).Respond("api.github.com/*", httpclienttest.FailedConnection())

	_, err := httpclient.Get(client.Context(), "https://api.github.com/user")

	var failed *httpclient.ConnectionError
	if !errors.As(err, &failed) || failed.URL != "https://api.github.com/user" {
		t.Errorf("err = %v, want a connection error", err)
	}
}

func TestAnswerFuncsSeeTheRequest(t *testing.T) {
	client := app(t)
	httpclienttest.New(client).Respond("api.example.com/*", httpclienttest.AnswerFunc(func(req *httpclienttest.Request) httpclienttest.Answer {
		if req.HasHeader("Authorization", "Bearer secret") {
			return httpclienttest.Status(200)
		}
		return httpclienttest.Status(401)
	}))

	allowed, _ := httpclient.Token("secret").Get(client.Context(), "https://api.example.com/user")
	refused, _ := httpclient.Get(client.Context(), "https://api.example.com/user")

	if allowed.Status != 200 || refused.Status != 401 {
		t.Errorf("statuses = %d, %d, want 200, 401", allowed.Status, refused.Status)
	}
}

func TestRequestsShowTheirData(t *testing.T) {
	app := app(t)
	fake := httpclienttest.New(app)
	ctx := app.Context()
	client := httpclient.BaseURL("https://example.com/v1")

	client.JSON(map[string]any{"name": "Taylor", "age": 40}).Post(ctx, "/users")
	client.Form(url.Values{"name": {"Sara"}}).Query(url.Values{"page": {"2"}}).Post(ctx, "/users")
	client.Attach("report", httpclient.AttachData([]byte("%PDF"), "q3.pdf")).Form(url.Values{"quarter": {"Q3"}}).Post(ctx, "/reports")

	sent := fake.Sent()
	type userPayload struct {
		Age int `json:"age"`
	}
	if decoded, err := sent[0].JSON[userPayload](); err != nil || decoded.Age != 40 || sent[0].Data()["name"] != "Taylor" {
		t.Errorf("JSON request: %+v, %v", sent[0].Data(), err)
	}
	if sent[1].URL != "https://example.com/v1/users?page=2" || sent[1].Data()["name"] != "Sara" {
		t.Errorf("form request: %s %+v", sent[1].URL, sent[1].Data())
	}
	if !sent[2].HasFile("report", "q3.pdf") || sent[2].Data()["quarter"] != "Q3" || string(sent[2].Files[0].Contents) != "%PDF" || sent[2].Files[0].ContentType != "application/pdf" {
		t.Errorf("multipart request: %+v %+v", sent[2].Data(), sent[2].Files)
	}
}

func TestFailedAssertionsListTheRequests(t *testing.T) {
	failing := &recorder{TB: t}
	client := app(failing)
	fake := httpclienttest.New(client)
	httpclient.Get(client.Context(), "https://example.com/users")
	httpclient.Delete(client.Context(), "https://example.com/users/1")

	fake.AssertSent(func(req *httpclienttest.Request) bool { return req.Method == http.MethodPost })
	fake.AssertNotSent(func(req *httpclienttest.Request) bool { return req.Method == http.MethodDelete })
	fake.AssertSentCount(1)
	fake.AssertNothingSent()

	sent := "  GET https://example.com/users\n  DELETE https://example.com/users/1"
	want := []string{
		"httpclienttest: expected a matching request to be sent, but none was. Sent:\n" + sent,
		"httpclienttest: expected no matching request to be sent, but DELETE https://example.com/users/1 was. Sent:\n" + sent,
		"httpclienttest: expected 1 requests to be sent, but 2 were. Sent:\n" + sent,
		"httpclienttest: expected no requests to be sent, but 2 were. Sent:\n" + sent,
	}
	if diff := cmp.Diff(want, failing.failures); diff != "" {
		t.Errorf("failures (-want +got):\n%s", diff)
	}
}

func TestTheApplicationsClientMayBeConfigured(t *testing.T) {
	var statuses []int
	client := laraveltest.New(t, laravel.Options{
		Config: laraveltest.Config(),
		HTTP: func(client *httpclient.Client) *httpclient.Client {
			return client.UserAgent("Acme/1.0").AfterResponse(func(res *httpclient.Response) { statuses = append(statuses, res.Status) })
		},
		Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) { route.Get("/profile", profile) }},
	})
	fake := httpclienttest.New(client).Respond("*", httpclienttest.JSON(map[string]string{"name": "Taylor Otwell"}))

	client.Get("/profile?login=taylor").AssertOK()

	fake.AssertSent(func(req *httpclienttest.Request) bool { return req.HasHeader("User-Agent", "Acme/1.0") })
	if !cmp.Equal(statuses, []int{200}) {
		t.Errorf("the hook saw %v", statuses)
	}
}

func TestJobsAndTestsSendWithTheApplicationsFake(t *testing.T) {
	client := app(t)
	github := httpclienttest.New(client).
		Respond("api.github.com/users/taylorotwell", httpclienttest.JSON(map[string]any{"login": "taylorotwell"})).
		Respond("api.github.com/users/missing", httpclienttest.Status(404))

	client.Attempt(syncProfile{Login: "taylorotwell"}).AssertSucceeded()
	client.Attempt(syncProfile{Login: "missing"}).AssertFailed()
	res, err := httpclient.Get(client.Context(), "https://api.github.com/users/taylorotwell")
	if err != nil || res.Status != 200 {
		t.Fatalf("got %v, %v", res, err)
	}

	github.AssertSentCount(3)
	github.AssertSent(func(req *httpclienttest.Request) bool {
		return req.URL == "https://api.github.com/users/missing" && req.HasHeader("Accept", "application/json")
	})
}

func TestSendingWithoutTheApplicationsContextPanics(t *testing.T) {
	defer func() {
		if p := fmt.Sprint(recover()); !strings.HasPrefix(p, "httpclient.Post needs the application's context") {
			t.Errorf("got the panic %q", p)
		}
	}()

	_, _ = httpclient.JSON(map[string]string{"text": "down"}).Post(t.Context(), "https://alerts.example.com")
}

func TestStreamedFakesCarryEvents(t *testing.T) {
	client := app(t)
	httpclienttest.New(client).Respond("api.openai.com/*", httpclienttest.Text("data: Hel\n\ndata: lo!\n\ndata: [DONE]\n\n").WithHeader("Content-Type", "text/event-stream"))

	res, err := httpclient.Stream(client.Context(), http.MethodPost, "https://api.openai.com/v1/chat/completions")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()

	var data []string
	for event, err := range httpclient.Events(res.Body) {
		if err != nil {
			t.Fatal(err)
		}
		data = append(data, event.Data)
	}
	if diff := cmp.Diff([]string{"Hel", "lo!", "[DONE]"}, data); diff != "" || res.Header.Get("Content-Type") != "text/event-stream" {
		t.Errorf("events (-want +got):\n%s", diff)
	}
}

func TestFakedRetriesStopAtTheTotalTimeoutAsRealOnesDo(t *testing.T) {
	client := app(t)
	fake := httpclienttest.New(client).Respond("*", httpclienttest.Status(503).WithHeader("Retry-After", "2"))

	_, err := httpclient.EnsureSuccessful().Retry(5, 100*time.Millisecond).TotalTimeout(3*time.Second).Get(client.Context(), "https://example.com")

	if err == nil {
		t.Fatal("the request succeeded, want the 503")
	}
	// The first 2-second wait fits in 3 seconds, and a second one doesn't.
	fake.AssertSentCount(2)
}

func TestRetryAfterReadsADateAgainstTheApplicationsClock(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{Config: laraveltest.Config()}).Travel(48 * time.Hour).FreezeSecond()
	fake := httpclienttest.New(client)
	ctx := client.Context()
	later := date.Now(ctx).Add(time.Hour).UTC().Format(http.TimeFormat)
	fake.Respond("example.com/date", httpclienttest.Status(503).WithHeader("Retry-After", later)).
		Respond("example.com/seconds", httpclienttest.Status(429).WithHeader("Retry-After", "120")).
		Respond("example.com/error", httpclienttest.Status(500).WithHeader("Retry-After", "120"))

	for path, want := range map[string]time.Duration{"date": time.Hour, "seconds": 2 * time.Minute} {
		res, err := httpclient.Get(ctx, "https://example.com/"+path)
		if err != nil {
			t.Fatal(err)
		}
		if wait, ok := res.RetryAfter(ctx); !ok || wait != want {
			t.Errorf("%s: RetryAfter = %s, %v; want %s", path, wait, ok, want)
		}
	}
	res, err := httpclient.Get(ctx, "https://example.com/error")
	if err != nil {
		t.Fatal(err)
	}
	if wait, ok := res.RetryAfter(ctx); ok {
		t.Errorf("a 500's RetryAfter = %s, want none", wait)
	}
}

// fatalRecorder is a testing.TB whose Fatalf records the failure and
// stops the goroutine, as a real test's does.
type fatalRecorder struct {
	testing.TB
	fatal string
}

func (r *fatalRecorder) Fatalf(format string, args ...any) {
	r.fatal = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func TestASecondFakeFailsTheTestRatherThanReplacingTheFirst(t *testing.T) {
	rec := &fatalRecorder{TB: t}
	client := app(rec)
	github := httpclienttest.New(client).Respond("api.github.com/*", httpclienttest.Text("github"))

	done := make(chan struct{})
	go func() {
		defer close(done)
		httpclienttest.New(client).Respond("*", httpclienttest.Text("stripe"))
	}()
	<-done

	if !strings.Contains(rec.fatal, "httpclienttest.New: the application under test has this kind of fake already") || !strings.Contains(rec.fatal, "Respond") {
		t.Errorf("the second fake failed with %q, want it to say to give the first a pattern for each API", rec.fatal)
	}
	res, err := httpclient.Get(client.Context(), "https://api.github.com/user")
	if err != nil || res.Text() != "github" {
		t.Errorf("got %v, %v, want the first fake's answer", res, err)
	}
	github.AssertSentCount(1)
}

func TestFailedAssertionsShowWhatEachRequestSent(t *testing.T) {
	failing := &recorder{TB: t}
	client := app(failing)
	fake := httpclienttest.New(client)
	httpclient.JSON(map[string]any{"name": "Taylor"}).Post(client.Context(), "https://example.com/users")
	httpclient.Form(url.Values{"name": {"Sara"}}).Post(client.Context(), "https://example.com/users")
	httpclient.Attach("report", httpclient.AttachData([]byte("%PDF"), "q3.pdf")).Post(client.Context(), "https://example.com/reports")

	fake.AssertSent(func(*httpclienttest.Request) bool { return false })

	want := []string{
		"httpclienttest: expected a matching request to be sent, but none was. Sent:\n" +
			"  POST https://example.com/users {\"name\":\"Taylor\"}\n" +
			"  POST https://example.com/users name=Sara\n" +
			"  POST https://example.com/reports file report=\"q3.pdf\"",
	}
	if diff := cmp.Diff(want, failing.failures); diff != "" {
		t.Errorf("failures (-want +got):\n%s", diff)
	}
}
