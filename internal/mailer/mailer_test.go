package mailer

import (
	"bufio"
	"bytes"
	"log"
	"net"
	"strings"
	"testing"
)

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })
	return &buf
}

func TestConfigWarnings(t *testing.T) {
	cases := []struct {
		name string
		m    *SMTPMailer
		want int // minimum warnings; 0 means exactly none
	}{
		{"empty", NewSMTPMailer("", "587", "", "", ""), 2},
		{"placeholder host", NewSMTPMailer("smtp.yourprovider.com", "587", "apikey", "secret", "no-reply@naijastream.com"), 1},
		{"resend complete", NewSMTPMailer("smtp.resend.com", "587", "resend", "re_realkey", "onboarding@resend.dev"), 0},
		{"mailpit no auth", NewSMTPMailer("localhost", "1025", "", "", "no-reply@naijastream.local"), 0},
		{"remote missing password", NewSMTPMailer("smtp.resend.com", "587", "resend", "", "onboarding@resend.dev"), 1},
		{"bad port", NewSMTPMailer("smtp.resend.com", "abc", "resend", "re_realkey", "onboarding@resend.dev"), 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.m.ConfigWarnings()
			if tc.want == 0 && len(got) != 0 {
				t.Fatalf("want no warnings, got %v", got)
			}
			if len(got) < tc.want {
				t.Fatalf("want at least %d warnings, got %v", tc.want, got)
			}
		})
	}
}

func TestDescribeNeverShowsPassword(t *testing.T) {
	m := NewSMTPMailer("smtp.resend.com", "587", "resend", "re_supersecret", "onboarding@resend.dev")
	d := m.Describe()
	if strings.Contains(d, "re_supersecret") {
		t.Fatalf("Describe leaked password: %s", d)
	}
	for _, want := range []string{"host=smtp.resend.com", "port=587", "from=onboarding@resend.dev", "username_set=true", "password_set=true"} {
		if !strings.Contains(d, want) {
			t.Fatalf("Describe missing %q: %s", want, d)
		}
	}
}

func TestSendUnconfiguredLogsFailure(t *testing.T) {
	buf := captureLog(t)
	m := NewSMTPMailer("", "587", "", "", "")
	err := m.SendOTPEmail("emmanuel@gmail.com", "123456", "email_verify")
	if err == nil {
		t.Fatal("want error for unconfigured SMTP")
	}
	out := buf.String()
	if !strings.Contains(out, "email send FAILED") || !strings.Contains(out, "kind=otp:email_verify") || !strings.Contains(out, "to_domain=gmail.com") {
		t.Fatalf("failure not logged with kind/domain: %s", out)
	}
	if strings.Contains(out, "123456") {
		t.Fatalf("log leaked OTP code: %s", out)
	}
}

func TestSendConnectionRefusedLogsFailure(t *testing.T) {
	buf := captureLog(t)
	m := NewSMTPMailer("127.0.0.1", "1", "", "", "no-reply@naijastream.local")
	err := m.SendOTPEmail("emmanuel@gmail.com", "654321", "password_reset")
	if err == nil {
		t.Fatal("want connection error")
	}
	out := buf.String()
	if !strings.Contains(out, "email send FAILED") || !strings.Contains(out, "kind=otp:password_reset") {
		t.Fatalf("failure not logged: %s", out)
	}
	if strings.Contains(out, "654321") {
		t.Fatalf("log leaked OTP code: %s", out)
	}
}

// fakeSMTP speaks just enough SMTP for net/smtp SendMail.
func fakeSMTP(t *testing.T) (host, port string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		conn.Write([]byte("220 fake ESMTP\r\n"))
		inData := false
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			if inData {
				if line == ".\r\n" {
					inData = false
					conn.Write([]byte("250 queued\r\n"))
				}
				continue
			}
			switch {
			case strings.HasPrefix(line, "EHLO"), strings.HasPrefix(line, "HELO"):
				conn.Write([]byte("250 fake\r\n"))
			case strings.HasPrefix(line, "DATA"):
				inData = true
				conn.Write([]byte("354 go ahead\r\n"))
			case strings.HasPrefix(line, "QUIT"):
				conn.Write([]byte("221 bye\r\n"))
				return
			default:
				conn.Write([]byte("250 ok\r\n"))
			}
		}
	}()
	h, p, _ := net.SplitHostPort(ln.Addr().String())
	return h, p
}

func TestSendSuccessLogsKindAndRecipient(t *testing.T) {
	buf := captureLog(t)
	host, port := fakeSMTP(t)
	m := NewSMTPMailer(host, port, "", "", "no-reply@naijastream.local")
	if err := m.SendOTPEmail("emmanuel@gmail.com", "111222", "email_verify"); err != nil {
		t.Fatalf("send: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "email sent") || !strings.Contains(out, "kind=otp:email_verify") || !strings.Contains(out, "to=emmanuel@gmail.com") {
		t.Fatalf("success not logged: %s", out)
	}
	if strings.Contains(out, "111222") {
		t.Fatalf("log leaked OTP code: %s", out)
	}
}

func TestRecipientDomain(t *testing.T) {
	if got := recipientDomain("a@b@gmail.com"); got != "gmail.com" {
		t.Fatalf("got %q", got)
	}
	if got := recipientDomain("not-an-email"); got != "(unknown)" {
		t.Fatalf("got %q", got)
	}
}
