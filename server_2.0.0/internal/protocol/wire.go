// Package protocol implements the bounded protobuf wire format used by the APK.
package protocol

import (
	"encoding/binary"
	"errors"
	"fmt"
)

const MaxFields = 16384

var ErrMalformed = errors.New("malformed protobuf message")

type Field struct {
	Number uint32
	Type   byte
	Value  uint64
	Data   []byte
}

// Message retains unknown fields and repeated field order without reflection.
// Byte fields reference the input buffer, which must remain alive during use.
type Message []Field

func Decode(data []byte) (Message, error) {
	var out Message
	if len(data) > 0 {
		out = make(Message, 0, 4)
	}
	return decode(data, out)
}

// DecodeInto reuses scratch for the decoded fields, overwriting its prior
// contents. Byte fields still reference data. The result must be consumed before
// either data or scratch is reused; a larger message may allocate a new slice.
func DecodeInto(data []byte, scratch Message) (Message, error) {
	return decode(data, scratch[:0])
}

func decode(data []byte, out Message) (Message, error) {
	for len(data) > 0 {
		if len(out) >= MaxFields {
			return nil, fmt.Errorf("%w: too many fields", ErrMalformed)
		}
		tag, n := binary.Uvarint(data)
		if n <= 0 || tag>>3 == 0 || tag>>3 > (1<<29)-1 {
			return nil, ErrMalformed
		}
		data = data[n:]
		f := Field{Number: uint32(tag >> 3), Type: byte(tag & 7)}
		switch f.Type {
		case 0:
			v, size := binary.Uvarint(data)
			if size <= 0 {
				return nil, ErrMalformed
			}
			f.Value, data = v, data[size:]
		case 1:
			if len(data) < 8 {
				return nil, ErrMalformed
			}
			f.Value, data = binary.LittleEndian.Uint64(data), data[8:]
		case 2:
			size, n := binary.Uvarint(data)
			if n <= 0 || size > uint64(len(data)-n) {
				return nil, ErrMalformed
			}
			data = data[n:]
			f.Data, data = data[:int(size)], data[int(size):]
		case 5:
			if len(data) < 4 {
				return nil, ErrMalformed
			}
			f.Value, data = uint64(binary.LittleEndian.Uint32(data)), data[4:]
		default:
			return nil, ErrMalformed
		}
		out = append(out, f)
	}
	return out, nil
}

func (m Message) Marshal() []byte {
	out := make([]byte, 0, len(m)*8)
	for _, f := range m {
		out = binary.AppendUvarint(out, uint64(f.Number)<<3|uint64(f.Type))
		switch f.Type {
		case 0:
			out = binary.AppendUvarint(out, f.Value)
		case 1:
			out = binary.LittleEndian.AppendUint64(out, f.Value)
		case 2:
			out = binary.AppendUvarint(out, uint64(len(f.Data)))
			out = append(out, f.Data...)
		case 5:
			out = binary.LittleEndian.AppendUint32(out, uint32(f.Value))
		}
	}
	return out
}

func (m *Message) AddUint(number uint32, value uint64) {
	*m = append(*m, Field{Number: number, Value: value})
}
func (m *Message) AddBytes(number uint32, data []byte) {
	*m = append(*m, Field{Number: number, Type: 2, Data: data})
}
func (m *Message) AddString(number uint32, value string)   { m.AddBytes(number, []byte(value)) }
func (m *Message) AddMessage(number uint32, value Message) { m.AddBytes(number, value.Marshal()) }
func (m Message) Uint(number uint32) uint64 {
	for i := len(m) - 1; i >= 0; i-- {
		if m[i].Number == number {
			return m[i].Value
		}
	}
	return 0
}
func (m Message) Bytes(number uint32) []byte {
	for i := len(m) - 1; i >= 0; i-- {
		if m[i].Number == number && m[i].Type == 2 {
			return m[i].Data
		}
	}
	return nil
}
func (m Message) String(number uint32) string { return string(m.Bytes(number)) }
func (m Message) Has(number uint32) bool {
	for _, f := range m {
		if f.Number == number {
			return true
		}
	}
	return false
}
