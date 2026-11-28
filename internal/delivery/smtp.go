package delivery

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/smtp"
	"net/textproto"
	"strings"
	"time"
	"unicode"

	"mailflow1/internal/mailflow"
)

type SMTP struct {
	address string
	host    string
	from    string
}

func NewSMTP(address, from string) (*SMTP, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || host == "" || port == "" {
		return nil, errors.New("SMTP_ADDR must be a host and port")
	}
	if !mailflow.ValidMailbox(from) {
		return nil, errors.New("SMTP_FROM must be a single email address")
	}
	return &SMTP{address: address, host: host, from: from}, nil
}

func (s *SMTP) Send(ctx context.Context, attempt mailflow.Attempt) mailflow.Outcome {
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", s.address)
	if err != nil {
		return smtpError("connect", err, false)
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return smtpError("set connection deadline", err, false)
		}
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()
	client, err := smtp.NewClient(conn, s.host)
	if err != nil {
		return smtpError("server greeting", err, false)
	}
	if err := client.Hello("localhost"); err != nil {
		return smtpError("EHLO/HELO", err, false)
	}
	if ok, _ := client.Extension("STARTTLS"); ok {
		if err := client.StartTLS(&tls.Config{ServerName: s.host, MinVersion: tls.VersionTLS12}); err != nil {
			return smtpError("STARTTLS", err, false)
		}
	}
	if err := client.Mail(s.from); err != nil {
		return smtpError("MAIL FROM", err, false)
	}
	if err := client.Rcpt(attempt.To); err != nil {
		return smtpError("RCPT TO", err, false)
	}
	data, err := client.Data()
	if err != nil {
		return smtpError("DATA command", err, false)
	}
	if _, err := data.Write(s.message(attempt)); err != nil {
		// The dot terminator has not been sent. Close the connection without flushing it.
		return smtpError("write message body", err, false)
	}
	if err := data.Close(); err != nil {
		// Closing the data writer sends the terminator and reads the final SMTP reply.
		return smtpError("final DATA reply", err, true)
	}
	// 250 committed the submission. Keep QUIT within both the SMTP and lease deadlines.
	quitDeadline := time.Now().Add(100 * time.Millisecond)
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(quitDeadline) {
		quitDeadline = deadline
	}
	if conn.SetDeadline(quitDeadline) == nil {
		_ = client.Quit()
	}
	return mailflow.Outcome{Kind: mailflow.Accepted}
}

func (s *SMTP) message(attempt mailflow.Attempt) []byte {
	var message bytes.Buffer
	fmt.Fprintf(&message, "From: <%s>\r\nTo: <%s>\r\nSubject: %s\r\nDate: %s\r\nMessage-ID: <%s@mailflow.local>\r\n",
		s.from, attempt.To, mime.QEncoding.Encode("UTF-8", attempt.Subject), time.Now().UTC().Format(time.RFC1123Z), attempt.ID)
	message.WriteString("MIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
	encoded := quotedprintable.NewWriter(&message)
	_, _ = encoded.Write([]byte(attempt.Body))
	_ = encoded.Close()
	return message.Bytes()
}

func smtpError(stage string, err error, finalReply bool) mailflow.Outcome {
	kind := mailflow.TemporaryFailure
	var reply *textproto.Error
	switch {
	case errors.As(err, &reply) && reply.Code >= 500 && reply.Code <= 599:
		kind = mailflow.PermanentFailure
	case reply != nil && reply.Code >= 400 && reply.Code <= 499:
		kind = mailflow.TemporaryFailure
	case finalReply:
		kind = mailflow.UnknownDelivery
	}
	reason := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, stage+": "+err.Error())
	if runes := []rune(reason); len(runes) > 512 {
		reason = string(runes[:512])
	}
	return mailflow.Outcome{Kind: kind, Reason: reason}
}
