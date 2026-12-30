package smtpmail

import (
	"bufio"
	"context"
	"net"
	"strings"
	"testing"
)

func TestBuildMessageStripsHeaderInjection(t *testing.T) {
	msg := string(BuildMessage("tcr@example.com", "a@example.com\r\nBcc: x@evil", "hi\nBcc: y@evil", "line1\nline2", "slo_burn"))
	head, body, _ := strings.Cut(msg, "\r\n\r\n")
	for _, l := range strings.Split(head, "\r\n") {
		if strings.HasPrefix(l, "Bcc:") {
			t.Fatalf("header injection: %q", l)
		}
	}
	if !strings.Contains(head, "X-TCR-Kind: slo_burn") {
		t.Fatalf("missing kind header: %q", head)
	}
	if body != "line1\r\nline2" {
		t.Fatalf("body not CRLF-normalised: %q", body)
	}
}

// fakeSMTP is a minimal plain SMTP server that records what it receives.
func fakeSMTP(t *testing.T) (port string, got chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	got = make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		w := func(s string) { _, _ = conn.Write([]byte(s + "\r\n")) }
		w("220 fake")
		var data strings.Builder
		inData := false
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			if inData {
				if line == ".\r\n" {
					inData = false
					w("250 ok")
					got <- data.String()
					continue
				}
				data.WriteString(line)
				continue
			}
			switch cmd := strings.ToUpper(strings.TrimSpace(line)); {
			case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
				w("250 fake")
			case cmd == "DATA":
				inData = true
				w("354 go")
			case cmd == "QUIT":
				w("221 bye")
				return
			default:
				w("250 ok")
			}
		}
	}()
	_, port, _ = net.SplitHostPort(ln.Addr().String())
	return port, got
}

func TestSendEmail(t *testing.T) {
	port, got := fakeSMTP(t)
	s := New(Config{Host: "127.0.0.1", Port: port, From: "tcr@example.com"})
	if err := s.SendEmail(context.Background(), "ops@example.com", "Budget alert", "Spend is at 90%.", "budget"); err != nil {
		t.Fatal(err)
	}
	msg := <-got
	if !strings.Contains(msg, "Subject: Budget alert") || !strings.Contains(msg, "Spend is at 90%.") {
		t.Fatalf("unexpected message: %q", msg)
	}
}

func TestEnabled(t *testing.T) {
	if (Config{Host: "smtp.example.com"}).Enabled() {
		t.Fatal("enabled without From")
	}
	if !(Config{Host: "smtp.example.com", From: "tcr@example.com"}).Enabled() {
		t.Fatal("not enabled with Host and From")
	}
}
