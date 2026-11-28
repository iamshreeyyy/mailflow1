package mailflow

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/mail"
	"strings"
	"time"
	"unicode"
)

type Submission struct {
	To      string     `json:"to"`
	Subject string     `json:"subject"`
	Body    string     `json:"body"`
	SendAt  *time.Time `json:"send_at,omitempty"`
}

func ValidMailbox(address string) bool {
	if len(address) > 254 || strings.ContainsAny(address, "<> \\()\t\r\n") ||
		strings.IndexFunc(address, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
		return false
	}
	parsed, err := mail.ParseAddress(address)
	return err == nil && parsed.Address == address && parsed.Name == ""
}

func (s *Submission) Validate() error {
	if !ValidMailbox(s.To) {
		return errors.New("to must be a single email address")
	}
	if strings.TrimSpace(s.Subject) == "" || strings.IndexFunc(s.Subject, unicode.IsControl) >= 0 {
		return errors.New("subject must be nonempty and contain no control characters")
	}
	if len(s.Subject) > 255 {
		return errors.New("subject must be at most 255 bytes")
	}
	if s.Body == "" || strings.IndexByte(s.Body, 0) >= 0 {
		return errors.New("body must be nonempty and contain no NUL bytes")
	}
	if s.SendAt != nil {
		utc := s.SendAt.UTC()
		latest := time.Date(9999, time.December, 31, 23, 59, 59, 999999000, time.UTC)
		if utc.Year() < 1 || utc.After(latest) {
			return errors.New("send_at must be between years 0001 and 9999 UTC")
		}
		s.SendAt = &utc
	}
	return nil
}

func (s Submission) Fingerprint() ([sha256.Size]byte, error) {
	data, err := json.Marshal(s)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(data), nil
}

type Status string

const (
	Queued          Status = "queued"
	Leased          Status = "leased"
	Submitting      Status = "submitting"
	RetryScheduled  Status = "retry_scheduled"
	SMTPAccepted    Status = "smtp_accepted"
	Failed          Status = "failed"
	DeliveryUnknown Status = "delivery_unknown"
)

type Event struct {
	Status       Status    `json:"status"`
	AttemptCount int       `json:"attempt_count"`
	At           time.Time `json:"at"`
	Reason       string    `json:"reason,omitempty"`
}

type JobStatus struct {
	ID           string     `json:"id"`
	Status       Status     `json:"status"`
	AttemptCount int        `json:"attempt_count"`
	NextRunAt    *time.Time `json:"next_run_at,omitempty"`
	NextRetryAt  *time.Time `json:"next_retry_at,omitempty"`
	History      []Event    `json:"history"`
}

type Lease struct {
	ID    string
	Token string
}

type Attempt struct {
	Lease
	To       string
	Subject  string
	Body     string
	Count    int
	Deadline time.Time
}

type OutcomeKind uint8

const (
	Accepted OutcomeKind = iota + 1
	TemporaryFailure
	PermanentFailure
	UnknownDelivery
)

type Outcome struct {
	Kind   OutcomeKind
	Reason string
}

var (
	ErrConflict  = errors.New("idempotency key already used for a different request")
	ErrNotFound  = errors.New("email job not found")
	ErrLeaseLost = errors.New("email job lease is no longer active")
)
