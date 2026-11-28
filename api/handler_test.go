package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mailflow1/internal/mailflow"
)

const testID = "00000000-0000-0000-0000-000000000001"
const validJSON = `{"to":"test@example.com","subject":"Test","body":"hello"}`

type storeStub struct {
	submit func(string, mailflow.Submission) (string, error)
	status func(string) (mailflow.JobStatus, error)
}

func (s storeStub) Submit(_ context.Context, key string, request mailflow.Submission) (string, error) {
	return s.submit(key, request)
}

func (s storeStub) Status(_ context.Context, id string) (mailflow.JobStatus, error) {
	return s.status(id)
}

func TestSubmitValidation(t *testing.T) {
	tests := []struct {
		name string
		keys []string
		body string
		want int
	}{
		{"accepted", []string{"key"}, validJSON, 202},
		{"missing key", nil, validJSON, 400},
		{"duplicate key headers", []string{"key", "other"}, validJSON, 400},
		{"invalid key", []string{"a b"}, validJSON, 400},
		{"bad recipient", []string{"key"}, strings.Replace(validJSON, "test@example.com", "Name <test@example.com>", 1), 400},
		{"header injection", []string{"key"}, strings.Replace(validJSON, "Test", `Test\r\nBcc: spam@example.com`, 1), 400},
		{"NUL body", []string{"key"}, strings.Replace(validJSON, "hello", `a\u0000b`, 1), 400},
		{"missing body", []string{"key"}, `{"to":"test@example.com","subject":"Test"}`, 400},
		{"bad date", []string{"key"}, validJSON[:len(validJSON)-1] + `,"send_at":"tomorrow"}`, 400},
		{"unknown field", []string{"key"}, validJSON[:len(validJSON)-1] + `,"extra":true}`, 400},
		{"malformed", []string{"key"}, `{`, 400},
		{"trailing JSON", []string{"key"}, validJSON + ` {}`, 400},
		{"oversized", []string{"key"}, strings.Replace(validJSON, "hello", strings.Repeat("x", maxRequestBytes), 1), 413},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := newHandler(storeStub{submit: func(key string, request mailflow.Submission) (string, error) {
				if tt.want != 202 || key != "key" || request.To != "test@example.com" || request.SendAt != nil {
					t.Fatalf("unexpected submission %s %+v", key, request)
				}
				return testID, nil
			}}, testLogger())
			r := httptest.NewRequest("POST", "/send-email", strings.NewReader(tt.body))
			for _, key := range tt.keys {
				r.Header.Add("Idempotency-Key", key)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tt.want || (tt.want == 202 && w.Header().Get("Location") != "/emails/"+testID) {
				t.Fatalf("got %d %s, want %d", w.Code, w.Body, tt.want)
			}
		})
	}
}

func TestRoutesAndStoreErrors(t *testing.T) {
	for _, tt := range []struct {
		method string
		path   string
		err    error
		want   int
	}{
		{"GET", "/emails/" + testID, nil, 200},
		{"GET", "/emails/" + testID, mailflow.ErrNotFound, 404},
		{"GET", "/emails/bad-id", nil, 404},
		{"GET", "/emails/" + testID, errors.New("database down"), 500},
		{"POST", "/send-email", mailflow.ErrConflict, 409},
		{"POST", "/send-email", errors.New("database down"), 500},
		{"GET", "/send-email", nil, 405},
	} {
		t.Run(tt.method+tt.path+http.StatusText(tt.want), func(t *testing.T) {
			handler := newHandler(storeStub{
				submit: func(string, mailflow.Submission) (string, error) { return "", tt.err },
				status: func(id string) (mailflow.JobStatus, error) {
					if id != testID {
						t.Fatalf("unexpected status lookup %s", id)
					}
					return mailflow.JobStatus{ID: id, Status: mailflow.Queued}, tt.err
				},
			}, testLogger())
			r := httptest.NewRequest(tt.method, tt.path, strings.NewReader(validJSON))
			r.Header.Set("Idempotency-Key", "key")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tt.want || strings.Contains(w.Body.String(), "database down") {
				t.Fatalf("got %d %s, want %d", w.Code, w.Body, tt.want)
			}
		})
	}
}

func testLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }
