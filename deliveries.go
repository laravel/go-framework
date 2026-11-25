package laravel

import (
	"context"
	"errors"
	"slices"
	"time"

	"go.laravel.com/crypt"
	"go.laravel.com/queue"
)

// The jobs that hand an email, a text message, a notification, a
// broadcast, or a Slack action to its provider share these steps: the
// payload is sealed with the application key, the job goes where the
// sender placed it, and a refusal that can't change fails it for good.

// deliveryOptions are the options of a job that delivers a message to a
// provider.
var deliveryOptions = queue.Options{Tries: 3, Backoff: []time.Duration{10 * time.Second, time.Minute}}

// seal encrypts a delivery job's payload with the application key, so the
// jobs table holds no addresses, codes, or reply URLs.
func (a *App) seal(payload []byte) (string, error) {
	encrypter, err := a.kernel.Encrypter()
	if err != nil {
		return "", err
	}

	return encrypter.EncryptString(string(payload))
}

// dispatchDelivery pushes a delivery job to the queue connection and queue
// named, or the defaults for empty names, to wait delay before a worker
// may run it.
func (a *App) dispatchDelivery(ctx context.Context, connection, onQueue string, delay time.Duration, job any) error {
	q := a.kernel.Queue.Delay(delay)
	if connection != "" {
		q = q.Connection(connection)
	}
	if onQueue != "" {
		q = q.OnQueue(onQueue)
	}
	_, err := q.Dispatch(ctx, job)

	return err
}

// openDelivery decrypts a payload that seal encrypted. A payload that
// doesn't decrypt fails the job for good, since trying again can't help,
// and a missing key retries it.
func openDelivery(ctx context.Context, sealed string) ([]byte, error) {
	payload, err := crypt.DecryptString(ctx, sealed)
	if errors.Is(err, crypt.ErrInvalidPayload) || errors.Is(err, crypt.ErrInvalidMAC) || errors.Is(err, crypt.ErrDecrypt) {
		return nil, queue.Fail(err)
	}

	return []byte(payload), err
}

// settle ends a delivery job: a provider's error whose Permanent method
// reports true fails the job without another try, since sending again
// can't succeed, and other errors retry.
func settle(err error) error {
	if permanent(err) {
		return queue.Fail(err)
	}

	return err
}

// permanent reports whether err, or the error it wraps, has a Permanent
// method that reports true. Joined errors, such as the failover mailer's,
// are permanent only when each is, since one mailer that may still send
// the email is worth another try.
func permanent(err error) bool {
	switch err := err.(type) {
	case interface{ Permanent() bool }:
		return err.Permanent()
	case interface{ Unwrap() error }:
		return permanent(err.Unwrap())
	case interface{ Unwrap() []error }:
		errs := err.Unwrap()
		return len(errs) > 0 && !slices.ContainsFunc(errs, func(err error) bool { return !permanent(err) })
	}

	return false
}
