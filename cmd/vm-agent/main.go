// mcm-vm-agent is the Fleet VM agent: one per VM, running as root, dialling out to the Panel like a
// Jenkins inbound agent. Over one WebSocket (mutual TLS + token) it streams live state, runs Fleet
// jobs with the same control program SSH used (remote.py), tails server journals, and serves each
// Minecraft server's agent API in-process. The Panel never opens a port on the VM.
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"log"
	"math"
	"net/http"
	"os"
	"time"

	"github.com/JIRAYUTRPY/MineCManager/internal/agentproto"
)

var version = "dev"

type config struct {
	PanelURL string `json:"panel_url"`
	Host     string `json:"host"`
	Token    string `json:"token"`
	CA       string `json:"ca"`
	Cert     string `json:"cert"`
	Key      string `json:"key"`
}

func loadConfig(path string) (config, *tls.Config, error) {
	var c config
	b, err := os.ReadFile(path)
	if err != nil {
		return c, nil, err
	}
	if err = json.Unmarshal(b, &c); err != nil {
		return c, nil, err
	}
	if c.PanelURL == "" || len(c.Token) < 32 || c.Host == "" {
		return c, nil, errors.New("panel_url, host and token are required")
	}
	pair, err := tls.LoadX509KeyPair(c.Cert, c.Key)
	if err != nil {
		return c, nil, err
	}
	ca, err := os.ReadFile(c.CA)
	if err != nil {
		return c, nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return c, nil, errors.New("invalid CA certificate")
	}
	// The Panel's agent endpoint presents a certificate for the name "mcm-panel" from the same CA,
	// whatever address the agent dials (a public URL or the SSH reverse tunnel on loopback).
	return c, &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{pair}, ServerName: "mcm-panel"}, nil
}

func main() {
	path := flag.String("config", "/etc/mcm-agent/agent.json", "agent configuration")
	flag.Parse()
	cfg, tlsCfg, err := loadConfig(*path)
	if err != nil {
		log.Fatal(err)
	}
	a := newAgent(cfg)
	for attempt := 0; ; attempt++ {
		started := time.Now()
		err := a.session(tlsCfg)
		if time.Since(started) > time.Minute {
			attempt = 0 // a session that lived a while resets the backoff
		}
		wait := time.Duration(math.Min(30, math.Pow(2, float64(attempt)))) * time.Second
		log.Printf("disconnected from Panel (%v); retrying in %s", err, wait)
		time.Sleep(wait)
	}
}

type agent struct {
	cfg     config
	servers *serverAPIs
	jobs    *registry
	tails   *registry
}

func newAgent(cfg config) *agent {
	return &agent{cfg: cfg, servers: newServerAPIs(), jobs: newRegistry(), tails: newRegistry()}
}

// session holds one connection until it drops.
func (a *agent) session(tlsCfg *tls.Config) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	conn, err := agentproto.Dial(ctx, a.cfg.PanelURL+agentproto.Path, tlsCfg, http.Header{"Authorization": {"Bearer " + a.cfg.Token}, "X-Mcm-Host": {a.cfg.Host}})
	cancel()
	if err != nil {
		return err
	}
	defer conn.Close()
	host, _ := os.Hostname()
	if err := conn.WriteMessage(agentproto.Message{Type: agentproto.Hello, Hello: &agentproto.HelloInfo{Version: version, Arch: arch(), Hostname: host}}); err != nil {
		return err
	}
	log.Printf("connected to Panel as %s", a.cfg.Host)
	live, stop := context.WithCancel(context.Background())
	defer stop()
	defer a.jobs.cancelAll() // jobs never outlive the session that started them
	defer a.tails.cancelAll()
	go a.publishState(live, conn)
	go func() {
		t := time.NewTicker(20 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-live.Done():
				return
			case <-t.C:
				if conn.Ping() != nil {
					return
				}
			}
		}
	}()
	for {
		m, err := conn.ReadMessage(70 * time.Second)
		if err != nil {
			return err
		}
		switch m.Type {
		case agentproto.JobRun:
			go a.runJob(live, conn, m)
		case agentproto.JobCancel:
			a.jobs.cancel(m.ID)
		case agentproto.TailStart:
			go a.tail(live, conn, m)
		case agentproto.TailStop:
			a.tails.cancel(m.ID)
		case agentproto.HTTPReq:
			go a.serveHTTP(conn, m)
		}
	}
}

// publishState sends the VM's state every 2 s when it changed, and at least every 10 s.
func (a *agent) publishState(ctx context.Context, conn *agentproto.Conn) {
	var last []byte
	lastSent := time.Time{}
	sampler := newCPUSampler()
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		st := agentproto.State{At: time.Now().UTC(), Metrics: collectMetrics(sampler), Servers: collectServers()}
		key, _ := json.Marshal(struct {
			M agentproto.Metrics
			S []agentproto.Server
		}{roundMetrics(st.Metrics), st.Servers})
		if string(key) != string(last) || time.Since(lastSent) >= 10*time.Second {
			if conn.WriteMessage(agentproto.Message{Type: agentproto.StateMsg, State: &st}) != nil {
				return
			}
			last, lastSent = key, time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func randomToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// lines calls f for each line of r until EOF.
func lines(r *bufio.Reader, f func(string)) {
	for {
		s, err := r.ReadString('\n')
		if len(s) > 0 {
			f(trimNewline(s))
		}
		if err != nil {
			return
		}
	}
}
func trimNewline(s string) string {
	for len(s) > 0 && (s[len(s)-1] == '\n' || s[len(s)-1] == '\r') {
		s = s[:len(s)-1]
	}
	return s
}
