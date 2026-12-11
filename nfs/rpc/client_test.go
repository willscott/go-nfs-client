// SPDX-License-Identifier: BSD-2-Clause
package rpc

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"testing"
	"time"
)

func TestDialTCPRejectsOtherNetworks(t *testing.T) {
	c, err := DialTCP("udp", "127.0.0.1:1", false)
	if c != nil {
		c.Close()
		t.Fatal("DialTCP accepted UDP")
	}
	if !errors.Is(err, net.UnknownNetworkError("udp")) {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestCanceledDial(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c, err := DialTCPContext(ctx, "tcp", "127.0.0.1:1", false)
	if c != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("got (%v, %v), want a canceled dial", c, err)
	}
}

func TestReconnectRetriesPendingCall(t *testing.T) {
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := ln.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	c, err := DialTCP("", ln.Addr().String(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	result := startCall(c)
	first, id := readRequest(t, ln)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second, retryID := readRequest(t, ln)
	defer second.Close()
	if id != retryID {
		t.Fatalf("changed xid: %d != %d", id, retryID)
	}
	// Accepted RPC reply with null verifier and no payload.
	reply := make([]byte, 24)
	binary.BigEndian.PutUint32(reply, id)
	binary.BigEndian.PutUint32(reply[4:], 1)
	if _, err := (&tcpTransport{wc: second}).Write(reply); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("retried call did not complete")
	}
}

func readRequest(t *testing.T, ln net.Listener) (net.Conn, uint32) {
	t.Helper()
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	body, err := (&tcpTransport{r: conn}).recv()
	if err != nil {
		t.Fatal(err)
	}
	var id uint32
	if err := binary.Read(body, binary.BigEndian, &id); err != nil {
		t.Fatal(err)
	}
	return conn, id
}

func TestCloseInterruptsCall(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	c, err := DialTCP("tcp", ln.Addr().String(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	peer, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	if err := peer.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	result := startCall(c)
	if _, err := (&tcpTransport{r: peer}).recv(); err != nil {
		t.Fatal(err)
	}
	c.Close()
	expectClosed(t, result)
	expectClosed(t, startCall(c))
}

func startCall(c *Client) <-chan error {
	result := make(chan error, 1)
	go func() {
		_, err := c.Call(&Header{Rpcvers: 2})
		result <- err
	}()
	return result
}

func expectClosed(t *testing.T, result <-chan error) {
	t.Helper()
	select {
	case err := <-result:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("got %v, want net.ErrClosed", err)
		}
	case <-time.After(time.Second):
		t.Fatal("RPC still pending after Close")
	}
}

func TestCloseInterruptsWrite(t *testing.T) {
	conn, peer := net.Pipe()
	defer peer.Close()
	defer conn.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &Client{
		ctx:          ctx,
		cancel:       cancel,
		tcpTransport: &tcpTransport{wc: conn},
		replies:      make(map[uint32]chan io.ReadSeeker),
	}
	if err := peer.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	result := startCall(c)
	// Reading just one byte leaves the rest of the RPC record blocked.
	if _, err := io.ReadFull(peer, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	go c.Close()
	expectClosed(t, result)
}
