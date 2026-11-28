package delivery

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"mailflow1/internal/mailflow"
	"mailflow1/internal/store"
	"mailflow1/internal/testdb"
)

func TestTwoWorkersAndScheduledDelivery(t *testing.T) {
	databaseURL := testdb.IsolatedURL(t)
	db := openTestQueue(t, databaseURL)
	otherDB := openTestQueue(t, databaseURL)
	var mu sync.Mutex
	received := map[string]int{}
	entered := make(chan string, 32)
	release := make(chan struct{})
	var released sync.Once
	unblock := func() { released.Do(func() { close(release) }) }
	address := startSMTP(t, smtpScript{afterData: func(to string, _ []byte) string {
		mu.Lock()
		received[to]++
		mu.Unlock()
		entered <- to
		<-release
		return "250 accepted"
	}})
	t.Cleanup(unblock)
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	defer unblock()
	futureAt := time.Now().Add(2 * time.Second)
	futureID := enqueue(t, ctx, db, "future@example.com", &futureAt)
	jobs := map[string]string{}
	for i := range 12 {
		to := fmt.Sprintf("batch-%d@example.com", i)
		jobs[to] = enqueue(t, ctx, db, to, nil)
	}
	startWorker(t, db, address)
	startWorker(t, otherDB, address)
	// Stall both SMTP sessions until each worker has independently claimed a job.
	for range 2 {
		select {
		case to := <-entered:
			if _, ok := jobs[to]; !ok {
				t.Fatalf("future job entered SMTP early: %s", to)
			}
		case <-time.After(time.Second):
			t.Fatal("both workers did not enter SMTP")
		}
	}
	queued := getJob(t, ctx, db, futureID)
	if queued.Status != mailflow.Queued || queued.AttemptCount != 0 || len(queued.History) != 1 {
		t.Fatalf("future job started early: %+v", queued)
	}
	unblock()
	jobs["future@example.com"] = futureID
	for to, id := range jobs {
		job := waitForStatus(t, ctx, db, id, mailflow.SMTPAccepted)
		assertHistory(t, job, 1, mailflow.Queued, mailflow.Leased, mailflow.Submitting, mailflow.SMTPAccepted)
		if id == futureID && job.History[2].At.Before(futureAt) {
			t.Fatalf("scheduled send began at %s, before %s", job.History[2].At, futureAt)
		}
		mu.Lock()
		count := received[to]
		mu.Unlock()
		if count != 1 {
			t.Fatalf("SMTP received %d copies for %s", count, to)
		}
		if id == futureID {
			testdb.RecordEvidence(t, "scheduled", testdb.Evidence{Job: job, Checkpoints: []testdb.Checkpoint{{Label: "Before the scheduled time", Job: queued}}})
		}
		if to == "batch-0@example.com" {
			testdb.RecordEvidence(t, "immediate", testdb.Evidence{Job: job})
		}
	}
}

func TestWorkerSMTPFailures(t *testing.T) {
	databaseURL := testdb.IsolatedURL(t)
	db := openTestQueue(t, databaseURL)
	var temporary, permanent, unknown atomic.Int32
	address := startSMTP(t, smtpScript{
		beforeData: func(to string) string {
			if to == "permanent@example.com" {
				permanent.Add(1)
				return "550 permanent rejection"
			}
			return "354 Enter message"
		},
		afterData: func(to string, _ []byte) string {
			switch to {
			case "temporary@example.com":
				if temporary.Add(1) == 1 {
					return "451 try later"
				}
			case "unknown@example.com":
				unknown.Add(1)
				return ""
			}
			return "250 accepted"
		},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	startWorker(t, db, address)
	tempID := enqueue(t, ctx, db, "temporary@example.com", nil)
	failID := enqueue(t, ctx, db, "permanent@example.com", nil)
	unknownID := enqueue(t, ctx, db, "unknown@example.com", nil)
	retryQueued := waitForStatus(t, ctx, db, tempID, mailflow.RetryScheduled)
	assertHistory(t, retryQueued, 1, mailflow.Queued, mailflow.Leased, mailflow.Submitting, mailflow.RetryScheduled)
	if retryQueued.NextRetryAt == nil || retryQueued.NextRetryAt.Sub(retryQueued.History[3].At) != 30*time.Second || !strings.Contains(retryQueued.History[3].Reason, "451") {
		t.Fatalf("unexpected retry details: %+v", retryQueued)
	}
	for _, tt := range []struct {
		id     string
		name   string
		status mailflow.Status
		reason string
	}{
		{failID, "permanent", mailflow.Failed, "550"},
		{unknownID, "lost-reply", mailflow.DeliveryUnknown, "final DATA reply"},
	} {
		job := waitForStatus(t, ctx, db, tt.id, tt.status)
		assertHistory(t, job, 1, mailflow.Queued, mailflow.Leased, mailflow.Submitting, tt.status)
		if job.NextRunAt != nil || !strings.Contains(job.History[3].Reason, tt.reason) {
			t.Fatalf("unexpected terminal outcome: %+v", job)
		}
		testdb.RecordEvidence(t, tt.name, testdb.Evidence{Job: job})
	}
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `UPDATE email_jobs SET next_run_at = clock_timestamp() WHERE id = $1::text::uuid`, tempID); err != nil {
		t.Fatal(err)
	}
	job := waitForStatus(t, ctx, db, tempID, mailflow.SMTPAccepted)
	assertHistory(t, job, 2, mailflow.Queued, mailflow.Leased, mailflow.Submitting, mailflow.RetryScheduled,
		mailflow.Leased, mailflow.Submitting, mailflow.SMTPAccepted)
	if temporary.Load() != 2 || permanent.Load() != 1 || unknown.Load() != 1 {
		t.Fatalf("unexpected SMTP attempts: temporary=%d permanent=%d unknown=%d", temporary.Load(), permanent.Load(), unknown.Load())
	}
	testdb.RecordEvidence(t, "retry", testdb.Evidence{Job: job, Checkpoints: []testdb.Checkpoint{{Label: "After SMTP 451", Job: retryQueued}}})
}

func TestWorkerProcessCrashRecovery(t *testing.T) {
	for _, phase := range []string{"before-submission", "after-acceptance"} {
		t.Run(phase, func(t *testing.T) {
			databaseURL := testdb.IsolatedURL(t)
			db := openTestQueue(t, databaseURL)
			var submissions atomic.Int32
			address := startSMTP(t, smtpScript{afterData: func(string, []byte) string {
				submissions.Add(1)
				return "250 accepted"
			}})
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			id := enqueue(t, ctx, db, "crash@example.com", nil)
			killAtCheckpoint(t, ctx, databaseURL, address, phase)
			job := getJob(t, ctx, db, id)
			if phase == "before-submission" {
				assertHistory(t, job, 0, mailflow.Queued, mailflow.Leased)
				if submissions.Load() != 0 {
					t.Fatal("SMTP was reached before submission started")
				}
				startWorker(t, db, address)
				job = waitForStatus(t, ctx, db, id, mailflow.SMTPAccepted)
				assertHistory(t, job, 1, mailflow.Queued, mailflow.Leased, mailflow.Queued, mailflow.Leased, mailflow.Submitting, mailflow.SMTPAccepted)
			} else {
				assertHistory(t, job, 1, mailflow.Queued, mailflow.Leased, mailflow.Submitting)
				if submissions.Load() != 1 {
					t.Fatal("SMTP had not accepted the message before the crash")
				}
				startWorker(t, db, address)
				job = waitForStatus(t, ctx, db, id, mailflow.DeliveryUnknown)
				assertHistory(t, job, 1, mailflow.Queued, mailflow.Leased, mailflow.Submitting, mailflow.DeliveryUnknown)
			}
			if submissions.Load() != 1 || job.NextRunAt != nil {
				t.Fatalf("unexpected recovery: %+v, %d SMTP submissions", job, submissions.Load())
			}
			testdb.RecordEvidence(t, phase, testdb.Evidence{Job: job})
		})
	}
}

func killAtCheckpoint(t *testing.T, ctx context.Context, databaseURL, address, phase string) {
	t.Helper()
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCrashWorkerHelper$")
	command.Env = append(os.Environ(), "MAILFLOW_CRASH_PHASE="+phase, "MAILFLOW_CRASH_DB="+databaseURL, "MAILFLOW_CRASH_SMTP="+address)
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	command.Stderr = os.Stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	checkpoint := make(chan bool, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			if scanner.Text() == "at-crash-checkpoint" {
				checkpoint <- true
				return
			}
			t.Log(scanner.Text())
		}
		checkpoint <- false
	}()
	var reached bool
	select {
	case reached = <-checkpoint:
	case <-ctx.Done():
	}
	killErr := command.Process.Kill()
	waitErr := command.Wait()
	if !reached || killErr != nil || waitErr == nil {
		t.Fatalf("crash checkpoint reached=%t, kill=%v, exit=%v", reached, killErr, waitErr)
	}
}

func TestCrashWorkerHelper(t *testing.T) {
	phase := os.Getenv("MAILFLOW_CRASH_PHASE")
	if phase == "" {
		t.Skip("subprocess helper")
	}
	db := openTestQueue(t, os.Getenv("MAILFLOW_CRASH_DB"))
	smtp, err := NewSMTP(os.Getenv("MAILFLOW_CRASH_SMTP"), "from@example.com")
	if err != nil {
		t.Fatal(err)
	}
	worker, err := NewWorker(crashQueue{Queue: db, phase: phase}, smtp, testSettings(), quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	worked, err := worker.processOne(context.Background())
	t.Fatalf("worker returned without crashing: worked=%t err=%v", worked, err)
}

type crashQueue struct {
	Queue
	phase string
}

func (q crashQueue) BeginAttempt(ctx context.Context, lease mailflow.Lease) (mailflow.Attempt, error) {
	if q.phase == "before-submission" {
		pauseForCrash()
	}
	return q.Queue.BeginAttempt(ctx, lease)
}

func (q crashQueue) FinishAttempt(ctx context.Context, attempt mailflow.Attempt, outcome mailflow.Outcome) error {
	if q.phase == "after-acceptance" && outcome.Kind == mailflow.Accepted {
		pauseForCrash()
	}
	return q.Queue.FinishAttempt(ctx, attempt, outcome)
}

func pauseForCrash() {
	fmt.Println("at-crash-checkpoint")
	time.Sleep(time.Minute)
}

func openTestQueue(t *testing.T, url string) *store.Store {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db
}

func startWorker(t *testing.T, db *store.Store, address string) {
	t.Helper()
	smtp, err := NewSMTP(address, "from@example.com")
	if err != nil {
		t.Fatal(err)
	}
	worker, err := NewWorker(db, smtp, testSettings(), quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

func enqueue(t *testing.T, ctx context.Context, db *store.Store, to string, at *time.Time) string {
	t.Helper()
	id, err := db.Submit(ctx, to, mailflow.Submission{To: to, Subject: "Subject", Body: "Body", SendAt: at})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func getJob(t *testing.T, ctx context.Context, db *store.Store, id string) mailflow.JobStatus {
	t.Helper()
	job, err := db.Status(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return job
}

func waitForStatus(t *testing.T, ctx context.Context, db *store.Store, id string, want mailflow.Status) mailflow.JobStatus {
	t.Helper()
	for {
		job := getJob(t, ctx, db, id)
		if job.Status == want {
			return job
		}
		wait(ctx, 10*time.Millisecond)
		if ctx.Err() != nil {
			t.Fatalf("job %s: got %+v, want %s", id, job, want)
		}
	}
}

func assertHistory(t *testing.T, job mailflow.JobStatus, attempts int, want ...mailflow.Status) {
	t.Helper()
	if job.AttemptCount != attempts || len(job.History) != len(want) {
		t.Fatalf("unexpected attempt count or history: %+v", job)
	}
	for i, event := range job.History {
		if event.Status != want[i] || event.At.IsZero() || (i > 0 && event.At.Before(job.History[i-1].At)) {
			t.Fatalf("unexpected history event %d: %+v, want %s", i, event, want[i])
		}
	}
}
