package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"mailflow1/internal/mailflow"
)

const maxRequestBytes = 1 << 20

var jobID = regexp.MustCompile(`(?i)^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

type emailStore interface {
	Submit(context.Context, string, mailflow.Submission) (string, error)
	Status(context.Context, string) (mailflow.JobStatus, error)
}

func newHandler(db emailStore, logger *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	registerDemo(mux)
	mux.HandleFunc("POST /send-email", func(w http.ResponseWriter, r *http.Request) {
		keys := r.Header.Values("Idempotency-Key")
		if len(keys) != 1 || !validKey(keys[0]) {
			writeError(w, http.StatusBadRequest, "Idempotency-Key must be a single value of 1 to 200 visible ASCII characters without commas")
			return
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBytes))
		decoder.DisallowUnknownFields()
		var submission mailflow.Submission
		if err := decoder.Decode(&submission); err != nil {
			writeDecodeError(w, err)
			return
		}
		if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
			writeDecodeError(w, err)
			return
		}
		if err := submission.Validate(); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		id, err := db.Submit(ctx, keys[0], submission)
		if errors.Is(err, mailflow.ErrConflict) {
			writeError(w, http.StatusConflict, mailflow.ErrConflict.Error())
			return
		}
		if err != nil {
			logger.Error("submit email", "error", err)
			writeError(w, http.StatusInternalServerError, "could not store email")
			return
		}
		w.Header().Set("Location", "/emails/"+id)
		writeJSON(w, http.StatusAccepted, map[string]string{"id": id})
	})
	mux.HandleFunc("GET /emails/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !jobID.MatchString(id) {
			writeError(w, http.StatusNotFound, mailflow.ErrNotFound.Error())
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		job, err := db.Status(ctx, id)
		if errors.Is(err, mailflow.ErrNotFound) {
			writeError(w, http.StatusNotFound, mailflow.ErrNotFound.Error())
			return
		}
		if err != nil {
			logger.Error("read email status", "job_id", id, "error", err)
			writeError(w, http.StatusInternalServerError, "could not read email status")
			return
		}
		writeJSON(w, http.StatusOK, job)
	})
	return mux
}

func validKey(key string) bool {
	return len(key) > 0 && len(key) <= 200 && strings.IndexFunc(key, func(r rune) bool {
		return r < 33 || r > 126 || r == ','
	}) == -1
}

func writeDecodeError(w http.ResponseWriter, err error) {
	var sizeError *http.MaxBytesError
	if errors.As(err, &sizeError) {
		writeError(w, http.StatusRequestEntityTooLarge, "request body exceeds 1 MiB")
		return
	}
	writeError(w, http.StatusBadRequest, "request body must be a single valid email JSON object")
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
