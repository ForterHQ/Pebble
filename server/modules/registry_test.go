package modules

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

func TestEnumLifecycleRegistrationAndFailureSemantics(t *testing.T) {
	p := NewPlatform()
	var calls []string
	if err := p.On(EventUserRegistered, func(context.Context, Event) error { calls = append(calls, "first"); return errors.New("retry") }); err != nil {
		t.Fatal(err)
	}
	if err := p.On(EventUserRegistered, func(context.Context, Event) error { calls = append(calls, "second"); return nil }); err != nil {
		t.Fatal(err)
	}
	event := Event{Name: EventUserRegistered.String(), Payload: json.RawMessage(`{}`)}
	if err := p.Dispatch(context.Background(), event, After); err == nil {
		t.Fatal("after failure not returned")
	}
	if !reflect.DeepEqual(calls, []string{"first", "second"}) {
		t.Fatalf("calls: %v", calls)
	}
	if err := p.On(EventUserRegistering, func(context.Context, Event) error { return errors.New("reject") }); err != nil {
		t.Fatal(err)
	}
	if err := p.Dispatch(context.Background(), Event{Name: EventUserRegistering.String(), Payload: json.RawMessage(`{}`)}, Before); err == nil {
		t.Fatal("before did not reject")
	}
	if err := p.On(EventType(250), func(context.Context, Event) error { return nil }); err == nil {
		t.Fatal("unknown enum accepted")
	}
}
