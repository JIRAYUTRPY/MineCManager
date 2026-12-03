// Package agentproto is the wire between the Panel and the VM agents: a minimal RFC 6455
// WebSocket (binary frames, stdlib only) carrying one JSON Message per frame. Agents dial out to
// the Panel (like a Jenkins inbound agent); the Panel never needs a port open on the VM.
package agentproto

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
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

const (
	// Path is where the Panel accepts agent connections.
	Path = "/v1/agent/connect"
	// MaxMessage bounds one message; plugin uploads (16 MiB, base64 in JSON) must fit.
	MaxMessage = 48 << 20
	wsGUID     = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	opCont     = 0x0
	opText     = 0x1
	opBinary   = 0x2
	opClose    = 0x8
	opPing     = 0x9
	opPong     = 0xA
)

// Conn is one WebSocket connection. Reads come from a single goroutine; writes are serialised.
type Conn struct {
	c      net.Conn
	r      *bufio.Reader
	client bool // clients mask their frames
	wmu    sync.Mutex
	closed chan struct{}
	once   sync.Once
}

func acceptKey(key string) string {
	h := sha1.Sum([]byte(key + wsGUID))
	return base64.StdEncoding.EncodeToString(h[:])
}

func headerHas(h http.Header, name, token string) bool {
	for _, v := range h.Values(name) {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

// Upgrade completes the server side of the handshake. The caller authenticates first.
func Upgrade(w http.ResponseWriter, r *http.Request) (*Conn, error) {
	key := r.Header.Get("Sec-WebSocket-Key")
	if r.Method != http.MethodGet || !headerHas(r.Header, "Connection", "upgrade") || !headerHas(r.Header, "Upgrade", "websocket") || r.Header.Get("Sec-WebSocket-Version") != "13" || key == "" {
		http.Error(w, "websocket upgrade required", http.StatusBadRequest)
		return nil, errors.New("not a websocket upgrade")
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "upgrade unsupported", http.StatusInternalServerError)
		return nil, errors.New("response cannot be hijacked")
	}
	c, rw, err := hj.Hijack()
	if err != nil {
		return nil, err
	}
	_ = c.SetDeadline(time.Time{})
	resp := "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + acceptKey(key) + "\r\n\r\n"
	if _, err = rw.WriteString(resp); err == nil {
		err = rw.Flush()
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	return &Conn{c: c, r: rw.Reader, closed: make(chan struct{})}, nil
}

// Dial opens a client connection to rawURL (https/wss or http/ws) with the given TLS config
// (nil for plain TCP) and extra request headers.
func Dial(ctx context.Context, rawURL string, cfg *tls.Config, header http.Header) (*Conn, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	secure := u.Scheme == "https" || u.Scheme == "wss"
	host := u.Host
	if u.Port() == "" {
		host = net.JoinHostPort(u.Hostname(), map[bool]string{true: "443", false: "80"}[secure])
	}
	d := net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	var c net.Conn
	if secure {
		if cfg == nil {
			cfg = &tls.Config{}
		}
		cfg = cfg.Clone()
		if cfg.ServerName == "" {
			cfg.ServerName = u.Hostname()
		}
		cfg.NextProtos = []string{"http/1.1"}
		c, err = (&tls.Dialer{NetDialer: &d, Config: cfg}).DialContext(ctx, "tcp", host)
	} else {
		c, err = d.DialContext(ctx, "tcp", host)
	}
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(dl)
	} else {
		_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	}
	nonce := make([]byte, 16)
	_, _ = rand.Read(nonce)
	key := base64.StdEncoding.EncodeToString(nonce)
	path := u.RequestURI()
	var b strings.Builder
	fmt.Fprintf(&b, "GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n", path, u.Host, key)
	for k, vs := range header {
		for _, v := range vs {
			if strings.ContainsAny(k+v, "\r\n") {
				c.Close()
				return nil, errors.New("invalid header")
			}
			fmt.Fprintf(&b, "%s: %s\r\n", k, v)
		}
	}
	b.WriteString("\r\n")
	if _, err = io.WriteString(c, b.String()); err != nil {
		c.Close()
		return nil, err
	}
	r := bufio.NewReader(c)
	resp, err := http.ReadResponse(r, &http.Request{Method: http.MethodGet})
	if err != nil {
		c.Close()
		return nil, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols || resp.Header.Get("Sec-WebSocket-Accept") != acceptKey(key) {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		c.Close()
		return nil, fmt.Errorf("agent connection refused: %s %s", resp.Status, strings.TrimSpace(string(body)))
	}
	_ = c.SetDeadline(time.Time{})
	return &Conn{c: c, r: r, client: true, closed: make(chan struct{})}, nil
}

func (c *Conn) writeFrame(op byte, payload []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	hdr := make([]byte, 0, 14)
	hdr = append(hdr, 0x80|op)
	mask := byte(0)
	if c.client {
		mask = 0x80
	}
	switch n := len(payload); {
	case n < 126:
		hdr = append(hdr, mask|byte(n))
	case n <= 0xFFFF:
		hdr = append(hdr, mask|126, byte(n>>8), byte(n))
	default:
		hdr = append(hdr, mask|127)
		hdr = binary.BigEndian.AppendUint64(hdr, uint64(n))
	}
	if c.client {
		var key [4]byte
		_, _ = rand.Read(key[:])
		hdr = append(hdr, key[:]...)
		masked := make([]byte, len(payload))
		for i, b := range payload {
			masked[i] = b ^ key[i%4]
		}
		payload = masked
	}
	_ = c.c.SetWriteDeadline(time.Now().Add(60 * time.Second))
	if _, err := c.c.Write(append(hdr, payload...)); err != nil {
		c.Close()
		return err
	}
	return nil
}

// readFrame returns one frame's opcode, FIN flag and unmasked payload.
func (c *Conn) readFrame(limit int) (byte, bool, []byte, error) {
	var h [2]byte
	if _, err := io.ReadFull(c.r, h[:]); err != nil {
		return 0, false, nil, err
	}
	fin, op, masked := h[0]&0x80 != 0, h[0]&0x0F, h[1]&0x80 != 0
	if h[0]&0x70 != 0 {
		return 0, false, nil, errors.New("websocket: reserved bits set")
	}
	if masked == c.client {
		return 0, false, nil, errors.New("websocket: wrong masking for this side")
	}
	n := uint64(h[1] & 0x7F)
	switch n {
	case 126:
		var b [2]byte
		if _, err := io.ReadFull(c.r, b[:]); err != nil {
			return 0, false, nil, err
		}
		n = uint64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err := io.ReadFull(c.r, b[:]); err != nil {
			return 0, false, nil, err
		}
		n = binary.BigEndian.Uint64(b[:])
	}
	if n > uint64(limit) {
		return 0, false, nil, errors.New("websocket: message too large")
	}
	var key [4]byte
	if masked {
		if _, err := io.ReadFull(c.r, key[:]); err != nil {
			return 0, false, nil, err
		}
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(c.r, p); err != nil {
		return 0, false, nil, err
	}
	if masked {
		for i := range p {
			p[i] ^= key[i%4]
		}
	}
	return op, fin, p, nil
}

// Read returns the next data message, answering pings and reassembling fragments.
// idle bounds the wait for any frame (keepalive pings arrive well within it).
func (c *Conn) Read(idle time.Duration) ([]byte, error) {
	var msg []byte
	inMessage := false
	for {
		_ = c.c.SetReadDeadline(time.Now().Add(idle))
		op, fin, p, err := c.readFrame(MaxMessage - len(msg))
		if err != nil {
			c.Close()
			return nil, err
		}
		switch op {
		case opPing:
			if err := c.writeFrame(opPong, p); err != nil {
				return nil, err
			}
			continue
		case opPong:
			continue
		case opClose:
			_ = c.writeFrame(opClose, nil)
			c.Close()
			return nil, io.EOF
		case opText, opBinary:
			if inMessage {
				return nil, errors.New("websocket: new message inside a fragmented one")
			}
			inMessage = true
		case opCont:
			if !inMessage {
				return nil, errors.New("websocket: stray continuation frame")
			}
		default:
			return nil, fmt.Errorf("websocket: unknown opcode %d", op)
		}
		msg = append(msg, p...)
		if fin {
			return msg, nil
		}
	}
}

// Write sends one binary message.
func (c *Conn) Write(p []byte) error { return c.writeFrame(opBinary, p) }

// Ping sends a keepalive; the peer answers with a pong that resets its read deadline too.
func (c *Conn) Ping() error { return c.writeFrame(opPing, nil) }

// Close closes the connection once; Done is closed afterwards.
func (c *Conn) Close() error {
	var err error
	c.once.Do(func() {
		close(c.closed)
		err = c.c.Close()
	})
	return err
}

// Done is closed when the connection closes.
func (c *Conn) Done() <-chan struct{} { return c.closed }

// ReadMessage and WriteMessage carry one JSON Message per WebSocket message.
func (c *Conn) ReadMessage(idle time.Duration) (Message, error) {
	var m Message
	b, err := c.Read(idle)
	if err != nil {
		return m, err
	}
	err = json.Unmarshal(b, &m)
	return m, err
}
func (c *Conn) WriteMessage(m Message) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return c.Write(b)
}
