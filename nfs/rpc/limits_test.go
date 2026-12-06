package rpc

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"runtime"
	"strings"
	"testing"
)

func fragment(last bool, data []byte) []byte {
	hdr := uint32(len(data))
	if last {
		hdr |= 0x80000000
	}
	return append(binary.BigEndian.AppendUint32(nil, hdr), data...)
}

func TestRecvAllocatesOnlyWhatArrives(t *testing.T) {
	// A fragment claiming nearly MaxRecordSize whose sender stops after 100
	// bytes must not cost a MaxRecordSize allocation.
	stream := binary.BigEndian.AppendUint32(nil, 0x80000000|uint32(MaxRecordSize-1))
	stream = append(stream, make([]byte, 100)...)
	tr := &tcpTransport{r: bytes.NewReader(stream)}

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := tr.recv()
	runtime.ReadMemStats(&after)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("got %v, want io.ErrUnexpectedEOF", err)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 64<<10 {
		t.Fatalf("allocated %d bytes for a 100-byte partial record", allocated)
	}
}

func TestRecvRefusesOversizedRecord(t *testing.T) {
	stream := binary.BigEndian.AppendUint32(nil, 0xffffffff)
	tr := &tcpTransport{r: bytes.NewReader(stream)}
	if _, err := tr.recv(); !errors.Is(err, errRecordTooLarge) {
		t.Fatalf("got %v, want errRecordTooLarge", err)
	}

	// The limit applies to the record as a whole, not each fragment.
	half := make([]byte, MaxRecordSize/2+1)
	stream = append(fragment(false, half), fragment(true, half)...)
	tr = &tcpTransport{r: bytes.NewReader(stream)}
	if _, err := tr.recv(); !errors.Is(err, errRecordTooLarge) {
		t.Fatalf("got %v, want errRecordTooLarge", err)
	}
}

func TestRecvJoinsFragments(t *testing.T) {
	stream := append(fragment(false, []byte("hel")), fragment(true, []byte("lo"))...)
	stream = append(stream, fragment(true, []byte("next"))...)
	tr := &tcpTransport{r: bytes.NewReader(stream)}
	for _, want := range []string{"hello", "next"} {
		r, err := tr.recv()
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(r)
		if string(got) != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
}

// serveOneReply accepts one connection, reads one call and answers it with
// body (after the XID), then holds the connection open.
func serveOneReply(t *testing.T, body []byte) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		tr := &tcpTransport{r: bufio.NewReader(conn), wc: conn}
		call, err := tr.recv()
		if err != nil {
			return
		}
		xid := make([]byte, 4)
		if _, err := io.ReadFull(call, xid); err != nil {
			return
		}
		if _, err := tr.Write(append(xid, body...)); err != nil {
			return
		}
		io.Copy(io.Discard, conn)
	}()
	return l.Addr().String()
}

func TestCallMalformedRepliesReturnErrors(t *testing.T) {
	u32 := func(vs ...uint32) []byte {
		var b []byte
		for _, v := range vs {
			b = binary.BigEndian.AppendUint32(b, v)
		}
		return b
	}
	for name, tc := range map[string]struct {
		body []byte
		want string
	}{
		// These used to panic.
		"rpc mismatch":       {u32(1, MsgDenied, RpcMismatch, 2, 2), "RPC_MISMATCH"},
		"truncated verifier": {u32(1, MsgAccepted, 0), "EOF"},
		"huge verifier":      {u32(1, MsgAccepted, 0, 0xffffffff), "max slice"},
		// This used to read as Success.
		"missing accept status": {u32(1, MsgAccepted, 0, 0), "EOF"},
	} {
		t.Run(name, func(t *testing.T) {
			c, err := DialTCP("tcp", serveOneReply(t, tc.body), false)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			_, err = c.Call(&Header{Rpcvers: 2})
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tc.want)) {
				t.Fatalf("got %v, want an error mentioning %q", err, tc.want)
			}
		})
	}
}

func TestDisconnectWakesWaitersOnce(t *testing.T) {
	// disconnect used to close reply channels without forgetting them, so a
	// second disconnect before the caller cleaned up panicked.
	c := &Client{replies: make(map[uint32]chan io.ReadSeeker)}
	reply := make(chan io.ReadSeeker, 1)
	c.replies[1] = reply
	c.disconnect()
	c.disconnect()
	if res := <-reply; res != nil {
		t.Fatalf("got %v, want a nil wake-up", res)
	}
	if len(c.replies) != 0 {
		t.Fatalf("%d replies still registered", len(c.replies))
	}
}
