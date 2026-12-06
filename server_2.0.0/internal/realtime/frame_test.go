package realtime

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"
)

type fragmentReader struct {
	io.Reader
	chunk int
}

func (r fragmentReader) Read(p []byte) (int, error) {
	if len(p) > r.chunk {
		p = p[:r.chunk]
	}
	return r.Reader.Read(p)
}

type fragmentWriter struct {
	w     io.Writer
	chunk int
}

func (w fragmentWriter) Write(p []byte) (int, error) {
	if len(p) > w.chunk {
		p = p[:w.chunk]
	}
	return w.w.Write(p)
}

func TestFrameHandlesFragmentedAndStickyMessages(t *testing.T) {
	values := [][]byte{[]byte(`{"op":"heartbeat"}`), []byte(`{"op":"测试"}`)}
	var network bytes.Buffer
	for _, value := range values {
		if err := WriteFrame(fragmentWriter{w: &network, chunk: 1}, value, 1024); err != nil {
			t.Fatal(err)
		}
	}
	if got := binary.LittleEndian.Uint32(network.Bytes()[:4]); got != uint32(len(values[0])) {
		t.Fatalf("length = %d, want JSON byte count %d", got, len(values[0]))
	}
	reader := fragmentReader{Reader: &network, chunk: 1}
	for _, want := range values {
		got, err := ReadFrame(reader, 1024)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("frame = %q, error = %v, want %q", got, err, want)
		}
	}
	if _, err := ReadFrame(reader, 1024); !errors.Is(err, io.EOF) {
		t.Fatalf("end of stream error = %v", err)
	}
}

func TestFrameRejectsTruncationAndOversize(t *testing.T) {
	for _, size := range []uint32{0, 1025, 0xffffffff} {
		var prefix [4]byte
		binary.LittleEndian.PutUint32(prefix[:], size)
		if _, err := ReadFrame(bytes.NewReader(prefix[:]), 1024); !errors.Is(err, ErrFrameSize) {
			t.Errorf("size %d error = %v", size, err)
		}
	}
	if _, err := ReadFrame(bytes.NewReader([]byte{1, 0}), 1024); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated header error = %v", err)
	}
	if _, err := ReadFrame(bytes.NewReader([]byte{3, 0, 0, 0, 'a'}), 1024); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated payload error = %v", err)
	}
	if err := WriteFrame(io.Discard, nil, 1024); !errors.Is(err, ErrFrameSize) {
		t.Fatalf("empty output error = %v", err)
	}
	if err := WriteFrame(io.Discard, []byte("too long"), 1); !errors.Is(err, ErrFrameSize) {
		t.Fatalf("oversized output error = %v", err)
	}
}

type stalledWriter struct{}

func (stalledWriter) Write([]byte) (int, error) { return 0, nil }

type failureWriter struct{ err error }

func (w failureWriter) Write([]byte) (int, error) { return 0, w.err }

func TestFramePropagatesWriteFailure(t *testing.T) {
	want := errors.New("disconnected")
	if err := WriteFrame(failureWriter{err: want}, []byte("json"), 1024); !errors.Is(err, want) {
		t.Fatalf("write error = %v", err)
	}
	if err := WriteFrame(stalledWriter{}, []byte("json"), 1024); !errors.Is(err, io.ErrNoProgress) {
		t.Fatalf("stalled writer error = %v", err)
	}
}
