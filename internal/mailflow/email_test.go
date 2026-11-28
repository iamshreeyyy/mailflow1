package mailflow

import (
	"testing"
	"time"
)

func TestFingerprintNormalizesScheduledTime(t *testing.T) {
	first := Submission{To: "to@example.com", Subject: "subject", Body: "hello"}
	second := first
	assertEqualFingerprint(t, first, second, true)
	firstAt := time.Date(2030, 7, 1, 13, 0, 0, 0, time.FixedZone("+01", 3600))
	secondAt := firstAt.UTC()
	first.SendAt = &firstAt
	assertEqualFingerprint(t, first, second, false)
	second.SendAt = &secondAt
	assertEqualFingerprint(t, first, second, true)
	second.Body = "changed"
	assertEqualFingerprint(t, first, second, false)
}

func assertEqualFingerprint(t *testing.T, a, b Submission, equal bool) {
	t.Helper()
	for _, submission := range []*Submission{&a, &b} {
		if err := submission.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	first, err := a.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	second, err := b.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if (first == second) != equal {
		t.Fatalf("fingerprint equality was %t, want %t", first == second, equal)
	}
}
