// Package rpc calls another machine over gRPC and serves gRPC services from
// this process.
//
// Dial returns a [Client] whose connection carries a timeout, optional
// retries, metadata, and a trace span for each call. Generated clients take
// [Client.Conn]:
//
//	client, err := rpc.Dial(ctx, "billing.internal:50051", rpc.WithTimeout(2*time.Second))
//	if err != nil {
//		return err
//	}
//	defer client.Close()
//
//	reply, err := billingv1.NewBillingClient(client.Conn()).Charge(ctx, req)
//
// [NewServer] serves the services you register on [Server.GRPC]. [Server.Serve]
// listens until ctx is canceled, then stops gracefully:
//
//	srv := rpc.NewServer()
//	billingv1.RegisterBillingServer(srv.GRPC(), Billing{})
//	err := srv.Serve(ctx, ":50051")
//
// Without [WithTLS], Dial sends plaintext, which suits a private network.
// Set TLS for a call that leaves that network.
package rpc

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
)

const defaultTimeout = 30 * time.Second

// Client calls a gRPC server. A Client is safe to share across goroutines.
type Client struct {
	conn *grpc.ClientConn
}

// Option configures a [Client] from [Dial].
type Option func(*dialConfig)

type dialConfig struct {
	timeout time.Duration
	retries int
	wait    time.Duration
	meta    metadata.MD
	creds   credentials.TransportCredentials
	setCred bool
	dialer  func(context.Context, string) (net.Conn, error)
	extra   []grpc.DialOption
}

// Dial connects to target, such as "billing.internal:50051". The connection
// is established on the first call, so ctx is checked for cancellation and
// does not bound that later dial. Close the client when the process is done
// with the server.
func Dial(ctx context.Context, target string, opts ...Option) (*Client, error) {
	if target == "" {
		return nil, fmt.Errorf("rpc: dial target is empty")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cfg := dialConfig{timeout: defaultTimeout}
	for _, opt := range opts {
		opt(&cfg)
	}
	creds := cfg.creds
	if !cfg.setCred {
		creds = insecure.NewCredentials()
	}
	dial := []grpc.DialOption{
		grpc.WithTransportCredentials(creds),
		grpc.WithChainUnaryInterceptor(
			retrying(cfg.retries, cfg.wait),
			timing(cfg.timeout),
			sending(cfg.meta),
			tracing(target),
		),
		grpc.WithChainStreamInterceptor(
			streamTiming(cfg.timeout),
			streamSending(cfg.meta),
			streamTracing(target),
		),
	}
	if cfg.dialer != nil {
		dial = append(dial, grpc.WithContextDialer(cfg.dialer))
	}
	dial = append(dial, cfg.extra...)

	conn, err := grpc.NewClient(target, dial...)
	if err != nil {
		return nil, fmt.Errorf("rpc: dial %s: %w", target, err)
	}

	return &Client{conn: conn}, nil
}

// Conn returns the connection generated clients take.
func (c *Client) Conn() grpc.ClientConnInterface { return c.conn }

// Invoke sends one unary call. method is the full gRPC path, such as
// "/billing.v1.Billing/Charge". Generated clients call this for you.
func (c *Client) Invoke(ctx context.Context, method string, args, reply any, opts ...grpc.CallOption) error {
	return c.conn.Invoke(ctx, method, args, reply, opts...)
}

// Close releases the connection. Later calls fail.
func (c *Client) Close() error { return c.conn.Close() }

// WithTimeout bounds each call that has no deadline of its own. Zero leaves
// the call's deadline alone. The default is 30 seconds.
func WithTimeout(d time.Duration) Option {
	return func(cfg *dialConfig) { cfg.timeout = d }
}

// WithRetry tries a unary call up to attempts times when the server returns
// Unavailable, waiting between tries. Attempts counts the first call, so 1
// disables retries. Streams are not retried, and a call the server finished
// is not sent again.
func WithRetry(attempts int, wait time.Duration) Option {
	return func(cfg *dialConfig) {
		cfg.retries = attempts
		cfg.wait = wait
	}
}

// WithMetadata adds key-value pairs to every call, such as an authorization
// header. Keys are matched without case.
func WithMetadata(kv ...string) Option {
	return func(cfg *dialConfig) {
		if len(kv)%2 != 0 {
			panic("rpc: WithMetadata needs an even list of key, value pairs")
		}
		if cfg.meta == nil {
			cfg.meta = metadata.MD{}
		}
		for i := 0; i < len(kv); i += 2 {
			cfg.meta.Append(kv[i], kv[i+1])
		}
	}
}

// WithTLS verifies the server with conf. Without it, Dial sends plaintext.
func WithTLS(conf *tls.Config) Option {
	return func(cfg *dialConfig) {
		cfg.creds = credentials.NewTLS(conf)
		cfg.setCred = true
	}
}

// WithContextDialer replaces TCP. Tests use it to dial an in-memory listener.
func WithContextDialer(dialer func(context.Context, string) (net.Conn, error)) Option {
	return func(cfg *dialConfig) { cfg.dialer = dialer }
}

// WithDialOption adds a gRPC dial option, such as a compressor or a load
// balancer. It is applied after the options Dial installs.
func WithDialOption(opt grpc.DialOption) Option {
	return func(cfg *dialConfig) { cfg.extra = append(cfg.extra, opt) }
}
