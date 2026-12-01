package hub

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
	"time"
)

// The slice of RFC 6455 the app needs: small unfragmented text messages.
const (
	maxMessage = 64*1024 - 1
	opText     = 0x1
	opClose    = 0x8
	opPing     = 0x9
	opPong     = 0xA
)

func upgrade(w http.ResponseWriter, r *http.Request) (net.Conn, *bufio.Reader, error) {
	key := r.Header.Get("Sec-WebSocket-Key")
	hj, ok := w.(http.Hijacker)
	if r.Method != http.MethodGet || key == "" || !ok || !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		http.Error(w, "not a websocket", http.StatusBadRequest)
		return nil, nil, errors.New("not a websocket")
	}
	c, rw, err := hj.Hijack()
	if err != nil {
		return nil, nil, err
	}
	sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	c.SetDeadline(time.Now().Add(10 * time.Second))
	_, err = c.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " +
		base64.StdEncoding.EncodeToString(sum[:]) + "\r\n\r\n"))
	if err != nil {
		c.Close()
		return nil, nil, err
	}
	c.SetDeadline(time.Time{})
	return c, rw.Reader, nil
}

// writeFrame sends one unmasked server frame.
func writeFrame(c net.Conn, opcode byte, data []byte) error {
	if len(data) > maxMessage {
		return errors.New("message too large")
	}
	h := []byte{0x80 | opcode}
	if len(data) < 126 {
		h = append(h, byte(len(data)))
	} else {
		h = binary.BigEndian.AppendUint16(append(h, 126), uint16(len(data)))
	}
	c.SetWriteDeadline(time.Now().Add(10 * time.Second))
	_, err := c.Write(append(h, data...))
	return err
}

func readFrame(r io.Reader) (byte, []byte, error) {
	var h [2]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, err
	}
	if h[0]&0xf0 != 0x80 {
		return 0, nil, errors.New("unsupported frame")
	}
	if h[1]&0x80 == 0 {
		return 0, nil, errors.New("unmasked client frame")
	}
	n := int(h[1] & 0x7f)
	if n == 127 {
		return 0, nil, errors.New("frame too large")
	}
	if n == 126 {
		var x uint16
		if err := binary.Read(r, binary.BigEndian, &x); err != nil {
			return 0, nil, err
		}
		n = int(x)
	}
	buf := make([]byte, n+4)
	if _, err := io.ReadFull(r, buf); err != nil {
		return 0, nil, err
	}
	data := buf[4:]
	for i := range data {
		data[i] ^= buf[i&3]
	}
	return h[0] & 0x0f, data, nil
}
