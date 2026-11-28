package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"mailflow1/internal/mailflow"
)

func (s *Store) Claim(ctx context.Context, leaseDuration time.Duration) (mailflow.Lease, error) {
	var lease mailflow.Lease
	err := s.pool.QueryRow(ctx, `
		WITH candidate AS (
		    SELECT id FROM email_jobs
		    WHERE status IN ('queued', 'retry_scheduled') AND next_run_at <= statement_timestamp()
		    ORDER BY next_run_at, id LIMIT 1 FOR UPDATE SKIP LOCKED
		), claimed AS (
		    UPDATE email_jobs AS j
		    SET status = 'leased', next_run_at = NULL,
		        lease_token = gen_random_uuid(), lease_expires_at = clock_timestamp() + $1::interval
		    FROM candidate WHERE j.id = candidate.id
		    RETURNING j.id, j.status, j.attempt_count, j.lease_token
		), event AS (
		    INSERT INTO email_events (job_id, status, attempt_count, occurred_at)
		    SELECT id, status, attempt_count, clock_timestamp() FROM claimed
		)
		SELECT id::text, lease_token::text FROM claimed`, interval(leaseDuration)).Scan(&lease.ID, &lease.Token)
	if errors.Is(err, pgx.ErrNoRows) {
		return mailflow.Lease{}, mailflow.ErrNotFound
	}
	return lease, err
}

func (s *Store) BeginAttempt(ctx context.Context, lease mailflow.Lease) (mailflow.Attempt, error) {
	attempt := mailflow.Attempt{Lease: lease}
	// Start the local monotonic clock before the round trip. The resulting deadline
	// cannot exceed the lease even if the worker and database clocks differ.
	started := time.Now()
	var remainingMicros int64
	err := s.pool.QueryRow(ctx, `
		WITH locked AS (
		    SELECT id FROM email_jobs
		    WHERE id = $1::text::uuid AND lease_token = $2::text::uuid AND status = 'leased'
		    FOR UPDATE
		), tick AS MATERIALIZED (
		    SELECT id, clock_timestamp() AS ts FROM locked
		), begun AS (
		    UPDATE email_jobs AS j SET status = 'submitting', attempt_count = attempt_count + 1
		    FROM tick WHERE j.id = tick.id AND j.lease_expires_at > tick.ts
		    RETURNING j.id, j.status, j.attempt_count, j.recipient, j.subject, j.body,
		        tick.ts, (EXTRACT(EPOCH FROM (j.lease_expires_at - tick.ts)) * 1000000)::bigint AS remaining
		), event AS (
		    INSERT INTO email_events (job_id, status, attempt_count, occurred_at)
		    SELECT id, status, attempt_count, ts FROM begun
		)
		SELECT recipient, subject, body, attempt_count, remaining FROM begun`, lease.ID, lease.Token).
		Scan(&attempt.To, &attempt.Subject, &attempt.Body, &attempt.Count, &remainingMicros)
	if errors.Is(err, pgx.ErrNoRows) {
		return mailflow.Attempt{}, mailflow.ErrLeaseLost
	}
	if err != nil {
		return mailflow.Attempt{}, err
	}
	attempt.Deadline = started.Add(time.Duration(remainingMicros) * time.Microsecond)
	return attempt, nil
}

func (s *Store) FinishAttempt(ctx context.Context, attempt mailflow.Attempt, outcome mailflow.Outcome) error {
	status, delay, reason := resolution(attempt.Count, outcome)
	result, err := s.pool.Exec(ctx, `
		WITH locked AS (
		    SELECT id FROM email_jobs
		    WHERE id = $1::text::uuid AND lease_token = $2::text::uuid AND status = 'submitting'
		    FOR UPDATE
		), tick AS MATERIALIZED (
		    SELECT id, clock_timestamp() AS ts FROM locked
		), finished AS (
		    UPDATE email_jobs AS j SET status = $3, lease_token = NULL, lease_expires_at = NULL,
		        next_run_at = CASE WHEN $3 = 'retry_scheduled' THEN tick.ts + $4::interval END
		    FROM tick WHERE j.id = tick.id AND j.lease_expires_at > tick.ts AND j.attempt_count = $5
		    RETURNING j.id, j.status, j.attempt_count, tick.ts
		)
		INSERT INTO email_events (job_id, status, attempt_count, occurred_at, reason)
		SELECT id, status, attempt_count, ts, NULLIF($6, '') FROM finished`,
		attempt.ID, attempt.Token, status, interval(delay), attempt.Count, reason)
	if err == nil && result.RowsAffected() == 0 {
		return mailflow.ErrLeaseLost
	}
	return err
}

func resolution(attempt int, outcome mailflow.Outcome) (mailflow.Status, time.Duration, string) {
	delays := [...]time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute}
	switch outcome.Kind {
	case mailflow.Accepted:
		return mailflow.SMTPAccepted, 0, ""
	case mailflow.TemporaryFailure:
		if attempt >= 1 && attempt <= len(delays) {
			return mailflow.RetryScheduled, delays[attempt-1], outcome.Reason
		}
		return mailflow.Failed, 0, "attempt limit reached: " + outcome.Reason
	case mailflow.PermanentFailure:
		return mailflow.Failed, 0, outcome.Reason
	case mailflow.UnknownDelivery:
		return mailflow.DeliveryUnknown, 0, outcome.Reason
	default:
		return mailflow.DeliveryUnknown, 0, "SMTP outcome was unavailable"
	}
}

func (s *Store) RecoverExpired(ctx context.Context) (int64, error) {
	result, err := s.pool.Exec(ctx, `
		WITH expired AS (
		    SELECT id, status AS prior_status FROM email_jobs
		    WHERE status IN ('leased', 'submitting') AND lease_expires_at <= statement_timestamp()
		    ORDER BY lease_expires_at, id LIMIT 100 FOR UPDATE SKIP LOCKED
		), recovered AS (
		    UPDATE email_jobs AS j SET lease_token = NULL, lease_expires_at = NULL,
		        status = CASE WHEN expired.prior_status = 'leased' THEN 'queued' ELSE 'delivery_unknown' END,
		        next_run_at = CASE WHEN expired.prior_status = 'leased' THEN clock_timestamp() END
		    FROM expired WHERE j.id = expired.id
		    RETURNING j.id, j.status, j.attempt_count, expired.prior_status
		)
		INSERT INTO email_events (job_id, status, attempt_count, occurred_at, reason)
		SELECT id, status, attempt_count, clock_timestamp(),
		    CASE WHEN prior_status = 'leased' THEN 'lease expired before SMTP submission started'
		         ELSE 'lease expired after SMTP submission started' END
		FROM recovered`)
	return result.RowsAffected(), err
}

func interval(duration time.Duration) pgtype.Interval {
	return pgtype.Interval{Microseconds: duration.Microseconds(), Valid: true}
}
