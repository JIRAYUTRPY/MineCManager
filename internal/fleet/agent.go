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
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// Agent nodes for Fleet servers. The Panel installs mcm-agent on a Fleet VM over the pinned SSH
// connection and reaches it the same way: the agent listens on 127.0.0.1:9081 only, and the Panel
// dials it through an SSH tunnel, so no port is opened on the VM. Mutual TLS (a private CA kept in
// the encrypted vault) and a per-node bearer token still protect every request end to end.

// AgentAuthority is the vault-held private CA and the Panel's client certificate (PEM).
type AgentAuthority struct {
	CACert     string `json:"ca_cert"`
	CAKey      string `json:"ca_key"`
	ClientCert string `json:"client_cert"`
	ClientKey  string `json:"client_key"`
}

// AgentNode is the agent installed on one VM (one agent per VM, managing one Fleet server).
type AgentNode struct {
	Node      string    `json:"node"`
	Host      string    `json:"host"`
	Server    string    `json:"server"`
	Token     string    `json:"token"`
	Bridge    bool      `json:"bridge"`
	Installed time.Time `json:"installed"`
}

// AgentURL is the address the Panel uses for a node; its host is a name only the tunnel resolves.
func AgentURL(node string) string          { return "https://" + agentName(node) + ":9081" }
func agentName(node string) string         { return "mcm-agent-" + node }
func agentNode(host, server string) string { return host + "-" + server }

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

// authority returns the vault CA, creating it and the Panel client certificate on first use.
// The caller holds Store.mu.
func (s *state) authority() (AgentAuthority, error) {
	if s.Agent.CACert != "" {
		return s.Agent, nil
	}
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
	a := AgentAuthority{CACert: pemBlock("CERTIFICATE", caDER), CAKey: caKeyPEM}
	if a.ClientCert, a.ClientKey, e = a.issue("mcm-panel", x509.ExtKeyUsageClientAuth); e != nil {
		return AgentAuthority{}, e
	}
	s.Agent = a
	return a, nil
}

// issue signs a leaf certificate; a server certificate names only the tunnel host name.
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

// AgentBundle is where the Panel finds mcm-agent-linux-<arch> and, optionally,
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

// bridgeRelease matches the Paper releases the bundled bridge plugin supports (api-version 1.21).
var bridgeRelease = regexp.MustCompile(`^1\.21(?:\.[0-9]+)?$`)

// prepareAgentInstall adds the agent binary, credentials and optional bridge to a job's input,
// at dispatch time only, so they are never stored in the job record. It returns the node record
// to save once the VM reports success.
func (s *Service) prepareAgentInstall(ctx context.Context, h Host, input map[string]any) (AgentNode, error) {
	server, _ := input["server"].(string)
	if !idPattern.MatchString(server) {
		return AgentNode{}, errors.New("invalid server ID")
	}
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
	var platform, version string
	for _, sv := range probe.Servers {
		if sv.Server == server {
			platform, version = sv.Platform, sv.Version
		}
	}
	if platform == "" {
		return AgentNode{}, errors.New("server " + server + " is not installed on this VM")
	}
	binary, e := readBundle("mcm-agent-linux-"+arch, 64<<20)
	if e != nil {
		return AgentNode{}, errors.New("this Panel build has no mcm-agent for " + arch + " (MCM_AGENT_BUNDLE)")
	}
	node := agentNode(h.ID, server)
	s.Store.mu.Lock()
	a, e := s.Store.data.authority()
	existing, had := s.Store.data.Agents[h.ID]
	if e == nil && !had {
		e = s.Store.save() // keep the CA even if this install fails
	}
	s.Store.mu.Unlock()
	if e != nil {
		return AgentNode{}, e
	}
	if had && existing.Server != server {
		return AgentNode{}, errors.New("this VM's agent already manages " + existing.Server + "; one agent per VM")
	}
	cert, key, e := a.issue(agentName(node), x509.ExtKeyUsageServerAuth)
	if e != nil {
		return AgentNode{}, e
	}
	token := existing.Token
	if token == "" {
		b := make([]byte, 32)
		_, _ = rand.Read(b)
		token = hex.EncodeToString(b)
	}
	sum := sha256.Sum256(binary)
	input["agent"] = base64.StdEncoding.EncodeToString(binary)
	input["agent_sha256"] = hex.EncodeToString(sum[:])
	input["ca_pem"], input["cert_pem"], input["key_pem"], input["token"] = a.CACert, cert, key, token
	n := AgentNode{Node: node, Host: h.ID, Server: server, Token: token}
	switch {
	case platform != "paper" || !bridgeRelease.MatchString(version):
		logf(ctx, "ข้าม Paper bridge: รองรับเฉพาะ Paper 1.21.x (server นี้เป็น %s %s) · หน้าผู้เล่นและ inventory จะใช้ไม่ได้", platform, version)
	default:
		if jar, e := readBundle("MineCManagerBridge.jar", 16<<20); e == nil {
			bsum := sha256.Sum256(jar)
			input["bridge"], input["bridge_sha256"] = base64.StdEncoding.EncodeToString(jar), hex.EncodeToString(bsum[:])
			n.Bridge = true
		} else {
			logf(ctx, "ข้าม Paper bridge: Panel build นี้ไม่มี MineCManagerBridge.jar")
		}
	}
	logf(ctx, "ออก certificate ของ %s จาก CA ใน vault (ไม่แสดง key / token)", agentName(node))
	return n, nil
}

// agentInstalled records a node after the VM reports a successful install and registers it.
func (s *Service) agentInstalled(n AgentNode) error {
	n.Installed = time.Now().UTC()
	s.Store.mu.Lock()
	if s.Store.data.Agents == nil {
		s.Store.data.Agents = map[string]AgentNode{}
	}
	s.Store.data.Agents[n.Host] = n
	e := s.Store.save()
	s.Store.mu.Unlock()
	s.dropTunnel(n.Host)
	if e == nil && s.OnAgent != nil {
		e = s.OnAgent(n.Node, AgentURL(n.Node))
	}
	return e
}

func (s *Service) agentByNode(node string) (AgentNode, Host, bool) {
	s.Store.mu.Lock()
	defer s.Store.mu.Unlock()
	for _, n := range s.Store.data.Agents {
		if n.Node == node {
			h, ok := s.Store.data.Hosts[n.Host]
			return n, h, ok
		}
	}
	return AgentNode{}, Host{}, false
}

// AgentToken is the bearer token for a Fleet agent node ("" when unknown).
func (s *Service) AgentToken(node string) string {
	n, _, _ := s.agentByNode(node)
	return n.Token
}

type tunnels struct {
	mu      sync.Mutex
	clients map[string]*ssh.Client
	http    *http.Client
}

func (s *Service) dropTunnel(host string) {
	s.tunnels.mu.Lock()
	defer s.tunnels.mu.Unlock()
	if c := s.tunnels.clients[host]; c != nil {
		c.Close()
		delete(s.tunnels.clients, host)
	}
}

// dialAgent opens a connection to a node's agent (127.0.0.1:9081 on its VM) through SSH.
func (s *Service) dialAgent(ctx context.Context, addr string) (net.Conn, error) {
	name, _, e := net.SplitHostPort(addr)
	if e != nil || !strings.HasPrefix(name, "mcm-agent-") {
		return nil, errors.New("not a Fleet agent address")
	}
	n, h, ok := s.agentByNode(strings.TrimPrefix(name, "mcm-agent-"))
	if !ok {
		return nil, errors.New("unknown Fleet agent node")
	}
	for attempt := 0; attempt < 2; attempt++ {
		s.tunnels.mu.Lock()
		c := s.tunnels.clients[n.Host]
		s.tunnels.mu.Unlock()
		if c == nil {
			if c, _, e = connect(ctx, h); e != nil {
				return nil, e
			}
			s.tunnels.mu.Lock()
			if s.tunnels.clients == nil {
				s.tunnels.clients = map[string]*ssh.Client{}
			}
			if old := s.tunnels.clients[n.Host]; old != nil {
				c.Close()
				c = old
			} else {
				s.tunnels.clients[n.Host] = c
			}
			s.tunnels.mu.Unlock()
		}
		conn, e := c.DialContext(ctx, "tcp", "127.0.0.1:9081")
		if e == nil {
			return conn, nil
		}
		s.dropTunnel(n.Host) // a stale SSH connection: redial once
	}
	return nil, errors.New("agent on VM is not reachable through SSH")
}

// AgentClient is the HTTP client for Fleet agent nodes: SSH-tunnelled, mutual TLS with the vault CA.
func (s *Service) AgentClient() (*http.Client, error) {
	s.Store.mu.Lock()
	a := s.Store.data.Agent
	s.Store.mu.Unlock()
	if a.CACert == "" {
		return nil, errors.New("no Fleet agent has been installed")
	}
	s.tunnels.mu.Lock()
	defer s.tunnels.mu.Unlock()
	if s.tunnels.http != nil {
		return s.tunnels.http, nil
	}
	pair, e := tls.X509KeyPair([]byte(a.ClientCert), []byte(a.ClientKey))
	if e != nil {
		return nil, e
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(a.CACert))
	tr := &http.Transport{
		DialContext:           func(ctx context.Context, _, addr string) (net.Conn, error) { return s.dialAgent(ctx, addr) },
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{pair}},
		ResponseHeaderTimeout: 10 * time.Minute,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConnsPerHost:   2,
	}
	s.tunnels.http = &http.Client{Transport: tr, Timeout: 10 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return s.tunnels.http, nil
}
