package session

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"go.laravel.com/internal/scope"
)

// A Store keeps session payloads between requests. The framework has stores
// for files, memory, and a database table, the redis package has one for
// Redis, and cookie sessions live in the cookie itself.
//
// Read returns nil when the store has no session with that ID, or when the
// session has expired.
//
// Write stores a payload. When write.Existing is true, Read found the
// session at the start of the request, and another request may have
// destroyed it since, such as by signing out. Write must then store the
// payload only if the session is still stored, so that a destroyed session
// stays destroyed. Otherwise Write creates the session, or replaces an
// expired copy.
//
// Destroy removes a session. A missing session isn't an error.
type Store interface {
	Read(ctx context.Context, id string) ([]byte, error)
	Write(ctx context.Context, id string, payload []byte, write Write) error
	Destroy(ctx context.Context, id string) error
}

// Write describes the request that saves a session, for [Store.Write].
type Write struct {
	// Existing reports whether the store had the session when the request
	// started. It's false for a new session and for a regenerated ID.
	Existing bool
	// IP is the client's IP address, as the trusted proxies report it.
	IP string
	// UserAgent is the request's User-Agent header, up to its first 500
	// characters.
	UserAgent string
	// UserID is the logged-in user's ID, as the session holds it at
	// [UserIDKey], or "" for a guest.
	UserID string
}

// UserSessions is a [Store] that knows each session's user, so it can end a
// user's other sessions when they change their password.
type UserSessions interface {
	DestroyOthers(ctx context.Context, userID, except string) error
}

// A GarbageCollector is a [Store] that must be asked to remove its expired
// sessions. StartSession asks on about one request in fifty.
type GarbageCollector interface {
	CollectGarbage(ctx context.Context) error
}

// MemoryStore keeps sessions in memory. They are lost when the process exits,
// which suits tests.
type MemoryStore struct {
	lifetime time.Duration

	mu       sync.Mutex
	sessions map[string]memorySession
}

type memorySession struct {
	payload []byte
	written time.Time
}

// NewMemoryStore returns a store whose sessions expire once they are idle
// for lifetime.
func NewMemoryStore(lifetime time.Duration) *MemoryStore {
	return &MemoryStore{lifetime: lifetime, sessions: map[string]memorySession{}}
}

func (m *MemoryStore) Read(ctx context.Context, id string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	session, ok := m.sessions[id]
	if !ok || scope.Now(ctx).Sub(session.written) > m.lifetime {
		return nil, nil
	}

	return session.payload, nil
}

func (m *MemoryStore) Write(ctx context.Context, id string, payload []byte, write Write) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, stored := m.sessions[id]; write.Existing && !stored {
		return nil
	}
	m.sessions[id] = memorySession{payload: payload, written: scope.Now(ctx)}

	return nil
}

func (m *MemoryStore) Destroy(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	delete(m.sessions, id)

	return nil
}

func (m *MemoryStore) CollectGarbage(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for id, session := range m.sessions {
		if scope.Now(ctx).Sub(session.written) > m.lifetime {
			delete(m.sessions, id)
		}
	}

	return nil
}

// FileStore keeps each session in a file named after its ID. It keeps a
// destroyed session destroyed against the writes of its own process, so
// give each process its own directory.
type FileStore struct {
	dir      string
	lifetime time.Duration

	// mu holds a write's check that the session is stored together with
	// its rename, so a Destroy can't land between them.
	mu sync.Mutex
}

// NewFileStore returns a store that keeps sessions in dir, which it creates
// on the first write. Sessions expire once they are idle for lifetime.
func NewFileStore(dir string, lifetime time.Duration) *FileStore {
	return &FileStore{dir: dir, lifetime: lifetime}
}

func (f *FileStore) Read(ctx context.Context, id string) ([]byte, error) {
	path, err := f.path(id)
	if err != nil {
		return nil, nil
	}

	// An open file stays readable when another request destroys the
	// session, so the expiry check and the read see the same file.
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if scope.Now(ctx).Sub(info.ModTime()) > f.lifetime {
		return nil, nil
	}

	return io.ReadAll(file)
}

func (f *FileStore) Write(_ context.Context, id string, payload []byte, write Write) error {
	path, err := f.path(id)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(f.dir, 0o700); err != nil {
		return err
	}

	// Rename is atomic, so a concurrent read never sees half a session.
	temp, err := os.CreateTemp(f.dir, "."+id+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())

	if _, err := temp.Write(payload); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	if _, err := os.Stat(path); write.Existing && errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	return os.Rename(temp.Name(), path)
}

func (f *FileStore) Destroy(_ context.Context, id string) error {
	path, err := f.path(id)
	if err != nil {
		return nil
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	return nil
}

func (f *FileStore) CollectGarbage(ctx context.Context) error {
	entries, err := os.ReadDir(f.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}

	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || !ValidID(entry.Name()) || scope.Now(ctx).Sub(info.ModTime()) <= f.lifetime {
			continue
		}
		os.Remove(filepath.Join(f.dir, entry.Name()))
	}

	return nil
}

// An ID becomes a file name, so only IDs this package makes are accepted.
func (f *FileStore) path(id string) (string, error) {
	if !ValidID(id) {
		return "", errors.New("session: invalid session ID")
	}

	return filepath.Join(f.dir, id), nil
}
