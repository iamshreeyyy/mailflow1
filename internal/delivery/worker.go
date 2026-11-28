package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"mailflow1/internal/mailflow"
)

const dbTimeout = 5 * time.Second
const resultReserve = 250 * time.Millisecond

type Queue interface {
	Claim(context.Context, time.Duration) (mailflow.Lease, error)
	BeginAttempt(context.Context, mailflow.Lease) (mailflow.Attempt, error)
	FinishAttempt(context.Context, mailflow.Attempt, mailflow.Outcome) error
	RecoverExpired(context.Context) (int64, error)
}

type Sender interface {
	Send(context.Context, mailflow.Attempt) mailflow.Outcome
}

type Settings struct {
	PollInterval     time.Duration
	RecoveryInterval time.Duration
	LeaseDuration    time.Duration
	SMTPTimeout      time.Duration
}

type Worker struct {
	queue    Queue
	sender   Sender
	settings Settings
	logger   *slog.Logger
}

func NewWorker(queue Queue, sender Sender, settings Settings, logger *slog.Logger) (*Worker, error) {
	if settings.PollInterval <= 0 || settings.RecoveryInterval <= 0 || settings.SMTPTimeout <= 0 ||
		settings.LeaseDuration <= 0 || settings.LeaseDuration-settings.SMTPTimeout < resultReserve {
		return nil, errors.New("worker durations must be positive and LEASE_DURATION must exceed SMTP_TIMEOUT by at least 250ms")
	}
	return &Worker{queue: queue, sender: sender, settings: settings, logger: logger}, nil
}

func (w *Worker) Run(ctx context.Context) {
	recoveryDone := make(chan struct{})
	go func() {
		defer close(recoveryDone)
		w.recover(ctx)
	}()
	defer func() { <-recoveryDone }()
	for ctx.Err() == nil {
		worked, err := w.processOne(ctx)
		if err != nil && ctx.Err() == nil && !errors.Is(err, mailflow.ErrLeaseLost) {
			w.logger.Error("process email job", "error", err)
		}
		if !worked || err != nil {
			wait(ctx, w.settings.PollInterval)
		}
	}
}

func (w *Worker) processOne(ctx context.Context) (bool, error) {
	query, cancel := context.WithTimeout(ctx, dbTimeout)
	lease, err := w.queue.Claim(query, w.settings.LeaseDuration)
	cancel()
	if errors.Is(err, mailflow.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("claim job: %w", err)
	}
	query, cancel = context.WithTimeout(ctx, dbTimeout)
	attempt, err := w.queue.BeginAttempt(query, lease)
	cancel()
	if err != nil {
		return false, fmt.Errorf("begin SMTP submission for job %s: %w", lease.ID, err)
	}
	// Give a running SMTP submission a bounded chance to finish during shutdown.
	work := context.WithoutCancel(ctx)
	smtpDeadline := attempt.Deadline.Add(-resultReserve)
	if limit := time.Now().Add(w.settings.SMTPTimeout); limit.Before(smtpDeadline) {
		smtpDeadline = limit
	}
	outcome := mailflow.Outcome{Kind: mailflow.TemporaryFailure, Reason: "insufficient lease time to start SMTP"}
	if time.Now().Before(smtpDeadline) {
		send, stop := context.WithDeadline(work, smtpDeadline)
		outcome = w.sender.Send(send, attempt)
		stop()
	}
	query, cancel = context.WithDeadline(work, attempt.Deadline)
	defer cancel()
	query, finish := context.WithTimeout(query, dbTimeout)
	defer finish()
	if err := w.queue.FinishAttempt(query, attempt, outcome); err != nil {
		return true, fmt.Errorf("save SMTP outcome for job %s: %w", attempt.ID, err)
	}
	return true, nil
}

func (w *Worker) recover(ctx context.Context) {
	for ctx.Err() == nil {
		query, cancel := context.WithTimeout(ctx, dbTimeout)
		count, err := w.queue.RecoverExpired(query)
		cancel()
		if err != nil && ctx.Err() == nil {
			w.logger.Error("recover expired leases", "error", err)
		}
		if count > 0 {
			w.logger.Info("recovered expired leases", "count", count)
		}
		wait(ctx, w.settings.RecoveryInterval)
	}
}

func wait(ctx context.Context, delay time.Duration) {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}
