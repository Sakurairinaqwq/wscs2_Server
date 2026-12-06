package protocol

import (
	"bytes"
	"reflect"
	"testing"
)

func TestWireUnknownAndRepeated(t *testing.T) {
	m := Message{{Number: 1, Value: 150}, {Number: 1, Value: 20}, {Number: 2, Type: 2, Data: []byte("测试")}, {Number: 100, Type: 5, Value: 123}, {Number: 500, Type: 1, Value: 1 << 60}}
	encoded := m.Marshal()
	got, err := Decode(encoded)
	if err != nil || got.Uint(1) != 20 || got.String(2) != "测试" || !bytes.Equal(encoded, got.Marshal()) {
		t.Fatalf("roundtrip: %v %v", got, err)
	}
}

func TestWireRejectsMalformed(t *testing.T) {
	for _, data := range [][]byte{{0}, {8, 128}, {18, 255, 255, 255, 255, 127}, {11}, {13, 1}, {9, 1}} {
		if _, err := Decode(data); err == nil {
			t.Fatalf("accepted malformed %x", data)
		}
	}
}

func TestDecodeIntoReusesFieldsAndMatchesAllocatingDecoder(t *testing.T) {
	var scratch [8]Field
	for _, message := range []Message{
		nil,
		{{Number: 1, Value: 150}, {Number: 1, Value: 20}, {Number: 2, Type: 2, Data: []byte("测试")}, {Number: 100, Type: 5, Value: 123}, {Number: 500, Type: 1, Value: 1 << 60}},
		{{Number: 7, Type: 2, Data: []byte("shorter replacement")}},
	} {
		encoded := message.Marshal()
		want, err := Decode(encoded)
		if err != nil {
			t.Fatal(err)
		}
		got, err := DecodeInto(encoded, scratch[:])
		if err != nil || len(got) != len(want) || len(got) > 0 && !reflect.DeepEqual(got, want) {
			t.Fatalf("scratch decoding differs: got=%v want=%v err=%v", got, want, err)
		}
		if len(got) != 0 && &got[0] != &scratch[0] {
			t.Fatal("small message did not reuse scratch")
		}
	}
	var large Message
	for range 100 {
		large.AddUint(1, 3)
	}
	got, err := DecodeInto(large.Marshal(), scratch[:])
	if err != nil || len(got) != 100 {
		t.Fatal("large message could not grow beyond scratch")
	}
	for _, invalid := range [][]byte{{0}, {8, 128}, {18, 10, 1}, {13, 1}} {
		if got, err := DecodeInto(invalid, scratch[:]); err == nil || got != nil {
			t.Fatal("malformed message returned successful or partial scratch result")
		}
	}
	for range MaxFields {
		large.AddUint(1, 3)
	}
	if _, err := DecodeInto(large.Marshal(), scratch[:]); err == nil {
		t.Fatal("scratch decoding bypassed field limit")
	}
}

func FuzzDecode(f *testing.F) {
	f.Add([]byte{8, 1, 18, 2, 111, 107})
	f.Fuzz(func(t *testing.T, b []byte) {
		m, err := Decode(b)
		var scratch [8]Field
		reused, reuseErr := DecodeInto(b, scratch[:])
		if (err == nil) != (reuseErr == nil) || err == nil && !bytes.Equal(m.Marshal(), reused.Marshal()) {
			t.Fatal("scratch decoder differs from allocating decoder")
		}
		if err == nil {
			if _, err = Decode(m.Marshal()); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func BenchmarkDecode(b *testing.B) {
	m := Message{{Number: 1, Value: 2000}, {Number: 2, Type: 2, Data: []byte("local-player")}, {Number: 3, Value: 123456}, {Number: 4, Type: 2, Data: make([]byte, 256)}}.Marshal()
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Decode(m); err != nil {
			b.Fatal(err)
		}
	}
}
