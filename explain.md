# MailFlow — Reliable email delivery

## Project idea

Build a service that accepts an email, sends it now or at a scheduled time, and lets the caller see what happened to it. The current MailFlow worker removes a job from Redis before sending and logs any SMTP error. The next version gives each email a durable record with its current status, next retry time, and delivery history.

The central design question is what to do when a request is repeated, two workers pick up jobs at the same time, or a worker crashes during a send. Those are the scenarios to build and demonstrate.

## Architecture

```mermaid
flowchart LR
    Client -->|Submit email or check status| API[Go API]
    API -->|Store jobs and read history| DB[(PostgreSQL)]
    Worker[Go workers] -->|Claim due jobs and record results| DB
    Worker -->|Submit via SMTP| Mailpit[Mailpit]
```

- **Go API** validates incoming requests, saves jobs, and returns a job ID the caller can use to check status.
- **PostgreSQL** takes over the queue from Redis and stores job history. Keeping both in one database lets a transaction update a job and record its status change together. A persistent Docker volume keeps jobs across container restarts.
- **Go workers** poll for due jobs. Multiple instances can share the queue. A periodic check handles jobs whose workers stopped responding.
- **Mailpit** captures successful sends for the local demo. A small scripted SMTP server can return specific SMTP replies or disconnect mid-send to test failures.

## API and data

| Endpoint | Behavior |
| --- | --- |
| `POST /send-email` | Accepts `to`, `subject`, `body`, and optional `send_at`. Requires an `Idempotency-Key` header. A new request returns `202 Accepted` with the job ID. |
| `GET /emails/{id}` | Returns the current status, attempt count, next retry time if applicable, and a timestamped history. |

Store the idempotency key under a unique constraint and save a fingerprint of the validated request. If a caller times out and repeats the same request with the same key, return the existing job ID. If that key is reused with different input, return `409 Conflict`. Fingerprint an omitted `send_at` consistently, then assign its actual run time when the job is created.

Use an `email_jobs` table for the message, status, attempt count, next run time, and lease details. Use an `email_events` table for timestamped status changes and failure reasons. Index queued jobs by next run time so the worker can find due jobs efficiently.

## Delivery flow

1. **Queue the email.** The API creates the job and its first history event in one transaction. A job becomes eligible at `send_at`, or immediately if the caller omitted it.
2. **Claim a due job.** A worker uses `FOR UPDATE SKIP LOCKED` to skip rows another worker is claiming. In the same short transaction it records a lease token and expiration. It then commits and releases the row lock before doing any network work. [PostgreSQL locking documentation](https://www.postgresql.org/docs/current/sql-select.html#SQL-FOR-UPDATE-SHARE)
3. **Start the attempt.** Before contacting SMTP, the worker checks its lease, records that submission is starting, and increments the attempt count in one transaction. The SMTP deadline fits within the remaining lease. Any result update must match the current lease token and an unexpired lease.
4. **Record the outcome.** Update the job and append an event in one transaction. The next action depends on what the worker knows about the SMTP exchange.

| Outcome | What MailFlow does |
| --- | --- |
| SMTP confirms acceptance after the message body | Marks the job `smtp_accepted`. This records that the SMTP server took responsibility for the message. |
| SMTP returns a temporary rejection such as `451`, or the connection fails before the message can be accepted | Schedules another attempt with increasing delays. Start with four total attempts and delays of 30 seconds, 2 minutes, and 10 minutes. |
| SMTP returns a permanent rejection such as `550`, or the job uses up its attempts | Marks the job `failed` and saves the reason. |
| The connection drops while waiting for the final SMTP reply | Marks the job `delivery_unknown` and stops automatic retries. The server could already have accepted it, so a resend could create a duplicate. |

The worker can use an SMTP client that exposes the submission stages so it can tell a connection failure before sending from a lost reply after sending the message body. [SMTP specification](https://www.rfc-editor.org/rfc/rfc5321.html#section-4.2.5)

When a lease expires before the worker records that submission is starting, the recovery check puts the job back in the queue. When it expires after that point, the check marks the job `delivery_unknown`. That includes the case where SMTP accepted the message and the worker crashed before saving the result. This trades an automatic retry in ambiguous cases for a lower risk of sending duplicate emails.

## Build order

1. **Persist jobs and expose status.** Add the PostgreSQL schema, submit endpoint, and status endpoint. Confirm that duplicate requests share a job ID and that conflicting requests return `409`.
2. **Send across two worker instances.** Implement job claiming, scheduling, and the SMTP send. Submit a batch and check that each job has one recorded attempt and appears once in Mailpit. Submit a future job and verify that neither worker starts it early.
3. **Exercise failures.** Simulate `451` followed by success, `550`, and a lost final reply. Kill a worker before it starts submission to demonstrate recovery, then kill it after SMTP accepts the message and before it records the result to demonstrate `delivery_unknown`. Use the status endpoint to show how each job moved through the system.
