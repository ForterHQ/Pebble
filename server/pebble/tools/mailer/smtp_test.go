package mailer

import (
	"errors"
	"io"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestLoginAuthStart(t *testing.T) {
	auth := smtpLoginAuth{username: "test", password: "123456"}

	scenarios := []struct {
		name        string
		serverInfo  *smtp.ServerInfo
		expectError bool
	}{
		{
			"localhost without tls",
			&smtp.ServerInfo{TLS: false, Name: "localhost"},
			false,
		},
		{
			"localhost with tls",
			&smtp.ServerInfo{TLS: true, Name: "localhost"},
			false,
		},
		{
			"127.0.0.1 without tls",
			&smtp.ServerInfo{TLS: false, Name: "127.0.0.1"},
			false,
		},
		{
			"127.0.0.1 with tls",
			&smtp.ServerInfo{TLS: false, Name: "127.0.0.1"},
			false,
		},
		{
			"::1 without tls",
			&smtp.ServerInfo{TLS: false, Name: "::1"},
			false,
		},
		{
			"::1 with tls",
			&smtp.ServerInfo{TLS: false, Name: "::1"},
			false,
		},
		{
			"non-localhost without tls",
			&smtp.ServerInfo{TLS: false, Name: "example.com"},
			true,
		},
		{
			"non-localhost with tls",
			&smtp.ServerInfo{TLS: true, Name: "example.com"},
			false,
		},
	}

	for _, s := range scenarios {
		t.Run(s.name, func(t *testing.T) {
			method, resp, err := auth.Start(s.serverInfo)

			hasErr := err != nil
			if hasErr != s.expectError {
				t.Fatalf("Expected hasErr %v, got %v", s.expectError, hasErr)
			}

			if hasErr {
				return
			}

			if len(resp) != 0 {
				t.Fatalf("Expected empty data response, got %v", resp)
			}

			if method != "LOGIN" {
				t.Fatalf("Expected LOGIN, got %v", method)
			}
		})
	}
}

func TestLoginAuthNext(t *testing.T) {
	auth := smtpLoginAuth{username: "test", password: "123456"}

	{
		// example|false
		r1, err := auth.Next([]byte("example:"), false)
		if err != nil {
			t.Fatalf("[example|false] Unexpected error %v", err)
		}
		if len(r1) != 0 {
			t.Fatalf("[example|false] Expected empty part, got %v", r1)
		}

		// example|true
		r2, err := auth.Next([]byte("example:"), true)
		if err != nil {
			t.Fatalf("[example|true] Unexpected error %v", err)
		}
		if len(r2) != 0 {
			t.Fatalf("[example|true] Expected empty part, got %v", r2)
		}
	}

	// ---------------------------------------------------------------

	{
		// username:|false
		r1, err := auth.Next([]byte("username:"), false)
		if err != nil {
			t.Fatalf("[username|false] Unexpected error %v", err)
		}
		if len(r1) != 0 {
			t.Fatalf("[username|false] Expected empty part, got %v", r1)
		}

		// username:|true
		r2, err := auth.Next([]byte("username:"), true)
		if err != nil {
			t.Fatalf("[username|true] Unexpected error %v", err)
		}
		if str := string(r2); str != auth.username {
			t.Fatalf("[username|true] Expected %s, got %s", auth.username, str)
		}

		// uSeRnAmE:|true
		r3, err := auth.Next([]byte("uSeRnAmE:"), true)
		if err != nil {
			t.Fatalf("[uSeRnAmE|true] Unexpected error %v", err)
		}
		if str := string(r3); str != auth.username {
			t.Fatalf("[uSeRnAmE|true] Expected %s, got %s", auth.username, str)
		}
	}

	// ---------------------------------------------------------------

	{
		// password:|false
		r1, err := auth.Next([]byte("password:"), false)
		if err != nil {
			t.Fatalf("[password|false] Unexpected error %v", err)
		}
		if len(r1) != 0 {
			t.Fatalf("[password|false] Expected empty part, got %v", r1)
		}

		// password:|true
		r2, err := auth.Next([]byte("password:"), true)
		if err != nil {
			t.Fatalf("[password|true] Unexpected error %v", err)
		}
		if str := string(r2); str != auth.password {
			t.Fatalf("[password|true] Expected %s, got %s", auth.password, str)
		}

		// pAsSwOrD:|true
		r3, err := auth.Next([]byte("pAsSwOrD:"), true)
		if err != nil {
			t.Fatalf("[pAsSwOrD|true] Unexpected error %v", err)
		}
		if str := string(r3); str != auth.password {
			t.Fatalf("[pAsSwOrD|true] Expected %s, got %s", auth.password, str)
		}
	}
}

func TestSMTPImplicitTLSPortDetection(t *testing.T) {
	if !(&SMTPClient{Port: 465}).usesImplicitTLS() {
		t.Fatal("port 465 must use implicit TLS even when TLS is not explicitly enabled")
	}
	if (&SMTPClient{Port: 587}).usesImplicitTLS() {
		t.Fatal("port 587 must use STARTTLS rather than implicit TLS by default")
	}
	if !(&SMTPClient{Port: 587, TLS: true}).usesImplicitTLS() {
		t.Fatal("explicit TLS setting must still enable implicit TLS")
	}
}

func TestSMTPEnvelopeSenderUsesAuthorizedMailbox(t *testing.T) {
	if got := smtpEnvelopeSender("account@example.test", "pebble@example.test"); got != "account@example.test" {
		t.Fatalf("expected authenticated mailbox as SMTP envelope sender, got %q", got)
	}
	if got := smtpEnvelopeSender("api-key", "pebble@example.test"); got != "pebble@example.test" {
		t.Fatalf("expected configured sender for non-email SMTP username, got %q", got)
	}
}

func TestSMTPImplicitTLSAuthMarksConnectionEncrypted(t *testing.T) {
	auth := &smtpImplicitTLSAuth{Auth: smtp.PlainAuth("", "user@example.test", "password", "smtp.example.test")}
	mechanism, _, err := auth.Start(&smtp.ServerInfo{Name: "smtp.example.test", TLS: false})
	if err != nil {
		t.Fatalf("implicit TLS PLAIN auth was rejected: %v", err)
	}
	if mechanism != "PLAIN" {
		t.Fatalf("expected PLAIN mechanism, got %q", mechanism)
	}
}

func TestSMTPClientDeliveryFallback(t *testing.T) {
	t.Run("accepted", func(t *testing.T) {
		testSMTPClientDelivery(t, "250 message accepted", 0, nil)
	})
	t.Run("rejected", func(t *testing.T) {
		testSMTPClientDelivery(t, "554 message rejected", 1, nil)
	})
	t.Run("connection lost before confirmation", func(t *testing.T) {
		testSMTPClientDelivery(t, "", 0, errDeliveryUncertain)
	})
}

func testSMTPClientDelivery(t *testing.T, finalReply string, wantFallback int, wantErr error) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	envelopeSender := make(chan string, 1)
	messageData := make(chan string, 1)
	serverErr := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			serverErr <- err
			return
		}
		defer conn.Close()
		server := textproto.NewConn(conn)
		defer server.Close()
		if err := server.PrintfLine("220 test SMTP server ready"); err != nil {
			serverErr <- err
			return
		}
		var body strings.Builder
		for {
			line, err := server.ReadLine()
			if err != nil {
				serverErr <- err
				return
			}
			upper := strings.ToUpper(line)
			switch {
			case strings.HasPrefix(upper, "EHLO "):
				_ = server.PrintfLine("250-localhost")
				_ = server.PrintfLine("250 AUTH PLAIN")
			case strings.HasPrefix(upper, "HELO "):
				_ = server.PrintfLine("250 localhost")
			case strings.HasPrefix(upper, "AUTH "):
				_ = server.PrintfLine("235 authentication successful")
			case strings.HasPrefix(upper, "MAIL FROM:"):
				envelopeSender <- line
				_ = server.PrintfLine("250 sender accepted")
			case strings.HasPrefix(upper, "RCPT TO:"):
				_ = server.PrintfLine("250 recipient accepted")
			case upper == "DATA":
				_ = server.PrintfLine("354 send message")
				for {
					dataLine, readErr := server.ReadLine()
					if readErr != nil {
						serverErr <- readErr
						return
					}
					if dataLine == "." {
						break
					}
					body.WriteString(dataLine)
					body.WriteByte('\n')
				}
				messageData <- body.String()
				if finalReply == "" {
					return
				}
				_ = server.PrintfLine("%s", finalReply)
			case upper == "QUIT":
				_ = server.PrintfLine("221 closing connection")
				return
			default:
				_ = server.PrintfLine("500 unsupported command")
			}
		}
	}()

	address, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	_ = address
	client := &SMTPClient{
		Host:     "127.0.0.1",
		Port:     portNumber,
		Username: "authorized@example.test",
		Password: "smtp-password",
	}
	backup := &testMailer{}
	transport := &FallbackClient{Clients: []Mailer{client, backup}}
	err = transport.Send(&Message{
		From:    mail.Address{Name: "Pebble", Address: "pebble@example.test"},
		To:      []mail.Address{{Address: "receiver@example.test"}},
		Subject: "SMTP test",
		Text:    "test body",
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("SMTP send returned %v, want %v", err, wantErr)
	}
	if backup.calls != wantFallback {
		t.Fatalf("backup got %d calls, want %d", backup.calls, wantFallback)
	}

	select {
	case got := <-envelopeSender:
		if got != "MAIL FROM:<authorized@example.test>" {
			t.Fatalf("unexpected SMTP envelope sender %q", got)
		}
	case err := <-serverErr:
		t.Fatalf("SMTP mock server failed: %v", err)
	}
	select {
	case got := <-messageData:
		if !strings.Contains(got, "From: Pebble <pebble@example.test>") {
			t.Fatalf("visible From header was not preserved: %q", got)
		}
	case err := <-serverErr:
		t.Fatalf("SMTP mock server failed: %v", err)
	}
}

func TestSMTPClientHonorsTimeoutWhileWaitingForServerGreeting(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	accepted := make(chan struct{})
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		close(accepted)
		_, _ = io.Copy(io.Discard, conn)
	}()

	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	client := &SMTPClient{Host: "127.0.0.1", Port: portNumber, Timeout: 100 * time.Millisecond}
	started := time.Now()
	err = client.Send(&Message{
		From: mail.Address{Address: "sender@example.test"},
		To:   []mail.Address{{Address: "receiver@example.test"}},
		Text: "test body",
	})
	if err == nil {
		t.Fatal("expected SMTP greeting timeout")
	}
	select {
	case <-accepted:
	case <-time.After(time.Second):
		t.Fatal("SMTP client did not connect to the test server")
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("SMTP timeout took too long: %s", elapsed)
	}
}
