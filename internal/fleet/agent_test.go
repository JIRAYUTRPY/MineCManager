package fleet

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestAgentAuthorityIssuesVerifiableServerAndClientCerts(t *testing.T) {
	var st state
	a, e := st.authority()
	if e != nil || a.CACert == "" || a.ClientCert == "" {
		t.Fatal(e)
	}
	if again, _ := st.authority(); again.CACert != a.CACert {
		t.Fatal("CA regenerated")
	}
	certPEM, _, e := a.issue(agentName("game-survival"), x509.ExtKeyUsageServerAuth)
	if e != nil {
		t.Fatal(e)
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
	if e := verify(certPEM, "mcm-agent-game-survival", x509.ExtKeyUsageServerAuth); e != nil {
		t.Fatal("server cert", e)
	}
	if e := verify(certPEM, "mcm-agent-other", x509.ExtKeyUsageServerAuth); e == nil {
		t.Fatal("server cert accepted for another node")
	}
	if e := verify(a.ClientCert, "", x509.ExtKeyUsageClientAuth); e != nil {
		t.Fatal("client cert", e)
	}
}

// sshTunnelServer accepts password logins and forwards every direct-tcpip channel to target.
func sshTunnelServer(t *testing.T, target string) (port int, fingerprint string) {
	t.Helper()
	_, private, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(private)
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { l.Close() })
	cfg := &ssh.ServerConfig{PasswordCallback: func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) { return nil, nil }}
	cfg.AddHostKey(signer)
	go func() {
		for {
			conn, e := l.Accept()
			if e != nil {
				return
			}
			go func() {
				_, chans, reqs, e := ssh.NewServerConn(conn, cfg)
				if e != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for nc := range chans {
					var dest struct {
						Host       string
						Port       uint32
						OriginHost string
						OriginPort uint32
					}
					if nc.ChannelType() != "direct-tcpip" || ssh.Unmarshal(nc.ExtraData(), &dest) != nil || dest.Host != "127.0.0.1" || dest.Port != 9081 {
						nc.Reject(ssh.Prohibited, "only the agent port")
						continue
					}
					ch, rq, e := nc.Accept()
					if e != nil {
						continue
					}
					go ssh.DiscardRequests(rq)
					up, e := net.Dial("tcp", target)
					if e != nil {
						ch.Close()
						continue
					}
					go func() { io.Copy(up, ch); up.Close() }()
					go func() { io.Copy(ch, up); ch.Close() }()
				}
			}()
		}
	}()
	port, _ = strconv.Atoi(strings.Split(l.Addr().String(), ":")[1])
	return port, ssh.FingerprintSHA256(signer.PublicKey())
}

func TestAgentInstallRegistersNodeAndTunnelReachesAgent(t *testing.T) {
	s, r := fixture(t)
	addHost(t, s)
	bundle := t.TempDir()
	os.WriteFile(filepath.Join(bundle, "mcm-agent-linux-amd64"), []byte("agent-binary"), 0o755)
	t.Setenv("MCM_AGENT_BUNDLE", bundle)
	r.metrics = `{"arch":"x86_64","servers":[{"server":"survival","platform":"paper","version":"1.21.6"}]}`
	var registered [2]string
	s.OnAgent = func(node, url string) error { registered = [2]string{node, url}; return nil }
	if w := call(s, "POST", "jobs", `{"host":"game","action":"agent-install","input":{"server":"survival","token":"client-chosen"}}`); w.Code != 202 {
		t.Fatal(w.Code, w.Body)
	}
	s.tick(context.Background())
	if j := s.Store.data.Jobs[len(s.Store.data.Jobs)-1]; j.Status != "succeeded" {
		t.Fatal(j.Status, j.Error)
	}
	// The VM received credentials and the binary; the client could not choose the token.
	tok, _ := r.input["token"].(string)
	if len(tok) != 64 || r.input["agent"] == nil || !strings.HasPrefix(r.input["key_pem"].(string), "-----BEGIN PRIVATE KEY") {
		t.Fatal("install input incomplete", r.input["token"])
	}
	if r.input["bridge"] != nil {
		t.Fatal("bridge sent without a bundled jar")
	}
	if registered != [2]string{"game-survival", "https://mcm-agent-game-survival:9081"} || s.AgentToken("game-survival") != tok {
		t.Fatal("node not registered", registered)
	}
	raw, _ := json.Marshal(s.Store.data.Jobs)
	w := call(s, "GET", "status", "")
	if strings.Contains(string(raw)+w.Body.String(), tok) || !strings.Contains(w.Body.String(), `"node":"game-survival"`) {
		t.Fatal("token leaked or agent not reported")
	}
	// A second server on the same VM is refused: one agent per VM.
	call(s, "POST", "jobs", `{"host":"game","action":"agent-install","input":{"server":"creative"}}`)
	r.metrics = `{"arch":"x86_64","servers":[{"server":"creative","platform":"paper","version":"1.21.6"}]}`
	s.tick(context.Background())
	if j := s.Store.data.Jobs[len(s.Store.data.Jobs)-1]; j.Status != "failed" || !strings.Contains(j.Error, "one agent per VM") {
		t.Fatal(j.Status, j.Error)
	}

	// The Panel reaches the agent through SSH with mutual TLS from the vault CA.
	a := s.Store.data.Agent
	cert, key, _ := a.issue(agentName("game-survival"), x509.ExtKeyUsageServerAuth)
	pair, _ := tls.X509KeyPair([]byte(cert), []byte(key))
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(a.CACert))
	agent := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+tok || len(r.TLS.PeerCertificates) == 0 {
			http.Error(w, "denied", 401)
			return
		}
		w.Write([]byte(`{"state":"active"}`))
	}))
	agent.TLS = &tls.Config{Certificates: []tls.Certificate{pair}, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS13}
	agent.StartTLS()
	defer agent.Close()
	port, fp := sshTunnelServer(t, agent.Listener.Addr().String())
	h := s.Store.data.Hosts["game"]
	h.PrivateIP, h.PublicIP, h.Address, h.Port, h.Fingerprint = "", "127.0.0.1", "", port, fp
	s.Store.data.Hosts["game"] = h
	client, e := s.AgentClient()
	if e != nil {
		t.Fatal(e)
	}
	req, _ := http.NewRequest("GET", AgentURL("game-survival")+"/v1/status", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, e := client.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != `{"state":"active"}` {
		t.Fatal(resp.StatusCode, string(body))
	}
	if _, e := client.Get("https://example.com/"); e == nil {
		t.Fatal("agent client dialled a non-agent address")
	}
	// Removing the VM forgets its agent.
	call(s, "DELETE", "hosts/game", "")
	if s.AgentToken("game-survival") != "" {
		t.Fatal("agent survived host removal")
	}
}
