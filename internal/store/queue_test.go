package store

import (
	"context"
	"errors"
	"fmt"
	"mailflow1/internal/mailflow"
	"mailflow1/internal/testdb"
	"strings"
	"testing"
	"time"
)

func TestQueueClaimSkipsLockedAndFutureJobs(t *testing.T) {
	db, ctx := testStore(t)
	first := submitJob(t, db, ctx, "first", nil)
	second := submitJob(t, db, ctx, "second", nil)
	futureAt := time.Now().Add(time.Hour)
	future := submitJob(t, db, ctx, "future", &futureAt)
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT id FROM email_jobs WHERE id = $1::text::uuid FOR UPDATE`, first); err != nil {
		t.Fatal(err)
	}
	lease, err := db.Claim(ctx, 5*time.Second)
	if err != nil || lease.ID != second {
		t.Fatalf("claim should skip locked first and future jobs: %+v %v", lease, err)
	}
	if _, err := db.Claim(ctx, 5*time.Second); !errors.Is(err, mailflow.ErrNotFound) {
		t.Fatalf("claim with no eligible jobs: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if lease, err := db.Claim(ctx, 5*time.Second); err != nil || lease.ID != first {
		t.Fatalf("claim after unlocking: %+v %v", lease, err)
	}
	job := readJob(t, db, ctx, future)
	if job.Status != mailflow.Queued || len(job.History) != 1 || job.AttemptCount != 0 {
		t.Fatalf("future job changed: %+v", job)
	}
}

func TestExpiredLeaseAndStaleWorker(t *testing.T) {
	db, ctx := testStore(t)
	id := submitJob(t, db, ctx, "expires", nil)
	first, err := db.Claim(ctx, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	expire(t, db, ctx, id)
	if _, err := db.BeginAttempt(ctx, first); !errors.Is(err, mailflow.ErrLeaseLost) {
		t.Fatalf("begin with expired lease: %v", err)
	}
	if count, err := db.RecoverExpired(ctx); err != nil || count != 1 {
		t.Fatalf("recover unstarted lease: %d %v", count, err)
	}
	job := readJob(t, db, ctx, id)
	if job.Status != mailflow.Queued || job.AttemptCount != 0 || !strings.Contains(job.History[2].Reason, "before SMTP") {
		t.Fatalf("unexpected recovered job: %+v", job)
	}
	second, err := db.Claim(ctx, 5*time.Second)
	if err != nil || second.ID != id || second.Token == first.Token {
		t.Fatalf("reclaim job: %+v %v", second, err)
	}
	if _, err := db.BeginAttempt(ctx, first); !errors.Is(err, mailflow.ErrLeaseLost) {
		t.Fatalf("begin with superseded token: %v", err)
	}
	attempt, err := db.BeginAttempt(ctx, second)
	if err != nil || attempt.Count != 1 || time.Until(attempt.Deadline) <= 0 {
		t.Fatalf("begin attempt: %+v %v", attempt, err)
	}
	if _, err := db.BeginAttempt(ctx, second); !errors.Is(err, mailflow.ErrLeaseLost) {
		t.Fatalf("begin an already started lease: %v", err)
	}
	stale := attempt
	stale.Token = first.Token
	accepted := mailflow.Outcome{Kind: mailflow.Accepted}
	if err := db.FinishAttempt(ctx, stale, accepted); !errors.Is(err, mailflow.ErrLeaseLost) {
		t.Fatalf("finish with superseded token: %v", err)
	}
	expire(t, db, ctx, id)
	if err := db.FinishAttempt(ctx, attempt, accepted); !errors.Is(err, mailflow.ErrLeaseLost) {
		t.Fatalf("finish with expired lease: %v", err)
	}
	if count, err := db.RecoverExpired(ctx); err != nil || count != 1 {
		t.Fatalf("recover started lease: %d %v", count, err)
	}
	job = readJob(t, db, ctx, id)
	if job.Status != mailflow.DeliveryUnknown || job.AttemptCount != 1 || job.NextRunAt != nil ||
		len(job.History) != 6 || !strings.Contains(job.History[5].Reason, "after SMTP") {
		t.Fatalf("unexpected terminal history: %+v", job)
	}
	if count, err := db.RecoverExpired(ctx); err != nil || count != 0 {
		t.Fatalf("second recovery: %d %v", count, err)
	}
	if _, err := db.Claim(ctx, 5*time.Second); !errors.Is(err, mailflow.ErrNotFound) {
		t.Fatalf("claimed unknown delivery: %v", err)
	}
}

func TestFourAttemptsWithIncreasingDelays(t *testing.T) {
	db, ctx := testStore(t)
	id := submitJob(t, db, ctx, "repeated-failures", nil)
	var checkpoints []testdb.Checkpoint
	for i, delay := range []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, 0} {
		lease, err := db.Claim(ctx, 5*time.Second)
		if err != nil || lease.ID != id {
			t.Fatalf("claim: %+v %v", lease, err)
		}
		attempt, err := db.BeginAttempt(ctx, lease)
		if err != nil || attempt.Count != i+1 {
			t.Fatalf("begin: %+v %v", attempt, err)
		}
		if err := db.FinishAttempt(ctx, attempt, mailflow.Outcome{Kind: mailflow.TemporaryFailure, Reason: "451 try later"}); err != nil {
			t.Fatal(err)
		}
		job := readJob(t, db, ctx, id)
		last := job.History[len(job.History)-1]
		if last.AttemptCount != i+1 || !strings.Contains(last.Reason, "451") {
			t.Fatalf("missing attempt history: %+v", job)
		}
		if delay == 0 {
			if job.Status != mailflow.Failed || job.NextRetryAt != nil || job.NextRunAt != nil ||
				!strings.Contains(last.Reason, "attempt limit reached") {
				t.Fatalf("unexpected exhausted job: %+v", job)
			}
			testdb.RecordEvidence(t, "retry-exhausted", testdb.Evidence{Job: job, Checkpoints: checkpoints})
			break
		}
		if job.Status != mailflow.RetryScheduled || job.NextRetryAt == nil || job.NextRetryAt.Sub(last.At) != delay {
			t.Fatalf("unexpected retry job: %+v, want delay %s", job, delay)
		}
		checkpoints = append(checkpoints, testdb.Checkpoint{Label: fmt.Sprintf("Retry after attempt %d", i+1), Job: job})
		if _, err := db.Claim(ctx, 5*time.Second); !errors.Is(err, mailflow.ErrNotFound) {
			t.Fatalf("retry was claimed early: %v", err)
		}
		if _, err := db.pool.Exec(ctx, `UPDATE email_jobs SET next_run_at = clock_timestamp() WHERE id = $1::text::uuid`, id); err != nil {
			t.Fatal(err)
		}
	}
}

func testStore(t *testing.T) (*Store, context.Context) {
	t.Helper()
	url := testdb.IsolatedURL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	db, err := Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db, ctx
}

func submitJob(t *testing.T, db *Store, ctx context.Context, key string, sendAt *time.Time) string {
	t.Helper()
	id, err := db.Submit(ctx, key, mailflow.Submission{To: "to@example.com", Subject: "Subject", Body: "Body", SendAt: sendAt})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func readJob(t *testing.T, db *Store, ctx context.Context, id string) mailflow.JobStatus {
	t.Helper()
	job, err := db.Status(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return job
}

func expire(t *testing.T, db *Store, ctx context.Context, id string) {
	t.Helper()
	if _, err := db.pool.Exec(ctx, `UPDATE email_jobs SET lease_expires_at = clock_timestamp() WHERE id = $1::text::uuid`, id); err != nil {
		t.Fatal(err)
	}
}
