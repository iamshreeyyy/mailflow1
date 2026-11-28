# MailFlow

MailFlow accepts immediate or scheduled emails over HTTP, stores jobs and their history in PostgreSQL, and sends through SMTP. Multiple workers can share the same queue.

[Recruiter demo](https://iamshreeyyy.github.io/mailflow1/) · [Build and test results](https://github.com/iamshreeyyy/mailflow1/actions/workflows/ci.yml) · [Project design](explain.md)

The reviewer page includes nine recorded integration scenarios. Inspect actual job histories, a scheduled job before release, a retry before its next attempt, and the HTTP exchanges for replay and conflict. The live console runs with the Docker stack below.

## Start locally

From the project directory, use Docker with the Compose plugin.

```sh
docker compose up --build --scale worker=2
```

Open the [MailFlow demo](http://localhost:8080/) to submit jobs, inspect their HTTP requests and responses, and follow their delivery history. Captured emails appear in [Mailpit](http://localhost:8025). The API and workers initialize the schema on startup. PostgreSQL data persists in the `postgres_data` volume across container restarts.

## Demo walkthrough

1. Click **Submit email**. The HTTP panel shows `POST /send-email`, its JSON, the idempotency key, and the `202` response. The delivery panel polls `GET /emails/{id}` until the job reaches `smtp_accepted`. Open Mailpit to read the message.
2. Click **Replay same request**. MailFlow returns the same ID with `202` and adds no new attempt. Click **Change payload, reuse key** to see `409 Conflict`.
3. Click **Send in 15s**. The job starts `queued` with zero attempts and an eligible time. When due, a worker claims it and its history records submission and SMTP acceptance.
4. Open Mailpit’s **Settings → Chaos**. Set the **Recipient** trigger to `451` at 100% and submit an email. When the history shows `retry_scheduled`, set the probability back to 0%. The next attempt runs after 30 seconds. To see a permanent failure, repeat with `550` and reset the probability afterward. The setting applies to every submission to that local Mailpit instance while enabled.

Run the scripted disconnect and worker-crash demonstrations with the test database URL configured as described below.

```sh
go test -count=1 -v ./internal/delivery -run 'TestWorkerSMTPFailures|TestWorkerProcessCrashRecovery'
```

The tests verify that a lost final reply becomes `delivery_unknown`, a worker killed before SMTP submission leaves a reclaimable job, and a worker killed after SMTP acceptance leaves a job in `delivery_unknown` without another attempt.

To refresh the reviewer records, run the PostgreSQL integration tests with an absolute output directory.

```sh
MAILFLOW_DEMO_EVIDENCE="$PWD/api/review/evidence" go test -count=1 ./api ./internal/delivery ./internal/store
```

## API requests

```sh
# Submit an immediate email. Copy the id to check its status.
curl -i http://localhost:8080/send-email \
  -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: demo-1' \
  --data '{"to":"recipient@example.com","subject":"Hello","body":"Sent through MailFlow"}'

job_id='replace-with-job-id'
curl "http://localhost:8080/emails/$job_id"
```

In Windows PowerShell, the same request uses `Invoke-RestMethod`.

```powershell
$job = Invoke-RestMethod -Method Post -Uri 'http://localhost:8080/send-email' `
  -Headers @{ 'Idempotency-Key' = 'demo-1' } -ContentType 'application/json' `
  -Body '{"to":"recipient@example.com","subject":"Hello","body":"Sent through MailFlow"}'
Invoke-RestMethod -Uri "http://localhost:8080/emails/$($job.id)"
```

`POST /send-email` returns `202` with a JSON `id` and a `Location` header. Reuse the same key and input to retrieve the same ID. Reusing the key with different input returns `409`. Supply `send_at` as an RFC 3339 timestamp for scheduled delivery. The key must be 1–200 visible ASCII characters without commas. Request bodies are limited to 1 MiB.

`GET /emails/{id}` returns the current status, attempt count, next run or retry time when applicable, and timestamped events. `smtp_accepted` records the SMTP server's final acceptance. `delivery_unknown` records a missing final reply or a worker lease that expired during submission. These jobs require review before resending because SMTP may already have accepted them. Temporary failures get up to four total attempts with retry delays of 30 seconds, 2 minutes, and 10 minutes.

## Install dependencies and run tests

Install Go 1.25.7 or newer and start PostgreSQL for the integration suite.

```sh
go mod download
docker compose up -d --wait postgres
export MAILFLOW_TEST_DATABASE_URL='postgres://mailflow:mailflow@127.0.0.1:5432/mailflow?sslmode=disable'
go test -count=1 ./...
go vet ./...
```

In PowerShell, set the URL with `$env:MAILFLOW_TEST_DATABASE_URL = 'postgres://mailflow:mailflow@127.0.0.1:5432/mailflow?sslmode=disable'`. The tests create and remove isolated schemas using the supplied test account. Without the URL, `go test ./...` runs the unit tests. With it, the suite also runs concurrent submissions, a two-worker delivery batch, scheduled sends, SMTP rejections and disconnects, retry exhaustion, and process kills before submission and after SMTP acceptance.

GitHub Actions builds the project, checks the browser scripts, runs `go vet`, and runs the full test suite with Go's race detector and PostgreSQL before publishing the reviewer page.

## Deploy the live stack

Use a Linux host with Docker Compose 2.24.4 or later. Point a hostname at the server and allow inbound TCP ports 80 and 443 so Caddy can provision HTTPS. Run the deployment from a fresh Compose project so its PostgreSQL volume initializes with the deployment password.

1. Copy `deploy/.env.example` to `deploy/.env` and set `MAILFLOW_DOMAIN` and `MAILFLOW_REVIEW_USER`.
2. Set `MAILFLOW_DB_PASSWORD` to a random hex value, for example from `openssl rand -hex 24`.
3. Run `docker run --rm -it caddy:2-alpine caddy hash-password`, enter the reviewer password, and paste the resulting hash between the single quotes on the `MAILFLOW_REVIEW_PASSWORD_HASH` line.
4. From the repository root, start the stack and check its service status.

```sh
docker compose --env-file deploy/.env -p mailflow-live -f docker-compose.yml -f deploy/compose.yaml up -d --build --scale worker=2 --wait
docker compose --env-file deploy/.env -p mailflow-live -f docker-compose.yml -f deploy/compose.yaml ps
```

Share `https://<hostname>/review/` for public case histories. The live console, job API, and Mailpit inbox use HTTPS and require the reviewer username and password. PostgreSQL and SMTP listen on the internal Docker network. Mailpit captures email within the stack and persists the inbox in a named volume.

## Run the Go services directly

Start PostgreSQL and Mailpit with `docker compose up -d --wait postgres smtp`, or supply your own instances. Set `DATABASE_URL` for each process using the PostgreSQL URL shown in the test instructions, then run `go run ./api` and `go run ./worker` in separate terminals. Run a second `go run ./worker` to share the queue.

| Variable | Default |
| --- | --- |
| `DATABASE_URL` | Required PostgreSQL connection URL. The role needs schema creation privileges on first startup. |
| `HTTP_ADDR` | `:8080` |
| `SMTP_ADDR` | `127.0.0.1:1025` |
| `SMTP_FROM` | `hello@mailflow.com` |
| `SMTP_TIMEOUT` | `15s` |
| `LEASE_DURATION` | `30s` |
| `POLL_INTERVAL` | `250ms` |
| `RECOVERY_INTERVAL` | `1s` |

Use Go duration syntax such as `250ms` or `15s`. Leave at least 250 ms between the SMTP timeout and the lease duration so the worker can save the outcome. The SMTP client supports STARTTLS when offered and expects a relay that accepts unauthenticated submissions from the worker. The Compose stack uses loopback ports and demo database credentials. For a server deployment, provide your own PostgreSQL connection settings and put the API behind your access controls.
