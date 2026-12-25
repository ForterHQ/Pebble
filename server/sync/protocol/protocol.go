// Package syncproto defines Pebble synchronization frames and the upload connector.
package syncproto

import (
	"encoding/json"
	"errors"
	"hash/crc32"
	"io"
	"strconv"
)

const NDJSONContentType = "application/x-ndjson"

type Offset struct {
	Bucket string `json:"partition"`
	After  int64  `json:"cursor,string"`
}

type Subscription struct {
	Stream     string                     `json:"stream"`
	Parameters map[string]json.RawMessage `json:"parameters"`
	Priority   *int                       `json:"override_priority"`
}

type Streams struct {
	IncludeDefaults *bool          `json:"include_defaults,omitempty"`
	Subscriptions   []Subscription `json:"subscriptions"`
}

func (s Streams) IncludesDefaults() bool { return s.IncludeDefaults == nil || *s.IncludeDefaults }

type Request struct {
	Parameters  map[string]json.RawMessage `json:"parameters,omitempty"`
	AppMetadata map[string]string          `json:"app_metadata,omitempty"`
	ClientID    string                     `json:"client_id"`
	Buckets     []Offset                   `json:"partitions"`
	Only        []string                   `json:"only,omitempty"`
	Streams     Streams                    `json:"streams"`
}

type Bucket struct {
	Name          string            `json:"partition"`
	Checksum      int32             `json:"checksum"`
	Count         int64             `json:"operation_count"`
	Priority      int               `json:"priority"`
	Subscriptions []StreamReference `json:"subscriptions,omitempty"`
}

type StreamReference struct {
	Default *int `json:"default,omitempty"`
	Sub     *int `json:"sub,omitempty"`
}

type StreamDescription struct {
	Name    string        `json:"name"`
	Default bool          `json:"automatic"`
	Errors  []StreamError `json:"errors"`
}

type StreamError struct {
	Subscription *int   `json:"subscription_index,omitempty"`
	Message      string `json:"message"`
}

type Target struct {
	LastOp int64  `json:"revision,string"`
	Write  *int64 `json:"accepted_write,string,omitempty"`
}

type Checkpoint struct {
	Target
	Buckets []Bucket            `json:"partitions"`
	Streams []StreamDescription `json:"streams"`
}

type Diff struct {
	Target
	Updated []Bucket `json:"set_partitions"`
	Removed []string `json:"drop_partitions"`
}

type Partial struct {
	Target
	Priority int `json:"priority"`
}

type Operation struct {
	ID       int64  `json:"sequence,string"`
	Kind     string `json:"change"`
	Table    string `json:"table,omitempty"`
	RowID    string `json:"row,omitempty"`
	Subkey   string `json:"source,omitempty"`
	Data     string `json:"values,omitempty"`
	Checksum uint32 `json:"checksum"`
}

type Data struct {
	Bucket     string      `json:"partition"`
	Operations []Operation `json:"operations"`
	After      int64       `json:"cursor,string"`
	Next       int64       `json:"next_cursor,string"`
	More       bool        `json:"more"`
}

type Line struct {
	Checkpoint *Checkpoint
	Diff       *Diff
	Data       *Data
	Partial    *Partial
	Complete   *Target
	Expires    *int64
}

type Entry struct {
	Op             string                     `json:"action"`
	Table          string                     `json:"collection"`
	ID             string                     `json:"row_id"`
	Data           map[string]json.RawMessage `json:"values,omitempty"`
	MergeRelations []string                   `json:"merge_relations,omitempty"`
	Preconditions  map[string]json.RawMessage `json:"preconditions,omitempty"`
	Old            json.RawMessage            `json:"previous,omitempty"`
	Metadata       *string                    `json:"metadata,omitempty"`
}

// MarshalJSON preserves an empty object for CRUD operations that carry data.
func (e Entry) MarshalJSON() ([]byte, error) {
	type entry Entry
	var data *map[string]json.RawMessage
	if e.Data != nil {
		data = &e.Data
	}
	return json.Marshal(struct {
		entry
		Data *map[string]json.RawMessage `json:"values,omitempty"`
	}{entry(e), data})
}

type Upload struct {
	ClientID string  `json:"client_id"`
	TxID     int64   `json:"transaction,string"`
	Entries  []Entry `json:"mutations"`
}

const MaxUploadBytes = 2 << 20

var ErrUploadTooLarge = errors.New("单个同步事务超过 2 MiB，请拆分为更小的事务")

func (u Upload) ValidateSize() error {
	raw, err := json.Marshal(u)
	if err == nil && len(raw) > MaxUploadBytes {
		return ErrUploadTooLarge
	}
	return err
}

type CheckpointRequest struct {
	ClientID string `json:"client_id"`
	ID       int64  `json:"request_number,string"`
}

type CheckpointResponse struct {
	Data CheckpointAcceptance `json:"data"`
}

type CheckpointAcceptance struct {
	ID int64 `json:"request_number,string"`
}

func PutChecksum(table, id, data string) uint32 {
	return checksum("PUT", table, id, data)
}

func DeleteChecksum(sourceKey string) uint32 {
	return checksum("REMOVE", sourceKey)
}

func checksum(values ...string) uint32 {
	hash := crc32.NewIEEE()
	for _, value := range values {
		_, _ = io.WriteString(hash, strconv.Itoa(len(value)))
		_, _ = io.WriteString(hash, ":")
		_, _ = io.WriteString(hash, value)
	}
	return hash.Sum32()
}
