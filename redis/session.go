package redis

import (
	"context"
	"errors"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"go.laravel.com/session"
)

// SessionStore keeps each session in Redis under the prefix and its ID,
// with the session's lifetime. Each request writes the session again, so
// Redis expires the sessions that go idle, and the store needs no garbage
// collection.
type SessionStore struct {
	client   Client
	prefix   string
	lifetime time.Duration
}

// NewSessionStore returns a store that keeps sessions through client,
// under keys that start with prefix. Sessions expire once they are idle
// for lifetime.
func NewSessionStore(client Client, prefix string, lifetime time.Duration) *SessionStore {
	return &SessionStore{client: client, prefix: prefix, lifetime: lifetime}
}

func (s *SessionStore) Read(ctx context.Context, id string) ([]byte, error) {
	payload, err := s.client.Get(ctx, s.prefix+id).Bytes()
	if errors.Is(err, goredis.Nil) {
		return nil, nil
	}

	return payload, err
}

// Write rewrites an existing session only while it's still stored, with
// SET's XX, so a request that overlaps a sign-out can't store the session
// again.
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

func (s *SessionStore) Destroy(ctx context.Context, id string) error {
	return s.client.Del(ctx, s.prefix+id).Err()
}
