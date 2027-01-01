# Laravel Go Changelog

## [Unreleased](https://github.com/laravel/go-framework/compare/v0.7.0...0.x)

### Added

* Add package `go.laravel.com/api` for [building typed JSON APIs](docs/api.md) with model-backed resources, declarative filtering and sorting, bounded relationship includes, validation-backed OpenAPI 3.1.2 generation, local Scalar documentation, and the `api:export` and `api:docs` commands.

## [v0.7.0](https://github.com/laravel/go-framework/compare/v0.6.0...v0.7.0) - 2026-12-26

Before you upgrade, read the [upgrade guide](docs/upgrade.md#v0-7-0). `numeric.Decimal` can no longer be compared with `==`, and if your environment sets `ASSET_URL`, your pages now load their assets from it.

### Added

* Set `ASSET_URL` to [serve your built Vite assets from a CDN](docs/vite.md#serving-assets-from-a-cdn). [#962](https://github.com/laravel/go-framework/pull/962)
* Set `SQS_REGION` when your [SQS queues](docs/queues.md#amazon-sqs) are in a different region from your other AWS services. [#959](https://github.com/laravel/go-framework/pull/959)
* Return `auth.ErrUserNotFound` from a [user provider or request guard](docs/authentication.md#stateless-authentication) to turn a user away. You may also return a query's error as it is when no row matches. [#948](https://github.com/laravel/go-framework/pull/948)
* `WhereJSONContains` can use a GIN index on PostgreSQL and a multi-valued index on MySQL. [#956](https://github.com/laravel/go-framework/pull/956)
* When a [sub-agent's](docs/ai.md#sub-agents) tool needs approval, the parent agent pauses and lists it with its own pending approvals. [#1000](https://github.com/laravel/go-framework/pull/1000)
* Agents can send PDFs, audio, and other files to OpenAI-compatible providers, instead of only images. [#979](https://github.com/laravel/go-framework/pull/979)

### Changed

* `numeric.Decimal` can't be compared with `==`. Use `Equal` or `Cmp`. [#965](https://github.com/laravel/go-framework/pull/965)
* Dispatching a chain fails when a `Catch` callback has no `Catch` method. [#961](https://github.com/laravel/go-framework/pull/961)
* Prompts [check their default](docs/console.md#running-unattended) before they accept it, including when a command runs unattended. [#985](https://github.com/laravel/go-framework/pull/985)
* Stored AI conversations keep a [reference to each file](docs/ai.md#attachments-in-stored-conversations) attached from a storage disk or a local path, instead of a copy of the file. [#954](https://github.com/laravel/go-framework/pull/954)
* Gemini and OpenAI-compatible providers receive the options you set with `Option`, and each provider in a failover chain receives its own options. [#1005](https://github.com/laravel/go-framework/pull/1005)
* Gemini requests fail when a web search has a domain filter, because Gemini can't apply it. [#978](https://github.com/laravel/go-framework/pull/978)
* Typesense searches that filter by `nil` return an error, and so do Meilisearch searches that compare a range or a list with `nil`. [#1004](https://github.com/laravel/go-framework/pull/1004)
* [`workflow:recover`](docs/workflows.md#commands) waits until a run is 15 minutes overdue, so it no longer repeats jobs that are still in the queue. [#983](https://github.com/laravel/go-framework/pull/983)
* `laravel.Run` loads `.env` into the process environment before it builds your application, so libraries you set up in `services.New` can read it. [#1002](https://github.com/laravel/go-framework/pull/1002)

### Fixed

Database, cache, and queues:

* On MySQL and MariaDB, a transaction that a deadlock rolled back returns the deadlock, even if your code ignores the first error. [#997](https://github.com/laravel/go-framework/pull/997)
* On MySQL and MariaDB, an update or upsert that both sets a column and reads it in another expression reads the value from before the update. [#1006](https://github.com/laravel/go-framework/pull/1006)
* Changing join rows through a `belongs_to_many` relationship with a scope leaves the pair's other join rows alone. [#957](https://github.com/laravel/go-framework/pull/957)
* Calculations and comparisons with a `numeric.Decimal` stay exact on MariaDB, work with integer columns on PostgreSQL, and compare as numbers on SQLite. [#973](https://github.com/laravel/go-framework/pull/973)
* `LimitPer` with `Distinct` counts each row once. [#975](https://github.com/laravel/go-framework/pull/975)
* Counts and other aggregates work on a grouped or distinct query that has an order. [#998](https://github.com/laravel/go-framework/pull/998)
* Updating several items of a JSON array applies them in order, so item 10 comes after item 9. [#969](https://github.com/laravel/go-framework/pull/969)
* `model.Update` skips timestamps that were `nil` and stay `nil`. [#1003](https://github.com/laravel/go-framework/pull/1003)
* Reading a table's columns on MariaDB returns `nil` for a column without a default. [#984](https://github.com/laravel/go-framework/pull/984)
* The database cache store accepts keys longer than 255 characters. [#953](https://github.com/laravel/go-framework/pull/953)
* Large SQS payloads are kept for 14 days after a delayed job is due, instead of 14 days after you dispatch it. [#993](https://github.com/laravel/go-framework/pull/993)
* API requests that use a session follow `PreventStaleDatabaseReads` when your `web` middleware group has it. [#991](https://github.com/laravel/go-framework/pull/991)

Views and responses:

* `selected` and `checked` match `bool` values, including pointers and your own `bool` types. [#963](https://github.com/laravel/go-framework/pull/963)
* Views and translations print floats in digits, such as `1250000.5` instead of `1.2500005e+06`. Translations also show the value of a pointer, and nothing for `nil`. [#972](https://github.com/laravel/go-framework/pull/972)
* Relationships that you loaded and found empty appear as `null` in views and broadcasts, instead of being left out. [#970](https://github.com/laravel/go-framework/pull/970)
* The `unique` view helper compares pointers by their values. [#960](https://github.com/laravel/go-framework/pull/960)
* `web.Fail` responds with a `403` when a signed URL is invalid or expired. [#966](https://github.com/laravel/go-framework/pull/966)

AI SDK:

* An approved tool call runs once, even if two requests approve it, and its result is saved even if the user disconnects. [#996](https://github.com/laravel/go-framework/pull/996), [#1000](https://github.com/laravel/go-framework/pull/1000)
* Web searches on OpenAI and xAI follow the domains you allow or block. [#978](https://github.com/laravel/go-framework/pull/978)
* A stream from Anthropic or an OpenAI-compatible provider that ends early fails instead of looking like a complete answer. [#967](https://github.com/laravel/go-framework/pull/967)
* Failover stops once a stream has sent part of its answer, so users never see two answers joined together. [#986](https://github.com/laravel/go-framework/pull/986)
* Errors that an OpenAI-compatible provider sends in a successful response or in a stream are reported as errors. [#990](https://github.com/laravel/go-framework/pull/990)
* When OpenAI refuses a request, you receive the refusal message, and Laravel doesn't ask for the structured output again. [#980](https://github.com/laravel/go-framework/pull/980)
* When Laravel repairs structured output, the conversation stores the accepted answer with the tokens used by both attempts. [#968](https://github.com/laravel/go-framework/pull/968)
* Tools and output with open-ended fields, such as a map, work on OpenAI. [#981](https://github.com/laravel/go-framework/pull/981)
* Optional fields in structured output accept `null`. [#977](https://github.com/laravel/go-framework/pull/977)
* An agent can't run a tool that your step middleware removed. [#951](https://github.com/laravel/go-framework/pull/951)
* Changes you make to one step's messages no longer end up in the stored conversation. [#1001](https://github.com/laravel/go-framework/pull/1001)
* A failed run no longer marks an earlier reply as failed. [#995](https://github.com/laravel/go-framework/pull/995)
* Claude requests use the thinking and sampling settings that the model's version supports. [#982](https://github.com/laravel/go-framework/pull/982)
* Gemini conversations replay earlier replies in their original order. [#994](https://github.com/laravel/go-framework/pull/994)
* Cached embeddings are read from the cache store you choose. [#976](https://github.com/laravel/go-framework/pull/976)
* Conversation titles are no longer cut in the middle of a character. [#988](https://github.com/laravel/go-framework/pull/988)
* Pruning old conversations deletes them in batches. [#950](https://github.com/laravel/go-framework/pull/950)
* Uploads and generated media get the right extension and MIME type, such as `.aac` and `.webm`. [#952](https://github.com/laravel/go-framework/pull/952), [#964](https://github.com/laravel/go-framework/pull/964)

Other fixes:

* Prompts read pasted text and arrow keys correctly, and keep text you type ahead for the next prompt. [#971](https://github.com/laravel/go-framework/pull/971)
* A process keeps all of its output when your writer is slow. [#992](https://github.com/laravel/go-framework/pull/992)
* `laraveltest.RefreshDatabase` runs migrations with your application's services available. [#989](https://github.com/laravel/go-framework/pull/989)

## [v0.6.0](https://github.com/laravel/go-framework/compare/v0.5.0...v0.6.0) - 2026-12-26

Before you upgrade, read the [upgrade guide](docs/upgrade.md#v0-6-0). Some default table names have changed, and login attempts are now throttled by default.

### API authentication

Your users can now [create personal access tokens](docs/api-authentication.md) for mobile apps, scripts, and integrations. You may limit each token to scopes such as `orders:read`, give it an expiration date, and revoke it at any time. Your own frontend may instead [call API routes with its session cookie](docs/api-authentication.md#single-page-apps) and CSRF protection. Both work with your existing user provider and `auth.Authenticate` middleware, and you enable each one separately with `m.Tokens` and `m.StatefulAPI`. [#867](https://github.com/laravel/go-framework/pull/867), [#947](https://github.com/laravel/go-framework/pull/947)

### Two-factor authentication

Users can now [protect their accounts with an authenticator app](docs/two-factor-authentication.md). Laravel generates the QR code and recovery codes, and your existing login handler sends users who have enabled it to your challenge page. [#929](https://github.com/laravel/go-framework/pull/929)

The same release adds more ways to protect accounts:

* [`auth.RequirePassword`](docs/authentication.md#password-confirmation) asks users to confirm their password before they reach a sensitive page.
* `auth.Attempt` and `auth.Validate` allow [five attempts per minute](docs/authentication.md#throttling-login-attempts) by default.
* [`auth.LogoutOtherDevices`](docs/authentication.md#logging-out-other-devices) signs a user out everywhere else.

### Database queries

* Sort models by a relationship's [sum, average, minimum, or maximum](docs/model-relationships.md#sums-extremes-averages-and-existence) with methods such as `OrderBySumDesc("posts", "votes")`. [#814](https://github.com/laravel/go-framework/pull/814)
* Update a table with values from another table or query using [`UpdateFrom`](docs/queries.md#updating-from-another-source). [#866](https://github.com/laravel/go-framework/pull/866)
* Lock only some of the joined tables with [`LockOnly`](docs/queries.md#locking-specific-tables), or let other transactions insert related rows with [`LockForNoKeyUpdate`](docs/queries.md#non-key-updates). [#866](https://github.com/laravel/go-framework/pull/866)

### File storage and mail

* Delete many files with one call to [`storage.DeleteMany`](docs/filesystem.md#deleting-files). [#813](https://github.com/laravel/go-framework/pull/813)
* Choose the [encryption and storage class](docs/filesystem.md#s3-encryption-and-storage-class) of an S3 disk's files. [#852](https://github.com/laravel/go-framework/pull/852)
* Set how often Laravel retries [queued mail](docs/mail.md#queueing-mail) with `MAIL_TRIES` and `MAIL_BACKOFF`, or with `Tries` and `Backoff` on one email. [#865](https://github.com/laravel/go-framework/pull/865)

### AI SDK

* Record failed streams with `OnError`. [#810](https://github.com/laravel/go-framework/pull/810)
* Report your AG-UI client's own IDs with `ThreadID` and `RunID`. [#812](https://github.com/laravel/go-framework/pull/812)
* Read the provider's own usage details, such as Anthropic's web search count, from each step's `RawUsage`. [#920](https://github.com/laravel/go-framework/pull/920)
* Check whether a provider supports images, audio, or another kind of AI with `Registry.Service`. [#798](https://github.com/laravel/go-framework/pull/798)

### Added

* `m.TrustedHeaders` chooses [which forwarded headers](docs/middleware.md#trusting-proxies) Laravel accepts from your proxies. [#818](https://github.com/laravel/go-framework/pull/818)

### Changed

* Default table names, resource route parameters, and the `str.Plural` and `str.Singular` helpers follow new English inflection rules. For example, the `Feedback` model now uses the `feedback` table.
* `Middleware.Proxies` is now `Middleware.TrustedProxies`. [#818](https://github.com/laravel/go-framework/pull/818)
* Commands, jobs, workflows, and broadcast events with an optional method that Laravel can't call now return an error instead of ignoring the method.
* `laravel.BuildServices` stores a returned pointer or interface directly.
* Dispatching a unique job that is already waiting or running returns an empty `queue.JobID`. [#743](https://github.com/laravel/go-framework/pull/743)
* PostgreSQL queries bind `WhereIn` lists as one array, and every database binds limits and offsets, so PostgreSQL can reuse prepared statements. [#226](https://github.com/laravel/go-framework/pull/226), [#227](https://github.com/laravel/go-framework/pull/227)
* Visitors who read Traditional Chinese, such as `zh_TW`, no longer see Simplified Chinese translations. [#803](https://github.com/laravel/go-framework/pull/803)

### Fixed

Database:

* MySQL and MariaDB upserts fail with a unique violation, instead of updating a different row, when a row conflicts on another unique index. [#826](https://github.com/laravel/go-framework/pull/826)
* `model.Update` keeps an explicit `updated_at` value even when it equals the value the model already holds. [#742](https://github.com/laravel/go-framework/pull/742)
* `model.Update` writes maps, slices, and pointers that you changed in place. [#820](https://github.com/laravel/go-framework/pull/820)
* A rolled back transaction restores the model's fields, so repeating the update writes them again. [#823](https://github.com/laravel/go-framework/pull/823)
* Limits in relationship filters, counts, and aggregates apply to each parent. [#822](https://github.com/laravel/go-framework/pull/822)
* Relationships that use `Distinct` with a join no longer repeat models in limited eager loads and aggregates. [#815](https://github.com/laravel/go-framework/pull/815)
* Updating a nested JSON path creates missing and null parents, and setting a path to a null expression on PostgreSQL no longer erases the column. [#827](https://github.com/laravel/go-framework/pull/827), [#817](https://github.com/laravel/go-framework/pull/817)
* Comparisons with a whole JSON column match arrays and objects on MySQL and MariaDB. [#851](https://github.com/laravel/go-framework/pull/851), [#869](https://github.com/laravel/go-framework/pull/869)
* Waiting for a database cache lock continues when MySQL reports a deadlock. [#854](https://github.com/laravel/go-framework/pull/854)
* `PreventStaleDatabaseReads` runs before `auth.Session`, so a user who just registered is found on the next request.
* SQLite schema dumps leave out shadow tables with newer versions of `sqlite3`. [#796](https://github.com/laravel/go-framework/pull/796)

Requests and scheduling:

* JSON responses list map keys in the same order every time, so identical responses have the same `ETag`. [#821](https://github.com/laravel/go-framework/pull/821)
* Route constraints apply while Laravel chooses a route, so a refused value can still match another route or a fallback. [#819](https://github.com/laravel/go-framework/pull/819)
* `r.Is` keeps an encoded slash inside its path segment. [#690](https://github.com/laravel/go-framework/pull/690)
* Multipart bodies follow `Limits.Body` unless Laravel reads them as a form. [#688](https://github.com/laravel/go-framework/pull/688)
* Large number input has a limit on digits and exponents. [#689](https://github.com/laravel/go-framework/pull/689)
* Storage mounts match the decoded request path. [#691](https://github.com/laravel/go-framework/pull/691)
* Workflow URLs with a zero or negative duration expire. [#648](https://github.com/laravel/go-framework/pull/648)
* Date comparison rules read each field in its own `DateFormat`. [#924](https://github.com/laravel/go-framework/pull/924)
* Tasks that use both `OnOneRunner` and `WithoutOverlapping` no longer skip a repeat on every server. [#825](https://github.com/laravel/go-framework/pull/825)
* The development reload script no longer holds connections open for pages in the back/forward cache. [#799](https://github.com/laravel/go-framework/pull/799)

AI SDK:

* A stream that ends early fails instead of looking like a complete answer. [#801](https://github.com/laravel/go-framework/pull/801)
* Prompts and agents follow the timeout you set. [#933](https://github.com/laravel/go-framework/pull/933)
* Tool calls cut off by the token limit no longer run. [#922](https://github.com/laravel/go-framework/pull/922)
* Conversations keep working after a new message is sent while a tool call waits for approval. [#800](https://github.com/laravel/go-framework/pull/800)
* Anthropic web searches and fallback replies stay in the conversation between steps. [#921](https://github.com/laravel/go-framework/pull/921), [#923](https://github.com/laravel/go-framework/pull/923)
* Errors no longer include API keys that a provider quotes. [#811](https://github.com/laravel/go-framework/pull/811)
* OpenAI-compatible endpoints may send numeric content and tool calls without an index. [#795](https://github.com/laravel/go-framework/pull/795), [#809](https://github.com/laravel/go-framework/pull/809)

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
