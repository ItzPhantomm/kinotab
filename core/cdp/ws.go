package cdp

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"
)

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// WSConn is a minimal pure-Go RFC 6455 client WebSocket connection.
// Zero third-party dependencies keep KinoTab tiny and portable across Termux/ARM64.
type WSConn struct {
	conn   net.Conn
	br     *bufio.Reader
	wmu    sync.Mutex
	closed bool
}

// DialWS opens a WebSocket connection to ws:// or wss:// URL.
func DialWS(ctx context.Context, rawURL string) (*WSConn, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("parse ws url: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "ws" && scheme != "wss" {
		return nil, fmt.Errorf("unsupported websocket scheme %q", scheme)
	}
	host := u.Host
	if !strings.Contains(host, ":") {
		if scheme == "wss" {
			host += ":443"
		} else {
			host += ":80"
		}
	}
	dialer := &net.Dialer{Timeout: 8 * time.Second}
	var conn net.Conn
	if scheme == "wss" {
		td := &tls.Dialer{NetDialer: dialer}
		conn, err = td.DialContext(ctx, "tcp", host)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", host)
	}
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", host, err)
	}

	var keyBytes [16]byte
	if _, err := rand.Read(keyBytes[:]); err != nil {
		_ = conn.Close()
		return nil, err
	}
	secKey := base64.StdEncoding.EncodeToString(keyBytes[:])

	path := u.RequestURI()
	if path == "" {
		path = "/"
	}
	// Note: intentionally omit Origin header so Chrome DevTools accepts loopback connections.
	req := fmt.Sprintf(
		"GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n",
		path, u.Host, secKey,
	)
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	if _, err := conn.Write([]byte(req)); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("ws handshake write: %w", err)
	}

	br := bufio.NewReaderSize(conn, 64*1024)
	statusLine, err := br.ReadString('\n')
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("ws handshake read: %w", err)
	}
	if !strings.Contains(statusLine, " 101 ") {
		_ = conn.Close()
		return nil, fmt.Errorf("ws handshake rejected: %s", strings.TrimSpace(statusLine))
	}

	var accept string
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("ws header read: %w", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if colon := strings.IndexByte(line, ':'); colon > 0 {
			k := strings.ToLower(strings.TrimSpace(line[:colon]))
			v := strings.TrimSpace(line[colon+1:])
			if k == "sec-websocket-accept" {
				accept = v
			}
		}
	}
	expected := computeAccept(secKey)
	if accept != expected {
		_ = conn.Close()
		return nil, fmt.Errorf("ws invalid Sec-WebSocket-Accept")
	}
	_ = conn.SetDeadline(time.Time{})
	return &WSConn{conn: conn, br: br}, nil
}

// ReadText reads the next complete text message (reassembling fragmented frames).
func (w *WSConn) ReadText() ([]byte, error) {
	var msg []byte
	inFrag := false
	for {
		fin, opcode, payload, err := w.readFrame()
		if err != nil {
			return nil, err
		}
		switch opcode {
		case 0x8: // close
			_ = w.writeControl(0x8, nil)
			return nil, io.EOF
		case 0x9: // ping
			_ = w.writeControl(0xA, payload)
			continue
		case 0xA: // pong
			continue
		case 0x0: // continuation
			if !inFrag {
				continue
			}
			msg = append(msg, payload...)
			if fin {
				return msg, nil
			}
		case 0x1, 0x2: // text or binary
			if fin && !inFrag {
				return payload, nil
			}
			msg = append(msg[:0], payload...)
			inFrag = true
			if fin {
				return msg, nil
			}
		default:
			continue
		}
	}
}

// WriteText sends a masked RFC 6455 text frame.
func (w *WSConn) WriteText(payload []byte) error {
	return w.writeFrame(0x1, payload)
}

// Close sends a close frame and shuts down the underlying socket.
func (w *WSConn) Close() error {
	w.wmu.Lock()
	if w.closed {
		w.wmu.Unlock()
		return nil
	}
	w.closed = true
	_ = w.writeFrameLocked(0x8, []byte{0x03, 0xe8})
	err := w.conn.Close()
	w.wmu.Unlock()
	return err
}

func (w *WSConn) readFrame() (fin bool, opcode byte, payload []byte, err error) {
	var hdr [2]byte
	if _, err = io.ReadFull(w.br, hdr[:]); err != nil {
		return false, 0, nil, err
	}
	fin = hdr[0]&0x80 != 0
	opcode = hdr[0] & 0x0f
	masked := hdr[1]&0x80 != 0
	length := uint64(hdr[1] & 0x7f)

	switch length {
	case 126:
		var ext [2]byte
		if _, err = io.ReadFull(w.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err = io.ReadFull(w.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	// Guard against runaway frames (allow up to 64 MB for high-res screenshots).
	if length > 64*1024*1024 {
		return false, 0, nil, errors.New("ws frame exceeds 64MB limit")
	}

	var maskKey [4]byte
	if masked {
		if _, err = io.ReadFull(w.br, maskKey[:]); err != nil {
			return false, 0, nil, err
		}
	}
	payload = make([]byte, length)
	if length > 0 {
		if _, err = io.ReadFull(w.br, payload); err != nil {
			return false, 0, nil, err
		}
	}
	if masked {
		for i := range payload {
			payload[i] ^= maskKey[i&3]
		}
	}
	return fin, opcode, payload, nil
}

func (w *WSConn) writeControl(opcode byte, payload []byte) error {
	if len(payload) > 125 {
		payload = payload[:125]
	}
	return w.writeFrame(opcode, payload)
}

func (w *WSConn) writeFrame(opcode byte, payload []byte) error {
	w.wmu.Lock()
	defer w.wmu.Unlock()
	if w.closed {
		return net.ErrClosed
	}
	return w.writeFrameLocked(opcode, payload)
}

func (w *WSConn) writeFrameLocked(opcode byte, payload []byte) error {
	n := len(payload)
	header := make([]byte, 0, 14)
	header = append(header, 0x80|opcode)
	switch {
	case n < 126:
		header = append(header, 0x80|byte(n))
	case n <= 65535:
		header = append(header, 0x80|126, byte(n>>8), byte(n))
	default:
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		header = append(header, 0x80|127)
		header = append(header, ext[:]...)
	}
	var mask [4]byte
	if _, err := rand.Read(mask[:]); err != nil {
		return err
	}
	header = append(header, mask[:]...)

	frame := make([]byte, len(header)+n)
	copy(frame, header)
	for i := 0; i < n; i++ {
		frame[len(header)+i] = payload[i] ^ mask[i&3]
	}
	_, err := w.conn.Write(frame)
	return err
}

func computeAccept(secKey string) string {
	h := sha1.New()
	_, _ = h.Write([]byte(secKey + wsGUID))
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}
