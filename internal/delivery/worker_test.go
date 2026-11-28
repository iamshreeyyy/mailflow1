package delivery

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"mailflow1/internal/mailflow"
	"testing"
	"time"
)

type queueStub struct {
	claim  func() (mailflow.Lease, error)
	begin  func(mailflow.Lease) (mailflow.Attempt, error)
	finish func(context.Context, mailflow.Attempt, mailflow.Outcome) error
}

func (q queueStub) Claim(context.Context, time.Duration) (mailflow.Lease, error) { return q.claim() }
func (q queueStub) BeginAttempt(_ context.Context, lease mailflow.Lease) (mailflow.Attempt, error) {
	return q.begin(lease)
}
func (q queueStub) FinishAttempt(ctx context.Context, attempt mailflow.Attempt, outcome mailflow.Outcome) error {
	return q.finish(ctx, attempt, outcome)
}
func (q queueStub) RecoverExpired(context.Context) (int64, error) { return 0, nil }

type senderFunc func(context.Context, mailflow.Attempt) mailflow.Outcome

func (f senderFunc) Send(ctx context.Context, attempt mailflow.Attempt) mailflow.Outcome {
	return f(ctx, attempt)
}

func TestWorkerDeadlines(t *testing.T) {
	for _, tt := range []struct {
		name      string
		remaining time.Duration
		want      mailflow.OutcomeKind
	}{
		{"enough time", time.Second, mailflow.Accepted},
		{"lease nearly expired", 150 * time.Millisecond, mailflow.TemporaryFailure},
	} {
		t.Run(tt.name, func(t *testing.T) {
			lease := mailflow.Lease{ID: "id", Token: "token"}
			attempt := mailflow.Attempt{Lease: lease, Deadline: time.Now().Add(tt.remaining)}
			queue := queueStub{
				claim: func() (mailflow.Lease, error) { return lease, nil },
				begin: func(got mailflow.Lease) (mailflow.Attempt, error) {
					if got != lease {
						t.Fatalf("unexpected lease %+v", got)
					}
					return attempt, nil
				},
				finish: func(ctx context.Context, got mailflow.Attempt, outcome mailflow.Outcome) error {
					deadline, ok := ctx.Deadline()
					if !ok || deadline.After(attempt.Deadline) || got != attempt || outcome.Kind != tt.want {
						t.Fatalf("unexpected finish: %+v %+v deadline %s", got, outcome, deadline)
					}
					return nil
				},
			}
			sender := senderFunc(func(ctx context.Context, _ mailflow.Attempt) mailflow.Outcome {
				deadline, ok := ctx.Deadline()
				if tt.want != mailflow.Accepted || !ok || deadline.After(attempt.Deadline.Add(-resultReserve)) {
					t.Fatalf("SMTP unexpectedly started or exceeded its deadline: %s", deadline)
				}
				return mailflow.Outcome{Kind: mailflow.Accepted}
			})
			worker, err := NewWorker(queue, sender, testSettings(), quietLogger())
			if err != nil {
				t.Fatal(err)
			}
			if worked, err := worker.processOne(context.Background()); !worked || err != nil {
				t.Fatalf("work: %t %v", worked, err)
			}
		})
	}
}

func TestWorkerWithoutALease(t *testing.T) {
	for _, tt := range []struct {
		claim error
		begin error
		want  error
	}{
		{claim: mailflow.ErrNotFound},
		{begin: mailflow.ErrLeaseLost, want: mailflow.ErrLeaseLost},
	} {
		queue := queueStub{
			claim: func() (mailflow.Lease, error) { return mailflow.Lease{}, tt.claim },
			begin: func(mailflow.Lease) (mailflow.Attempt, error) { return mailflow.Attempt{}, tt.begin },
		}
		worker, err := NewWorker(queue, nil, testSettings(), quietLogger())
		if err != nil {
			t.Fatal(err)
		}
		if worked, err := worker.processOne(context.Background()); worked || !errors.Is(err, tt.want) {
			t.Fatalf("work: %t %v, want %v", worked, err, tt.want)
		}
	}
}

func testSettings() Settings {
	return Settings{PollInterval: 10 * time.Millisecond, RecoveryInterval: 20 * time.Millisecond,
		LeaseDuration: 2 * time.Second, SMTPTimeout: time.Second}
}

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }
