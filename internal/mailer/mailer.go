package mailer

import (
	"fmt"
	"log"
	"net/smtp"
	"strconv"
	"strings"
)

// Mailer is the interface handlers depend on — swap the SMTP implementation
// below for SendGrid/Mailgun/SES/etc. without touching any handler code.
type Mailer interface {
	SendOTPEmail(to, code, purpose string) error
}

type SMTPMailer struct {
	host     string
	port     string
	username string
	password string
	from     string
}

func NewSMTPMailer(host, port, username, password, from string) *SMTPMailer {
	return &SMTPMailer{host: host, port: port, username: username, password: password, from: from}
}

// ConfigWarnings names SMTP settings that will stop email working, so a
// misconfigured .env is obvious in the startup log instead of failing
// silently on the first registration. Empty slice means config looks sane.
func (m *SMTPMailer) ConfigWarnings() []string {
	var warnings []string
	if strings.TrimSpace(m.host) == "" {
		warnings = append(warnings, "SMTP_HOST is empty — no email can be sent (set it in .env, e.g. smtp.resend.com or localhost for Mailpit)")
	} else if isPlaceholder(m.host) {
		warnings = append(warnings, fmt.Sprintf("SMTP_HOST %q looks like a placeholder — set your real SMTP host in .env", m.host))
	}
	if port, err := strconv.Atoi(strings.TrimSpace(m.port)); err != nil || port < 1 || port > 65535 {
		warnings = append(warnings, fmt.Sprintf("SMTP_PORT %q is not a valid port — use 587 for Resend/Brevo, 1025 for Mailpit", m.port))
	}
	if strings.TrimSpace(m.from) == "" {
		warnings = append(warnings, "SMTP_FROM is empty — providers reject mail with no sender (e.g. onboarding@resend.dev for Resend testing)")
	} else if isPlaceholder(m.from) {
		warnings = append(warnings, fmt.Sprintf("SMTP_FROM %q looks like a placeholder — use a sender your provider has verified", m.from))
	}
	// Local catch-alls (Mailpit) need no credentials; real providers do.
	if !isLocalHost(m.host) {
		if strings.TrimSpace(m.username) == "" {
			warnings = append(warnings, "SMTP_USERNAME is empty — real providers need it (Resend: the literal word resend)")
		}
		if strings.TrimSpace(m.password) == "" {
			warnings = append(warnings, "SMTP_PASSWORD is empty — real providers need it (Resend: your API key)")
		} else if isPlaceholder(m.password) {
			warnings = append(warnings, "SMTP_PASSWORD looks like a placeholder — set your real SMTP password/API key in .env")
		}
	}
	return warnings
}

func isPlaceholder(v string) bool {
	lower := strings.ToLower(strings.TrimSpace(v))
	for _, marker := range []string{"yourprovider", "your_provider", "your-provider", "replace_me", "replace-me", "placeholder", "example.com", "example.org"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func isLocalHost(host string) bool {
	switch strings.ToLower(strings.TrimSpace(host)) {
	case "", "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

// Describe is the startup-log line for SMTP config. It never includes the
// password — only whether one is set.
func (m *SMTPMailer) Describe() string {
	return fmt.Sprintf("smtp: host=%s port=%s from=%s username_set=%v password_set=%v",
		orEmpty(m.host), orEmpty(m.port), orEmpty(m.from),
		strings.TrimSpace(m.username) != "", strings.TrimSpace(m.password) != "")
}

func orEmpty(v string) string {
	if strings.TrimSpace(v) == "" {
		return "(empty)"
	}
	return v
}

// SendOTPEmail sends a plain-text email containing the raw OTP code.
// purpose is used only to pick the subject/body wording below.
func (m *SMTPMailer) SendOTPEmail(to, code, purpose string) error {
	subject, body := otpContent(code, purpose)
	return m.send(to, "otp:"+purpose, subject, body)
}

// SendMagicWatchLink emails a guest buyer their watch link. It is kept off
// the Mailer interface above (auth only needs OTP); the guest package
// declares its own small interface that this method satisfies.
func (m *SMTPMailer) SendMagicWatchLink(to, watchURL, eventTitle string) error {
	subject := "Your Naija Stream watch link"
	body := fmt.Sprintf(
		"Thanks for your purchase.\n\nWatch %s here:\n%s\n\nKeep this link private — anyone with it can watch. If you didn't buy this ticket, you can ignore this email.",
		eventTitle, watchURL,
	)
	return m.send(to, "magic_watch_link", subject, body)
}

// send is the shared plain-text SMTP path for every email type. It logs
// every outcome: handlers deliberately return generic responses (so
// forgot-password/resend never leak whether an account exists), which
// means this log is the only place a delivery failure can surface.
// Logs carry the kind and recipient, never the code, link or password.
func (m *SMTPMailer) send(to, kind, subject, body string) error {
	if strings.TrimSpace(m.host) == "" || strings.TrimSpace(m.from) == "" {
		err := fmt.Errorf("smtp not configured: SMTP_HOST=%q SMTP_FROM=%q", m.host, m.from)
		log.Printf("email send FAILED kind=%s to_domain=%s err=%v", kind, recipientDomain(to), err)
		return err
	}

	msg := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\n\r\n%s", m.from, to, subject, body)

	var auth smtp.Auth
	if strings.TrimSpace(m.username) != "" || strings.TrimSpace(m.password) != "" {
		auth = smtp.PlainAuth("", m.username, m.password, m.host)
	}
	addr := fmt.Sprintf("%s:%s", m.host, m.port)

	if err := smtp.SendMail(addr, auth, m.from, []string{to}, []byte(msg)); err != nil {
		log.Printf("email send FAILED kind=%s to_domain=%s smtp_host=%s err=%v", kind, recipientDomain(to), m.host, err)
		return err
	}
	log.Printf("email sent kind=%s to=%s smtp_host=%s", kind, to, m.host)
	return nil
}

// recipientDomain keeps failure logs useful (which provider rejected it)
// without printing the full address.
func recipientDomain(to string) string {
	if i := strings.LastIndex(to, "@"); i >= 0 && i < len(to)-1 {
		return to[i+1:]
	}
	return "(unknown)"
}

func otpContent(code, purpose string) (subject, body string) {
	switch purpose {
	case "password_reset":
		subject = "Reset your Naija Stream password"
		body = fmt.Sprintf("Your password reset code is: %s\n\nThis code expires in 10 minutes. If you didn't request this, you can ignore this email.", code)
	case "login_2fa", "admin_mfa":
		subject = "Your Naija Stream sign-in code"
		body = fmt.Sprintf("Your sign-in code is: %s\n\nThis code expires in 10 minutes. If you didn't try to sign in, change your password.", code)
	default: // email_verify
		subject = "Verify your Naija Stream account"
		body = fmt.Sprintf("Your verification code is: %s\n\nThis code expires in 10 minutes.", code)
	}
	return
}
