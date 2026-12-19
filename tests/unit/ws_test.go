package unit

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/kinotab/kinotab/core/cdp"
)

func TestWSClientRoundTrip(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		br := bufio.NewReader(conn)
		var secKey string
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				break
			}
			if strings.HasPrefix(strings.ToLower(line), "sec-websocket-key:") {
				secKey = strings.TrimSpace(strings.SplitN(line, ":", 2)[1])
			}
		}
		h := sha1.New()
		_, _ = h.Write([]byte(secKey + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
		accept := base64.StdEncoding.EncodeToString(h.Sum(nil))
		_, _ = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + accept + "\r\n\r\n"))

		for {
			var hdr [2]byte
			if _, err := io.ReadFull(br, hdr[:]); err != nil {
				return
			}
			op := hdr[0] & 0x0f
			if op == 0x8 {
				return
			}
			n := uint64(hdr[1] & 0x7f)
			switch n {
			case 126:
				var ext [2]byte
				_, _ = io.ReadFull(br, ext[:])
				n = uint64(binary.BigEndian.Uint16(ext[:]))
			case 127:
				var ext [8]byte
				_, _ = io.ReadFull(br, ext[:])
				n = binary.BigEndian.Uint64(ext[:])
			}
			var mask [4]byte
			_, _ = io.ReadFull(br, mask[:])
			payload := make([]byte, n)
			_, _ = io.ReadFull(br, payload)
			for i := range payload {
				payload[i] ^= mask[i&3]
			}
			// Echo unmasked frame back to client.
			out := []byte{0x80 | op}
			switch {
			case n < 126:
				out = append(out, byte(n))
			case n <= 65535:
				out = append(out, 126, byte(n>>8), byte(n))
			default:
				var ext [8]byte
				binary.BigEndian.PutUint64(ext[:], n)
				out = append(out, 127)
				out = append(out, ext[:]...)
			}
			out = append(out, payload...)
			_, _ = conn.Write(out)
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ws, err := cdp.DialWS(ctx, "ws://"+ln.Addr().String()+"/devtools/page/test")
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer ws.Close()

	for _, msg := range []string{"hello", strings.Repeat("a", 250), strings.Repeat("b", 70000)} {
		if err := ws.WriteText([]byte(msg)); err != nil {
			t.Fatalf("WriteText(len=%d): %v", len(msg), err)
		}
		got, err := ws.ReadText()
		if err != nil {
			t.Fatalf("ReadText(len=%d): %v", len(msg), err)
		}
		if string(got) != msg {
			t.Fatalf("echo mismatch for len=%d (got %d)", len(msg), len(got))
		}
	}
}
