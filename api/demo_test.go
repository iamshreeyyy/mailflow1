package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mailflow1/internal/mailflow"
	"mailflow1/internal/testdb"
)

func TestDemoRoutes(t *testing.T) {
	handler := newHandler(storeStub{}, testLogger())
	for _, tt := range []struct {
		path, contentType, content string
	}{
		{"/?job=" + testID, "text/html", "Email delivery demo"},
		{"/demo-assets/demo.css", "text/css", ".workspace"},
		{"/demo-assets/demo.js", "javascript", "watchJob"},
		{"/review/", "text/html", "Reliable email delivery"},
		{"/review/review.css", "text/css", ".explorer"},
		{"/review/review.js", "javascript", "loadScenario"},
		{"/review/evidence/retry.json", "application/json", "retry_scheduled"},
	} {
		t.Run(tt.path, func(t *testing.T) {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, tt.path, nil))
			if response.Code != http.StatusOK || !strings.Contains(response.Header().Get("Content-Type"), tt.contentType) ||
				!strings.Contains(response.Body.String(), tt.content) || response.Header().Get("Content-Security-Policy") == "" {
				t.Fatalf("unexpected demo response: %d, %v", response.Code, response.Header())
			}
		})
	}
	for _, path := range []string{"/missing", "/demo-assets/", "/demo-assets/index.html", "/review/evidence/missing.json", "/review/evidence/%2E%2E%2Findex.html"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusNotFound {
			t.Fatalf("GET %s returned %d, want 404", path, response.Code)
		}
	}
}

func TestReviewEvidence(t *testing.T) {
	for _, tt := range []struct {
		name     string
		status   mailflow.Status
		attempts int
	}{
		{"immediate", mailflow.SMTPAccepted, 1},
		{"scheduled", mailflow.SMTPAccepted, 1},
		{"idempotency", mailflow.Queued, 0},
		{"retry", mailflow.SMTPAccepted, 2},
		{"retry-exhausted", mailflow.Failed, 4},
		{"permanent", mailflow.Failed, 1},
		{"lost-reply", mailflow.DeliveryUnknown, 1},
		{"before-submission", mailflow.SMTPAccepted, 1},
		{"after-acceptance", mailflow.DeliveryUnknown, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body, err := demoFiles.ReadFile("review/evidence/" + tt.name + ".json")
			if err != nil {
				t.Fatal(err)
			}
			var evidence testdb.Evidence
			if err := json.Unmarshal(body, &evidence); err != nil {
				t.Fatal(err)
			}
			job := evidence.Job
			if !jobID.MatchString(job.ID) || job.Status != tt.status || job.AttemptCount != tt.attempts || len(job.History) == 0 ||
				job.History[len(job.History)-1].Status != job.Status {
				t.Fatalf("invalid review evidence: %+v", evidence)
			}
			if tt.name == "retry" {
				if len(job.History) < 4 || len(evidence.Checkpoints) != 1 || evidence.Checkpoints[0].Job.NextRetryAt == nil ||
					evidence.Checkpoints[0].Job.NextRetryAt.Sub(job.History[3].At) != 30*time.Second {
					t.Fatalf("invalid retry interval: %+v", evidence)
				}
			}
			if tt.name == "idempotency" {
				x := evidence.Exchanges
				if len(x) != 4 || x[0].Status != 202 || x[1].Status != 202 || x[0].Location != x[1].Location || x[2].Status != 409 || x[3].Status != 200 {
					t.Fatalf("invalid idempotency transcript: %+v", x)
				}
			}
		})
	}
}
