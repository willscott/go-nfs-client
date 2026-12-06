// Copyright © 2017 VMware, Inc. All Rights Reserved.
// SPDX-License-Identifier: BSD-2-Clause
package rpc

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"time"
)

type tcpTransport struct {
	r       io.Reader
	wc      net.Conn
	timeout time.Duration
}

// MaxRecordSize bounds the bytes of one RPC reply record, summed over its
// fragments. A reply that claims more is refused and the connection is reset.
// It leaves room for a full READ of MaxReadSize bytes plus its headers.
var MaxRecordSize = MaxReadSize + 64<<10

// MaxReadSize is the most data a client asks for in one READ, whatever the
// server advertises, so that its reply fits in MaxRecordSize.
const MaxReadSize = 16 << 20

var errRecordTooLarge = errors.New("rpc: reply record exceeds MaxRecordSize")

// Get the response from the conn, buffer the contents, and return a reader to
// it.
//
// The record may arrive in several fragments (RFC 5531 section 11). The buffer
// grows as data is received: the length a record marker claims is never
// allocated up front, so a server that declares a large fragment and then
// stalls costs only what it sent.
func (t *tcpTransport) recv() (io.ReadSeeker, error) {
	var buf bytes.Buffer
	for {
		var hdr uint32
		if err := binary.Read(t.r, binary.BigEndian, &hdr); err != nil {
			return nil, err
		}

		size := int64(hdr & 0x7fffffff)
		if int64(buf.Len())+size > int64(MaxRecordSize) {
			return nil, errRecordTooLarge
		}
		n, err := buf.ReadFrom(io.LimitReader(t.r, size))
		if err != nil {
			return nil, err
		}
		if n != size {
			return nil, io.ErrUnexpectedEOF
		}
		if hdr&0x80000000 != 0 {
			return bytes.NewReader(buf.Bytes()), nil
		}
	}
}

func (t *tcpTransport) Write(buf []byte) (int, error) {
	var hdr uint32 = uint32(len(buf)) | 0x80000000
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, hdr)
	if t.timeout != 0 {
		deadline := time.Now().Add(t.timeout)
		t.wc.SetWriteDeadline(deadline)
	}
	n, err := t.wc.Write(append(b, buf...))

	return n, err
}

func (t *tcpTransport) Close() error {
	return t.wc.Close()
}

func (t *tcpTransport) SetTimeout(d time.Duration) {
	t.timeout = d
	if d == 0 {
		var zeroTime time.Time
		t.wc.SetDeadline(zeroTime)
	}
}
