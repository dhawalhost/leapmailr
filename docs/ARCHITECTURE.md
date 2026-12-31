# How the backend is organised

One Go program and one PostgreSQL database. There is no Redis or message broker to run. You can start a second copy of the program against the same database: each email is claimed by one worker only.

```
request ─► middleware ─► handlers ─► service ─► models (PostgreSQL)
                                       │
                                       ▼ stores the email and a job together
                                  email_jobs table
                                       │
                                       ▼ claimed with SKIP LOCKED
                                    delivery ─► message (builds the email)
                                       │     └► provider (hands it over)
                                       ▼
                                    Observer (alerts)
```

Form messages for other apps take a second, smaller path: `service` saves the message and a row in `forwards` together, and `forward` sends it to Slack, Discord or a web address.

| Package | Its one job | It must not know about |
| --- | --- | --- |
| `handlers` | Read a request, call a service, write the answer | SQL, email delivery |
| `service` | The rules of the product: accounts, templates, forms, alerts | HTTP |
| `delivery` | Take queued emails to a provider: route, fail over, retry, never send twice | Templates, forms, alerts |
| `forward` | Take form messages to other apps: retry, slow down when asked | Accounts, email, alerts |
| `worker` | Run queued jobs and share the workers fairly between customers | What the jobs are |
| `provider` | Talk to one email provider | The queue and the database |
| `message` | Turn a template and its values into a finished email | Everything else |
| `erasure` | Delete everything that belongs to an account | Everything else |
| `inbound` | Read an email someone sent back: the words, without the quote | Accounts, the database |
| `files` | Decide which files a form accepts, and ask the virus scanner | Accounts, the database |
| `sender` | Say which addresses a domain or a login proves, and read DNS | Accounts, the queue |
| `netguard` | Keep customer-chosen addresses away from our own network | Everything else |
| `models` | The tables | Everything else |

Imports only go down this list. `service/background.go` is the one place where delivery is connected to the rest.

## What you can replace

| To change this | Do this |
| --- | --- |
| Add a provider with its own HTTP API | Implement `provider.Sender` and return it from `provider.New` |
| Send form messages to another app | Add a kind to `forward/forward.go` and a function that builds its request |
| Keep a queue somewhere other than PostgreSQL | Implement `delivery.Store` or `forward.Store` |
| React to sent or failed emails | Implement `delivery.Observer` |

`delivery/queue_test.go` replaces the sender, store and observer to test the queue without a database or a mail server.

## Patterns in use

- **Outbox.** An email and its job are saved in one transaction, so an accepted email is never lost. Form messages and their copies for other apps work the same way.
- **Lease.** A worker holds a job for five minutes. If the server dies, another worker picks it up. If it died while handing the email over, the email becomes `unconfirmed` instead of being sent twice.
- **Circuit breaker** (`gokit/circuitbreaker`). A provider that fails three times in a row goes to the back of the line for a minute, so emails don't wait for it to time out. With no other provider it is still tried.
- **Bulkhead** (`gokit/bulkhead`). One customer can use at most four in five workers, so a slow provider of theirs doesn't hold up everyone else.
- **Quota.** `service/limits.go` refuses emails over an account's daily limit before they are queued. A paused account keeps its queue: `Claim` skips its jobs until someone resumes it.
- **Retry with growing delays**, and a rate limit for each provider.
- **One error type** (`gokit/errors`). A service returns `invalid(...)` or `missing(...)` with a message for the customer. `respondError` turns it into an answer. Any other error is logged, and the customer only sees "Something went wrong".
- **Request rules.** `binding` tags on request types are checked by `utils.RequestValidator`, which names the field that is wrong.
- **Masked logs** (`gokit/logger`). Fields named like passwords, tokens and keys are hidden.

## Not needed yet

gokit also has Redis, Kafka, sagas, sharding and more. Add one when you can name the problem it solves:

| When this happens | Add |
| --- | --- |
| Several servers need to share request limits | `gokit/ratelimit` with Redis. Limits are counted per server today |
| An event has several slow listeners | `gokit/eventbus` behind `delivery.Observer` |
| The database is busy with reads | A read replica through `gokit/database` |

## Still to move

Most of `service` still finds the database through `database.GetDB()` instead of being given it. Move one area at a time, the way `delivery` was done: its own package, a small interface for what it needs, and tests that replace it.
