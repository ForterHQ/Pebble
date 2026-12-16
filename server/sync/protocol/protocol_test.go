package syncproto

import (
	"bytes"
	"encoding/json"
	"io"
	"testing"
)

func TestStreamFormatsPreserveOplogData(t *testing.T) {
	const object = `{"value":9223372036854775807}`
	page := Line{Data: &Data{Bucket: "notes", Next: 9007199254740994, Operations: []Operation{
		{ID: 9007199254740993, Kind: "PUT", Table: "notes", Data: object, Checksum: 4294967295},
		{ID: 9007199254740994, Kind: "REMOVE", Table: "notes"},
	}}}
	var b bytes.Buffer
	if err := WriteBSON(&b, page); err != nil {
		t.Fatal(err)
	}
	if err := WriteBSON(&b, Line{Complete: &Target{LastOp: 9007199254740994}}); err != nil {
		t.Fatal(err)
	}
	read, err := ReadBSON(&b)
	if err != nil {
		t.Fatal(err)
	}
	if read.Data == nil || len(read.Data.Operations) != 2 || read.Data.Operations[0] != page.Data.Operations[0] {
		t.Fatalf("BSON operation: %+v", read.Data)
	}
	next, err := ReadBSON(&b)
	if err != nil || next.Complete == nil {
		t.Fatalf("next BSON document: %+v %v", next, err)
	}
	if _, err := ReadBSON(&b); err != io.EOF {
		t.Fatalf("expected EOF, got %v", err)
	}
	raw, err := json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(object)
	if err != nil || !bytes.Contains(raw, append([]byte(`"values":`), encoded...)) {
		t.Fatalf("raw stream page: %s (%v)", raw, err)
	}
	read, err = DecodeLine(raw)
	if err != nil || read.Data == nil || read.Data.Operations[0] != page.Data.Operations[0] {
		t.Fatalf("raw operation: %+v %v", read.Data, err)
	}
}

func TestDecodeLineRejectsInvalidFrames(t *testing.T) {
	for _, encoded := range []string{
		`{}`,
		`{"type":"unknown","body":{}}`,
		`{"type":"snapshot","body":[]}`,
		`{"type":"session","body":{"seconds":null}}`,
		`{"type":"publish","body":{"revision":"-1"}}`,
		`{"type":"publish_priority","body":{"revision":"3","priority":4}}`,
		`{"type":"changes","body":{"partition":"notes","cursor":"2","next_cursor":"1","operations":[{"sequence":"1","change":"CLEAR","checksum":0}]}}`,
		`{"type":"changes","body":{"partition":"notes","cursor":"2","next_cursor":"3","operations":[{"sequence":"3","change":"unexpected","checksum":0}]}}`,
	} {
		if _, err := DecodeLine([]byte(encoded)); err == nil {
			t.Errorf("invalid frame accepted: %s", encoded)
		}
	}
}
