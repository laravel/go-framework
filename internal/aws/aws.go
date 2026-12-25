// Package aws signs requests to AWS services and finds the credentials that
// sign them, as the AWS SDKs do, with the standard library alone. S3 disks,
// the SES mailer, and the SQS queue share it.
//
// A client whose configuration has keys signs with them. One without keys
// uses [DefaultChain], which looks in the environment, the shared config and
// credentials files, a web identity token, the ECS container endpoint, and
// the EC2 instance metadata service, in that order:
//
//	signer := aws.Signer{Credentials: aws.CredentialsFor(keys), Region: "us-east-1", Service: "ses"}
//	err := signer.Sign(ctx, req, aws.PayloadHash(body))
package aws

import (
	"context"
	"sync"
	"time"

	"go.laravel.com/config"
)

// Credentials sign requests to AWS.
type Credentials struct {
	AccessKeyID     string
	SecretAccessKey string
	// SessionToken comes with temporary credentials.
	SessionToken string
	// Expires is when temporary credentials stop working. The zero time
	// means they don't expire.
	Expires time.Time
}

// A Provider finds credentials. A provider's Retrieve may be called from
// many goroutines at once.
type Provider interface {
	Retrieve(ctx context.Context) (Credentials, error)
}

// Static is a provider that always returns the same credentials.
type Static Credentials

// Retrieve returns the credentials.
func (s Static) Retrieve(context.Context) (Credentials, error) {
	return Credentials(s), nil
}

// CredentialsFor returns keys when they have an access key ID and a secret
// access key, as a client's configuration gives them, and a new
// [DefaultChain] otherwise.
func CredentialsFor(keys config.AWSCredentials) Provider {
	if keys.AccessKeyID != "" && keys.SecretAccessKey != "" {
		return Static{AccessKeyID: keys.AccessKeyID, SecretAccessKey: keys.SecretAccessKey, SessionToken: keys.SessionToken}
	}

	return DefaultChain()
}

// PlatformCredentialsFor returns keys when they have an access key ID and a
// secret access key, and a new [PlatformChain] otherwise.
func PlatformCredentialsFor(keys config.AWSCredentials) Provider {
	if keys.AccessKeyID != "" && keys.SecretAccessKey != "" {
		return Static{AccessKeyID: keys.AccessKeyID, SecretAccessKey: keys.SecretAccessKey, SessionToken: keys.SessionToken}
	}

	return PlatformChain()
}

const (
	// refreshWindow is how long before they expire cached credentials are
	// fetched again. Credentials that haven't expired keep signing while the
	// new ones are fetched.
	refreshWindow = 5 * time.Minute
	// defaultLifetime is how long credentials that don't expire, such as
	// keys in a profile, are kept before they're read again.
	defaultLifetime = 15 * time.Minute
	// fetchTimeout bounds a fetch, which no caller's cancellation stops.
	fetchTimeout = time.Minute
)

// A cache keeps a provider's credentials until shortly before they expire,
// and fetches them once for every caller that needs them at the same time.
// A caller that stops waiting doesn't stop the fetch, and the next caller
// after a fetch that failed tries again.
type cache struct {
	provider Provider
	now      func() time.Time

	mu      sync.Mutex
	current Credentials
	// expires is when current stops working. It's zero before the first
	// fetch succeeds.
	expires time.Time
	pending *fetch
}

type fetch struct {
	done        chan struct{}
	credentials Credentials
	err         error
}

func newCache(provider Provider, now func() time.Time) *cache {
	return &cache{provider: provider, now: now}
}

func (c *cache) Retrieve(ctx context.Context) (Credentials, error) {
	c.mu.Lock()
	now := c.now()
	current, usable := c.current, now.Before(c.expires)
	if usable && now.Add(refreshWindow).Before(c.expires) {
		c.mu.Unlock()

		return current, nil
	}
	f := c.pending
	if f == nil {
		f = &fetch{done: make(chan struct{})}
		c.pending = f
		go c.fetch(context.WithoutCancel(ctx), f)
	}
	c.mu.Unlock()

	if usable {
		return current, nil
	}
	select {
	case <-f.done:
		return f.credentials, f.err
	case <-ctx.Done():
		return Credentials{}, ctx.Err()
	}
}

func (c *cache) fetch(ctx context.Context, f *fetch) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()

	f.credentials, f.err = c.provider.Retrieve(ctx)

	c.mu.Lock()
	if f.err == nil {
		c.current, c.expires = f.credentials, f.credentials.Expires
		if c.expires.IsZero() {
			c.expires = c.now().Add(defaultLifetime)
		}
	}
	c.pending = nil
	c.mu.Unlock()
	close(f.done)
}
