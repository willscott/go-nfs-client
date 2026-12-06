package xdr

import (
	"bytes"
	"errors"
	"testing"

	xdr2 "github.com/rasky/go-xdr/xdr2"
)

func wantOverflow(t *testing.T, err error) {
	t.Helper()
	var decodeErr *xdr2.UnmarshalError
	if !errors.As(err, &decodeErr) || decodeErr.ErrorCode != xdr2.ErrOverflow {
		t.Fatalf("got %v, want a length overflow error", err)
	}
}

func TestDecodeBoundedByRemaining(t *testing.T) {
	// Opaque data claiming 0xffffffff bytes in a 4-byte message must fail
	// rather than allocate (or, on 32-bit, panic in makeslice).
	_, err := ReadOpaque(bytes.NewReader([]byte{0xff, 0xff, 0xff, 0xff}))
	wantOverflow(t, err)

	// The same bound applies to reflective decoding.
	var name struct{ Name string }
	wantOverflow(t, Read(bytes.NewReader([]byte{0, 0, 0, 9, 'a', 'b', 'c', 'd'}), &name))

	// And to lists of uint32, which need four bytes per entry.
	if _, err := ReadUint32List(bytes.NewReader([]byte{0, 0, 0, 2, 0, 0, 0, 1})); err == nil {
		t.Fatal("ReadUint32List accepted a count the message cannot hold")
	}
}

func TestDecodeUnknownLengthReaderUsesMaxItemSize(t *testing.T) {
	// A reader that does not report its length is bounded by MaxItemSize.
	r := maxReadSizeReader{n: 4, r: bytes.NewReader([]byte{0x7f, 0xff, 0xff, 0xff})}
	_, err := ReadOpaque(r)
	wantOverflow(t, err)
}

func TestReadOpaqueConsumesPadding(t *testing.T) {
	r := bytes.NewReader([]byte{0, 0, 0, 5, 'h', 'e', 'l', 'l', 'o', 0, 0, 0, 0, 0, 0, 7})
	got, err := ReadOpaque(r)
	if err != nil || string(got) != "hello" {
		t.Fatalf("got %q, %v", got, err)
	}
	if next, err := ReadUint32(r); err != nil || next != 7 {
		t.Fatalf("padding not consumed: got %d, %v", next, err)
	}
}

func TestReadUint32List(t *testing.T) {
	got, err := ReadUint32List(bytes.NewReader([]byte{0, 0, 0, 2, 0, 0, 0, 1, 0, 0, 0, 2}))
	if err != nil || len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("got %v, %v", got, err)
	}
}
