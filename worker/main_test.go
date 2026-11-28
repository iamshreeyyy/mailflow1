package main

import (
	"strings"
	"testing"
	"time"

	"mailflow1/internal/delivery"
)

func TestLoadSettings(t *testing.T) {
	for _, key := range []string{"POLL_INTERVAL", "RECOVERY_INTERVAL", "LEASE_DURATION", "SMTP_TIMEOUT"} {
		t.Setenv(key, "")
	}
	got, err := loadSettings()
	want := delivery.Settings{PollInterval: 250 * time.Millisecond, RecoveryInterval: time.Second,
		LeaseDuration: 30 * time.Second, SMTPTimeout: 15 * time.Second}
	if err != nil || got != want {
		t.Fatalf("settings %+v, %v, want %+v", got, err, want)
	}
	t.Setenv("POLL_INTERVAL", "10ms")
	got, err = loadSettings()
	if err != nil || got.PollInterval != 10*time.Millisecond {
		t.Fatalf("custom poll interval: %+v, %v", got, err)
	}
	for _, value := range []string{"invalid", "0s", "-1s"} {
		t.Setenv("SMTP_TIMEOUT", value)
		if _, err := loadSettings(); err == nil || !strings.Contains(err.Error(), "SMTP_TIMEOUT") {
			t.Fatalf("invalid setting %q returned %v", value, err)
		}
	}
}
