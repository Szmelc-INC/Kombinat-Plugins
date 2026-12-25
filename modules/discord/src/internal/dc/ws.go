package dc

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
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// A minimal WebSocket client (RFC 6455): text messages, no extensions.
const (
	opContinue = 0x0
	opText     = 0x1
	opBinary   = 0x2
	opClose    = 0x8
	opPing     = 0x9
	opPong     = 0xa
	wsMax      = 8 << 20
	wsGUID     = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
)

// closeError is the end of a connection the server announced.
type closeError struct{ Code int }

func (e closeError) Error() string {
	return fmt.Sprintf("the gateway closed the connection (%d)", e.Code)
}

type wsConn struct {
	c  net.Conn
	br *bufio.Reader
	mu sync.Mutex // one frame at a time
}

func dialWS(ctx context.Context, u *url.URL) (*wsConn, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	addr := u.Host
	if u.Port() == "" {
		addr = net.JoinHostPort(u.Hostname(), map[string]string{"ws": "80", "wss": "443"}[u.Scheme])
	}
	var c net.Conn
	var err error
	if u.Scheme == "wss" {
		c, err = (&tls.Dialer{Config: &tls.Config{NextProtos: []string{"http/1.1"}, MinVersion: tls.VersionTLS12}}).DialContext(ctx, "tcp", addr)
	} else {
		c, err = (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return nil, err
	}
	deadline, _ := ctx.Deadline()
	_ = c.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = c.SetDeadline(time.Now()) })
	w, err := upgrade(c, u)
	if !stop() && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	_ = c.SetDeadline(time.Time{})
	return w, nil
}

func upgrade(c net.Conn, u *url.URL) (*wsConn, error) {
	raw := make([]byte, 16)
	_, _ = rand.Read(raw)
	key := base64.StdEncoding.EncodeToString(raw)
	path := u.RequestURI()
	if _, err := fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\nUser-Agent: %s\r\n\r\n", path, u.Host, key, userAgent); err != nil {
		return nil, err
	}
	br := bufio.NewReader(c)
	res, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		return nil, err
	}
	sum := sha1.Sum([]byte(key + wsGUID))
	if res.StatusCode != http.StatusSwitchingProtocols || !strings.EqualFold(res.Header.Get("Upgrade"), "websocket") ||
		!strings.Contains(strings.ToLower(res.Header.Get("Connection")), "upgrade") ||
		res.Header.Get("Sec-WebSocket-Accept") != base64.StdEncoding.EncodeToString(sum[:]) {
		return nil, fmt.Errorf("the gateway refused the WebSocket (HTTP %d)", res.StatusCode)
	}
	return &wsConn{c: c, br: br}, nil
}

// write sends one whole masked frame.
func (w *wsConn) write(op byte, p []byte) error {
	b := []byte{0x80 | op}
	switch n := len(p); {
	case n < 126:
		b = append(b, 0x80|byte(n))
	case n <= 0xffff:
		b = binary.BigEndian.AppendUint16(append(b, 0x80|126), uint16(n))
	default:
		b = binary.BigEndian.AppendUint64(append(b, 0x80|127), uint64(n))
	}
	var mask [4]byte
	_, _ = rand.Read(mask[:])
	b = append(b, mask[:]...)
	for i, x := range p {
		b = append(b, x^mask[i%4])
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	_ = w.c.SetWriteDeadline(time.Now().Add(10 * time.Second))
	_, err := w.c.Write(b)
	return err
}

func (w *wsConn) frame() (fin bool, op byte, p []byte, err error) {
	var h [2]byte
	if _, err = io.ReadFull(w.br, h[:]); err != nil {
		return
	}
	fin, op = h[0]&0x80 != 0, h[0]&0x0f
	if h[0]&0x70 != 0 || h[1]&0x80 != 0 {
		return false, 0, nil, errors.New("the gateway sent a malformed frame")
	}
	n := uint64(h[1])
	var ext [8]byte
	switch n {
	case 126:
		_, err = io.ReadFull(w.br, ext[:2])
		n = uint64(binary.BigEndian.Uint16(ext[:2]))
	case 127:
		_, err = io.ReadFull(w.br, ext[:])
		n = binary.BigEndian.Uint64(ext[:])
	}
	if err != nil {
		return
	}
	if n > wsMax || (op >= opClose && (n > 125 || !fin)) {
		return false, 0, nil, errors.New("the gateway sent a frame that is too large")
	}
	p = make([]byte, n)
	_, err = io.ReadFull(w.br, p)
	return
}

// read returns the next message, answering pings on the way.
func (w *wsConn) read() ([]byte, error) {
	var msg []byte
	started := false
	for {
		fin, op, p, err := w.frame()
		if err != nil {
			return nil, err
		}
		switch op {
		case opPing:
			if err := w.write(opPong, p); err != nil {
				return nil, err
			}
			continue
		case opPong:
			continue
		case opClose:
			code := 1005
			if len(p) >= 2 {
				code = int(binary.BigEndian.Uint16(p))
			}
			_ = w.write(opClose, p[:min(len(p), 2)])
			return nil, closeError{code}
		case opText, opBinary:
			if started {
				return nil, errors.New("the gateway mixed two messages")
			}
			started = true
		case opContinue:
			if !started {
				return nil, errors.New("the gateway continued no message")
			}
		default:
			return nil, errors.New("the gateway sent an unknown frame")
		}
		if len(msg)+len(p) > wsMax {
			return nil, errors.New("the gateway sent a message that is too large")
		}
		msg = append(msg, p...)
		if fin {
			return msg, nil
		}
	}
}

// close says goodbye with code and drops the connection. 1000 ends the session;
// 4000 keeps it for a resume.
func (w *wsConn) close(code int) {
	_ = w.write(opClose, binary.BigEndian.AppendUint16(nil, uint16(code)))
	w.c.Close()
}
