package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"mailflow1/internal/mailflow"
	"mailflow1/internal/store"
	"mailflow1/internal/testdb"
)

func TestPostgresSubmitAndStatus(t *testing.T) {
	databaseURL := testdb.IsolatedURL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if db != nil {
			db.Close()
		}
	})
	handler := newHandler(db, testLogger())
	post := func(key, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/send-email", strings.NewReader(body)).WithContext(ctx)
		r.Header.Set("Idempotency-Key", key)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, r)
		return response
	}
	const requests = 16
	responses := make(chan *httptest.ResponseRecorder, requests)
	var wg sync.WaitGroup
	for range requests {
		wg.Go(func() { responses <- post("repeat-key", validJSON) })
	}
	wg.Wait()
	close(responses)
	var location string
	var firstResponse, repeatResponse *httptest.ResponseRecorder
	for response := range responses {
		if response.Code != 202 {
			t.Fatalf("submit: %d %s", response.Code, response.Body)
		}
		if location == "" {
			location = response.Header().Get("Location")
			firstResponse = response
		} else {
			repeatResponse = response
		}
		if location == "" || response.Header().Get("Location") != location {
			t.Fatalf("different or missing job ID: %s, %s", location, response.Body)
		}
	}
	changedJSON := strings.Replace(validJSON, "hello", "different", 1)
	conflict := post("repeat-key", changedJSON)
	if conflict.Code != 409 {
		t.Fatalf("conflict: %d %s", conflict.Code, conflict.Body)
	}
	// Reopen the pool to verify migration is repeatable and status survives process restarts.
	db.Close()
	db, err = store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	handler = newHandler(db, testLogger())
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("GET", location, nil).WithContext(ctx))
	var job mailflow.JobStatus
	if err := json.Unmarshal(w.Body.Bytes(), &job); err != nil {
		t.Fatal(err)
	}
	if w.Code != 200 || location != "/emails/"+job.ID || job.Status != mailflow.Queued || job.AttemptCount != 0 ||
		job.NextRunAt == nil || job.NextRetryAt != nil || len(job.History) != 1 ||
		job.History[0].Status != mailflow.Queued || !job.History[0].At.Equal(*job.NextRunAt) {
		t.Fatalf("unexpected persisted job: %d %s", w.Code, w.Body)
	}
	testdb.RecordEvidence(t, "idempotency", testdb.Evidence{Job: job, Exchanges: []testdb.Exchange{
		recordedExchange("Submit", http.MethodPost, "/send-email", "repeat-key", validJSON, firstResponse),
		recordedExchange("Replay", http.MethodPost, "/send-email", "repeat-key", validJSON, repeatResponse),
		recordedExchange("Conflict", http.MethodPost, "/send-email", "repeat-key", changedJSON, conflict),
		recordedExchange("Look up job", http.MethodGet, location, "", "", w),
	}})
	for _, tt := range []struct {
		status  mailflow.Status
		outcome mailflow.Outcome
	}{
		{mailflow.RetryScheduled, mailflow.Outcome{Kind: mailflow.TemporaryFailure, Reason: "451 try again"}},
		{mailflow.Failed, mailflow.Outcome{Kind: mailflow.PermanentFailure, Reason: "550 rejected"}},
		{mailflow.DeliveryUnknown, mailflow.Outcome{Kind: mailflow.UnknownDelivery, Reason: "final DATA reply: EOF"}},
	} {
		if tt.status != mailflow.RetryScheduled {
			response := post(string(tt.status), validJSON)
			if response.Code != 202 {
				t.Fatalf("submit: %d %s", response.Code, response.Body)
			}
			location = response.Header().Get("Location")
		}
		lease, err := db.Claim(ctx, 5*time.Second)
		if err != nil || "/emails/"+lease.ID != location {
			t.Fatalf("unexpected claim: %+v %v", lease, err)
		}
		attempt, err := db.BeginAttempt(ctx, lease)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.FinishAttempt(ctx, attempt, tt.outcome); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", location, nil).WithContext(ctx))
		var current mailflow.JobStatus
		if err := json.Unmarshal(w.Body.Bytes(), &current); err != nil {
			t.Fatal(err)
		}
		if w.Code != 200 || current.Status != tt.status || current.AttemptCount != 1 || len(current.History) != 4 ||
			current.History[3].Status != tt.status || current.History[3].Reason != tt.outcome.Reason ||
			(current.NextRetryAt != nil) != (tt.status == mailflow.RetryScheduled) {
			t.Fatalf("unexpected status response: %d %s", w.Code, w.Body)
		}
	}
}

func recordedExchange(label, method, path, key, body string, response *httptest.ResponseRecorder) testdb.Exchange {
	return testdb.Exchange{Label: label, Method: method, Path: path, Key: key, RequestBody: json.RawMessage(body),
		Status: response.Code, Location: response.Header().Get("Location"), ResponseBody: json.RawMessage(response.Body.Bytes())}
}
