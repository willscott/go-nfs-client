// Copyright © 2017 VMware, Inc. All Rights Reserved.
// SPDX-License-Identifier: BSD-2-Clause
package rpc

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/willscott/go-nfs-client/nfs/util"
	"github.com/willscott/go-nfs-client/nfs/xdr"
)

const (
	MsgAccepted = iota
	MsgDenied
)

const (
	Success = iota
	ProgUnavail
	ProgMismatch
	ProcUnavail
	GarbageArgs
	SystemErr
)

const (
	RpcMismatch = iota
)

var xid uint32

func init() {
	// seed the XID (which is set by the client)
	xid = rand.New(rand.NewSource(time.Now().UnixNano())).Uint32()
}

var DefaultReadTimeout = time.Second * 5

type Client struct {
	*tcpTransport
	sync.Mutex
	network    string
	addr       string
	privileged bool

	closed  bool
	replies map[uint32]chan io.ReadSeeker
}

func isAddrInUse(err error) bool {
	if er, ok := (err.(*net.OpError)); ok {
		if syser, ok := er.Err.(*os.SyscallError); ok {
			return syser.Err == syscall.EADDRINUSE
		}
	}
	return false
}

func DialTCP(network string, addr string, privileged bool) (*Client, error) {
	c := &Client{
		network:    network,
		addr:       addr,
		privileged: privileged,
		replies:    make(map[uint32]chan io.ReadSeeker),
	}
	if t, err := c.connect(); err != nil {
		return nil, err
	} else {
		c.tcpTransport = t
	}
	go c.receive()
	return c, nil
}

func (c *Client) pickLdr() *net.TCPAddr {
	if c.privileged {
		r1 := rand.New(rand.NewSource(time.Now().UnixNano()))
		p := r1.Intn(1023) + 1
		return &net.TCPAddr{Port: p}
	}

	// let the kernel choose a free ephemeral port.
	return nil
}

type message struct {
	Xid     uint32
	Msgtype uint32
	Body    interface{}
}

func (c *Client) receive() {
	for {
		c.Lock()
		if c.closed {
			c.Unlock()
			break
		}
		t := c.tcpTransport
		c.Unlock()
		if t == nil {
			var err error
			t, err = c.connect()
			if err != nil {
				time.Sleep(time.Millisecond * 100)
				continue
			}
			c.Lock()
			c.tcpTransport = t
			c.Unlock()
		}
		res, err := t.recv()
		if err != nil {
			util.Debugf("nfs rpc: recv got error: %s", err)
			c.disconnect()
			continue
		}
		xid, err := xdr.ReadUint32(res)
		if err != nil {
			c.disconnect()
			continue
		}

		c.Lock()
		r, ok := c.replies[xid]
		c.Unlock()
		if ok {
			// The channel is buffered and gets at most one reply, so this
			// never blocks, even if the caller has already given up.
			select {
			case r <- res:
			default:
			}
		} else {
			util.Errorf("received unexpected response with xid: %x", xid)
		}
	}
}

func (c *Client) connect() (*tcpTransport, error) {
	a, err := net.ResolveTCPAddr(c.network, c.addr)
	if err != nil {
		return nil, err
	}
	conn, err := net.DialTCP(a.Network(), c.pickLdr(), a)
	for err != nil && isAddrInUse(err) && c.privileged {
		// bind error, pick a new port
		conn, err = net.DialTCP(a.Network(), c.pickLdr(), a)
	}
	if err != nil {
		return nil, err
	}
	util.Debugf("connected with local %s -> remote %s", conn.LocalAddr(), c.addr)
	return &tcpTransport{
		r:  bufio.NewReader(conn),
		wc: conn,
	}, nil
}

func (c *Client) disconnect() {
	c.Lock()
	defer c.Unlock()
	if c.tcpTransport != nil {
		c.tcpTransport.Close()
		c.tcpTransport = nil
	}
	// Wake every waiting caller with a nil reply so it retries.
	for x, r := range c.replies {
		select {
		case r <- nil:
		default:
		}
		delete(c.replies, x)
	}
}

func (c *Client) Close() {
	c.Lock()
	c.closed = true
	c.Unlock()
	c.disconnect()
}

func (c *Client) Call(call interface{}) (io.ReadSeeker, error) {
	msg := &message{
		Xid:  atomic.AddUint32(&xid, 1),
		Body: call,
	}
	w := new(bytes.Buffer)
	if err := xdr.Write(w, msg); err != nil {
		return nil, err
	}

	retries := 0
	garbage := false
retry:
	retries++
	if retries > 100 {
		return nil, errors.New("disconnected")
	}

	c.Lock()
	if c.tcpTransport == nil {
		c.Unlock()
		time.Sleep(time.Millisecond * 100)
		goto retry
	}
	if _, err := c.Write(w.Bytes()); err != nil {
		c.Unlock()
		c.disconnect()
		goto retry
	}
	reply := make(chan io.ReadSeeker, 1)
	c.replies[msg.Xid] = reply
	c.Unlock()

	var res io.ReadSeeker
	select {
	case res = <-reply:
	case <-time.After(DefaultReadTimeout):
	}

	c.Lock()
	delete(c.replies, msg.Xid)
	c.Unlock()

	if res == nil {
		goto retry
	}

	mtype, err := xdr.ReadUint32(res)
	if err != nil {
		return nil, err
	}
	if mtype != 1 {
		return nil, fmt.Errorf("message as not a reply: %d", mtype)
	}

	status, err := xdr.ReadUint32(res)
	if err != nil {
		return nil, err
	}

	switch status {
	case MsgAccepted:

		// verifier: flavor, then opaque body
		if _, err = xdr.ReadUint32(res); err != nil {
			return nil, err
		}
		if _, err = xdr.ReadOpaque(res); err != nil {
			return nil, err
		}

		acceptStatus, err := xdr.ReadUint32(res)
		if err != nil {
			return nil, err
		}

		switch acceptStatus {
		case Success:
			return res, nil
		case ProgUnavail:
			return nil, fmt.Errorf("rpc: PROG_UNAVAIL - server does not recognize the program number")
		case ProgMismatch:
			return nil, fmt.Errorf("rpc: PROG_MISMATCH - program version does not exist on the server")
		case ProcUnavail:
			return nil, fmt.Errorf("rpc: PROC_UNAVAIL - unrecognized procedure number")
		case GarbageArgs:
			// emulate Linux behaviour for GARBAGE_ARGS
			if !garbage {
				util.Debugf("Retrying on GARBAGE_ARGS per linux semantics")
				garbage = true
				goto retry
			}

			return nil, fmt.Errorf("rpc: GARBAGE_ARGS - rpc arguments cannot be XDR decoded")
		case SystemErr:
			return nil, fmt.Errorf("rpc: SYSTEM_ERR - unknown error on server")
		default:
			return nil, fmt.Errorf("rpc: unknown accepted status error: %d", acceptStatus)
		}

	case MsgDenied:
		rejectStatus, err := xdr.ReadUint32(res)
		if err != nil {
			return nil, err
		}
		if rejectStatus == RpcMismatch {
			return nil, errors.New("rpc: RPC_MISMATCH - server does not support RPC version 2")
		}
		return nil, fmt.Errorf("rpc: call rejected with status %d", rejectStatus)

	default:
		return nil, fmt.Errorf("rpc: reply status was not valid: %d", status)
	}
}
