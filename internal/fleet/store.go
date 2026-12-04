// Package fleet manages privileged SSH hosts independently of legacy Agent nodes.
package fleet

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

type Host struct {
	ID          string `json:"id"`
	PublicIP    string `json:"public_ip"`
	PrivateIP   string `json:"private_ip"`
	Address     string `json:"address,omitempty"` // legacy explicit IP; tried after private and public
	Port        int    `json:"port"`
	User        string `json:"user"`
	Fingerprint string `json:"fingerprint"`
	Password    string `json:"password,omitempty"`
	PrivateKey  string `json:"private_key,omitempty"`
}

// Cloud is the hosting configuration: one Cloudflare credential (API token or OAuth) drives DNS,
// the Panel's Tunnel and R2; Storage may instead point at AWS S3 or any S3-compatible service.
type Cloud struct {
	Token       string                `json:"token,omitempty"`    // API token, or the OAuth access token
	TokenID     string                `json:"token_id,omitempty"` // API token ID (R2 S3 access key when derived)
	OAuth       *OAuthToken           `json:"oauth,omitempty"`
	Account     string                `json:"account"`
	AccountName string                `json:"account_name,omitempty"`
	Storage     Storage               `json:"storage"`
	Tunnel      Tunnel                `json:"tunnel"`
	PanelDNS    DNSBinding            `json:"panel_dns"`
	Domains     map[string]DNSBinding `json:"domains,omitempty"` // "host/server" → game records
}
type OAuthToken struct {
	Refresh string    `json:"refresh,omitempty"`
	Expiry  time.Time `json:"expiry"`
}

// Storage is the backup object store. Provider r2 uses the Cloudflare account endpoint; Derived
// computes its S3 keys from the API token (access key = token ID, secret = SHA-256 of the token).
type Storage struct {
	Provider  string `json:"provider,omitempty"` // r2, s3 or custom
	Endpoint  string `json:"endpoint,omitempty"` // custom only
	Region    string `json:"region,omitempty"`
	Bucket    string `json:"bucket,omitempty"`
	AccessKey string `json:"access_key,omitempty"`
	SecretKey string `json:"secret_key,omitempty"`
	Derived   bool   `json:"derived,omitempty"`
}
type Tunnel struct {
	ID       string `json:"id,omitempty"`
	Hostname string `json:"hostname,omitempty"`
	Zone     string `json:"zone,omitempty"`
	RecordID string `json:"record_id,omitempty"`
}
type DNSBinding struct {
	Zone      string `json:"zone,omitempty"`
	Name      string `json:"name,omitempty"` // FQDN
	IP        string `json:"ip,omitempty"`
	Port      int    `json:"port,omitempty"`
	Proxied   bool   `json:"proxied,omitempty"`
	Record    string `json:"record,omitempty"`     // A/AAAA record ID
	SRVRecord string `json:"srv_record,omitempty"` // _minecraft._tcp record ID, when the port is not 25565
}

// UnmarshalJSON migrates the original flat R2 fields into Storage.
func (c *Cloud) UnmarshalJSON(b []byte) error {
	type plain Cloud
	var v struct {
		plain
		AccessKey string `json:"access_key"`
		SecretKey string `json:"secret_key"`
		Bucket    string `json:"bucket"`
	}
	if e := json.Unmarshal(b, &v); e != nil {
		return e
	}
	*c = Cloud(v.plain)
	if c.Storage.Provider == "" && (v.Bucket != "" || v.AccessKey != "") {
		c.Storage = Storage{Provider: "r2", Bucket: v.Bucket, AccessKey: v.AccessKey, SecretKey: v.SecretKey}
	}
	return nil
}

type Job struct {
	ID       string          `json:"id"`
	Host     string          `json:"host"`
	Action   string          `json:"action"`
	Status   string          `json:"status"`
	Created  time.Time       `json:"created"`
	Finished *time.Time      `json:"finished,omitempty"`
	Input    map[string]any  `json:"input,omitempty"`
	Result   json.RawMessage `json:"result,omitempty"`
	Error    string          `json:"error,omitempty"`
	Actor    string          `json:"actor"`
	Log      []LogLine       `json:"log,omitempty"`
}
type Schedule struct {
	ID         string    `json:"id"`
	Host       string    `json:"host"`
	Server     string    `json:"server"`
	EveryHours int       `json:"every_hours"`
	Retain     int       `json:"retain"`
	R2         bool      `json:"r2"`
	Next       time.Time `json:"next"`
	Enabled    bool      `json:"enabled"`
	Actor      string    `json:"actor"`
}
type state struct {
	Hosts     map[string]Host      `json:"hosts"`
	Jobs      []Job                `json:"jobs"`
	Schedules map[string]Schedule  `json:"schedules"`
	Cloud     Cloud                `json:"cloud"`
	Agent     AgentAuthority       `json:"agent,omitempty"`  // private CA for Fleet agent nodes
	Agents    map[string]AgentNode `json:"agents,omitempty"` // by host ID: one agent per VM
}
type Store struct {
	mu     sync.Mutex
	path   string
	aead   cipher.AEAD
	data   state
	failed error
}

func Open(path string, key []byte) (*Store, error) {
	if len(key) != 32 {
		return nil, errors.New("vault key must be exactly 32 bytes")
	}
	block, e := aes.NewCipher(key)
	if e != nil {
		return nil, e
	}
	a, e := cipher.NewGCM(block)
	if e != nil {
		return nil, e
	}
	s := &Store{path: path, aead: a, data: state{Hosts: map[string]Host{}, Schedules: map[string]Schedule{}}}
	b, e := os.ReadFile(path)
	if os.IsNotExist(e) {
		return s, nil
	}
	if e != nil {
		return nil, e
	}
	if len(b) < a.NonceSize() {
		return nil, errors.New("truncated vault")
	}
	plain, e := a.Open(nil, b[:a.NonceSize()], b[a.NonceSize():], []byte("MineCManager fleet v1"))
	if e != nil {
		return nil, errors.New("vault authentication failed")
	}
	if e = json.Unmarshal(plain, &s.data); e != nil {
		return nil, e
	}
	if s.data.Hosts == nil || s.data.Schedules == nil {
		return nil, errors.New("invalid vault state")
	}
	// Never replay a privileged operation whose outcome is unknown after a crash.
	for i := range s.data.Jobs {
		if s.data.Jobs[i].Status == "running" {
			s.data.Jobs[i].Status = "interrupted"
			s.data.Jobs[i].Error = "Panel restarted; inspect remote state before retry"
		}
	}
	if e = s.save(); e != nil {
		return nil, e
	}
	return s, nil
}
func (s *Store) save() error {
	if s.failed != nil {
		return s.failed
	}
	b, e := json.Marshal(s.data)
	if e != nil {
		return e
	}
	nonce := make([]byte, s.aead.NonceSize())
	if _, e = rand.Read(nonce); e != nil {
		return e
	}
	encrypted := s.aead.Seal(nonce, nonce, b, []byte("MineCManager fleet v1"))
	f, e := os.CreateTemp(filepath.Dir(s.path), ".vault-*")
	if e != nil {
		s.failed = e
		return e
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, e = f.Write(encrypted); e == nil {
		e = f.Sync()
	}
	if e == nil {
		e = f.Close()
	}
	if e == nil {
		e = os.Rename(f.Name(), s.path)
	}
	if e == nil {
		var d *os.File
		d, e = os.Open(filepath.Dir(s.path))
		if e == nil {
			e = d.Sync()
			d.Close()
		}
	}
	if e != nil {
		s.failed = e
	}
	return e
}

// addresses lists SSH targets in connection order: private, public, then a legacy explicit address.
func (h Host) addresses() []string {
	out := []string{}
	for _, ip := range []string{h.PrivateIP, h.PublicIP, h.Address} {
		if ip != "" && !slices.Contains(out, ip) {
			out = append(out, ip)
		}
	}
	return out
}
func publicHost(h Host) Host { h.Password = ""; h.PrivateKey = ""; return h }
func publicJob(j Job) Job    { j.Input = nil; j.Log = nil; return j }

func (s *state) hostBusy(id string) bool {
	for _, job := range s.Jobs {
		if job.Host == id && (job.Status == "queued" || job.Status == "running") {
			return true
		}
	}
	return false
}
