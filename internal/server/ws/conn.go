// Package ws is the dashboard WebSocket of docs/04-api/api-overview.md. This
// file is the server side of RFC 6455, limited to what the dashboard needs:
// text messages, ping, pong and close, without extensions.
package ws

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// maxFrame bounds a message from a browser, which is only a subscription.
	maxFrame     = 4 << 10
	writeTimeout = 10 * time.Second
	// readTimeout ends a connection that stopped answering pings.
	readTimeout = 90 * time.Second

	opContinuation = 0x0
	opText         = 0x1
	opClose        = 0x8
	opPing         = 0x9
	opPong         = 0xA

	closeNormal   = 1000
	closeProtocol = 1002
	closePolicy   = 1008
)

var errProtocol = errors.New("ws: protocol violation")

type conn struct {
	nc net.Conn
	r  *bufio.Reader
	mu sync.Mutex // serializes writes
}

// upgrade answers the opening handshake and takes over the connection.
func upgrade(w http.ResponseWriter, r *http.Request) (*conn, error) {
	key := r.Header.Get("Sec-WebSocket-Key")
	if r.Method != http.MethodGet || !hasToken(r.Header, "Connection", "upgrade") ||
		!hasToken(r.Header, "Upgrade", "websocket") || r.Header.Get("Sec-WebSocket-Version") != "13" || key == "" {
		w.Header().Set("Sec-WebSocket-Version", "13")
		http.Error(w, "A WebSocket upgrade is required.", http.StatusUpgradeRequired)
		return nil, errProtocol
	}
	nc, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		http.Error(w, "Upgrade not supported.", http.StatusInternalServerError)
		return nil, err
	}
	// The deadlines of the HTTP server must not end a long lived socket.
	_ = nc.SetDeadline(time.Time{})
	_ = nc.SetWriteDeadline(time.Now().Add(writeTimeout))
	_, err = nc.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + acceptKey(key) + "\r\n\r\n"))
	if err != nil {
		_ = nc.Close()
		return nil, err
	}
	return &conn{nc: nc, r: buf.Reader}, nil
}

func acceptKey(key string) string {
	sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	return base64.StdEncoding.EncodeToString(sum[:])
}

func hasToken(h http.Header, name, token string) bool {
	for _, value := range h.Values(name) {
		for part := range strings.SplitSeq(value, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

// read returns the next text message, answering control frames on the way.
func (c *conn) read() ([]byte, error) {
	var message []byte
	started := false
	for {
		_ = c.nc.SetReadDeadline(time.Now().Add(readTimeout))
		var head [2]byte
		if _, err := io.ReadFull(c.r, head[:]); err != nil {
			return nil, err
		}
		fin, op := head[0]&0x80 != 0, head[0]&0x0F
		length := uint64(head[1] & 0x7F)
		// Clients must mask, and no extension may set the reserved bits.
		if head[0]&0x70 != 0 || head[1]&0x80 == 0 {
			return nil, errProtocol
		}
		switch length {
		case 126:
			var b [2]byte
			if _, err := io.ReadFull(c.r, b[:]); err != nil {
				return nil, err
			}
			length = uint64(binary.BigEndian.Uint16(b[:]))
		case 127:
			var b [8]byte
			if _, err := io.ReadFull(c.r, b[:]); err != nil {
				return nil, err
			}
			length = binary.BigEndian.Uint64(b[:])
		}
		if length > maxFrame || uint64(len(message))+length > maxFrame || (op >= opClose && (length > 125 || !fin)) {
			return nil, errProtocol
		}
		var mask [4]byte
		if _, err := io.ReadFull(c.r, mask[:]); err != nil {
			return nil, err
		}
		payload := make([]byte, length)
		if _, err := io.ReadFull(c.r, payload); err != nil {
			return nil, err
		}
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
		switch {
		case op == opClose:
			return nil, io.EOF
		case op == opPing:
			if err := c.write(opPong, payload); err != nil {
				return nil, err
			}
			continue
		case op == opPong:
			continue
		case op == opText && !started, op == opContinuation && started:
			started = true
			message = append(message, payload...)
		default:
			return nil, errProtocol
		}
		if fin {
			return message, nil
		}
	}
}

func (c *conn) write(op byte, payload []byte) error {
	frame := []byte{0x80 | op}
	switch n := len(payload); {
	case n < 126:
		frame = append(frame, byte(n))
	case n <= 0xFFFF:
		frame = binary.BigEndian.AppendUint16(append(frame, 126), uint16(n))
	default:
		frame = binary.BigEndian.AppendUint64(append(frame, 127), uint64(n))
	}
	frame = append(frame, payload...)
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.nc.SetWriteDeadline(time.Now().Add(writeTimeout))
	_, err := c.nc.Write(frame)
	return err
}

// close says why and closes. It is safe to call more than once.
func (c *conn) close(code uint16) {
	_ = c.write(opClose, binary.BigEndian.AppendUint16(nil, code))
	_ = c.nc.Close()
}
