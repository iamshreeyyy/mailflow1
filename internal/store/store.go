package store

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mailflow1/internal/mailflow"
)

//go:embed 001_initial.sql
var initialSchema string

type Store struct {
	pool *pgxpool.Pool
}

func Open(ctx context.Context, url string) (*Store, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("configure PostgreSQL: %w", err)
	}
	store := &Store{pool: pool}
	if err := store.migrate(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("initialize PostgreSQL schema: %w", err)
	}
	return store, nil
}

func (s *Store) Close() { s.pool.Close() }

func (s *Store) migrate(ctx context.Context) error {
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		// API and worker processes may start together on a fresh database.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(1835100524, 1718382455)`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS mailflow_schema_migrations
			(version integer PRIMARY KEY)`); err != nil {
			return err
		}
		var applied bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS
			(SELECT 1 FROM mailflow_schema_migrations WHERE version = 1)`).Scan(&applied); err != nil {
			return err
		}
		if applied {
			return nil
		}
		if _, err := tx.Exec(ctx, initialSchema, pgx.QueryExecModeSimpleProtocol); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO mailflow_schema_migrations (version) VALUES (1)`)
		return err
	})
}

func (s *Store) Submit(ctx context.Context, key string, request mailflow.Submission) (string, error) {
	fingerprint, err := request.Fingerprint()
	if err != nil {
		return "", err
	}
	var scheduled *time.Time
	if request.SendAt != nil {
		// PostgreSQL stores microseconds. Round toward the future to avoid early sends.
		at := *request.SendAt
		if remainder := at.Nanosecond() % 1000; remainder != 0 {
			at = at.Add(time.Duration(1000-remainder) * time.Nanosecond)
		}
		scheduled = &at
	}
	var id string
	err = pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			WITH created AS (
			    INSERT INTO email_jobs
			        (idempotency_key, fingerprint, recipient, subject, body, status, next_run_at, created_at)
			    SELECT $1, $2, $3, $4, $5, 'queued', COALESCE($6::timestamptz, ts), ts
			    FROM (SELECT clock_timestamp() AS ts) AS clock
			    ON CONFLICT (idempotency_key) DO NOTHING
			    RETURNING id, status, attempt_count, created_at
			)
			INSERT INTO email_events (job_id, status, attempt_count, occurred_at)
			SELECT id, status, attempt_count, created_at FROM created
			RETURNING job_id::text`, key, fingerprint[:], request.To, request.Subject, request.Body, scheduled).Scan(&id)
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		// A new statement sees the committed conflicting insert at READ COMMITTED.
		var existing []byte
		if err := tx.QueryRow(ctx, `SELECT id::text, fingerprint FROM email_jobs WHERE idempotency_key = $1`, key).
			Scan(&id, &existing); err != nil {
			return err
		}
		if !bytes.Equal(existing, fingerprint[:]) {
			return mailflow.ErrConflict
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return id, nil
}

func (s *Store) Status(ctx context.Context, id string) (mailflow.JobStatus, error) {
	job := mailflow.JobStatus{History: []mailflow.Event{}}
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT id::text, status, attempt_count, next_run_at
			FROM email_jobs WHERE id = $1::text::uuid`, id).
			Scan(&job.ID, &job.Status, &job.AttemptCount, &job.NextRunAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return mailflow.ErrNotFound
		}
		if err != nil {
			return err
		}
		if job.NextRunAt != nil {
			utc := job.NextRunAt.UTC()
			job.NextRunAt = &utc
		}
		if job.Status == mailflow.RetryScheduled {
			job.NextRetryAt = job.NextRunAt
		}
		rows, err := tx.Query(ctx, `SELECT status, attempt_count, occurred_at, COALESCE(reason, '')
			FROM email_events WHERE job_id = $1::text::uuid ORDER BY id`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var event mailflow.Event
			if err := rows.Scan(&event.Status, &event.AttemptCount, &event.At, &event.Reason); err != nil {
				return err
			}
			event.At = event.At.UTC()
			job.History = append(job.History, event)
		}
		return rows.Err()
	})
	return job, err
}
