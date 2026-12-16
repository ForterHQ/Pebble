package syncproto

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

type sessionFrame struct {
	Seconds *int64 `json:"seconds"`
}

type frame struct {
	Type string          `json:"type"`
	Body json.RawMessage `json:"body"`
}

func (line Line) MarshalJSON() ([]byte, error) {
	var kind string
	var payload any
	switch {
	case line.Checkpoint != nil:
		kind, payload = "snapshot", line.Checkpoint
	case line.Diff != nil:
		kind, payload = "delta", line.Diff
	case line.Data != nil:
		kind, payload = "changes", line.Data
	case line.Partial != nil:
		kind, payload = "publish_priority", line.Partial
	case line.Complete != nil:
		kind, payload = "publish", line.Complete
	case line.Expires != nil:
		kind, payload = "session", sessionFrame{Seconds: line.Expires}
	default:
		return nil, errors.New("missing sync frame payload")
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return json.Marshal(frame{Type: kind, Body: body})
}

func (line *Line) UnmarshalJSON(encoded []byte) error {
	var packet frame
	if err := decodeObject(encoded, &packet); err != nil {
		return err
	}
	var next Line
	var session sessionFrame
	var payload any
	switch packet.Type {
	case "snapshot":
		next.Checkpoint = new(Checkpoint)
		payload = next.Checkpoint
	case "delta":
		next.Diff = new(Diff)
		payload = next.Diff
	case "changes":
		next.Data = new(Data)
		payload = next.Data
	case "publish_priority":
		next.Partial = new(Partial)
		payload = next.Partial
	case "publish":
		next.Complete = new(Target)
		payload = next.Complete
	case "session":
		payload = &session
	default:
		return fmt.Errorf("unknown sync frame type %q", packet.Type)
	}
	if err := decodeObject(packet.Body, payload); err != nil {
		return fmt.Errorf("sync %s frame: %w", packet.Type, err)
	}
	if packet.Type == "session" {
		if session.Seconds == nil {
			return errors.New("missing session expiration")
		}
		next.Expires = session.Seconds
	}
	if err := next.validate(); err != nil {
		return fmt.Errorf("sync %s frame: %w", packet.Type, err)
	}
	*line = next
	return nil
}

func decodeObject(raw []byte, dst any) error {
	raw = bytes.TrimSpace(raw)
	if !json.Valid(raw) || raw[0] != '{' {
		return errors.New("expected a JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(dst)
}

func (line Line) validate() error {
	var target *Target
	var buckets []Bucket
	switch {
	case line.Checkpoint != nil:
		target, buckets = &line.Checkpoint.Target, line.Checkpoint.Buckets
	case line.Diff != nil:
		target, buckets = &line.Diff.Target, line.Diff.Updated
	case line.Partial != nil:
		target = &line.Partial.Target
		if !validPriority(line.Partial.Priority) {
			return errors.New("invalid publish priority")
		}
	case line.Complete != nil:
		target = line.Complete
	case line.Data != nil:
		return line.Data.validate()
	}
	if target != nil && (target.LastOp < 0 || target.Write != nil && *target.Write <= 0) {
		return errors.New("invalid sync target")
	}
	for _, bucket := range buckets {
		if bucket.Name == "" || bucket.Count < 0 || !validPriority(bucket.Priority) {
			return errors.New("invalid bucket")
		}
	}
	return nil
}

func (page Data) validate() error {
	if page.Bucket == "" || page.After < 0 {
		return errors.New("invalid changes page")
	}
	last := page.After
	for _, change := range page.Operations {
		if change.ID <= last {
			return errors.New("changes are out of order")
		}
		switch change.Kind {
		case "PUT":
			if change.Table == "" || change.Data == "" {
				return errors.New("invalid row update")
			}
		case "REMOVE":
			if change.Table == "" {
				return errors.New("invalid row removal")
			}
		case "MOVE", "CLEAR":
		default:
			return fmt.Errorf("unknown change kind %q", change.Kind)
		}
		last = change.ID
	}
	if page.Next != last {
		return errors.New("invalid changes cursor")
	}
	return nil
}

func validPriority(priority int) bool {
	return priority >= 0 && priority <= 3
}

func DecodeLine(encoded []byte) (Line, error) {
	var line Line
	err := json.Unmarshal(encoded, &line)
	return line, err
}
