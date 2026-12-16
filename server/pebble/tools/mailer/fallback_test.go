package mailer

import (
	"errors"
	"testing"
)

type testMailer struct {
	err   error
	calls int
}

func (m *testMailer) Send(*Message) error {
	m.calls++
	return m.err
}

func TestFallbackClientTriesInOrder(t *testing.T) {
	first := &testMailer{err: errors.New("primary unavailable")}
	second := &testMailer{err: errors.New("secondary unavailable")}
	last := &testMailer{}
	client := &FallbackClient{Clients: []Mailer{first, second, last}}
	if err := client.Send(&Message{}); err != nil {
		t.Fatal(err)
	}
	if first.calls != 1 || second.calls != 1 || last.calls != 1 {
		t.Fatalf("expected all transports in priority order to be tried: %d, %d, %d", first.calls, second.calls, last.calls)
	}
}

func TestFallbackClientStopsAfterSuccess(t *testing.T) {
	first := &testMailer{}
	last := &testMailer{}
	client := &FallbackClient{Clients: []Mailer{first, last}}
	if err := client.Send(&Message{}); err != nil {
		t.Fatal(err)
	}
	if first.calls != 1 || last.calls != 0 {
		t.Fatalf("fallback ran despite successful primary: %d, %d", first.calls, last.calls)
	}
}
