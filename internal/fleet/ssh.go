package fleet

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"

	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

//go:embed remote.py
var remoteScript string

type Runner interface {
	Run(context.Context, Host, map[string]any) (json.RawMessage, error)
}
type SSHRunner struct{}

var (
	errSSHNetwork      = errors.New("SSH network connection failed; check the IP and port")
	errPrivateKey      = errors.New("invalid SSH private key; an unencrypted key is required")
	errHostKeyMismatch = errors.New("SSH host fingerprint mismatch; verify the host key in the VM console")
	errSSHHandshake    = errors.New("SSH authentication or negotiation failed; check the user, credentials and SSH settings")
)

type boundedBuffer struct {
	data bytes.Buffer
	max  int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.data.Len()+len(p) > b.max {
		return 0, errors.New("remote output exceeds limit")
	}
	return b.data.Write(p)
}

// logWriter routes "MCM_LOG <json string>" lines to the live log and keeps the
// rest (the final JSON result) in the bounded result buffer.
type logWriter struct {
	ctx context.Context
	out *boundedBuffer
	buf []byte
}

func (l *logWriter) Write(p []byte) (int, error) {
	l.buf = append(l.buf, p...)
	for {
		i := bytes.IndexByte(l.buf, '\n')
		if i < 0 {
			break
		}
		if text, ok := bytes.CutPrefix(l.buf[:i], []byte("MCM_LOG ")); ok {
			var line string
			if json.Unmarshal(text, &line) == nil {
				logf(l.ctx, "%s", line)
			}
		} else if _, e := l.out.Write(l.buf[:i+1]); e != nil {
			return 0, e
		}
		l.buf = l.buf[i+1:]
	}
	if len(l.buf) > l.out.max {
		return 0, errors.New("remote output exceeds limit")
	}
	return len(p), nil
}
func (l *logWriter) flush() error { _, e := l.out.Write(l.buf); l.buf = nil; return e }

func dialOne(ctx context.Context, addr string, port int, cfg *ssh.ClientConfig, timeout time.Duration) (*ssh.Client, error) {
	d := net.Dialer{Timeout: timeout}
	target := net.JoinHostPort(addr, strconv.Itoa(port))
	c, e := d.DialContext(ctx, "tcp", target)
	if e != nil {
		return nil, errSSHNetwork
	}
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	conn, ch, req, e := ssh.NewClientConn(c, target, cfg)
	if e != nil {
		c.Close()
		return nil, e
	}
	_ = c.SetDeadline(time.Time{})
	return ssh.NewClient(conn, ch, req), nil
}

// dial tries private, then public (then a legacy explicit address). It moves on only when an
// IP is unreachable or presents a different host key: credentials are sent only after the
// pinned key matches, so an authentication failure is final and never repeated elsewhere.
func dial(ctx context.Context, h Host, cfg *ssh.ClientConfig) (*ssh.Client, string, error) {
	addrs := h.addresses()
	timeout := 10 * time.Second
	if len(addrs) > 1 {
		timeout = 7 * time.Second
	}
	var last error = errSSHNetwork
	for i, addr := range addrs {
		logf(ctx, "เชื่อมต่อ SSH %s@%s:%d", cfg.User, addr, h.Port)
		c, e := dialOne(ctx, addr, h.Port, cfg, timeout)
		if e == nil {
			return c, addr, nil
		}
		last = e
		if (!errors.Is(e, errSSHNetwork) && !errors.Is(e, errHostKeyMismatch)) || ctx.Err() != nil {
			return nil, addr, e
		}
		if i < len(addrs)-1 {
			logf(ctx, "%s: %v → ลอง IP ถัดไป", addr, e)
		}
	}
	return nil, "", last
}

// Discover obtains a fingerprint without sending user credentials, trying private then public IP.
// It does NOT trust the key and returns the IP that answered.
func Discover(ctx context.Context, h Host) (string, string, error) {
	var e error = errSSHNetwork
	addrs := h.addresses()
	for i, addr := range addrs {
		logf(ctx, "เชื่อมต่อ %s:%d เพื่ออ่าน host key", addr, h.Port)
		var fingerprint string
		var c *ssh.Client
		c, e = dialOne(ctx, addr, h.Port, &ssh.ClientConfig{User: "mcm-host-key-discovery", HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
			fingerprint = ssh.FingerprintSHA256(k)
			return errors.New("discovery complete")
		}}, 7*time.Second)
		if c != nil {
			c.Close()
		}
		if fingerprint != "" {
			return fingerprint, addr, nil
		}
		if ctx.Err() != nil {
			logf(ctx, "%s: หมดเวลา", addr)
			break
		}
		if i < len(addrs)-1 {
			logf(ctx, "%s: %v → ลอง IP ถัดไป", addr, e)
		} else {
			logf(ctx, "%s: %v", addr, e)
		}
	}
	return "", "", e
}

// connect logs in to a host with its pinned host key, trying its addresses in order.
func connect(ctx context.Context, h Host) (*ssh.Client, string, error) {
	auth := []ssh.AuthMethod{}
	if h.PrivateKey != "" {
		k, e := ssh.ParsePrivateKey([]byte(h.PrivateKey))
		if e != nil {
			return nil, "", errPrivateKey
		}
		auth = append(auth, ssh.PublicKeys(k))
	}
	if h.Password != "" {
		auth = append(auth, ssh.Password(h.Password))
	}
	c, addr, e := dial(ctx, h, &ssh.ClientConfig{User: h.User, Auth: auth, HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
		if ssh.FingerprintSHA256(k) != h.Fingerprint {
			return errHostKeyMismatch
		}
		return nil
	}})
	if e != nil {
		if errors.Is(e, errHostKeyMismatch) || errors.Is(e, errSSHNetwork) {
			logf(ctx, "SSH ล้มเหลว: %v", e)
			return nil, addr, e
		}
		logf(ctx, "SSH ล้มเหลว: %v", errSSHHandshake)
		return nil, addr, errSSHHandshake
	}
	return c, addr, nil
}
func (SSHRunner) Run(ctx context.Context, h Host, input map[string]any) (json.RawMessage, error) {
	c, addr, e := connect(ctx, h)
	if e != nil {
		return nil, e
	}
	defer c.Close()
	logf(ctx, "%s: host key ตรงกับ %s และเข้าสู่ระบบสำเร็จ", addr, h.Fingerprint)
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			c.Close()
		case <-done:
		}
	}()
	session, e := c.NewSession()
	if e != nil {
		return nil, e
	}
	defer session.Close()
	b, e := json.Marshal(input)
	if e != nil {
		return nil, e
	}
	b = append([]byte("MCM_INPUT_V1\n"), b...)
	command := "python3 -c \"import base64;exec(base64.b64decode('" + base64.StdEncoding.EncodeToString([]byte(remoteScript)) + "'))\""
	if h.User != "root" {
		if h.Password != "" {
			command = "sudo -S -p '' " + command
			b = append([]byte(h.Password+"\n"), b...)
		} else {
			command = "sudo -n " + command
		}
	}
	if h.User == "root" {
		logf(ctx, "รันโปรแกรมควบคุมบน VM ในฐานะ root")
	} else {
		logf(ctx, "รันโปรแกรมควบคุมบน VM ผ่าน sudo")
	}
	session.Stdin = bytes.NewReader(b)
	out := &boundedBuffer{max: 4 << 20}
	lw := &logWriter{ctx: ctx, out: out}
	session.Stdout = lw
	// stderr may contain credentials or secrets from files; never persist or expose it.
	session.Stderr = io.Discard
	if e = session.Run(command); e == nil {
		e = lw.flush()
	}
	if e != nil {
		logf(ctx, "โปรแกรมบน VM จบด้วยข้อผิดพลาด (ไม่แสดง stderr เพื่อป้องกัน secret รั่ว)")
		return nil, errors.New("remote operation failed: verify Python 3, sudo rights, OS and connectivity; inspect VM state before retry")
	}
	result := bytes.TrimSpace(out.data.Bytes())
	if !json.Valid(result) {
		return nil, errors.New("invalid remote response")
	}
	var envelope struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(result, &envelope)
	if envelope.Error != "" {
		return nil, errors.New(strings.TrimSpace(envelope.Error))
	}
	return append(json.RawMessage(nil), result...), nil
}
