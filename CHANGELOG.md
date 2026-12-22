# Laravel Go Changelog

## [Unreleased](https://github.com/laravel/go-framework/compare/v0.5.0...0.x)

### Changed

* The `debug` [log line for a failed query](docs/database.md#logging-queries) now includes the database's `error`. The error's message may repeat a bound value, such as a duplicate email address. [#712](https://github.com/laravel/go-framework/pull/712)

### Fixed

* `model.Update` now keeps an explicit `updated_at` value even when it equals the value the model already holds, instead of replacing it with the current time.

## [v0.5.0](https://github.com/laravel/go-framework/compare/v0.4.0...v0.5.0) - 2026-12-22

### AI SDK

You can now [build with AI models](docs/ai.md) in Laravel. Generate and stream text, give models tools to call, create embeddings, classify content, and work with images and audio. Vector queries such as `WhereVectorSimilarTo` also accept plain text, and Laravel generates the embedding for you. [#741](https://github.com/laravel/go-framework/pull/741)

### Localization

Laravel can now [show your application in other languages](docs/localization.md). Write translations in JSON files such as `lang/es.json`, register them with the `Translations` option, and retrieve them with `lang.Get` and `lang.Choice`, or with `__` and `transChoice` in views:

```go
greeting := lang.Get(r, "Welcome back, :name!", "name", user.Name)
comments := lang.Choice(r, count, ":count comment", ":count comments")
```

* Answer each visitor in their language with `lang.WithLocale` and `r.PreferredLocale()`, which reads the `Accept-Language` header. Queued jobs, workflows, and background work keep the language of the code that started them.
* Send an email or notification in another language with `Locale`, or give your `User` model a `PreferredLocale` method.
* Run `laravel lang:publish es` to translate Laravel's own messages, including validation errors, failed logins, pagination links, and password reset emails.
* Set the default and fallback languages with `APP_LOCALE` and `APP_FALLBACK_LOCALE`.
* Packages add translations with `app.Translations`.

This release changes the signatures of `Mailable.Build` and `Notification.Messages`, which now receive a `ctx`. The [upgrade guide](docs/upgrade.md#mailables-and-notifications-receive-the-context) shows what to change.

### IPv6 rate limits

Laravel now [limits guest requests](docs/rate-limiting.md) by IPv6 `/64` network and login attempts by login and network. IPv4 limits still apply per address. Use `r.IPNetwork()` for the same behavior in custom limits.

### Lost database connections

Laravel now pings MySQL and MariaDB connections before reuse after more than one second of idle time, matching PostgreSQL. Laravel sends no pings while the pool is idle.

Laravel now retries reads and writes once on a new connection if the database connection drops. Laravel skips the retry inside transactions and once the driver starts returning rows. If the database committed a write before the connection dropped, the retry can apply it twice.

Laravel also recognizes failover messages from PlanetScale and Vitess when the server returns a generic error code. MySQL errors about `--secure-file-priv` no longer trigger a retry.

## [v0.4.0](https://github.com/laravel/go-framework/compare/v0.3.0...v0.4.0) - 2026-12-16

### Unique jobs

Set `Unique: true` in `JobOptions` to [ignore duplicate dispatches](docs/queues.md#unique-jobs) while a job is waiting or running. Add a `UniqueID() string` method to keep one job per record, or set `UniqueFor: time.Hour` to limit how long the lock lasts.

### Relationship queries

You can now [filter an eager load](docs/model-relationships.md#constraining-eager-loads) and decide whether to keep users who have no matching posts. In these examples, `published` is a callback that limits the query to published posts. [#663](https://github.com/laravel/go-framework/pull/663)

| Method | Which users appear? | Which posts load? |
| --- | --- | --- |
| `WithWhere("posts", published)` | All users | Published posts only |
| `WithRequired("posts")` | Users with at least one post | All their posts |
| `WithRequiredWhere("posts", published)` | Users with at least one published post | Published posts only |

To count matching posts without loading them, pass the same condition to `WithCountWhere`. If you already have the users, use `model.LoadWhere` for one user or `model.LoadManyWhere` for a slice.

When only one relationship matches, you may omit its name in calls like `model.Related[Post](&user)`, `model.CreateRelated(r, &post, &comment)`, `WhereBelongsTo(&user)`, and `factories.User.Has(3, factories.Post)`. If a user can write or edit a post, [name the relationship](docs/model-relationships.md#filtering-by-a-parent-model) you want, as in `WhereBelongsTo(&user, "editor")`.

### Added

* [Reverb middleware](docs/websockets.md#middleware) runs before WebSocket upgrades, publishing API requests, and health checks on `reverb:start`. Register it with `m.Reverb.Append(...)` in `bootstrap/app.go`.
* [`db.ObserveTransaction` and `DB.Observe`](docs/database.md#observing-a-transaction) return a `*db.TransactionObserver` for checking (`Outcome`), selecting on (`Done`), or waiting for (`Wait`) whether a transaction ended in `db.TransactionCommitted`, `db.TransactionRolledBack`, or `db.TransactionUnknown` after its connection returns to the pool.
* [`c.Search`](docs/console.md#searching) prompts users to search for and pick an option whose results load dynamically as they type, with `console.Placeholder`, `console.Hint`, `console.Validate`, and `laraveltest.AnswerSearch` for testing.
* [`laravel.OnFinish` and `laravel.OnFinishFor`](docs/context.md#finish-callbacks) let handlers, commands, queued jobs, scheduled tasks, ticks, background tasks, and packages run cleanup or flush buffered changes when a unit of work finishes.
* [Social login](docs/social-login.md#dynamic-client-credentials) can use a different OAuth client and callback URL for each login. Set `social.Options.Client` and pass the options to `social.RedirectWith` and `social.UserWith`.
* [S3 disks](docs/filesystem.md#s3-timeouts) now support `ConnectTimeout` to limit how long opening a connection takes and `Timeout` to limit each request.
* [`event.HasListeners[events.OrderPlaced](ctx)`](docs/events.md#dispatching-events) lets you skip work that only registered listeners need.
* [Batch tests](docs/queues.md#testing-batches) can assert directly on batched jobs, including jobs inside chains within a batch, with `AssertBatchedJob`, `AssertBatchedJobTimes`, and `BatchedJobs`.
* [Isolatable commands](docs/console.md#isolatable-commands) let callers pass `--isolated` to skip a command when another instance holds the lock. Return `console.Isolation{Always: true}` from `Isolation` to take the lock on every run.
* [Laravel Precognition](docs/validation.md#precognition) lets Inertia validate fields as users fill out a form. Call `Precognitive()` on a route or group. In your handler, return `web.Fail(err)` when `r.Validate` returns a non-nil error so live checks stop before saving. [#675](https://github.com/laravel/go-framework/pull/675)
* Listen for [authentication events](docs/authentication.md#events) such as `auth.LoggedIn[models.User]`, `auth.LoginThrottled`, and `auth.PasswordReset[models.User]`.
* [`auth.AttemptThrottled`](docs/authentication.md#throttling-login-attempts) limits login attempts by login and IP address, tells the user how long to wait, and clears the count on success.
* [Search queries](docs/search.md#filtering-and-ordering) now accept `WhereEqIf` like table and model queries.
* [`r.Session().ValueOr("theme", "light")`](docs/session.md#retrieving-data) reads a session value using the type of its default.
* [`env.String`, `env.Int`, and `env.Bool`](docs/configuration.md#reading-environment-variables) now default to `""`, `0`, and `false` when you omit the fallback.
* [`AssertPropCount`](docs/inertia.md#testing-pages) checks the number of items in an Inertia prop.
* Embed `model.Model` to [track loaded relationships](docs/model-relationships.md#checking-whether-a-relationship-is-loaded). `post.RelationLoaded("editor")` tells you whether Laravel looked for an editor, even when `post.Editor` is nil. [#661](https://github.com/laravel/go-framework/pull/661)
* `WhereContains` searches for text anywhere in a column and treats `%` and `_` literally. [Conditional filters](docs/queries.md#conditional-clauses) like `WhereContainsIf` and `WhereEqIf` take the condition separately from the value, so you can filter by `0` or `false`. [#663](https://github.com/laravel/go-framework/pull/663)
* `Latest()` and `Oldest()` now default to `created_at` on table, model, and search queries. You may still pass a column, as in `Latest("published_at")`. [#663](https://github.com/laravel/go-framework/pull/663)
* `model.FromRoute[Post](r)` infers `{post}` from the model type. When a [named route](docs/routing.md#named-routes) has one parameter, you may pass its value alone. For `/users/{user}/posts/{post}`, `urls.Route(r, "posts.show", &user, &post)` accepts the models in either order. Redirects and signed URLs follow the same rules. [#663](https://github.com/laravel/go-framework/pull/663)
* [Feature tests](docs/testing.md#named-routes) can visit a named route with `client.GetRoute`, find a model by its key with `client.Find`, and reload it with `client.Refresh`. [#663](https://github.com/laravel/go-framework/pull/663)
* `AssertSeeText`, `AssertDontSeeText`, and `AssertSeeTextInOrder` check response text after stripping HTML tags, decoding character references, and collapsing whitespace. [3c8517e](https://github.com/laravel/go-framework/commit/3c8517e99d92317a9ed884aca6d320dd8870d46a)
* [Request guards](docs/authentication.md#fallback-guards) created with `auth.Via` can try another guard with `Or`, fall back to the session with `OrSession`, or allow guests with `Optional`. [#658](https://github.com/laravel/go-framework/pull/658)
* `auth.Session.RememberFor` sets how long remembered logins last. `auth.LogoutCurrentDevice` signs the user out on this device while preserving remembered logins elsewhere. [#651](https://github.com/laravel/go-framework/pull/651), [c6ebf58](https://github.com/laravel/go-framework/commit/c6ebf585671c1ff11dbd398218e333b8cf9c9ae8)
* Model writes to `db.JSON[T]` columns accept plain values, pointers, and `validation.Sometimes` fields in `db.Values`. [#659](https://github.com/laravel/go-framework/pull/659)
* PostgreSQL and MySQL connections can request a [fresh password](docs/database.md#short-lived-passwords) each time they open, including an Amazon RDS IAM token. [76d4c53](https://github.com/laravel/go-framework/commit/76d4c53cf23da21ad24d3cb25aaec4c8181ba589)
* Migrations can use `TimestampTZ`, `TimestampsTZ`, and `SoftDeletesTZ` for time zone-aware timestamps on PostgreSQL. [3eb6475](https://github.com/laravel/go-framework/commit/3eb64759b33e1d8af94a152addf91d804dd8b86c)
* `web.Response.WithBody` lets middleware [format JSON errors](docs/errors.md#formatting-json-error-responses) while keeping the original status and headers such as `Retry-After`. [#657](https://github.com/laravel/go-framework/pull/657)
* `INERTIA_DEVTOOLS_HOSTS` lets [Inertia DevTools](docs/inertia.md#inspecting-requests-with-devtools) record requests through a tunnel or remote development host in the local environment. [c23033d](https://github.com/laravel/go-framework/commit/c23033d1d236a573983edd64c2c7f5d9fda2178f)
* [`laravel event:list`](docs/events.md#listing-listeners) shows listeners in execution order. `queue.JobProcessed.Err` tells listeners why a job failed, retried, or hit a rate limit. [#654](https://github.com/laravel/go-framework/pull/654), [#655](https://github.com/laravel/go-framework/pull/655)
* `storage.Path` and `Disk.Path` return the [filesystem path](docs/filesystem.md#file-paths) of a file on a local disk. [#656](https://github.com/laravel/go-framework/pull/656)
* Packages can [register other packages](docs/packages.md#registering-additional-packages) with `Registrar.Packages` and share a [configuration builder](docs/packages.md#custom-registrar-builders) during startup with `laravel.Builder[T]`. [#652](https://github.com/laravel/go-framework/pull/652)

### Changed

* `r.OnFinish` on `*web.Request` is renamed to [`r.AfterResponse`](docs/context.md#running-work-after-the-response) to distinguish post-send cleanup from [`laravel.OnFinish`](docs/context.md#finish-callbacks).
* [Attach and detach models](docs/model-relationships.md#attaching-and-syncing-join-rows) without naming the relationship, as in `model.Attach(r, &post, tag)` or `factories.Post.Attach(tags...)`. For IDs or multiple matching relationships, use `AttachTo`, `AttachMissingTo`, or `DetachFrom`. `AttachWith`, `AttachMissingWith`, and `UpdateJoinRow` take the name last. [Check calls with string IDs even if they compile.](docs/upgrade.md#attaching-and-detaching-models)
* Relationship callbacks now use a `Where` suffix, such as `HasWhere` and `WithWhere`. Move explicit relationship names to the last argument in model writes, parent filters, and factory calls. Rename `r.ValidateInInto` to `r.ValidateIntoBag`. The [upgrade guide](docs/upgrade.md#v0-4-0) lists each affected call. [#663](https://github.com/laravel/go-framework/pull/663)
* For models that embed `model.Model`, `LoadMissing` skips relationships that returned no match, and `Refresh` reloads them. With `json:"editor,omitzero"`, `web.JSON` and Inertia omit an unloaded editor but return `"editor": null` when no editor matched. `model.Is` also compares database connections. [#661](https://github.com/laravel/go-framework/pull/661)
* Password resets now look up users by email even when they sign in with a username. [Custom user providers](docs/authentication.md#finding-users-yourself) must implement `FindByEmail`. [#610](https://github.com/laravel/go-framework/pull/610)
* `model.FirstOrCreate` and `model.UpdateOrCreate` return an error without lookup attributes. `UpdateOrInsert` requires lookup attributes or a `Where` condition to prevent updating every row. [4d43c4d](https://github.com/laravel/go-framework/commit/4d43c4d8340b16e5324448eedeb77d27b785ec8e)
* `str.ULID`, `factory.Faker.ULID`, and model keys generated with `db:",ulid"` now use lowercase. Existing uppercase IDs remain unchanged. Check comparisons on case-sensitive databases. [#635](https://github.com/laravel/go-framework/pull/635)
* Remote search engines now index `numeric.Decimal` fields as numbers. Reimport affected models on Meilisearch. On Typesense and Turbopuffer, [rebuild the index](docs/search.md#creating-indexes) to change the field type. [d5e4546](https://github.com/laravel/go-framework/commit/d5e45466920c66191932ed27286844d5c1f274bf)
* `r.JSON` and `r.JSONInto` now apply input middleware. `TrimStrings` and `ConvertEmptyStrings` accept wildcards in `Except` paths, such as `items.*.code`. [#580](https://github.com/laravel/go-framework/pull/580)
* The server ends requests when the body stops arriving for 60 seconds. Set [`SERVER_BODY_TIMEOUT`](docs/deployment.md#limiting-connections) to change the idle limit. [#605](https://github.com/laravel/go-framework/pull/605)
* On Laravel Cloud, the default `TrustHosts` middleware accepts every domain Cloud routes to your application. [#604](https://github.com/laravel/go-framework/pull/604)
* `queue:clear` asks for confirmation in production. Pass `--force` in unattended scripts. Custom commands can use `Console.ConfirmToProceed` for the same prompt. [5ed03de](https://github.com/laravel/go-framework/commit/5ed03dedf4d33b814ee2de36a2987d202dc55286)
* Laravel sorts template blocks once when it compiles views instead of sorting them on every render. [#660](https://github.com/laravel/go-framework/pull/660)
* The [login throttling example](docs/authentication.md#throttling-login-attempts) now counts attempts before checking passwords so concurrent requests can't bypass the limit. It clears the count after a successful login. [#653](https://github.com/laravel/go-framework/pull/653)
* The [Sentry guide](docs/logging.md#sentry) now uses `sentry-go` v0.50. The [session guide](docs/session.md#the-database-session-table) describes the separate migration for the `sessions` table in new applications. [#607](https://github.com/laravel/go-framework/pull/607), [#630](https://github.com/laravel/go-framework/pull/630)

### Fixed

* Laravel Cloud managed queues (`cloud`) sign SQS requests with the platform's role credentials instead of picking up the application's `AWS_*` environment variables or shared profiles.
* Closed several request and WebSocket memory amplification paths: `Precognition-Validate-Only` matches wildcard patterns without compiling a regex; form, query, and multipart parsing enforce nested container limits and avoid quadratic path allocations in input transforms; multipart uploads cap per-part header size, count field names against `Limits.Body`, and limit empty file-input parts; `r.JSON` and `r.JSONInto` charge JSON container overhead against `Limits.Body`; validation sorts collection keys without allocating per-comparison errors and caps `:unexpected` in `AllowedKeys`; validation redirects bound flashed `_old_input` (and oversized cookie sessions skip encrypting and emitting `Set-Cookie` in production); and Reverb discards untrusted `channel_data` on public channels and defers parsing until authorization succeeds.
* Laravel skips `Exists` and `Unique` checks inside a list or object that fails validation. List limits still apply when Precognition selects only the items.
* `web.Back` and validation redirects ignore unsafe and cross-origin `Referer` headers. [#577](https://github.com/laravel/go-framework/pull/577)
* Text validation rules read transformed strings. Rules for nested slice items now receive the bound Go value instead of the raw input. [#608](https://github.com/laravel/go-framework/pull/608), [#530](https://github.com/laravel/go-framework/pull/530)
* `model.Fresh` and `model.Refresh` read from the write connection to avoid stale replicas. Locking queries also use the writer for eager loads and aggregates. [8f10614](https://github.com/laravel/go-framework/commit/8f10614b84ef9f8df6a310d8e7284e7c0009e593)
* Scoped many-to-many writes (`model.Detach`, `model.DetachFrom`, and `model.UpdateJoinRow`) read matching keys from the write connection to avoid stale replicas.
* Model writes convert numbers and strings for pointer fields and treat typed nil pointers as nil. [#568](https://github.com/laravel/go-framework/pull/568)
* Updating a JSON path in a `NULL` column starts with an empty object. PostgreSQL comparisons against numbers and booleans now treat JSON `null` as SQL `NULL`. [a544b78](https://github.com/laravel/go-framework/commit/a544b78e3e85015ae9fe86e0e3b328765a97f4ac), [0d85cdb](https://github.com/laravel/go-framework/commit/0d85cdb687d47dd4cb1aa134fecfe0132671a627)
* `Count` works on queries with `Having` and no explicit `Select`. [#518](https://github.com/laravel/go-framework/pull/518)
* `db.InTransaction` no longer counts ended transactions or the transaction that `RefreshDatabase` uses to isolate a test. [b8c32fd](https://github.com/laravel/go-framework/commit/b8c32fdda8a7bcb80f16455e2a28aeb91460c5c4)
* Selecting the default database connection by name reuses its pool. PostgreSQL and MySQL pool checks now count time spent in hibernation when deciding whether to reuse a connection. [#578](https://github.com/laravel/go-framework/pull/578), [#582](https://github.com/laravel/go-framework/pull/582)
* New `sessions` tables use an unsigned `user_id` on MySQL and MariaDB to match the default `users.id`. [#664](https://github.com/laravel/go-framework/pull/664)
* Cancelling a workflow lets the running step finish. Workflows reschedule early wake-ups, and Redis and SQS round job delays up to avoid running jobs early. [#581](https://github.com/laravel/go-framework/pull/581), [#557](https://github.com/laravel/go-framework/pull/557)
* Queue timeout errors now name the job that timed out. [#637](https://github.com/laravel/go-framework/pull/637)
* Inertia renders nil `*inertia.Prop` values as `null` and avoids duplicate page titles during server-side rendering. [#601](https://github.com/laravel/go-framework/pull/601), [#571](https://github.com/laravel/go-framework/pull/571)
* Short streamed responses keep their implicit `Content-Length` when a route has a timeout. [#609](https://github.com/laravel/go-framework/pull/609)
* Local disks treat a path beneath a file as missing. [#616](https://github.com/laravel/go-framework/pull/616)
* Long links wrap inside the default email layout. [fd2e549](https://github.com/laravel/go-framework/commit/fd2e5497c32304efcc51819382404e66ea5c4619)
