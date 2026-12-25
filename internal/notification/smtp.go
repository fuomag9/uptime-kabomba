package notification

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

// SMTPProvider sends email notifications
type SMTPProvider struct{}

func init() {
	RegisterProvider(&SMTPProvider{})
}

func (s *SMTPProvider) Name() string {
	return "smtp"
}

// sanitizeEmailContent removes characters that could be used for header injection
// or otherwise interfere with the structure of the email.
func sanitizeEmailContent(s string) string {
	// Remove CR and LF to prevent header injection and normalize content
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}

func (s *SMTPProvider) Send(ctx context.Context, notification *Notification, message *Message) error {
	// Get SMTP configuration
	host, _ := notification.Config["smtp_host"].(string)
	port, _ := notification.Config["smtp_port"].(float64)
	username, _ := notification.Config["smtp_username"].(string)
	password, _ := notification.Config["smtp_password"].(string)
	from, _ := notification.Config["from_email"].(string)
	to, _ := notification.Config["to_email"].(string)
	useTLS, _ := notification.Config["use_tls"].(bool)

	if host == "" || from == "" || to == "" {
		return fmt.Errorf("missing required SMTP configuration")
	}

	// Sanitize header values to prevent SMTP header injection.
	from = sanitizeEmailContent(from)
	to = sanitizeEmailContent(to)

	// Default port
	if port == 0 {
		if useTLS {
			port = 587
		} else {
			port = 25
		}
	}

	// Resolve and validate host atomically (pins IP against DNS rebinding).
	ip, err := resolveOutboundHostContext(ctx, host)
	if err != nil {
		return err
	}

	// Build email message
	subject := sanitizeEmailContent(message.Title)
	body := sanitizeEmailContent(FormatMessage(message))

	msg := fmt.Sprintf("From: %s\r\n", from)
	msg += fmt.Sprintf("To: %s\r\n", to)
	msg += fmt.Sprintf("Subject: %s\r\n", subject)
	msg += "MIME-Version: 1.0\r\n"
	msg += "Content-Type: text/plain; charset=UTF-8\r\n"
	msg += "\r\n"
	msg += body

	// Parse recipient addresses
	rawRecipients := strings.Split(to, ",")
	recipients := make([]string, 0, len(rawRecipients))
	for _, r := range rawRecipients {
		r = sanitizeEmailContent(r)
		if r != "" {
			recipients = append(recipients, r)
		}
	}
	if len(recipients) == 0 {
		return fmt.Errorf("no valid recipient email addresses")
	}

	// Dial with context and timeout using the validated IP literal.
	addr := net.JoinHostPort(ip.String(), strconv.Itoa(int(port)))
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("failed to connect to SMTP server: %w", err)
	}

	deadline := time.Now().Add(15 * time.Second)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	_ = conn.SetDeadline(deadline)

	tlsConfig := &tls.Config{ServerName: host}
	implicitTLS := int(port) == 465
	if implicitTLS {
		tlsConn := tls.Client(conn, tlsConfig)
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			conn.Close()
			return fmt.Errorf("SMTP TLS handshake failed: %w", err)
		}
		conn = tlsConn
	}

	c, err := smtp.NewClient(conn, host)
	if err != nil {
		conn.Close()
		return fmt.Errorf("failed to create SMTP client: %w", err)
	}
	defer c.Close()

	if !implicitTLS {
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err := c.StartTLS(tlsConfig); err != nil {
				return fmt.Errorf("SMTP STARTTLS failed: %w", err)
			}
		} else if useTLS {
			return fmt.Errorf("SMTP server does not support STARTTLS")
		}
	}

	if username != "" && password != "" {
		auth := smtp.PlainAuth("", username, password, host)
		if err := c.Auth(auth); err != nil {
			return fmt.Errorf("SMTP authentication failed: %w", err)
		}
	}

	if err := c.Mail(from); err != nil {
		return fmt.Errorf("SMTP MAIL FROM failed: %w", err)
	}
	for _, rcpt := range recipients {
		if err := c.Rcpt(rcpt); err != nil {
			return fmt.Errorf("SMTP RCPT TO failed: %w", err)
		}
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("SMTP DATA failed: %w", err)
	}
	if _, err := w.Write([]byte(msg)); err != nil {
		_ = w.Close()
		return fmt.Errorf("failed to write email body: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("failed to finalize email body: %w", err)
	}
	_ = c.Quit()

	return nil
}

func (s *SMTPProvider) Validate(config map[string]interface{}) error {
	host, ok := config["smtp_host"].(string)
	if !ok || host == "" {
		return fmt.Errorf("smtp_host is required")
	}
	if err := validateOutboundHost(host); err != nil {
		return err
	}

	from, ok := config["from_email"].(string)
	if !ok || from == "" {
		return fmt.Errorf("from_email is required")
	}

	to, ok := config["to_email"].(string)
	if !ok || to == "" {
		return fmt.Errorf("to_email is required")
	}

	return nil
}
