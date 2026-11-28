CREATE TABLE email_jobs (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    idempotency_key text NOT NULL UNIQUE,
    fingerprint bytea NOT NULL CHECK (octet_length(fingerprint) = 32),
    recipient text NOT NULL,
    subject text NOT NULL,
    body text NOT NULL,
    status text NOT NULL CHECK (status IN (
        'queued', 'leased', 'submitting', 'retry_scheduled',
        'smtp_accepted', 'failed', 'delivery_unknown'
    )),
    attempt_count integer NOT NULL DEFAULT 0 CHECK (attempt_count BETWEEN 0 AND 4),
    next_run_at timestamptz,
    lease_token uuid,
    lease_expires_at timestamptz,
    created_at timestamptz NOT NULL,
    CHECK ((status IN ('queued', 'retry_scheduled')) = (next_run_at IS NOT NULL)),
    CHECK ((status IN ('leased', 'submitting')) = (lease_token IS NOT NULL)),
    CHECK ((lease_token IS NULL) = (lease_expires_at IS NULL))
);

CREATE INDEX email_jobs_due ON email_jobs (next_run_at, id)
    WHERE status IN ('queued', 'retry_scheduled');
CREATE INDEX email_jobs_expired ON email_jobs (lease_expires_at, id)
    WHERE status IN ('leased', 'submitting');

CREATE TABLE email_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    job_id uuid NOT NULL REFERENCES email_jobs (id),
    status text NOT NULL,
    attempt_count integer NOT NULL,
    occurred_at timestamptz NOT NULL,
    reason text
);

CREATE INDEX email_events_history ON email_events (job_id, id);
