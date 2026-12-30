// Package smtpmail is the canonical source of the SMTP sender services use
// for email when no notification service is configured. Like pkg/entitlements
// it is copied into each consumer (every service is its own Go module); edit
// this file, then run scripts/sync-shared-packages.sh from the repo root.
// Each consumer's CI diffs its copy against this file.
//
// Standard library only.
package smtpmail

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/smtp"
	"strings"
	"time"
)

// Config holds the SMTP settings (SMTP_HOST, SMTP_PORT, SMTP_USERNAME,
// SMTP_PASSWORD, SMTP_FROM).
type Config struct {
	Host     string
	Port     string // default 587; 465 uses implicit TLS
	Username string
	Password string
	From     string
}

// Enabled reports whether enough is set to send mail.
func (c Config) Enabled() bool { return c.Host != "" && c.From != "" }

// Sender sends email over SMTP. It satisfies interfaces of the form
// SendEmail(ctx, to, subject, body, kind string) error.
type Sender struct {
	cfg     Config
	timeout time.Duration
}

func New(cfg Config) *Sender {
	if cfg.Port == "" {
		cfg.Port = "587"
	}
	return &Sender{cfg: cfg, timeout: 15 * time.Second}
}

// SendEmail sends one message. kind is added as an X-TCR-Kind header.
func (s *Sender) SendEmail(ctx context.Context, to, subject, body, kind string) error {
	msg := BuildMessage(s.cfg.From, to, subject, body, kind)
	addr := net.JoinHostPort(s.cfg.Host, s.cfg.Port)

	deadline := time.Now().Add(s.timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	dialer := &net.Dialer{Deadline: deadline}

	var conn net.Conn
	var err error
	if s.cfg.Port == "465" {
		conn, err = tls.DialWithDialer(dialer, "tcp", addr, &tls.Config{ServerName: s.cfg.Host, MinVersion: tls.VersionTLS12})
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("smtp: dial %s: %w", addr, err)
	}
	_ = conn.SetDeadline(deadline)

	c, err := smtp.NewClient(conn, s.cfg.Host)
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("smtp: %w", err)
	}
	defer func() { _ = c.Close() }()

	if s.cfg.Port != "465" {
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err := c.StartTLS(&tls.Config{ServerName: s.cfg.Host, MinVersion: tls.VersionTLS12}); err != nil {
				return fmt.Errorf("smtp: starttls: %w", err)
			}
		}
	}
	if s.cfg.Username != "" {
		if err := c.Auth(smtp.PlainAuth("", s.cfg.Username, s.cfg.Password, s.cfg.Host)); err != nil {
			return fmt.Errorf("smtp: auth: %w", err)
		}
	}
	if err := c.Mail(s.cfg.From); err != nil {
		return fmt.Errorf("smtp: MAIL FROM: %w", err)
	}
	if err := c.Rcpt(to); err != nil {
		return fmt.Errorf("smtp: RCPT TO: %w", err)
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("smtp: DATA: %w", err)
	}
	if _, err := w.Write(msg); err != nil {
		return fmt.Errorf("smtp: write: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("smtp: %w", err)
	}
	return c.Quit()
}

// BuildMessage renders a plain-text RFC 5322 message. Header values are
// stripped of CR and LF so a subject or address cannot inject headers.
func BuildMessage(from, to, subject, body, kind string) []byte {
	clean := func(v string) string { return strings.NewReplacer("\r", "", "\n", " ").Replace(v) }
	var b strings.Builder
	b.WriteString("From: " + clean(from) + "\r\n")
	b.WriteString("To: " + clean(to) + "\r\n")
	b.WriteString("Subject: " + clean(subject) + "\r\n")
	b.WriteString("Date: " + time.Now().UTC().Format(time.RFC1123Z) + "\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	if kind != "" {
		b.WriteString("X-TCR-Kind: " + clean(kind) + "\r\n")
	}
	b.WriteString("\r\n")
	b.WriteString(strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\n", "\r\n"))
	return []byte(b.String())
}
