package redis

import (
	"context"
	"errors"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"go.laravel.com/session"
)

// SessionStore persists user sessions in Redis under prefixed session IDs with
// automatic expiration. Each request refreshes the key's expiration time, so
// idle sessions expire in Redis without background cleanup.
type SessionStore struct {
	client   Client
	prefix   string
	lifetime time.Duration
}

// NewSessionStore creates a [SessionStore] that stores sessions using client
// under keys starting with prefix. Sessions expire after being idle for
// lifetime.
func NewSessionStore(client Client, prefix string, lifetime time.Duration) *SessionStore {
	return &SessionStore{client: client, prefix: prefix, lifetime: lifetime}
}

// Read loads the encoded session payload for id, or returns nil if no session
// exists for that ID.
func (s *SessionStore) Read(ctx context.Context, id string) ([]byte, error) {
	payload, err := s.client.Get(ctx, s.prefix+id).Bytes()
	if errors.Is(err, goredis.Nil) {
		return nil, nil
	}

	return payload, err
}

// Write stores payload under id and resets its expiration to the store's
// lifetime. When write.Existing is true, Write updates the key only if it still
// exists in Redis (SET XX), preventing a concurrent request from reviving a
// session that was just signed out.
func (s *SessionStore) Write(ctx context.Context, id string, payload []byte, write session.Write) error {
	args := goredis.SetArgs{TTL: lifetime(s.lifetime)}
	if write.Existing {
		args.Mode = "XX"
	}
	err := s.client.SetArgs(ctx, s.prefix+id, payload, args).Err()
	if errors.Is(err, goredis.Nil) {
		return nil
	}

	return err
}

// Destroy deletes the session stored under id. Destroying a missing session
// succeeds with no error.
func (s *SessionStore) Destroy(ctx context.Context, id string) error {
	return s.client.Del(ctx, s.prefix+id).Err()
}
