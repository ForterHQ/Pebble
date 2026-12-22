package mailer

import (
	"bytes"
	"fmt"
	"io"
	"mime/quotedprintable"
	"net/mail"
	"strings"
	"testing"
)

func TestSendmailMessageFormatsItsBody(t *testing.T) {
	for _, tc := range []struct {
		name        string
		html        string
		contentType string
		body        string
	}{
		{"plain text", "", "text/plain", "验证码：123456\r\n请在 <5 分钟> 内使用。"},
		{"HTML template", "<p>验证码：123456</p>", "text/html", "<p>验证码：123456</p>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var raw bytes.Buffer
			err := writeSendmailMessage(&raw, &Message{
				From: mail.Address{Address: "sender@example.test"},
				To:   []mail.Address{{Address: "recipient@example.test"}},
				Text: "验证码：123456\n请在 <5 分钟> 内使用。",
				HTML: tc.html,
			})
			if err != nil {
				t.Fatal(err)
			}
			message, err := mail.ReadMessage(&raw)
			if err != nil {
				t.Fatal(err)
			}
			if got := message.Header.Get("Content-Type"); got != tc.contentType+"; charset=UTF-8" {
				t.Fatalf("unexpected content type %q", got)
			}
			if got := message.Header.Get("Content-Transfer-Encoding"); got != "quoted-printable" {
				t.Fatalf("unexpected transfer encoding %q", got)
			}
			body, err := io.ReadAll(quotedprintable.NewReader(message.Body))
			if err != nil || string(body) != tc.body {
				t.Fatalf("unexpected body %q, error: %v", body, err)
			}
		})
	}
}

func TestAddressesToStrings(t *testing.T) {
	t.Parallel()

	scenarios := []struct {
		withName  bool
		addresses []mail.Address
		expected  []string
	}{
		{
			true,
			[]mail.Address{{Name: "John Doe", Address: "test1@example.com"}, {Name: "Jane Doe", Address: "test2@example.com"}},
			[]string{`"John Doe" <test1@example.com>`, `"Jane Doe" <test2@example.com>`},
		},
		{
			true,
			[]mail.Address{{Name: "John Doe", Address: "test1@example.com"}, {Address: "test2@example.com"}},
			[]string{`"John Doe" <test1@example.com>`, `test2@example.com`},
		},
		{
			false,
			[]mail.Address{{Name: "John Doe", Address: "test1@example.com"}, {Name: "Jane Doe", Address: "test2@example.com"}},
			[]string{`test1@example.com`, `test2@example.com`},
		},
	}

	for _, s := range scenarios {
		t.Run(fmt.Sprintf("%v_%v", s.withName, s.addresses), func(t *testing.T) {
			result := addressesToStrings(s.addresses, s.withName)

			if len(s.expected) != len(result) {
				t.Fatalf("Expected\n%v\ngot\n%v", s.expected, result)
			}

			for k, v := range s.expected {
				if v != result[k] {
					t.Fatalf("Expected %d address %q, got %q", k, v, result[k])
				}
			}
		})
	}
}

func TestDetectReaderMimeType(t *testing.T) {
	t.Parallel()

	str := "#!/bin/node\n" + strings.Repeat("a", 10000) // ensure that it is large enough to remain after the signature sniffing

	r, mime, err := detectReaderMimeType(strings.NewReader(str))
	if err != nil {
		t.Fatal(err)
	}

	expectedMime := "text/javascript"
	if mime != expectedMime {
		t.Fatalf("Expected mime %q, got %q", expectedMime, mime)
	}

	raw, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	rawStr := string(raw)

	if rawStr != str {
		t.Fatalf("Expected content\n%s\ngot\n%s", str, rawStr)
	}
}
