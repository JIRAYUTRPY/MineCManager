package fleet

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JIRAYUTRPY/MineCManager/internal/agentproto"
)

func TestAgentAuthorityIssuesVerifiableCerts(t *testing.T) {
	var st state
	a, e := st.authority()
	if e != nil || a.CACert == "" || a.ServerCert == "" {
		t.Fatal(e)
	}
	if again, _ := st.authority(); again.CACert != a.CACert || again.ServerCert != a.ServerCert {
		t.Fatal("authority regenerated")
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(a.CACert))
	verify := func(pemText, name string, usage x509.ExtKeyUsage) error {
		block, _ := pem.Decode([]byte(pemText))
		cert, e := x509.ParseCertificate(block.Bytes)
		if e != nil {
			return e
		}
		_, e = cert.Verify(x509.VerifyOptions{Roots: roots, DNSName: name, KeyUsages: []x509.ExtKeyUsage{usage}})
		return e
	}
	if e := verify(a.ServerCert, panelName, x509.ExtKeyUsageServerAuth); e != nil {
		t.Fatal("panel cert", e)
	}
	client, _, _ := a.issue(agentClientName("game"), x509.ExtKeyUsageClientAuth)
	if e := verify(client, "", x509.ExtKeyUsageClientAuth); e != nil {
		t.Fatal("agent client cert", e)
	}
}

// fakeAgent dials the hub like mcm-vm-agent and answers jobs, tails and HTTP requests.
type fakeAgent struct {
	conn *agentproto.Conn
	jobs chan agentproto.Message
}

func dialAgent(t *testing.T, url string, input map[string]any, host, token string) (*fakeAgent, error) {
	t.Helper()
	pair, e := tls.X509KeyPair([]byte(input["cert_pem"].(string)), []byte(input["key_pem"].(string)))
	if e != nil {
		t.Fatal(e)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(input["ca_pem"].(string)))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, e := agentproto.Dial(ctx, url+agentproto.Path, &tls.Config{RootCAs: roots, Certificates: []tls.Certificate{pair}, ServerName: panelName}, http.Header{"Authorization": {"Bearer " + token}, "X-Mcm-Host": {host}})
	if e != nil {
		return nil, e
	}
	a := &fakeAgent{conn: c, jobs: make(chan agentproto.Message, 8)}
	_ = c.WriteMessage(agentproto.Message{Type: agentproto.Hello, Hello: &agentproto.HelloInfo{Version: "test", Arch: "x86_64"}})
	go func() {
		for {
			m, e := c.ReadMessage(10 * time.Second)
			if e != nil {
				return
			}
			switch m.Type {
			case agentproto.JobRun:
				a.jobs <- m
				c.WriteMessage(agentproto.Message{Type: agentproto.JobLog, ID: m.ID, Text: "agent step for " + m.Input["action"].(string)})
				c.WriteMessage(agentproto.Message{Type: agentproto.JobDone, ID: m.ID, Result: json.RawMessage(`{"ok":true}`)})
			case agentproto.TailStart:
				c.WriteMessage(agentproto.Message{Type: agentproto.TailLine, ID: m.ID, Text: "[INFO] Done (1.0s)! for " + m.Server})
			case agentproto.HTTPReq:
				c.WriteMessage(agentproto.Message{Type: agentproto.HTTPRes, ID: m.ID, HTTP: &agentproto.HTTPExchange{Status: 200, Header: map[string]string{"Content-Type": "application/json"}, Body: []byte(`{"state":"active","server":"` + m.Server + `","path":"` + m.HTTP.Path + `"}`)}})
			}
		}
	}()
	return a, nil
}

func TestVMAgentInstallConnectRunTailAndNodes(t *testing.T) {
	s, r := fixture(t)
	addHost(t, s)
	s.RequireAgent = true
	bundle := t.TempDir()
	os.WriteFile(filepath.Join(bundle, "mcm-vm-agent-linux-amd64"), []byte("vm-agent"), 0o755)
	t.Setenv("MCM_AGENT_BUNDLE", bundle)
	r.metrics = `{"arch":"x86_64","servers":[{"server":"survival","platform":"paper","version":"1.21.6"}]}`
	var regMu sync.Mutex
	registered := map[string]string{}
	s.OnAgent = func(node, url string) error { regMu.Lock(); registered[node] = url; regMu.Unlock(); return nil }
	inputs := make(chan map[string]any, 4)
	s.Runner = capture{r, inputs}
	endpoint := httptest.NewUnstartedServer(http.HandlerFunc(s.ServeAgent))
	endpoint.TLS = s.AgentTLS()
	endpoint.StartTLS()
	defer endpoint.Close()
	s.AgentURL = endpoint.URL

	// Before an agent: everything but the install is refused.
	if w := call(s, "POST", "jobs", `{"host":"game","action":"metrics"}`); w.Code != 409 || !strings.Contains(w.Body.String(), "agent") {
		t.Fatal(w.Code, w.Body)
	}
	if w := call(s, "POST", "jobs", `{"host":"game","action":"vm-agent-install","input":{"token":"client-chosen"}}`); w.Code != 202 {
		t.Fatal(w.Code, w.Body)
	}
	installed := make(chan struct{})
	go func() { s.tick(context.Background()); close(installed) }()
	var input map[string]any
	for input == nil {
		select {
		case in := <-inputs:
			if in["action"] == "vm-agent-install" {
				input = in
			}
		case <-time.After(5 * time.Second):
			t.Fatal("install never reached the VM")
		}
	}
	if input == nil || len(input["token"].(string)) != 64 || input["panel_url"] != endpoint.URL || input["host"] != "game" {
		t.Fatal("install input", input["panel_url"], input["host"])
	}
	token := input["token"].(string)
	// A wrong token or another VM's identity is refused.
	if _, e := dialAgent(t, endpoint.URL, input, "game", strings.Repeat("0", 64)); e == nil {
		t.Fatal("wrong token accepted")
	}
	if _, e := dialAgent(t, endpoint.URL, input, "other", token); e == nil {
		t.Fatal("certificate for game accepted as another VM")
	}
	agent, e := dialAgent(t, endpoint.URL, input, "game", token)
	if e != nil {
		t.Fatal(e)
	}
	<-installed
	if j := s.Store.data.Jobs[len(s.Store.data.Jobs)-1]; j.Status != "succeeded" {
		t.Fatal(j.Status, j.Error)
	}
	raw, _ := json.Marshal(s.Store.data.Jobs)
	if strings.Contains(string(raw), token) {
		t.Fatal("token stored in the job record")
	}

	// Live state makes the VM online and registers its servers as nodes.
	agent.conn.WriteMessage(agentproto.Message{Type: agentproto.StateMsg, State: &agentproto.State{At: time.Now(), Metrics: agentproto.Metrics{CPUCount: 4}, Servers: []agentproto.Server{{Server: "survival", Platform: "paper", Version: "1.21.6", Active: true}}}})
	waitFor(t, func() bool {
		regMu.Lock()
		defer regMu.Unlock()
		return registered["game-survival"] == AgentURL("game-survival")
	})
	w := call(s, "GET", "status", "")
	if !strings.Contains(w.Body.String(), `"connected":true`) || !strings.Contains(w.Body.String(), `"cpu_count":4`) || strings.Contains(w.Body.String(), token) {
		t.Fatal(w.Body)
	}

	// Jobs run through the agent, its log streams into the job console.
	if w := call(s, "POST", "jobs", `{"host":"game","action":"metrics"}`); w.Code != 202 {
		t.Fatal(w.Code, w.Body)
	}
	s.tick(context.Background())
	j := s.Store.data.Jobs[len(s.Store.data.Jobs)-1]
	if j.Status != "succeeded" || string(j.Result) != `{"ok":true}` || len(inputs) != 0 {
		t.Fatal("job did not run through the agent", j.Status, j.Error, len(inputs))
	}
	if p := readLog(t, s, j.ID, "0", "admin"); !strings.Contains(joinLines(p), "agent step for metrics") {
		t.Fatal(joinLines(p))
	}

	// Live server log.
	ctx, cancel := context.WithCancel(context.Background())
	lines, e := s.Tail(ctx, "game", "survival")
	if e != nil {
		t.Fatal(e)
	}
	select {
	case l := <-lines:
		if !strings.Contains(l, "Done") {
			t.Fatal(l)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no tail line")
	}
	cancel()

	// Node requests (plugins/config/…) travel over the agent connection.
	client := &http.Client{Transport: s.NodeTransport()}
	resp, e := client.Get(AgentURL("game-survival") + "/v1/status")
	if e != nil {
		t.Fatal(e)
	}
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"server":"survival"`) || !strings.Contains(string(body), `"path":"/v1/status"`) {
		t.Fatal(resp.StatusCode, string(body))
	}

	// When the agent drops, the VM goes offline and new jobs are refused.
	agent.conn.Close()
	waitFor(t, func() bool { return s.hub.get("game") == nil })
	if w := call(s, "POST", "jobs", `{"host":"game","action":"metrics"}`); w.Code != 409 {
		t.Fatal("job accepted for an offline agent", w.Code)
	}
	if w := call(s, "GET", "status", ""); !strings.Contains(w.Body.String(), `"state":"offline"`) {
		t.Fatal(w.Body)
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for i := 0; i < 250; i++ {
		if ok() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("condition not reached")
}

func joinLines(p logPage) string {
	var b strings.Builder
	for _, l := range p.Lines {
		b.WriteString(l.Text + "\n")
	}
	return b.String()
}

// capture forwards to a runner and reports a copy of every input it was given.
type capture struct {
	Runner
	seen chan map[string]any
}

func (c capture) Run(ctx context.Context, h Host, q map[string]any) (json.RawMessage, error) {
	cp := map[string]any{}
	for k, v := range q {
		cp[k] = v
	}
	c.seen <- cp
	return c.Runner.Run(ctx, h, q)
}

func TestEventsStreamStatusAndJobs(t *testing.T) {
	s, _ := fixture(t)
	addHost(t, s)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.Handle(w, r, "admin") }))
	defer srv.Close()
	resp, e := http.Get(srv.URL + "/v1/fleet/events")
	if e != nil || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatal(e, resp.Header)
	}
	defer resp.Body.Close()
	buf := make([]byte, 64<<10)
	read := func(want string) {
		t.Helper()
		var got strings.Builder
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) && !strings.Contains(got.String(), want) {
			n, _ := resp.Body.Read(buf)
			got.Write(buf[:n])
		}
		if !strings.Contains(got.String(), want) {
			t.Fatalf("no %q in %s", want, got.String())
		}
	}
	read("event: status")
	// A new job is pushed without the browser asking.
	call(s, "POST", "jobs", `{"host":"game","action":"metrics"}`)
	read(`"action":"metrics"`)
}
