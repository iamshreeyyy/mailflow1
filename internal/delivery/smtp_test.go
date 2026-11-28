package delivery

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/textproto"
	"strings"
	"sync"
	"testing"
	"time"

	"mailflow1/internal/mailflow"
)

type smtpScript struct {
	beforeData func(string) string
	afterData  func(string, []byte) string
}

func startSMTP(t *testing.T, script smtpScript) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var connections sync.WaitGroup
	connections.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			connections.Go(func() { serveSMTP(conn, script) })
		}
	})
	t.Cleanup(func() {
		_ = listener.Close()
		connections.Wait()
	})
	return listener.Addr().String()
}

func serveSMTP(conn net.Conn, script smtpScript) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	text := textproto.NewReader(bufio.NewReader(conn))
	if _, err := fmt.Fprint(conn, "220 test SMTP\r\n"); err != nil {
		return
	}
	var recipient string
	for {
		line, err := text.ReadLine()
		if err != nil {
			return
		}
		reply := "250 OK"
		switch {
		case strings.HasPrefix(line, "RCPT TO:"):
			recipient = strings.Trim(line[len("RCPT TO:"):], " <>")
		case line == "DATA":
			reply = "354 Enter message"
			if script.beforeData != nil {
				reply = script.beforeData(recipient)
			}
			if reply == "" {
				return
			}
			if strings.HasPrefix(reply, "354") {
				if _, err := fmt.Fprintln(conn, reply+"\r"); err != nil {
					return
				}
				data, err := text.ReadDotBytes()
				if err != nil {
					return
				}
				reply = "250 Message accepted"
				if script.afterData != nil {
					reply = script.afterData(recipient, data)
				}
				if reply == "" {
					return
				}
			}
		case line == "QUIT":
			_, _ = fmt.Fprint(conn, "221 Goodbye\r\n")
			return
		}
		if _, err := fmt.Fprintln(conn, reply+"\r"); err != nil {
			return
		}
	}
}

func TestSMTPOutcomes(t *testing.T) {
	for _, tt := range []struct {
		name   string
		before func(string) string
		after  func(string, []byte) string
		want   mailflow.OutcomeKind
		stage  string
	}{
		{name: "accepted", want: mailflow.Accepted},
		{name: "pre-body disconnect", before: func(string) string { return "" }, want: mailflow.TemporaryFailure, stage: "DATA command"},
		{name: "temporary final reply", after: func(string, []byte) string { return "451 try later" }, want: mailflow.TemporaryFailure, stage: "451"},
		{name: "permanent rejection", before: func(string) string { return "550 refused" }, want: mailflow.PermanentFailure, stage: "550"},
		{name: "permanent final reply", after: func(string, []byte) string { return "554 refused" }, want: mailflow.PermanentFailure, stage: "554"},
		{name: "missing final reply", after: func(string, []byte) string { return "" }, want: mailflow.UnknownDelivery, stage: "final DATA reply"},
		{name: "unexpected final reply", after: func(string, []byte) string { return "354 unexpected" }, want: mailflow.UnknownDelivery, stage: "final DATA reply"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			address := startSMTP(t, smtpScript{beforeData: tt.before, afterData: tt.after})
			client, err := NewSMTP(address, "from@example.com")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			attempt := mailflow.Attempt{To: "to@example.com", Subject: "Good day", Body: "Hello"}
			outcome := client.Send(ctx, attempt)
			if outcome.Kind != tt.want || !strings.Contains(outcome.Reason, tt.stage) {
				t.Fatalf("outcome %+v, want %v with %q", outcome, tt.want, tt.stage)
			}
		})
	}
}

func TestSMTPDeadlineAndMessage(t *testing.T) {
	release := make(chan struct{})
	messages := make(chan []byte, 1)
	address := startSMTP(t, smtpScript{afterData: func(_ string, data []byte) string {
		messages <- data
		<-release
		return "250 too late"
	}})
	defer close(release)
	client, err := NewSMTP(address, "from@example.com")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	attempt := mailflow.Attempt{Lease: mailflow.Lease{ID: "example-id"}, To: "to@example.com", Subject: "Olá", Body: "Hello\n.\nCafé"}
	if outcome := client.Send(ctx, attempt); outcome.Kind != mailflow.UnknownDelivery {
		t.Fatalf("unexpected timeout outcome: %+v", outcome)
	}
	select {
	case data := <-messages:
		message, err := mail.ReadMessage(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		subject, err := new(mime.WordDecoder).DecodeHeader(message.Header.Get("Subject"))
		if err != nil || subject != attempt.Subject || message.Header.Get("Message-ID") != "<example-id@mailflow.local>" {
			t.Fatalf("unexpected headers: %+v, %v", message.Header, err)
		}
		body, err := io.ReadAll(quotedprintable.NewReader(message.Body))
		if err != nil || strings.TrimSuffix(string(body), "\n") != attempt.Body {
			t.Fatalf("unexpected message body %q, %v", body, err)
		}
	default:
		t.Fatal("SMTP server never read the message body")
	}
}
