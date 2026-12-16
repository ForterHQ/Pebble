package syncproto

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const BSONContentType = "application/vnd.pebble.bson-stream"
const MaxLineSize = 32 << 20

// WriteBSON writes one self-framed document with the same protocol fields as
// raw NDJSON. The BSON stream is a sequence of these documents.
func WriteBSON(w io.Writer, line Line) error {
	jsonData, err := json.Marshal(line)
	if err != nil {
		return err
	}
	var document bson.D
	if err := bson.UnmarshalExtJSON(jsonData, false, &document); err != nil {
		return err
	}
	data, err := bson.Marshal(document)
	if err != nil {
		return err
	}
	n, err := w.Write(data)
	if err != nil {
		return err
	}
	if n != len(data) {
		return io.ErrShortWrite
	}
	return nil
}

func ReadBSON(r io.Reader) (Line, error) {
	var prefix [4]byte
	if _, err := io.ReadFull(r, prefix[:]); err != nil {
		return Line{}, err
	}
	length := binary.LittleEndian.Uint32(prefix[:])
	if length < 5 || length > MaxLineSize {
		return Line{}, errors.New("invalid sync BSON document length")
	}
	data := make([]byte, int(length))
	copy(data, prefix[:])
	if _, err := io.ReadFull(r, data[len(prefix):]); err != nil {
		return Line{}, err
	}
	var document bson.D
	if err := bson.Unmarshal(data, &document); err != nil {
		return Line{}, err
	}
	jsonData, err := bson.MarshalExtJSON(document, false, false)
	if err != nil {
		return Line{}, err
	}
	return DecodeLine(jsonData)
}
