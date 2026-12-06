package legacy

import (
	"sync"

	"wscs2/internal/protocol"
)

// Each buffer has a fixed maximum retained size. Oversized repeated lists can
// grow while decoding, but their allocations are never returned to the pool.
var validationBuffers = sync.Pool{New: func() any { return new([32]protocol.Field) }}

func (s schema) validateNested(name string, data []byte, depth int) error {
	buffer := validationBuffers.Get().(*[32]protocol.Field)
	msg, err := protocol.DecodeInto(data, buffer[:0])
	if err == nil && name != "" {
		err = s.validate(name, msg, depth)
	}
	// Field.Data aliases request bytes. Clear all references before reuse so
	// idle buffers cannot retain credentials, table bodies, or large packets.
	clear(buffer[:])
	validationBuffers.Put(buffer)
	return err
}
