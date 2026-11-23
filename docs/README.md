# Laravel for Go documentation

Welcome to Laravel for Go! Laravel for Go is a web application framework built on Go's `net/http` package. It includes the routing, validation, sessions, database tools, queues, and testing helpers that every web application needs, so you can spend your time on what your application does.

If you're new to Laravel, start with the [installation guide](installation.md) to create your first application, then read [Routing](routing.md) to add your first pages.

<a name="imports"></a>
### Imports

Each guide's examples import the packages they use. The framework's module is `github.com/laravel/go-framework`, and its root package is named `laravel`. Each part of the framework has a package of its own. For example, code that uses the application, its router, and its requests imports these three packages:

```go
import (
	laravel "github.com/laravel/go-framework"
	"github.com/laravel/go-framework/routing"
	"github.com/laravel/go-framework/web"
)
```

When an example imports a package you haven't met yet, this table tells you what the package is for:

| Package | What it holds |
| --- | --- |
| `laravel` | The application, its options, its commands, and packages. |
| `web` | Requests, responses, handlers, middleware, and errors. |
| `routing` | The router. |
| `middleware` | The middleware that applications run by default. |
| `session`, `cookie` | Sessions and cookies. |
| `urls` | URL generation and signed URLs. |
| `validation`, `validation/rule` | Validation and its rules. |
| `cache` | The cache and its locks. |
| `redis` | Redis connections, and the Redis cache store and session driver. |
| `storage` | File storage on local and S3-compatible disks. |
| `mail`, `mailtest` | Mail, its transports in `mail/resend`, `mail/ses`, and `mail/smtp`, and the test fake. |
| `rate` | Rate limits. |
| `feature` | Feature flags. |
| `lottery` | Odds that decide whether code runs, such as on 1 request in 100. |
| `view` | Rendering views, which are `html/template` files, and the functions Laravel gives them. |
| `head` | Head metadata, such as titles, descriptions, and social tags. |
| `vite` | The tags that load your Vite build, and the URLs of its files. |
| `pagination` | Paginators, and the page links in the `view` package. |
| `console` | A command's output, progress bars, and prompts. |
| `str`, `number`, `date` | Helpers for text, numbers, and dates, random strings and IDs, and formatting for people to read. |
| `numeric` | Exact decimal numbers, for money and `NUMERIC` columns. |
| `log` | Values that every log line, queued job, and error report of a unit of work carries. |
| `inertia` | Inertia pages. |
| `crypt` | Encryption. |
| `auth`, `auth/social`, `hash` | Authentication, authorization, password resets, email verification, social login, and password hashing. |
| `db` | Database connections, raw queries, transactions, the query builder, and migrations. |
| `schema` | The schema builder, which creates and changes tables in migrations. |
| `db/postgres`, `db/mysql`, `db/sqlite` | The database drivers. |
| `model` | Models, which read and write a table's rows as structs. |
| `factory` | Model factories and fake data, for tests and seeders. |
| `event`, `eventtest` | Events, their listeners, and the event fake. |
| `config` | Configuration and environment variables. |
| `webtest`, `laraveltest` | The test client. |
| `broadcast`, `broadcasttest` | Broadcasting events to browsers, and a fake that records broadcasts in tests. |
| `queue`, `queuetest` | Jobs, workers, chains, batches, and the queue fake. |
| `schedule` | Scheduled tasks, which `schedule:run` runs when they're due. |
| `notification`, `notificationtest` | Notifications, their channels, and their test fake. |
| `sms`, `smstest` | Text messages, their senders, and the test fake. |
| `slack`, `slacktest` | Slack messages, interactions, and installs, and the test fake. |
| `httpclient`, `httpclienttest` | Requests to other services' APIs, and the fake that answers them in tests. |
| `process`, `processtest` | Running other programs, and the fake that answers them in tests. |
| `tracing` | Spans of your own in the traces that Laravel exports with OpenTelemetry. |

The first example in each section shows its imports, and the shorter examples after it assume them.

Examples also import your application's own packages. New applications name their module `app`, so your handlers live in packages such as `app/handlers/users`, and a route file refers to a handler as `users.Show`. Examples that load data use the [models](models.md) in `app/models`, such as the `models.User` that new applications start with, the `models.Post` that the models guide defines, or a `models.Team` of your own. A few examples call an `app/store` package, which stands for your own code that the example doesn't need to show, such as placing an order.

Your code reaches the application through a `context.Context`. A handler passes its request, `r`, which is a context, and the functions it calls take a `ctx context.Context` as their first parameter and pass it on. To learn more, check out [the context guide](context.md).

## Getting started

- [Installation](installation.md)
- [Configuration](configuration.md)
- [Directory structure](structure.md)
- [Deployment](deployment.md)

## Architecture concepts

- [Request lifecycle](lifecycle.md)
- [The context](context.md)

## The basics

- [Routing](routing.md)
- [Middleware](middleware.md)
- [CSRF protection](csrf.md)
- [Handlers](handlers.md)
- [Requests](requests.md)
- [Validation](validation.md)
- [Responses](responses.md)
- [URL generation](urls.md)
- [Session](session.md)
- [Cookies](cookies.md)
- [Error handling](errors.md)
- [Logging](logging.md)
- [Tracing](tracing.md)
- [Strings, numbers, and dates](strings.md)

## Digging deeper

- [Broadcasting](broadcasting.md)
- [Cache](cache.md)
- [Console](console.md)
- [Events](events.md)
- [Feature flags](feature-flags.md)
- [File storage](filesystem.md)
- [HTTP client](http-client.md)
- [Lottery](lottery.md)
- [Mail](mail.md)
- [Notifications](notifications.md)
- [SMS](sms.md)
- [Slack](slack.md)
- [Package development](packages.md)
- [Processes](processes.md)
- [Rate limiting](rate-limiting.md)
- [Queues](queues.md)
- [Task scheduling](scheduling.md)

## Frontend

- [Views](views.md)
- [Templates](templates.md)
- [Inertia](inertia.md)
- [Head metadata](head.md)
- [Asset bundling (Vite)](vite.md)

## Database

- [Getting started](database.md)
- [Query builder](queries.md)
- [Pagination](pagination.md)
- [Schema builder](schema.md)
- [Migrations](migrations.md)
- [Seeding](seeding.md)
- [Model factories](factories.md)
- [Models](models.md)
- [Model relationships](model-relationships.md)
- [Redis](redis.md)

## Security

- [Authentication](authentication.md)
- [Authorization](authorization.md)
- [Email verification](verification.md)
- [Encryption](encryption.md)
- [Hashing](hashing.md)
- [Password reset](passwords.md)
- [Social login](social-login.md)

## Testing

- [Testing](testing.md)

<a name="whats-next"></a>
## What's next

Laravel for Go is new, and these guides cover everything it has today. A few features aren't built yet:

- Binding a model to a route parameter automatically. Until then, your handler loads the model with [`model.FromRoute`](routing.md#models-in-route-parameters).
- Constraints on route parameters, such as a parameter that must be a number.
- Maintenance mode.
- Workflows, which run multi-step work that waits days between steps.
