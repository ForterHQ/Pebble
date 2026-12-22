package mailer

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"mime/quotedprintable"
	"net/http"
	"os/exec"
	"strings"

	"github.com/pebble/pebble/tools/hook"
)

var _ Mailer = (*Sendmail)(nil)

// Sendmail implements [mailer.Mailer] interface and defines a mail
// client that sends emails via the "sendmail" *nix command.
//
// This client is usually recommended only for development and testing.
type Sendmail struct {
	onSend *hook.Hook[*SendEvent]
}

// OnSend implements [mailer.SendInterceptor] interface.
func (c *Sendmail) OnSend() *hook.Hook[*SendEvent] {
	if c.onSend == nil {
		c.onSend = &hook.Hook[*SendEvent]{}
	}
	return c.onSend
}

// Send implements [mailer.Mailer] interface.
func (c *Sendmail) Send(m *Message) error {
	if c.onSend != nil {
		return c.onSend.Trigger(&SendEvent{Message: m}, func(e *SendEvent) error {
			return c.send(e.Message)
		})
	}

	return c.send(m)
}

func (c *Sendmail) send(m *Message) error {
	cmdPath, err := findSendmailPath()
	if err != nil {
		return err
	}

	var message bytes.Buffer
	if err := writeSendmailMessage(&message, m); err != nil {
		return err
	}

	sendmail := exec.Command(cmdPath, "-i", "-t")
	sendmail.Stdin = &message

	return sendmail.Run()
}

func writeSendmailMessage(w io.Writer, m *Message) error {
	body, contentType := m.Text, "text/plain"
	if m.HTML != "" {
		body, contentType = m.HTML, "text/html"
	}

	headers := make(http.Header)
	headers.Set("Subject", mime.QEncoding.Encode("utf-8", m.Subject))
	headers.Set("From", m.From.String())
	headers.Set("MIME-Version", "1.0")
	headers.Set("Content-Type", contentType+"; charset=UTF-8")
	headers.Set("Content-Transfer-Encoding", "quoted-printable")
	headers.Set("To", strings.Join(addressesToStrings(m.To, false), ","))

	if len(m.Cc) > 0 {
		headers.Set("Cc", strings.Join(addressesToStrings(m.Cc, false), ","))
	}

	if len(m.Bcc) > 0 {
		headers.Set("Bcc", strings.Join(addressesToStrings(m.Bcc, false), ","))
	}

	if err := headers.Write(w); err != nil {
		return err
	}
	if _, err := io.WriteString(w, "\r\n"); err != nil {
		return err
	}

	encoded := quotedprintable.NewWriter(w)
	if _, err := io.WriteString(encoded, body); err != nil {
		return err
	}
	return encoded.Close()
}

func findSendmailPath() (string, error) {
	options := []string{
		"/usr/sbin/sendmail",
		"/usr/bin/sendmail",
		"sendmail",
	}

	for _, option := range options {
		path, err := exec.LookPath(option)
		if err == nil {
			return path, err
		}
	}

	return "", errors.New("failed to locate a sendmail executable path")
}
