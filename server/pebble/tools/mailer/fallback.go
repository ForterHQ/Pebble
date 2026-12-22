package mailer

import (
	"errors"

	"github.com/pebble/pebble/tools/hook"
)

// errDeliveryUncertain means the transport may have accepted the message.
var errDeliveryUncertain = errors.New("mail delivery could not be confirmed")

// FallbackClient tries mailers in order until one accepts the message or its
// acceptance cannot be determined.
type FallbackClient struct {
	Clients []Mailer
	onSend  *hook.Hook[*SendEvent]
}

func (c *FallbackClient) OnSend() *hook.Hook[*SendEvent] {
	if c.onSend == nil {
		c.onSend = &hook.Hook[*SendEvent]{}
	}
	return c.onSend
}

func (c *FallbackClient) Send(message *Message) error {
	send := func(m *Message) error {
		var failures []error
		for _, client := range c.Clients {
			if err := client.Send(m); err != nil {
				failures = append(failures, err)
				if errors.Is(err, errDeliveryUncertain) {
					break
				}
				continue
			}
			return nil
		}
		return errors.Join(failures...)
	}
	if c.onSend != nil {
		return c.onSend.Trigger(&SendEvent{Message: message}, func(e *SendEvent) error {
			return send(e.Message)
		})
	}
	return send(message)
}
