package agentproto

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDialUpgradeAndMessages(t *testing.T) {
	got := make(chan Message, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer t" {
			http.Error(w, "denied", 401)
			return
		}
		c, err := Upgrade(w, r)
		if err != nil {
			return
		}
		defer c.Close()
		for {
			m, err := c.ReadMessage(5 * time.Second)
			if err != nil {
				return
			}
			got <- m
			m.Text = "echo:" + m.Text
			if c.WriteMessage(m) != nil {
				return
			}
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := Dial(ctx, srv.URL+Path, nil, http.Header{"Authorization": {"Bearer wrong"}}); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatal("unauthenticated dial accepted:", err)
	}
	c, err := Dial(ctx, srv.URL+Path, nil, http.Header{"Authorization": {"Bearer t"}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	// Small, 16-bit and 64-bit length frames all round-trip, masked from the client.
	for _, n := range []int{5, 300, 70000} {
		text := strings.Repeat("x", n)
		if err := c.WriteMessage(Message{Type: JobLog, ID: "j1", Text: text}); err != nil {
			t.Fatal(err)
		}
		if m := <-got; m.Text != text || m.Type != JobLog {
			t.Fatal("server got wrong message", len(m.Text))
		}
		back, err := c.ReadMessage(5 * time.Second)
		if err != nil || back.Text != "echo:"+text {
			t.Fatal(err, len(back.Text))
		}
	}
	if err := c.Ping(); err != nil {
		t.Fatal(err)
	}
	c.Close()
	select {
	case <-c.Done():
	case <-time.After(time.Second):
		t.Fatal("Done not closed")
	}
}

// Frames assembled by hand: fragments are joined, pings are answered, unmasked client frames
// and oversize messages are rejected.
func TestFrameRules(t *testing.T) {
	frame := func(fin bool, op byte, payload []byte, mask bool) []byte {
		b := []byte{op}
		if fin {
			b[0] |= 0x80
		}
		m := byte(0)
		if mask {
			m = 0x80
		}
		b = append(b, m|byte(len(payload)))
		if mask {
			key := []byte{1, 2, 3, 4}
			b = append(b, key...)
			for i, c := range payload {
				b = append(b, c^key[i%4])
			}
			return b
		}
		return append(b, payload...)
	}
	read := func(input []byte) ([]byte, []byte, error) {
		var out bytes.Buffer
		c := &Conn{c: &pipe{r: bytes.NewReader(input), w: &out}, closed: make(chan struct{})}
		c.r = newReader(c.c)
		msg, err := c.Read(time.Second)
		return msg, out.Bytes(), err
	}
	in := append(frame(false, opBinary, []byte(`{"type":`), true), frame(true, opPing, []byte("hi"), true)...)
	in = append(in, frame(true, opCont, []byte(`"ping"}`), true)...)
	msg, out, err := read(in)
	if err != nil || string(msg) != `{"type":"ping"}` {
		t.Fatal(string(msg), err)
	}
	if !bytes.Equal(out, frame(true, opPong, []byte("hi"), false)) {
		t.Fatal("ping not answered with pong", out)
	}
	if _, _, err := read(frame(true, opBinary, []byte("x"), false)); err == nil {
		t.Fatal("unmasked client frame accepted by the server side")
	}
	big := []byte{0x82, 0x80 | 127, 0, 0, 0, 0, 0x10, 0, 0, 0}
	if _, _, err := read(big); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatal("oversize message accepted:", err)
	}
	var m Message
	if json.Unmarshal(msg, &m) != nil || m.Type != "ping" {
		t.Fatal(m)
	}
}

type pipe struct {
	r io.Reader
	w io.Writer
}

func (p *pipe) Read(b []byte) (int, error)       { return p.r.Read(b) }
func (p *pipe) Write(b []byte) (int, error)      { return p.w.Write(b) }
func (p *pipe) Close() error                     { return nil }
func (p *pipe) LocalAddr() net.Addr              { return nil }
func (p *pipe) RemoteAddr() net.Addr             { return nil }
func (p *pipe) SetDeadline(time.Time) error      { return nil }
func (p *pipe) SetReadDeadline(time.Time) error  { return nil }
func (p *pipe) SetWriteDeadline(time.Time) error { return nil }
func newReader(c net.Conn) *bufio.Reader         { return bufio.NewReader(c) }
