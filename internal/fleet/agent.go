package fleet

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"time"
)

// VM agents (mcm-vm-agent) are installed once per VM over SSH and then replace SSH for every
// operation. Like a Jenkins inbound agent, the agent dials out to the Panel's agent endpoint over
// mutual TLS (a private CA kept in the encrypted vault) with a per-VM token, and keeps one
// WebSocket open. When the Panel has no address the VM can reach (MCM_AGENT_URL unset), the Panel
// holds an SSH reverse tunnel so the agent dials 127.0.0.1:<port> on its own VM instead.

// AgentAuthority is the vault-held private CA and the Panel's agent-endpoint certificate (PEM).
type AgentAuthority struct {
	CACert     string `json:"ca_cert"`
	CAKey      string `json:"ca_key"`
	ServerCert string `json:"server_cert"`
	ServerKey  string `json:"server_key"`
}

// AgentNode is the agent installed on one VM.
type AgentNode struct {
	Host      string    `json:"host"`
	Token     string    `json:"token"`
	Bridge    bool      `json:"bridge"`
	Installed time.Time `json:"installed"`
}

// AgentURL is the registered URL of a Fleet node <host>-<server>; requests to it travel over the
// VM agent's connection, never over the network to this name.
func AgentURL(node string) string          { return "https://mcm-agent-" + node + ":9081" }
func agentNode(host, server string) string { return host + "-" + server }

// panelName is the name on the Panel's agent-endpoint certificate; agents verify it whatever
// address they dial (a public URL or the reverse tunnel on loopback).
const panelName = "mcm-panel"

func agentClientName(host string) string { return "mcm-vm-agent-" + host }

func pemBlock(kind string, der []byte) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}))
}

func newKey() (*ecdsa.PrivateKey, string, error) {
	k, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		return nil, "", e
	}
	der, e := x509.MarshalPKCS8PrivateKey(k)
	return k, pemBlock("PRIVATE KEY", der), e
}

func serial() *big.Int {
	n, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	return n.Add(n, big.NewInt(1))
}

// authority returns the vault CA and the Panel endpoint certificate, creating them on first use.
// The caller holds Store.mu.
func (s *state) authority() (AgentAuthority, error) {
	a := s.Agent
	if a.CACert == "" {
		caKey, caKeyPEM, e := newKey()
		if e != nil {
			return AgentAuthority{}, e
		}
		now := time.Now()
		ca := &x509.Certificate{SerialNumber: serial(), Subject: pkix.Name{CommonName: "MineCManager Fleet agent CA"}, NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(10, 0, 0),
			IsCA: true, BasicConstraintsValid: true, MaxPathLenZero: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign}
		caDER, e := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
		if e != nil {
			return AgentAuthority{}, e
		}
		a = AgentAuthority{CACert: pemBlock("CERTIFICATE", caDER), CAKey: caKeyPEM}
	}
	if a.ServerCert == "" {
		var e error
		if a.ServerCert, a.ServerKey, e = a.issue(panelName, x509.ExtKeyUsageServerAuth); e != nil {
			return AgentAuthority{}, e
		}
	}
	s.Agent = a
	return a, nil
}

// issue signs a leaf certificate named name (also its DNS name for server certificates).
func (a AgentAuthority) issue(name string, usage x509.ExtKeyUsage) (certPEM, keyPEM string, err error) {
	caCert, caKey, err := a.parse()
	if err != nil {
		return "", "", err
	}
	k, keyPEM, err := newKey()
	if err != nil {
		return "", "", err
	}
	now := time.Now()
	t := &x509.Certificate{SerialNumber: serial(), Subject: pkix.Name{CommonName: name}, NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(2, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage}, BasicConstraintsValid: true}
	if usage == x509.ExtKeyUsageServerAuth {
		t.DNSNames = []string{name}
	}
	der, err := x509.CreateCertificate(rand.Reader, t, caCert, &k.PublicKey, caKey)
	return pemBlock("CERTIFICATE", der), keyPEM, err
}

func (a AgentAuthority) parse() (*x509.Certificate, any, error) {
	cb, _ := pem.Decode([]byte(a.CACert))
	kb, _ := pem.Decode([]byte(a.CAKey))
	if cb == nil || kb == nil {
		return nil, nil, errors.New("agent CA unavailable")
	}
	c, e := x509.ParseCertificate(cb.Bytes)
	if e != nil {
		return nil, nil, e
	}
	k, e := x509.ParsePKCS8PrivateKey(kb.Bytes)
	return c, k, e
}

// AgentTLS is the TLS configuration of the Panel's agent endpoint: the vault certificate, and
// client certificates required and verified against the vault CA. It is read per handshake, so an
// authority created after start-up is picked up.
func (s *Service) AgentTLS() *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS13, GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
		s.Store.mu.Lock()
		fresh := s.Store.data.Agent.ServerCert == ""
		a, e := s.Store.data.authority()
		if e == nil && fresh {
			e = s.Store.save()
		}
		s.Store.mu.Unlock()
		if e != nil {
			return nil, e
		}
		pair, e := tls.X509KeyPair([]byte(a.ServerCert), []byte(a.ServerKey))
		if e != nil {
			return nil, e
		}
		roots := x509.NewCertPool()
		roots.AppendCertsFromPEM([]byte(a.CACert))
		return &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{pair}, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert, NextProtos: []string{"http/1.1"}}, nil
	}}
}

// agentBundle is where the Panel finds mcm-vm-agent-linux-<arch> and, optionally,
// MineCManagerBridge.jar to ship to VMs (MCM_AGENT_BUNDLE).
func agentBundle() string { return os.Getenv("MCM_AGENT_BUNDLE") }

var goArch = map[string]string{"x86_64": "amd64", "amd64": "amd64", "aarch64": "arm64", "arm64": "arm64"}

func readBundle(name string, limit int64) ([]byte, error) {
	dir := agentBundle()
	if dir == "" {
		return nil, os.ErrNotExist
	}
	p := filepath.Join(dir, name)
	info, e := os.Stat(p)
	if e != nil {
		return nil, e
	}
	if info.Size() > limit {
		return nil, errors.New(name + " is too large")
	}
	return os.ReadFile(p)
}

// bridgeRelease matches the Paper releases the bundled bridge plugin supports: 1.21.x (Java 21)
// and the year-numbered releases from 26.x (Java 25). The jar is Java 21 bytecode built against the
// 1.21 API; CI also compiles it against the 26.x API.
var bridgeRelease = regexp.MustCompile(`^(?:1\.21(?:\.[0-9]+)?|2[6-9](?:\.[0-9]+){1,2})$`)

// TunnelPort is where the agent dials on its own VM when the Panel holds a reverse tunnel.
const TunnelPort = 47811

// agentPanelURL is the address agents dial: MCM_AGENT_URL, or the reverse tunnel on loopback.
func (s *Service) agentPanelURL() string {
	if s.AgentURL != "" {
		return s.AgentURL
	}
	return "https://127.0.0.1:" + strconv.Itoa(TunnelPort)
}

// prepareAgentInstall adds the agent binary, credentials and bridge to a vm-agent-install job's
// input at dispatch only, so they are never stored in the job record.
func (s *Service) prepareAgentInstall(ctx context.Context, h Host, input map[string]any) (AgentNode, error) {
	logf(ctx, "อ่านสถาปัตยกรรม CPU ของ VM")
	raw, e := s.Runner.Run(ctx, h, map[string]any{"action": "metrics"})
	if e != nil {
		return AgentNode{}, e
	}
	var probe struct {
		Arch    string `json:"arch"`
		Servers []struct {
			Server, Platform, Version string
		} `json:"servers"`
	}
	_ = json.Unmarshal(raw, &probe)
	arch := goArch[probe.Arch]
	if arch == "" {
		return AgentNode{}, errors.New("unsupported VM architecture " + probe.Arch + "; amd64 or arm64 required")
	}
	binary, e := readBundle("mcm-vm-agent-linux-"+arch, 64<<20)
	if e != nil {
		return AgentNode{}, errors.New("this Panel build has no mcm-vm-agent for " + arch + " (MCM_AGENT_BUNDLE)")
	}
	s.Store.mu.Lock()
	a, e := s.Store.data.authority()
	if e == nil {
		e = s.Store.save() // keep the CA even if this install fails
	}
	existing := s.Store.data.Agents[h.ID]
	s.Store.mu.Unlock()
	if e != nil {
		return AgentNode{}, e
	}
	cert, key, e := a.issue(agentClientName(h.ID), x509.ExtKeyUsageClientAuth)
	if e != nil {
		return AgentNode{}, e
	}
	token := existing.Token
	if len(token) != 64 {
		b := make([]byte, 32)
		_, _ = rand.Read(b)
		token = hex.EncodeToString(b)
	}
	sum := sha256.Sum256(binary)
	input["host"], input["panel_url"] = h.ID, s.agentPanelURL()
	input["agent"], input["agent_sha256"] = base64.StdEncoding.EncodeToString(binary), hex.EncodeToString(sum[:])
	input["ca_pem"], input["cert_pem"], input["key_pem"], input["token"] = a.CACert, cert, key, token
	n := AgentNode{Host: h.ID, Token: token}
	fits := false
	for _, sv := range probe.Servers {
		fits = fits || sv.Platform == "paper" && bridgeRelease.MatchString(sv.Version)
	}
	if jar, e := readBundle("MineCManagerBridge.jar", 16<<20); e == nil && fits {
		bsum := sha256.Sum256(jar)
		input["bridge"], input["bridge_sha256"] = base64.StdEncoding.EncodeToString(jar), hex.EncodeToString(bsum[:])
		n.Bridge = true
	}
	logf(ctx, "ออก certificate ของ %s จาก CA ใน vault (ไม่แสดง key / token) · agent จะต่อไปที่ %s", agentClientName(h.ID), s.agentPanelURL())
	return n, nil
}

// agentInstalled records the VM's agent, opens its reverse tunnel when needed and waits for it
// to connect.
func (s *Service) agentInstalled(ctx context.Context, n AgentNode) error {
	n.Installed = time.Now().UTC()
	s.Store.mu.Lock()
	if s.Store.data.Agents == nil {
		s.Store.data.Agents = map[string]AgentNode{}
	}
	s.Store.data.Agents[n.Host] = n
	e := s.Store.save()
	s.Store.mu.Unlock()
	if e != nil {
		return e
	}
	s.hub.drop(n.Host) // a reinstall replaces the token: the old connection must reconnect
	s.ensureTunnels()
	logf(ctx, "รอ agent ต่อเข้ามา (สูงสุด 45 วินาที)")
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		if c := s.hub.get(n.Host); c != nil {
			logf(ctx, "agent ของ %s ต่อเข้ามาแล้ว (%s, %s)", n.Host, c.hello.Version, c.hello.Arch)
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return errors.New("agent installed but has not connected; check that the VM can reach " + s.agentPanelURL())
}

// tunnels keeps one SSH reverse tunnel per VM with an agent when MCM_AGENT_URL is unset.
type tunnels struct {
	mu      sync.Mutex
	running map[string]context.CancelFunc
}

// ensureTunnels starts tunnels for VMs with agents and stops those whose VM is gone.
func (s *Service) ensureTunnels() {
	if s.AgentURL != "" || s.AgentListen == "" {
		return
	}
	s.Store.mu.Lock()
	want := map[string]bool{}
	for host := range s.Store.data.Agents {
		if _, ok := s.Store.data.Hosts[host]; ok {
			want[host] = true
		}
	}
	s.Store.mu.Unlock()
	s.tunnels.mu.Lock()
	defer s.tunnels.mu.Unlock()
	if s.tunnels.running == nil {
		s.tunnels.running = map[string]context.CancelFunc{}
	}
	for host, stop := range s.tunnels.running {
		if !want[host] {
			stop()
			delete(s.tunnels.running, host)
		}
	}
	for host := range want {
		if s.tunnels.running[host] == nil {
			ctx, cancel := context.WithCancel(context.Background())
			s.tunnels.running[host] = cancel
			go s.holdTunnel(ctx, host)
		}
	}
}

// holdTunnel keeps VM 127.0.0.1:TunnelPort forwarded to the Panel's agent endpoint, reconnecting.
func (s *Service) holdTunnel(ctx context.Context, host string) {
	wait := 2 * time.Second
	for ctx.Err() == nil {
		s.Store.mu.Lock()
		h, ok := s.Store.data.Hosts[host]
		s.Store.mu.Unlock()
		if !ok {
			return
		}
		dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		c, _, e := connect(dctx, h)
		cancel()
		if e == nil {
			if l, le := c.Listen("tcp", "127.0.0.1:"+strconv.Itoa(TunnelPort)); le == nil {
				wait = 2 * time.Second
				stop := make(chan struct{})
				go func() {
					select {
					case <-ctx.Done():
					case <-stop:
					}
					c.Close()
				}()
				// Keepalives detect a dead SSH connection; the listener then fails and we redial.
				go func() {
					t := time.NewTicker(30 * time.Second)
					defer t.Stop()
					for {
						select {
						case <-stop:
							return
						case <-t.C:
							if _, _, e := c.SendRequest("keepalive@minecmanager", true, nil); e != nil {
								c.Close()
								return
							}
						}
					}
				}()
				for {
					in, ae := l.Accept()
					if ae != nil {
						break
					}
					go s.pipeToAgentEndpoint(in)
				}
				close(stop)
			} else {
				log.Printf("fleet: reverse tunnel on %s refused: %v", host, le)
			}
			c.Close()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(wait*2, time.Minute)
	}
}

func (s *Service) pipeToAgentEndpoint(in net.Conn) {
	defer in.Close()
	out, e := net.DialTimeout("tcp", s.AgentListen, 10*time.Second)
	if e != nil {
		return
	}
	defer out.Close()
	go func() { io.Copy(out, in); out.Close() }()
	io.Copy(in, out)
}
