package backend

import (
	"bytes"
	"io"
	"net/mail"
	"strings"
	"testing"
)

func TestSMTPAuthCodeMessagesDistinguishPurposes(t *testing.T) {
	for _, test := range []struct {
		name, subject, form string
		message             authCodeEmail
	}{
		{"recovery", "Astra Wanderer password reset", "password recovery form", passwordResetEmail},
		{"verification", "Astra Wanderer email verification", "email confirmation form", verificationEmail},
	} {
		t.Run(test.name, func(t *testing.T) {
			const sender, recipient, code = "sender@example.test", "player@example.test", "fixture-code"
			var content bytes.Buffer
			if err := writeAuthCodeEmail(&content, sender, recipient, code, test.message); err != nil {
				t.Fatal(err)
			}
			message, err := mail.ReadMessage(&content)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(message.Body)
			if err != nil {
				t.Fatal(err)
			}
			if message.Header.Get("From") != sender || message.Header.Get("To") != recipient || message.Header.Get("Subject") != test.subject ||
				!strings.Contains(string(body), test.form+" within 20 minutes") || !strings.Contains(string(body), "\r\n"+code+"\r\n") {
				t.Fatal("mail content did not describe the requested operation and code")
			}
		})
	}
}
