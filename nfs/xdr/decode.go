// Copyright © 2017 VMware, Inc. All Rights Reserved.
// SPDX-License-Identifier: BSD-2-Clause

package xdr

import (
	"fmt"
	"io"

	xdr "github.com/rasky/go-xdr/xdr2"
)

// MaxItemSize bounds the bytes a single variable-length item (opaque data,
// string or array) may claim when it is decoded from a reader whose remaining
// length is not known. Readers that report it (*bytes.Reader, *bytes.Buffer,
// *io.LimitedReader, ...) are bounded by what they have left instead.
var MaxItemSize uint = 16 << 20

// remaining is the most bytes any single variable-length item read from r can
// hold. Bounding decoded lengths by it keeps a malformed length (say
// 0xffffffff) from making the decoder allocate memory the message cannot fill.
func remaining(r io.Reader) uint {
	var n int64
	switch v := r.(type) {
	case interface{ Len() int }:
		n = int64(v.Len())
	case *io.LimitedReader:
		n = v.N
	default:
		return MaxItemSize
	}
	// The xdr2 decoder treats 0 as unlimited; 1 still refuses any non-empty
	// item, which could not be read anyway.
	if n < 1 {
		return 1
	}
	if uint64(n) > uint64(MaxItemSize) {
		return MaxItemSize
	}
	return uint(n)
}

// Read decodes val from r, refusing any variable-length item longer than the
// rest of r (or MaxItemSize).
func Read(r io.Reader, val interface{}) error {
	_, err := xdr.UnmarshalLimited(r, val, remaining(r))
	return err
}

func ReadUint32(r io.Reader) (uint32, error) {
	var n uint32
	if err := Read(r, &n); err != nil {
		return n, err
	}

	return n, nil
}

// ReadOpaque reads variable-length opaque data, refusing lengths longer than
// the rest of r (or MaxItemSize). It reads the data in full and consumes its
// padding.
func ReadOpaque(r io.Reader) ([]byte, error) {
	buf, _, err := xdr.NewDecoderLimited(r, remaining(r)).DecodeOpaque()
	return buf, err
}

// ReadUint32List reads a variable-length array of uint32, refusing counts
// that the rest of r could not hold.
func ReadUint32List(r io.Reader) ([]uint32, error) {
	limit := remaining(r)
	length, err := ReadUint32(r)
	if err != nil {
		return nil, err
	}
	if uint64(length)*4 > uint64(limit) {
		return nil, fmt.Errorf("xdr: list of %d uint32s exceeds the %d bytes remaining", length, limit)
	}

	buf := make([]uint32, length)
	for i := range buf {
		buf[i], err = ReadUint32(r)
		if err != nil {
			return nil, err
		}
	}

	return buf, nil
}
