# gRPC

- [Introduction](#introduction)
- [Calling another service](#calling-another-service)
- [Serving](#serving)
- [Timeouts and retries](#timeouts-and-retries)
- [Metadata](#metadata)
- [TLS](#tls)

<a name="introduction"></a>
## Introduction

An HTTP API talks to a browser. A gRPC call talks to another service: a billing process, a search process, a worker on another machine. The `rpc` package dials that service and can serve one of your own. You generate the Go types from your `.proto` files with `protoc`; this package supplies the connection, the timeout, the retries, and the server that stops when the process stops.

<a name="calling-another-service"></a>
## Calling another service

`rpc.Dial` takes the other machine's `host:port`. The connection is plaintext unless you set TLS, which is what you want on a private network. Pass the connection to the generated client:

```go
client, err := rpc.Dial(ctx, "billing.internal:50051", rpc.WithTimeout(2*time.Second))
if err != nil {
	return err
}
defer client.Close()

reply, err := billingv1.NewBillingClient(client.Conn()).Charge(ctx, &billingv1.ChargeRequest{Cents: 500})
```

`Dial` returns before the TCP connection exists. The first call dials. A canceled `ctx` passed to `Dial` fails immediately. Each later call uses its own `ctx`, so a request handler passes `r` and a job passes the `ctx` it received. When that context already carries a trace span, the call is a child span and the other machine receives the trace header.

<a name="serving"></a>
## Serving

`rpc.NewServer` hosts the services you register. `Serve` listens until `ctx` is canceled, then waits up to 10 seconds for calls already in progress. `ShutdownTimeout` changes that wait.

```go
srv := rpc.NewServer()
billingv1.RegisterBillingServer(srv.GRPC(), Billing{})

if err := srv.Serve(ctx, ":50051"); err != nil {
	log.Fatal(err)
}
```

Run this beside the HTTP server when the process does both. `Serve` blocks, so start it in a goroutine, or run it as its own process. A trace on the server's `ctx` continues a trace header the caller sent.

<a name="timeouts-and-retries"></a>
## Timeouts and retries

A call with no deadline of its own waits 30 seconds. `WithTimeout` changes that. A deadline already on `ctx` wins, so a request that has 200ms left does not grow a fresh 30 seconds inside the call.

`WithRetry` sends a unary call again when the server returns `Unavailable`. The count includes the first attempt. Streams are not retried, and a call the server completed is not sent again, so a charge that succeeded is not charged twice.

```go
client, err := rpc.Dial(ctx, "billing.internal:50051",
	rpc.WithTimeout(2*time.Second),
	rpc.WithRetry(3, 100*time.Millisecond),
)
```

<a name="metadata"></a>
## Metadata

`WithMetadata` adds pairs to every call. Use it for a bearer token or a tenant the other service expects:

```go
rpc.WithMetadata("authorization", "Bearer "+token)
```

<a name="tls"></a>
## TLS

`WithTLS` verifies the server certificate. Leave it off only for a network you control.

```go
client, err := rpc.Dial(ctx, "billing.example.com:443", rpc.WithTLS(&tls.Config{
	ServerName: "billing.example.com",
}))
```
