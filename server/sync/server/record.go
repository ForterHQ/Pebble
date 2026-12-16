package syncserver

import (
	"encoding/binary"
	"errors"
	"math"
)

var errRecord = errors.New("invalid Turso CDC row image")

// Turso full CDC stores before and after images as SQLite binary records.
func decodeRecord(record []byte) ([]any, error) {
	headerSize, headerStart := recordVarint(record)
	if headerStart == 0 || headerSize < uint64(headerStart) || headerSize > uint64(len(record)) {
		return nil, errRecord
	}
	header, data := record[headerStart:headerSize], record[headerSize:]
	var values []any
	for len(header) != 0 {
		kind, n := recordVarint(header)
		if n == 0 || kind == 10 || kind == 11 {
			return nil, errRecord
		}
		header = header[n:]
		var size uint64
		switch {
		case kind < 10:
			size = [...]uint64{0, 1, 2, 3, 4, 6, 8, 8, 0, 0}[kind]
		default:
			size = (kind - 12) / 2
		}
		if size > uint64(len(data)) {
			return nil, errRecord
		}
		value := data[:size]
		data = data[size:]
		var decoded any
		switch {
		case kind == 0:
		case kind <= 6:
			var number int64
			if value[0]&0x80 != 0 {
				number = -1
			}
			for _, b := range value {
				number = number<<8 | int64(b)
			}
			decoded = number
		case kind == 7:
			decoded = math.Float64frombits(binary.BigEndian.Uint64(value))
		case kind <= 9:
			decoded = int64(kind - 8)
		case kind%2 == 0:
			decoded = value
		default:
			decoded = string(value)
		}
		values = append(values, decoded)
	}
	if len(data) != 0 {
		return nil, errRecord
	}
	return values, nil
}

func recordVarint(data []byte) (uint64, int) {
	var result uint64
	for i, b := range data {
		if i == 8 {
			return result<<8 | uint64(b), 9
		}
		result = result<<7 | uint64(b&0x7f)
		if b&0x80 == 0 {
			return result, i + 1
		}
	}
	return 0, 0
}
