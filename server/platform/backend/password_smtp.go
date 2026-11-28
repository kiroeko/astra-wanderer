package backend

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"time"
)

// NewSMTPResetSender creates a STARTTLS mail relay with standard CA and
// hostname verification. Cleartext relays are refused before authentication.
func NewSMTPResetSender(address, from, username, password string) (PasswordResetSender, error) {
	host, port, err := net.SplitHostPort(address)
	sender, valid := normalizeEmail(from)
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
		return sendPasswordResetEmail(client, sender, recipient, code)
	}, nil
}

func sendPasswordResetEmail(client *smtp.Client, sender, recipient, code string) error {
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
	_, err = fmt.Fprintf(body, "From: %s\r\nTo: %s\r\nSubject: Astra Wanderer password reset\r\n"+
		"MIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n"+
		"Enter this code in the Astra Wanderer password recovery form within 20 minutes:\r\n\r\n%s\r\n\r\n"+
		"If you did not request a password reset, you may ignore this email.\r\n", sender, recipient, code)
	if err != nil {
		return err
	}
	if err := body.Close(); err != nil {
		return err
	}
	_ = client.Quit()
	return nil
}
