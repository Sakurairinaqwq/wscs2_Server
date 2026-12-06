package realtime

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
)

var ErrFrameSize = errors.New("realtime: invalid frame size")

// ReadFrame consumes exactly one length-prefixed frame, including split reads.
func ReadFrame(r io.Reader, maxBytes uint32) ([]byte, error) {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return nil, err
	}
	size := binary.LittleEndian.Uint32(header[:])
	if size == 0 || size > maxBytes || uint64(size) > uint64(math.MaxInt) {
		return nil, fmt.Errorf("%w: %d bytes", ErrFrameSize, size)
	}
	payload := make([]byte, int(size))
	if _, err := io.ReadFull(r, payload); err != nil {
		return nil, err
	}
	return payload, nil
}

// WriteFrame handles writers that accept fewer bytes than requested.
func WriteFrame(w io.Writer, payload []byte, maxBytes uint32) error {
	if len(payload) == 0 || uint64(len(payload)) > uint64(maxBytes) || uint64(len(payload)) > math.MaxUint32 {
		return fmt.Errorf("%w: %d bytes", ErrFrameSize, len(payload))
	}
	var header [4]byte
	binary.LittleEndian.PutUint32(header[:], uint32(len(payload)))
	if err := writeAll(w, header[:]); err != nil {
		return err
	}
	return writeAll(w, payload)
}

func writeAll(w io.Writer, value []byte) error {
	for len(value) != 0 {
		n, err := w.Write(value)
		if n < 0 || n > len(value) {
			return io.ErrShortWrite
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrNoProgress
		}
		value = value[n:]
	}
	return nil
}
