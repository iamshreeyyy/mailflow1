package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"mailflow1/internal/delivery"
	"mailflow1/internal/store"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, logger); err != nil {
		logger.Error("worker stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, logger *slog.Logger) error {
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		return errors.New("DATABASE_URL is required")
	}
	settings, err := loadSettings()
	if err != nil {
		return err
	}
	smtp, err := delivery.NewSMTP(envOr("SMTP_ADDR", "127.0.0.1:1025"), envOr("SMTP_FROM", "hello@mailflow.com"))
	if err != nil {
		return err
	}
	startup, cancel := context.WithTimeout(ctx, 15*time.Second)
	db, err := store.Open(startup, databaseURL)
	cancel()
	if err != nil {
		return err
	}
	defer db.Close()
	worker, err := delivery.NewWorker(db, smtp, settings, logger)
	if err != nil {
		return err
	}
	logger.Info("worker polling for email jobs")
	worker.Run(ctx)
	return nil
}

func loadSettings() (delivery.Settings, error) {
	var settings delivery.Settings
	for _, entry := range []struct {
		key      string
		fallback string
		target   *time.Duration
	}{
		{"POLL_INTERVAL", "250ms", &settings.PollInterval},
		{"RECOVERY_INTERVAL", "1s", &settings.RecoveryInterval},
		{"LEASE_DURATION", "30s", &settings.LeaseDuration},
		{"SMTP_TIMEOUT", "15s", &settings.SMTPTimeout},
	} {
		value, err := time.ParseDuration(envOr(entry.key, entry.fallback))
		if err != nil || value <= 0 {
			return delivery.Settings{}, fmt.Errorf("%s must be a positive Go duration", entry.key)
		}
		*entry.target = value
	}
	return settings, nil
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
