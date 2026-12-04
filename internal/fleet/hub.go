package fleet

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/JIRAYUTRPY/MineCManager/internal/agentproto"
)

var errAgentOffline = errors.New("this VM's agent is not connected; install or reconnect the agent first")

// agentConn is one connected VM agent.
type agentConn struct {
	host      string
	conn      *agentproto.Conn
	hello     agentproto.HelloInfo
	connected time.Time
	mu        sync.Mutex
	waiting   map[string]chan agentproto.Message // job.done / http.res by ID
	logs      map[string]func(string)            // job.log sinks by job ID
	tails     map[string]chan string             // tail lines by stream ID
}

func (c *agentConn) send(m agentproto.Message) error { return c.conn.WriteMessage(m) }

// hub tracks connected agents and the latest state each one reported.
type hub struct {
	mu     sync.Mutex
	conns  map[string]*agentConn
	states map[string]agentproto.State
	subs   map[chan struct{}]struct{}
}

func (h *hub) init() {
	if h.conns == nil {
		h.conns, h.states, h.subs = map[string]*agentConn{}, map[string]agentproto.State{}, map[chan struct{}]struct{}{}
	}
}

func (h *hub) get(host string) *agentConn {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.init()
	return h.conns[host]
}

func (h *hub) state(host string) (agentproto.State, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.init()
	st, ok := h.states[host]
	return st, ok
}

// drop disconnects a VM's agent (removed VM, reinstalled agent).
func (h *hub) drop(host string) {
	if c := h.get(host); c != nil {
		c.conn.Close()
	}
}

// subscribe returns a channel signalled (coalesced) whenever agents, their state or jobs change.
func (h *hub) subscribe() (chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	h.init()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() { h.mu.Lock(); delete(h.subs, ch); h.mu.Unlock() }
}

func (h *hub) notify() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// ServeAgent accepts an agent connection on the agent endpoint (mutual TLS already verified the
// client certificate against the vault CA). It checks that the certificate and token belong to
// the VM the agent claims, then holds the connection until it drops.
func (s *Service) ServeAgent(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != agentproto.Path {
		http.NotFound(w, r)
		return
	}
	host := r.Header.Get("X-Mcm-Host")
	s.Store.mu.Lock()
	n, ok := s.Store.data.Agents[host]
	_, hostExists := s.Store.data.Hosts[host]
	s.Store.mu.Unlock()
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	certOK := r.TLS != nil && len(r.TLS.PeerCertificates) > 0 && r.TLS.PeerCertificates[0].Subject.CommonName == agentClientName(host)
	if !ok || !hostExists || !certOK || len(n.Token) != 64 || subtle.ConstantTimeCompare([]byte(token), []byte(n.Token)) != 1 {
		http.Error(w, "unknown agent", http.StatusUnauthorized)
		return
	}
	conn, err := agentproto.Upgrade(w, r)
	if err != nil {
		return
	}
	c := &agentConn{host: host, conn: conn, connected: time.Now().UTC(), waiting: map[string]chan agentproto.Message{}, logs: map[string]func(string){}, tails: map[string]chan string{}}
	first, err := conn.ReadMessage(20 * time.Second)
	if err != nil || first.Type != agentproto.Hello || first.Hello == nil {
		conn.Close()
		return
	}
	c.hello = *first.Hello
	s.hub.mu.Lock()
	s.hub.init()
	old := s.hub.conns[host]
	s.hub.conns[host] = c
	s.hub.mu.Unlock()
	if old != nil {
		old.conn.Close() // the newest connection wins
	}
	_ = s.Audit("agent:"+host, host, "agent connected "+c.hello.Version, "result", 200)
	s.hub.notify()
	go func() {
		t := time.NewTicker(20 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-conn.Done():
				return
			case <-t.C:
				if conn.Ping() != nil {
					return
				}
			}
		}
	}()
	s.readAgent(c)
	s.hub.mu.Lock()
	if s.hub.conns[host] == c {
		delete(s.hub.conns, host)
	}
	s.hub.mu.Unlock()
	c.mu.Lock()
	for id, ch := range c.waiting {
		ch <- agentproto.Message{Type: agentproto.JobDone, ID: id, Error: "agent disconnected; inspect the VM before retrying"}
	}
	for _, ch := range c.tails {
		close(ch)
	}
	c.waiting, c.tails = map[string]chan agentproto.Message{}, map[string]chan string{}
	c.mu.Unlock()
	_ = s.Audit("agent:"+host, host, "agent disconnected", "result", 200)
	s.hub.notify()
}

func (s *Service) readAgent(c *agentConn) {
	for {
		m, err := c.conn.ReadMessage(70 * time.Second)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				log.Printf("fleet: agent %s: %v", c.host, err)
			}
			return
		}
		switch m.Type {
		case agentproto.StateMsg:
			if m.State != nil {
				s.hub.mu.Lock()
				s.hub.states[c.host] = *m.State
				s.hub.mu.Unlock()
				s.registerNodes(c.host, m.State.Servers)
				s.hub.notify()
			}
		case agentproto.JobLog:
			c.mu.Lock()
			sink := c.logs[m.ID]
			c.mu.Unlock()
			if sink != nil {
				sink(m.Text)
			}
		case agentproto.JobDone, agentproto.HTTPRes:
			c.mu.Lock()
			ch := c.waiting[m.ID]
			delete(c.waiting, m.ID)
			c.mu.Unlock()
			if ch != nil {
				ch <- m
			}
		case agentproto.TailLine:
			c.mu.Lock()
			ch := c.tails[m.ID]
			if m.Error != "" && ch != nil {
				delete(c.tails, m.ID)
				close(ch)
				ch = nil
			}
			c.mu.Unlock()
			if ch != nil {
				select {
				case ch <- m.Text:
				default: // a slow viewer drops lines rather than stalling the agent
				}
			}
		}
	}
}

// registerNodes makes every server on a connected VM an agent node <host>-<server>.
func (s *Service) registerNodes(host string, servers []agentproto.Server) {
	if s.OnAgent == nil {
		return
	}
	s.nodeMu.Lock()
	defer s.nodeMu.Unlock()
	if s.nodes == nil {
		s.nodes = map[string][2]string{}
	}
	for _, sv := range servers {
		id := agentNode(host, sv.Server)
		if _, known := s.nodes[id]; known {
			continue
		}
		if e := s.OnAgent(id, AgentURL(id)); e != nil {
			log.Printf("fleet: register node %s: %v", id, e)
			continue
		}
		s.nodes[id] = [2]string{host, sv.Server}
	}
}

func newMessageID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// agentRunner runs Fleet actions through the VM's agent, streaming its log into the job console.
type agentRunner struct{ s *Service }

func (r agentRunner) Run(ctx context.Context, h Host, input map[string]any) (json.RawMessage, error) {
	c := r.s.hub.get(h.ID)
	if c == nil {
		return nil, errAgentOffline
	}
	id := newMessageID()
	done := make(chan agentproto.Message, 1)
	c.mu.Lock()
	c.waiting[id] = done
	c.logs[id] = func(line string) { logf(ctx, "%s", line) }
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.waiting, id)
		delete(c.logs, id)
		c.mu.Unlock()
	}()
	logf(ctx, "ส่งงานให้ agent ของ %s (%s)", h.ID, c.hello.Version)
	if err := c.send(agentproto.Message{Type: agentproto.JobRun, ID: id, Input: input}); err != nil {
		return nil, errAgentOffline
	}
	select {
	case m := <-done:
		if m.Error != "" {
			return nil, errors.New(m.Error)
		}
		return m.Result, nil
	case <-ctx.Done():
		_ = c.send(agentproto.Message{Type: agentproto.JobCancel, ID: id})
		return nil, errors.New("job cancelled or timed out; inspect the VM before retrying")
	}
}

// Tail streams a server's journal through its VM agent until ctx ends.
func (s *Service) Tail(ctx context.Context, host, server string) (<-chan string, error) {
	c := s.hub.get(host)
	if c == nil {
		return nil, errAgentOffline
	}
	if !idPattern.MatchString(server) {
		return nil, errors.New("invalid server ID")
	}
	id := newMessageID()
	ch := make(chan string, 512)
	c.mu.Lock()
	c.tails[id] = ch
	c.mu.Unlock()
	if err := c.send(agentproto.Message{Type: agentproto.TailStart, ID: id, Server: server}); err != nil {
		return nil, errAgentOffline
	}
	go func() {
		<-ctx.Done()
		_ = c.send(agentproto.Message{Type: agentproto.TailStop, ID: id})
		c.mu.Lock()
		if t, ok := c.tails[id]; ok {
			delete(c.tails, id)
			close(t)
		}
		c.mu.Unlock()
	}()
	return ch, nil
}

// NodeTransport carries Fleet node requests (agent API of one server) over the VM agent's
// connection. The request URL host is mcm-agent-<host>-<server>.
func (s *Service) NodeTransport() http.RoundTripper { return nodeTransport{s} }

type nodeTransport struct{ s *Service }

func (t nodeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	node := strings.TrimSuffix(strings.TrimPrefix(r.URL.Host, "mcm-agent-"), ":9081")
	t.s.nodeMu.Lock()
	target, ok := t.s.nodes[node]
	t.s.nodeMu.Unlock()
	if !ok {
		return nil, errAgentOffline
	}
	c := t.s.hub.get(target[0])
	if c == nil {
		return nil, errAgentOffline
	}
	var body []byte
	if r.Body != nil {
		var err error
		if body, err = io.ReadAll(io.LimitReader(r.Body, agentproto.MaxMessage/2)); err != nil {
			return nil, err
		}
	}
	header := map[string]string{}
	for _, k := range []string{"Content-Type", "If-Match", "If-None-Match", "X-Request-ID"} {
		if v := r.Header.Get(k); v != "" {
			header[k] = v
		}
	}
	id := newMessageID()
	done := make(chan agentproto.Message, 1)
	c.mu.Lock()
	c.waiting[id] = done
	c.mu.Unlock()
	if err := c.send(agentproto.Message{Type: agentproto.HTTPReq, ID: id, Server: target[1], HTTP: &agentproto.HTTPExchange{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Header: header, Body: body}}); err != nil {
		return nil, errAgentOffline
	}
	select {
	case m := <-done:
		if m.HTTP == nil {
			return nil, errors.New(firstNonEmpty(m.Error, "agent disconnected"))
		}
		resp := &http.Response{StatusCode: m.HTTP.Status, Status: http.StatusText(m.HTTP.Status), Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(m.HTTP.Body))), Request: r, ProtoMajor: 1, ProtoMinor: 1}
		for k, v := range m.HTTP.Header {
			resp.Header.Set(k, v)
		}
		return resp, nil
	case <-r.Context().Done():
		c.mu.Lock()
		delete(c.waiting, id)
		c.mu.Unlock()
		return nil, r.Context().Err()
	}
}

// NodeServer is the live description (platform, version, …) of a Fleet node's server, from its
// VM agent's latest state.
func (s *Service) NodeServer(node string) (agentproto.Server, bool) {
	s.nodeMu.Lock()
	target, ok := s.nodes[node]
	s.nodeMu.Unlock()
	if !ok {
		return agentproto.Server{}, false
	}
	st, ok := s.hub.state(target[0])
	if !ok {
		return agentproto.Server{}, false
	}
	for _, sv := range st.Servers {
		if sv.Server == target[1] {
			return sv, true
		}
	}
	return agentproto.Server{}, false
}
