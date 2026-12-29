package laravel

import (
	"context"
	"errors"
	"slices"
	"time"

	"go.laravel.com/crypt"
	"go.laravel.com/queue"
)

var deliveryOptions = queue.Options{Tries: 3, Backoff: []time.Duration{10 * time.Second, time.Minute}}

// seal encrypts a delivery job's payload with the application key, so the
// jobs table holds no addresses, codes, or reply URLs.
func (a *App) seal(payload []byte) (string, error) {
	encrypter, err := a.encrypter()
	if err != nil {
		return "", err
	}

	return encrypter.EncryptString(string(payload)), nil
}

func (a *App) dispatchDelivery(ctx context.Context, connection, onQueue string, delay time.Duration, job queue.Job) error {
	_, err := a.queue.Connection(connection).OnQueue(onQueue).Delay(delay).Dispatch(ctx, job)

	return err
}

// Retrying can help when the worker lacks a key, but not when the payload is invalid.
func openDelivery(ctx context.Context, sealed string) ([]byte, error) {
	payload, err := crypt.DecryptString(ctx, sealed)
	if errors.Is(err, crypt.ErrInvalidPayload) || errors.Is(err, crypt.ErrInvalidMAC) || errors.Is(err, crypt.ErrDecrypt) {
		return nil, queue.Fail(err)
	}

	return []byte(payload), err
}

func settle(err error) error {
	if permanent(err) {
		return queue.Fail(err)
	}

	return err
}

func permanent(err error) bool {
	switch err := err.(type) {
	case interface{ Permanent() bool }:
		return err.Permanent()
	case interface{ Unwrap() error }:
		return permanent(err.Unwrap())
	case interface{ Unwrap() []error }:
		// Retry a failover delivery if any provider might still succeed.
		errs := err.Unwrap()
		return len(errs) > 0 && !slices.ContainsFunc(errs, func(err error) bool { return !permanent(err) })
	}

	return false
}
