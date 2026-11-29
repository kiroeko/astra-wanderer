package backend

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/smtp"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

type authCodeEmail struct {
	subject     string
	instruction string
	ignored     string
}

var passwordResetEmail = authCodeEmail{
	subject:     "Astra Wanderer password reset",
	instruction: "Enter this code in the Astra Wanderer password recovery form within 20 minutes:",
	ignored:     "If you did not request a password reset, you may ignore this email.",
}

var verificationEmail = authCodeEmail{
	subject:     "Astra Wanderer email verification",
	instruction: "Enter this code in the Astra Wanderer email confirmation form within 20 minutes:",
	ignored:     "If you did not request email verification, you may ignore this email.",
}

// NewSMTPResetSender creates a STARTTLS mail relay with standard CA and
// hostname verification. Cleartext relays are refused before authentication.
func NewSMTPResetSender(address, from, username, password string) (PasswordResetSender, error) {
	return newSMTPCodeSender(address, from, username, password, passwordResetEmail)
}

func NewSMTPEmailVerificationSender(address, from, username, password string) (EmailVerificationSender, error) {
	return newSMTPCodeSender(address, from, username, password, verificationEmail)
}

func newSMTPCodeSender(address, from, username, password string, message authCodeEmail) (func(context.Context, string, string) error, error) {
	host, port, err := net.SplitHostPort(address)
	sender, valid := identity.NormalizeEmail(from)
	if err != nil || host == "" || port == "" || !valid || (username == "") != (password == "") {
		return nil, errors.New("configure an SMTP host:port, sender address and optional credentials")
	}
	return func(ctx context.Context, recipient, code string) error {
		work, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		conn, err := (&net.Dialer{}).DialContext(work, "tcp", address)
		if err != nil {
			return err
		}
		defer conn.Close()
		stop := context.AfterFunc(work, func() { conn.Close() })
		defer stop()
		client, err := smtp.NewClient(conn, host)
		if err != nil {
			return err
		}
		defer client.Close()
		supported, _ := client.Extension("STARTTLS")
		if !supported {
			return errors.New("the mail relay must support STARTTLS")
		}
		if err := client.StartTLS(&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}); err != nil {
			return err
		}
		if username != "" {
			if err := client.Auth(smtp.PlainAuth("", username, password, host)); err != nil {
				return err
			}
		}
		return sendAuthCodeEmail(client, sender, recipient, code, message)
	}, nil
}

func sendAuthCodeEmail(client *smtp.Client, sender, recipient, code string, message authCodeEmail) error {
	if err := client.Mail(sender); err != nil {
		return err
	}
	if err := client.Rcpt(recipient); err != nil {
		return err
	}
	body, err := client.Data()
	if err != nil {
		return err
	}
	err = writeAuthCodeEmail(body, sender, recipient, code, message)
	if err != nil {
		return err
	}
	if err := body.Close(); err != nil {
		return err
	}
	_ = client.Quit()
	return nil
}

func writeAuthCodeEmail(w io.Writer, sender, recipient, code string, message authCodeEmail) error {
	_, err := fmt.Fprintf(w, "From: %s\r\nTo: %s\r\nSubject: %s\r\n"+
		"MIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n%s\r\n\r\n%s\r\n\r\n%s\r\n",
		sender, recipient, message.subject, message.instruction, code, message.ignored)
	return err
}
