package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/JIRAYUTRPY/MineCManager/internal/agentapi"
	"github.com/JIRAYUTRPY/MineCManager/internal/agentproto"
	"github.com/JIRAYUTRPY/MineCManager/internal/remote"
)

// Paths on the VM; variables so tests can point them at a temporary tree.
var (
	fleetState  = "/var/lib/minecmanager"
	agentState  = "/var/lib/mcm-vm-agent"
	paperEnv    = "/etc/mcm-agent/paper.env"
	python      = "python3"
	serverID    = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	journalctl  = "journalctl"
	tailBacklog = "200"
)

// registry tracks cancellable work (jobs, tails) by ID.
type registry struct {
	mu sync.Mutex
	m  map[string]context.CancelFunc
}

func newRegistry() *registry { return &registry{m: map[string]context.CancelFunc{}} }
func (r *registry) add(id string, c context.CancelFunc) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.m[id]; dup {
		return false
	}
	r.m[id] = c
	return true
}
func (r *registry) done(id string) { r.mu.Lock(); delete(r.m, id); r.mu.Unlock() }
func (r *registry) cancel(id string) {
	r.mu.Lock()
	c := r.m[id]
	r.mu.Unlock()
	if c != nil {
		c()
	}
}
func (r *registry) cancelAll() {
	r.mu.Lock()
	for _, c := range r.m {
		c()
	}
	r.mu.Unlock()
}

// command runs as its own process group, so cancelling kills the whole tree.
func command(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

// runJob runs one Fleet action with remote.py, streaming its MCM_LOG lines back.
func (a *agent) runJob(parent context.Context, conn *agentproto.Conn, m agentproto.Message) {
	ctx, cancel := context.WithTimeout(parent, 45*time.Minute)
	defer cancel()
	done := agentproto.Message{Type: agentproto.JobDone, ID: m.ID}
	if !a.jobs.add(m.ID, cancel) {
		done.Error = "job already running"
		_ = conn.WriteMessage(done)
		return
	}
	defer a.jobs.done(m.ID)
	frame, err := remote.Frame(m.Input)
	if err != nil {
		done.Error = "invalid job input"
		_ = conn.WriteMessage(done)
		return
	}
	args := remote.Args()
	cmd := command(ctx, python, args[1:]...)
	cmd.Stdin = bytes.NewReader(frame)
	out := &remote.Output{Log: func(line string) {
		_ = conn.WriteMessage(agentproto.Message{Type: agentproto.JobLog, ID: m.ID, Text: line})
	}}
	cmd.Stdout = out
	// stderr may hold secrets from files or commands; it is never sent.
	if err = cmd.Run(); err != nil {
		if ctx.Err() != nil {
			done.Error = "job cancelled or timed out on the agent"
		} else {
			done.Error = "remote operation failed: verify Python 3 and the VM state before retry"
		}
	} else if done.Result, err = out.Result(); err != nil {
		done.Error = err.Error()
	}
	_ = conn.WriteMessage(done)
}

// tail streams a server's journal until stopped or the session ends.
func (a *agent) tail(parent context.Context, conn *agentproto.Conn, m agentproto.Message) {
	if !serverID.MatchString(m.Server) {
		_ = conn.WriteMessage(agentproto.Message{Type: agentproto.TailLine, ID: m.ID, Error: "invalid server"})
		return
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	if !a.tails.add(m.ID, cancel) {
		return
	}
	defer a.tails.done(m.ID)
	cmd := command(ctx, journalctl, "-u", "mcm-"+m.Server+".service", "-f", "-n", tailBacklog, "-o", "cat", "--no-pager")
	stdout, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		_ = conn.WriteMessage(agentproto.Message{Type: agentproto.TailLine, ID: m.ID, Error: "journal unavailable"})
		return
	}
	lines(bufio.NewReaderSize(stdout, 64<<10), func(s string) {
		if conn.WriteMessage(agentproto.Message{Type: agentproto.TailLine, ID: m.ID, Text: s}) != nil {
			cancel()
		}
	})
	_ = cmd.Wait()
	_ = conn.WriteMessage(agentproto.Message{Type: agentproto.TailLine, ID: m.ID, Error: "tail ended"})
}

// serverAPIs hosts the per-server agent API in-process, one handler (and lease) per server.
type serverAPIs struct {
	mu       sync.Mutex
	token    string
	handlers map[string]http.Handler
}

func newServerAPIs() *serverAPIs {
	return &serverAPIs{token: randomToken(), handlers: map[string]http.Handler{}}
}

func readEnvValue(path, key string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, key+"="); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func (s *serverAPIs) handler(server string) (http.Handler, error) {
	if !serverID.MatchString(server) {
		return nil, errors.New("invalid server")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if h := s.handlers[server]; h != nil {
		return h, nil
	}
	var record struct{ Path, Platform string }
	b, err := os.ReadFile(filepath.Join(fleetState, "servers", server+".json"))
	if err != nil || json.Unmarshal(b, &record) != nil || record.Path == "" {
		return nil, errors.New("server is not installed on this VM")
	}
	// Fabric loads mods from mods/; Paper, Purpur (and Spigot-style servers) load plugins/.
	dir := "plugins"
	if record.Platform == "fabric" {
		dir = "mods"
	}
	if err = ensureGameDir(filepath.Join(record.Path, dir)); err != nil {
		return nil, err
	}
	state := filepath.Join(agentState, server)
	if err = os.MkdirAll(state, 0o700); err != nil {
		return nil, err
	}
	o := agentapi.Options{Token: s.token, Root: record.Path, Service: "mcm-" + server + ".service", StateRoot: state, PaperToken: readEnvValue(paperEnv, "MCM_PAPER_TOKEN"), PluginDir: dir}
	if _, err = agentapi.Lock(o); err != nil { // held for the life of the process
		return nil, err
	}
	h, err := agentapi.New(o)
	if err != nil {
		return nil, err
	}
	s.handlers[server] = h
	return h, nil
}

// serveHTTP answers one request for a server's agent API.
func (a *agent) serveHTTP(conn *agentproto.Conn, m agentproto.Message) {
	res := agentproto.Message{Type: agentproto.HTTPRes, ID: m.ID, HTTP: &agentproto.HTTPExchange{}}
	h, err := a.servers.handler(m.Server)
	if err != nil || m.HTTP == nil || !strings.HasPrefix(m.HTTP.Path, "/v1/") {
		res.HTTP.Status = http.StatusNotFound
		res.HTTP.Body = []byte("agent API unavailable for this server\n")
		_ = conn.WriteMessage(res)
		return
	}
	target := m.HTTP.Path
	if m.HTTP.Query != "" {
		target += "?" + m.HTTP.Query
	}
	req := httptest.NewRequest(m.HTTP.Method, target, bytes.NewReader(m.HTTP.Body))
	for k, v := range m.HTTP.Header {
		req.Header.Set(k, v)
	}
	req.Header.Set("Authorization", "Bearer "+a.servers.token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	res.HTTP.Status = rec.Code
	res.HTTP.Body = rec.Body.Bytes()
	res.HTTP.Header = map[string]string{}
	for _, k := range []string{"Content-Type", "ETag"} {
		if v := rec.Header().Get(k); v != "" {
			res.HTTP.Header[k] = v
		}
	}
	_ = conn.WriteMessage(res)
}

// ensureGameDir creates a plugins/mods directory the game user owns (setgid group mcm-game).
func ensureGameDir(p string) error {
	if info, err := os.Lstat(p); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New(filepath.Base(p) + " is not a directory")
		}
		return nil
	}
	if err := os.Mkdir(p, 0o770); err != nil {
		return err
	}
	if u, err := user.Lookup("mcm-game"); err == nil {
		uid, _ := strconv.Atoi(u.Uid)
		gid, _ := strconv.Atoi(u.Gid)
		_ = os.Chown(p, uid, gid)
	}
	return os.Chmod(p, 0o770|os.ModeSetgid)
}
