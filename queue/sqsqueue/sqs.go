// Package sqsqueue keeps a queue's jobs in Amazon SQS, and in Laravel
// Cloud's managed queues, which are SQS queues. An application gets an sqs
// connection from config.Queue.Connections, and a cloud connection on
// Laravel Cloud, without installing anything.
//
// A job's attempts are its message's receive count, which SQS keeps only
// approximately, so a job may now and then run once more or once less than
// its Tries. A release hides the message for its delay, at most until
// 12 hours after it was received, so the job keeps its place and its
// count. SQS delays a message at most 15 minutes, so a longer delay is sent
// in hops of up to 15 minutes: each message wraps its payload in an
// envelope that holds the time the delay ends.
//
// A FIFO queue, whose name ends in .fifo, runs each message group's jobs
// one at a time, in order. It can't delay a new message, and a delayed job
// would hold up its whole group, so dispatching one fails.
//
// An SQS message holds at most 1 MiB. With overflow on, a larger payload
// goes into the application's cache for 14 days, and the message carries
// its key.
package sqsqueue

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/laravel/go-framework/cache"
	"github.com/laravel/go-framework/config"
	"github.com/laravel/go-framework/internal/aws"
	"github.com/laravel/go-framework/queue"
)

const (
	// maxDelay is the longest SQS delays a message.
	maxDelay = 15 * time.Minute
	// maxVisibility is the longest SQS hides a received message, counted
	// from when it was received.
	maxVisibility = 12 * time.Hour
	// maxMessage is the largest message body SQS accepts, in bytes.
	maxMessage = 1024 * 1024
	// maxBatch is the most messages SQS takes in one batch.
	maxBatch = 10

	overflowPrefix = "laravel:sqs-payloads:"
	overflowTTL    = 14 * 24 * time.Hour
)

// Options are what a driver needs besides its configuration.
type Options struct {
	// Cache keeps the payloads too large for SQS, when the connection's
	// Overflow is set. Use a store that every process shares.
	Cache *cache.Cache
	// Logger receives the driver's warnings. Nil means [slog.Default].
	Logger *slog.Logger
	// Client sends the requests to SQS. Nil means [http.DefaultClient].
	Client *http.Client
}

// Driver keeps jobs in SQS queues. Laravel doesn't create the queues, so
// create them in AWS first.
type Driver struct {
	cfg         config.SQS
	endpoint    string
	region      func() string
	credentials aws.Provider
	options     Options

	mu   sync.Mutex
	urls map[string]string
}

// New returns a driver for the SQS queues that cfg describes. Without keys
// in cfg.Credentials, it signs requests with the default AWS credential
// chain, such as a container's role.
func New(cfg config.SQS, options Options) *Driver {
	options.Logger = cmp.Or(options.Logger, slog.Default())
	options.Client = cmp.Or(options.Client, http.DefaultClient)

	return &Driver{
		cfg:         cfg,
		endpoint:    strings.TrimRight(cfg.Endpoint, "/"),
		region:      aws.Region(cfg.Region, cfg.Endpoint),
		credentials: aws.CredentialsFor(cfg.Credentials),
		options:     options,
		urls:        map[string]string{},
	}
}

func (d *Driver) Push(ctx context.Context, queue string, payload []byte, delay time.Duration) error {
	url, err := d.url(ctx, queue)
	if err != nil {
		return err
	}
	e, dedup := grouped(payload)

	return d.send(ctx, url, e, delay, dedup)
}

// PushBulk sends the jobs in order, in batches of up to 10 messages and
// 1 MiB. It stops at the first batch that SQS doesn't take in full, so no
// job arrives ahead of one that wasn't sent.
func (d *Driver) PushBulk(ctx context.Context, queue string, payloads [][]byte) error {
	url, err := d.url(ctx, queue)
	if err != nil {
		return err
	}
	messages := make([]message, len(payloads))
	for i, payload := range payloads {
		e, dedup := grouped(payload)
		if messages[i], err = d.message(ctx, url, e, 0, dedup); err != nil {
			return err
		}
	}

	for len(messages) > 0 {
		var entries []map[string]any
		size := 0
		for len(messages) > 0 && len(entries) < maxBatch && (len(entries) == 0 || size+len(messages[0].body) <= maxMessage) {
			m := messages[0]
			messages = messages[1:]
			size += len(m.body)
			entries = append(entries, m.fields(map[string]any{"Id": strconv.Itoa(len(entries))}))
		}
		var sent struct {
			Failed []struct{ Code, Message string } `json:"Failed"`
		}
		if err := d.call(ctx, "SendMessageBatch", map[string]any{"QueueUrl": url, "Entries": entries}, &sent); err != nil {
			return failure("send jobs to", url, err)
		}
		if len(sent.Failed) > 0 {
			return fmt.Errorf("sqsqueue: SQS refused %d of the jobs sent to the queue %s: %s %s", len(sent.Failed), url, sent.Failed[0].Code, sent.Failed[0].Message)
		}
	}

	return nil
}

func (d *Driver) Reserve(ctx context.Context, queues []string) (queue.Reserved, error) {
	for _, name := range queues {
		job, err := d.receive(ctx, name)
		if job != nil || err != nil {
			return job, err
		}
	}

	return nil, nil
}

// Clear purges the queue, which SQS allows once a minute, and returns how
// many jobs SQS counted on it.
func (d *Driver) Clear(ctx context.Context, queue string) (int64, error) {
	sizes, err := d.Sizes(ctx, queue)
	if err != nil {
		return 0, err
	}
	url, err := d.url(ctx, queue)
	if err != nil {
		return 0, err
	}
	if err := d.call(ctx, "PurgeQueue", map[string]any{"QueueUrl": url}, nil); err != nil {
		return 0, failure("purge", url, err)
	}

	return sizes.Total(), nil
}

// Sizes returns SQS's approximate counts. SQS doesn't say when the oldest
// pending job was dispatched.
func (d *Driver) Sizes(ctx context.Context, name string) (queue.Sizes, error) {
	url, err := d.url(ctx, name)
	if err != nil {
		return queue.Sizes{}, err
	}
	var got struct {
		Attributes map[string]string `json:"Attributes"`
	}
	in := map[string]any{"QueueUrl": url, "AttributeNames": []string{"ApproximateNumberOfMessages", "ApproximateNumberOfMessagesDelayed", "ApproximateNumberOfMessagesNotVisible"}}
	if err := d.call(ctx, "GetQueueAttributes", in, &got); err != nil {
		return queue.Sizes{}, failure("count the jobs on", url, err)
	}
	count := func(name string) int64 {
		n, _ := strconv.ParseInt(got.Attributes[name], 10, 64)
		return n
	}

	return queue.Sizes{
		Pending:  count("ApproximateNumberOfMessages"),
		Delayed:  count("ApproximateNumberOfMessagesDelayed"),
		Reserved: count("ApproximateNumberOfMessagesNotVisible"),
	}, nil
}

// url returns the queue's URL: the name when it is one, the prefix, the
// name, and the suffix, or the URL SQS has for the name.
func (d *Driver) url(ctx context.Context, queue string) (string, error) {
	if strings.HasPrefix(queue, "https://") || strings.HasPrefix(queue, "http://") {
		return queue, nil
	}
	name := queue + d.cfg.Suffix
	if base, ok := strings.CutSuffix(queue, ".fifo"); ok {
		name = base + d.cfg.Suffix + ".fifo"
	}
	if prefix := strings.TrimRight(d.cfg.Prefix, "/"); prefix != "" {
		return prefix + "/" + name, nil
	}

	d.mu.Lock()
	url, ok := d.urls[name]
	d.mu.Unlock()
	if ok {
		return url, nil
	}
	var got struct {
		QueueURL string `json:"QueueUrl"`
	}
	if err := d.call(ctx, "GetQueueUrl", map[string]any{"QueueName": name}, &got); err != nil {
		return "", failure("find the URL of", name, err)
	}
	d.mu.Lock()
	d.urls[name] = got.QueueURL
	d.mu.Unlock()

	return got.QueueURL, nil
}

// send sends a job's envelope to the queue at url, available after delay.
func (d *Driver) send(ctx context.Context, url string, e envelope, delay time.Duration, dedup string) error {
	m, err := d.message(ctx, url, e, delay, dedup)
	if err != nil {
		return err
	}
	if err := d.call(ctx, "SendMessage", m.fields(map[string]any{"QueueUrl": url}), nil); err != nil {
		return failure("send a job to", url, err)
	}

	return nil
}

// A message is an envelope ready to send.
type message struct {
	body         string
	delaySeconds int64
	group, dedup string
}

func (m message) fields(fields map[string]any) map[string]any {
	fields["MessageBody"] = m.body
	if m.delaySeconds > 0 {
		fields["DelaySeconds"] = m.delaySeconds
	}
	if m.group != "" {
		fields["MessageGroupId"] = m.group
	}
	if m.dedup != "" {
		fields["MessageDeduplicationId"] = m.dedup
	}

	return fields
}

func (d *Driver) message(ctx context.Context, url string, e envelope, delay time.Duration, dedup string) (message, error) {
	fifo := strings.HasSuffix(url, ".fifo")
	secs := seconds(delay)
	if fifo && secs > 0 {
		return message{}, fmt.Errorf("sqsqueue: the SQS FIFO queue %s can't delay jobs, since a delayed job would hold up every job behind it in its group: dispatch delayed jobs to a standard queue", url)
	}
	e.AvailableAt = 0
	if secs > seconds(maxDelay) {
		e.AvailableAt = time.Now().Unix() + secs
	}
	body, err := json.Marshal(e)
	if err != nil {
		return message{}, err
	}
	if len(body) > maxMessage || d.cfg.OverflowAlways {
		if body, err = d.overflow(ctx, e, len(body)); err != nil {
			return message{}, err
		}
	}

	m := message{body: string(body), delaySeconds: min(secs, seconds(maxDelay)), group: e.Group}
	if fifo {
		m.group = cmp.Or(m.group, url[strings.LastIndex(url, "/")+1:])
		m.dedup = cmp.Or(dedup, rand.Text())
	}

	return m, nil
}

// overflow puts the envelope's payload in the cache, and returns the
// envelope that holds its key.
func (d *Driver) overflow(ctx context.Context, e envelope, size int) ([]byte, error) {
	if e.Cached {
		return json.Marshal(e)
	}
	if !d.cfg.Overflow && !d.cfg.OverflowAlways {
		return nil, fmt.Errorf("sqsqueue: the job is %d bytes, more than an SQS message holds: set SQS_OVERFLOW_ENABLED=true to keep large payloads in the cache", size)
	}
	if d.options.Cache == nil {
		return nil, errors.New("sqsqueue: the job is too large for SQS, and the driver has no cache to keep it in")
	}
	key := overflowPrefix + rand.Text()
	if err := d.options.Cache.Put(ctx, key, *e.Payload, overflowTTL); err != nil {
		return nil, err
	}
	e.Payload, e.Cached = &key, true

	return json.Marshal(e)
}

// opened is a received message: a job that's due, or an envelope whose
// delay hasn't ended, which goes back for wait.
type opened struct {
	payload  []byte
	attempts int

	early *envelope
	wait  time.Duration
}

func (d *Driver) open(ctx context.Context, body string, received int) (opened, error) {
	e := read(body)
	if now := time.Now().Unix(); e.AvailableAt > now {
		return opened{early: &e, wait: time.Duration(e.AvailableAt-now) * time.Second}, nil
	}
	payload := *e.Payload
	if e.Cached {
		if d.options.Cache == nil {
			return opened{}, errors.New("sqsqueue: the job's payload is in the cache, and the driver has no cache")
		}
		cached, ok, err := d.options.Cache.Get[string](ctx, payload)
		if err != nil {
			return opened{}, err
		}
		if !ok {
			d.options.Logger.WarnContext(ctx, "a queued job's payload is missing from the cache", "key", payload)
		}
		payload = cached
	}

	return opened{payload: []byte(payload), attempts: max(received, 1)}, nil
}

type receivedMessage struct {
	MessageID     string            `json:"MessageId"`
	ReceiptHandle string            `json:"ReceiptHandle"`
	Body          string            `json:"Body"`
	Attributes    map[string]string `json:"Attributes"`
}

func (d *Driver) receive(ctx context.Context, name string) (*job, error) {
	url, err := d.url(ctx, name)
	if err != nil {
		return nil, err
	}
	for {
		var got struct {
			Messages []receivedMessage `json:"Messages"`
		}
		in := map[string]any{
			"QueueUrl": url, "MaxNumberOfMessages": 1, "VisibilityTimeout": int64(queue.Lease / time.Second),
			"MessageSystemAttributeNames": []string{"ApproximateReceiveCount"}, "AttributeNames": []string{"ApproximateReceiveCount"},
		}
		if err := d.call(ctx, "ReceiveMessage", in, &got); err != nil {
			return nil, failure("receive a job from", url, err)
		}
		if len(got.Messages) == 0 {
			return nil, nil
		}
		m := got.Messages[0]
		received, _ := strconv.Atoi(m.Attributes["ApproximateReceiveCount"])
		o, err := d.open(ctx, m.Body, received)
		if err != nil {
			return nil, err
		}
		if o.early == nil {
			return &job{driver: d, url: url, receipt: m.ReceiptHandle, queue: name, payload: o.payload, attempts: o.attempts, received: time.Now()}, nil
		}
		// The hop finishes when the worker stops, so it doesn't send a copy
		// and keep the message.
		hop := context.WithoutCancel(ctx)
		if err := d.send(hop, url, *o.early, o.wait, ""); err != nil {
			return nil, err
		}
		if _, err := d.remove(hop, url, m.ReceiptHandle); err != nil {
			return nil, err
		}
	}
}

// hide hides the message for secs, and reports whether the receipt was
// still the worker's.
func (d *Driver) hide(ctx context.Context, url, receipt string, secs int64) (bool, error) {
	err := d.call(ctx, "ChangeMessageVisibility", map[string]any{"QueueUrl": url, "ReceiptHandle": receipt, "VisibilityTimeout": secs}, nil)
	if lost(err) {
		return false, nil
	}
	if err != nil {
		return false, failure("change a job's visibility on", url, err)
	}

	return true, nil
}

func (d *Driver) remove(ctx context.Context, url, receipt string) (bool, error) {
	err := d.call(ctx, "DeleteMessage", map[string]any{"QueueUrl": url, "ReceiptHandle": receipt}, nil)
	if lost(err) {
		return false, nil
	}
	if err != nil {
		return false, failure("delete a job from", url, err)
	}

	return true, nil
}

// releasedFor is how long to hide a released message, in whole seconds:
// its delay, up to the end of the 12 hours SQS lets a message stay hidden
// after it was received, held ago.
func (d *Driver) releasedFor(ctx context.Context, delay, held time.Duration) int64 {
	// A second more than held covers the time the receipt took to arrive.
	left := max(seconds(maxVisibility)-seconds(held)-1, 0)
	secs := seconds(delay)
	if secs > left {
		d.options.Logger.WarnContext(ctx, "SQS hides a released job for at most 12 hours after it was received, so it's available sooner than its delay", "seconds", secs)
	}

	return min(secs, left)
}

type job struct {
	driver   *Driver
	url      string
	receipt  string
	queue    string
	payload  []byte
	attempts int
	received time.Time
}

func (j *job) Queue() string   { return j.queue }
func (j *job) Payload() []byte { return j.payload }
func (j *job) Attempts() int   { return j.attempts }

func (j *job) Renew(ctx context.Context) (bool, error) {
	return j.driver.hide(ctx, j.url, j.receipt, int64(queue.Lease/time.Second))
}

func (j *job) Delete(ctx context.Context) (bool, error) {
	return j.driver.remove(ctx, j.url, j.receipt)
}

// Release hides the message for the delay, so the job keeps its place,
// and a FIFO queue's group waits for it.
func (j *job) Release(ctx context.Context, delay time.Duration) (bool, error) {
	return j.driver.hide(ctx, j.url, j.receipt, j.driver.releasedFor(ctx, delay, time.Since(j.received)))
}

// An envelope wraps a job's payload in an SQS message.
type envelope struct {
	// Payload is the job's payload, or its key in the cache when Cached.
	Payload     *string `json:"payload"`
	Cached      bool    `json:"cached,omitzero"`
	Group       string  `json:"group,omitzero"`
	AvailableAt int64   `json:"available_at,omitzero"`
}

// grouped wraps payload, with the message group and deduplication ID its
// dispatch gave it.
func grouped(payload []byte) (envelope, string) {
	var grouping struct {
		Group           string `json:"group"`
		DeduplicationID string `json:"deduplication_id"`
	}
	_ = json.Unmarshal(payload, &grouping)
	body := string(payload)

	return envelope{Payload: &body, Group: grouping.Group}, grouping.DeduplicationID
}

// read reads a message's body. A body that isn't an envelope, such as one
// another application sent, is a payload.
func read(body string) envelope {
	var e envelope
	if json.Unmarshal([]byte(body), &e) != nil || e.Payload == nil {
		return envelope{Payload: &body}
	}

	return e
}

// seconds rounds d up to whole seconds, so a job never runs early.
func seconds(d time.Duration) int64 {
	return int64((max(d, 0) + time.Second - 1) / time.Second)
}

// An apiError is an error SQS answered with.
type apiError struct {
	status        int
	code, message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("%s (HTTP %d): %s", e.code, e.status, e.message)
}

// call sends one request of SQS's JSON protocol, and decodes the answer
// into out.
func (d *Driver) call(ctx context.Context, action string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	region := d.region()
	endpoint := cmp.Or(d.endpoint, "https://sqs."+region+".amazonaws.com")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-amz-json-1.0")
	req.Header.Set("X-Amz-Target", "AmazonSQS."+action)
	if err := (aws.Signer{Credentials: d.credentials, Region: region, Service: "sqs"}).Sign(ctx, req, aws.PayloadHash(body)); err != nil {
		return fmt.Errorf("sqsqueue: couldn't sign the request: %w", err)
	}
	res, err := d.options.Client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if err != nil {
		return err
	}
	if res.StatusCode/100 != 2 {
		var failed struct {
			Type     string `json:"__type"`
			Message  string `json:"message"`
			Message2 string `json:"Message"`
		}
		_ = json.Unmarshal(answer, &failed)
		code := cmp.Or(failed.Type, strings.Split(res.Header.Get("X-Amzn-Query-Error"), ";")[0])

		return &apiError{status: res.StatusCode, code: code[strings.LastIndex(code, "#")+1:], message: cmp.Or(failed.Message, failed.Message2, strings.TrimSpace(string(answer)))}
	}
	if out == nil {
		return nil
	}

	return json.Unmarshal(answer, out)
}

// lost reports whether SQS rejected a receipt because the message's
// reservation lapsed or it was deleted.
func lost(err error) bool {
	var api *apiError
	if !errors.As(err, &api) {
		return false
	}
	switch api.code {
	case "ReceiptHandleIsInvalid", "MessageNotInflight", "AWS.SimpleQueueService.MessageNotInflight":
		return true
	case "InvalidParameterValue":
		return strings.Contains(api.message, "ReceiptHandle")
	}

	return false
}

func failure(action, queue string, err error) error {
	var api *apiError
	if errors.As(err, &api) && (api.code == "QueueDoesNotExist" || api.code == "AWS.SimpleQueueService.NonExistentQueue") {
		return fmt.Errorf("sqsqueue: the SQS queue %s doesn't exist", queue)
	}

	return fmt.Errorf("sqsqueue: couldn't %s the SQS queue %s: %w", action, queue, err)
}
