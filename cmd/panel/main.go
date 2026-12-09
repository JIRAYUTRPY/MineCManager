package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/JIRAYUTRPY/MineCManager/internal/accounts"
	"github.com/JIRAYUTRPY/MineCManager/internal/fleet"
	"github.com/JIRAYUTRPY/MineCManager/internal/lock"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type keyConfig struct {
	ID        string     `json:"id"`
	SHA256    string     `json:"sha256"`
	Scopes    []string   `json:"scopes"`
	Nodes     []string   `json:"nodes,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	Revoked   bool       `json:"revoked,omitempty"`
	// RCONCommands limits rcon:execute to these commands (first word, e.g. "say", "whitelist");
	// empty allows every console command.
	RCONCommands []string `json:"rcon_commands,omitempty"`
	// AllowedIPs limits where the key may be used from (IPs or CIDRs); empty allows any address.
	AllowedIPs []string `json:"allowed_ips,omitempty"`
	// RankGroups limits ranks:write to these LuckPerms groups; empty allows any group.
	RankGroups []string `json:"rank_groups,omitempty"`
	// Label is a display name (the ID stays the audit identity and never changes).
	Label string `json:"label,omitempty"`
}

// ipAllowed reports whether the request's peer may use the key. On the tunnel listener the peer
// is the visitor's address (Cf-Connecting-Ip); otherwise it is the TCP peer.
func (k keyConfig) ipAllowed(r *http.Request) bool {
	if len(k.AllowedIPs) == 0 {
		return true
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	ip = ip.Unmap()
	for _, a := range k.AllowedIPs {
		if p, err := allowedPrefix(a); err == nil && p.Contains(ip) {
			return true
		}
	}
	return false
}

// allowedPrefix parses an allowed_ips entry: an address (a /32 or /128) or a CIDR.
func allowedPrefix(s string) (netip.Prefix, error) {
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		return p.Masked(), err
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	return netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()), nil
}

type nodeConfig struct {
	ID       string `json:"id"`
	URL      string `json:"url"`
	TokenEnv string `json:"token_env,omitempty"`
	// Fleet nodes are agents the Panel installed over SSH: reached through an SSH tunnel with the
	// vault CA, and their token lives in the Fleet vault rather than in the environment.
	Fleet bool `json:"fleet,omitempty"`
}
type config struct {
	Keys  []keyConfig  `json:"keys"`
	Nodes []nodeConfig `json:"nodes"`
}
type server struct {
	accounts    *accounts.Store
	attempts    loginLimiter
	cfg         config
	client      *http.Client
	audit       *os.File
	mu          sync.Mutex
	cfgMu       sync.RWMutex
	configPath  string
	fleet       *fleet.Service
	auditFailed error
	health      *healthStore // server health history (metrics.sqlite3)
}
type auditEvent struct {
	At        time.Time `json:"at"`
	RequestID string    `json:"request_id"`
	Phase     string    `json:"phase"`
	KeyID     string    `json:"key_id"`
	NodeID    string    `json:"node_id"`
	Action    string    `json:"action"`
	Status    int       `json:"status"`
	// OnBehalfOf is who a service (e.g. a website backend) acted for (X-MCM-On-Behalf-Of); it is
	// recorded for tracing only and never used for authorization.
	OnBehalfOf string `json:"on_behalf_of,omitempty"`
	// Job links a limited API request (whitelist, rcon, ranks) to the Fleet job that ran it.
	Job string `json:"job,omitempty"`
}

var onBehalfOf = regexp.MustCompile(`^[A-Za-z0-9_.:@/-]{1,128}$`)

// rankGroup is a LuckPerms group name.
var rankGroup = regexp.MustCompile(`^[a-z0-9_-]{1,36}$`)

// version and commit are stamped at build time (-ldflags "-X main.version=0.5.1 -X
// main.commit=<sha>"); "dev" for local builds. Without a stamped commit, the Go toolchain's VCS
// stamp (go build inside a git checkout) is used.
var version, commit = "dev", ""

// buildInfo returns the version to show ("v0.5.1", or "dev…" as stamped) and a short commit
// ("abc1234", "abc1234+" when built from a modified tree; empty when unknown).
func buildInfo() (string, string) {
	shown := version
	if len(shown) > 0 && shown[0] >= '0' && shown[0] <= '9' {
		shown = "v" + shown
	}
	rev, dirty := commit, false
	if rev == "" {
		if bi, ok := debug.ReadBuildInfo(); ok {
			for _, s := range bi.Settings {
				switch s.Key {
				case "vcs.revision":
					rev = s.Value
				case "vcs.modified":
					dirty = s.Value == "true"
				}
			}
		}
	}
	if len(rev) > 7 {
		rev = rev[:7]
	}
	if dirty && rev != "" {
		rev += "+"
	}
	return shown, rev
}

var validID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
var scopes = map[string]bool{"admin:fleet": true, "nodes:read": true, "nodes:control": true, "plugins:read": true, "plugins:write": true, "configs:read": true, "configs:write": true, "backups:read": true, "backups:write": true, "backups:restore": true, "admin:keys": true, "admin:nodes": true, "audit:read": true, "players:read": true, "inventory:read": true, "inventory:write": true, "resources:read": true, "whitelist:read": true, "whitelist:write": true, "rcon:execute": true, "ranks:read": true, "ranks:write": true, "metrics:read": true}

func validate(c config) error {
	if len(c.Keys) == 0 {
		return errors.New("at least one key required")
	}
	keys := map[string]bool{}
	digests := map[string]bool{}
	nodes := map[string]bool{}
	for _, k := range c.Keys {
		if !validID.MatchString(k.ID) || keys[k.ID] {
			return errors.New("duplicate or invalid key ID")
		}
		keys[k.ID] = true
		b, e := hex.DecodeString(k.SHA256)
		if e != nil || len(b) != 32 || digests[strings.ToLower(k.SHA256)] {
			return fmt.Errorf("invalid or duplicate SHA256 for key %s", k.ID)
		}
		digests[strings.ToLower(k.SHA256)] = true
		if len(k.Scopes) == 0 {
			return fmt.Errorf("missing scopes for key %s", k.ID)
		}
		for _, scope := range k.Scopes {
			if !scopes[scope] {
				return fmt.Errorf("unsupported scope %s", scope)
			}
			if len(k.Nodes) > 0 && strings.HasPrefix(scope, "admin:") {
				return errors.New("administrative keys cannot be node restricted")
			}
		}
		for _, id := range k.Nodes {
			if !validID.MatchString(id) {
				return errors.New("invalid key node restriction")
			}
		}
		if len(k.RCONCommands) > 0 && !slices.Contains(k.Scopes, "rcon:execute") {
			return fmt.Errorf("key %s: RCON commands need the rcon:execute scope", k.ID)
		}
		if len(k.RCONCommands) > 64 {
			return fmt.Errorf("key %s: at most 64 RCON commands", k.ID)
		}
		for _, c := range k.RCONCommands {
			if !rconCommandName.MatchString(c) {
				return fmt.Errorf("key %s: invalid RCON command %q (one lowercase word, e.g. say)", k.ID, c)
			}
		}
		if len(k.Label) > 64 || strings.ContainsFunc(k.Label, func(r rune) bool { return r < 32 || r == 127 }) {
			return fmt.Errorf("key %s: label must be one line of at most 64 characters", k.ID)
		}
		if len(k.AllowedIPs) > 32 {
			return fmt.Errorf("key %s: at most 32 allowed IPs", k.ID)
		}
		for _, a := range k.AllowedIPs {
			if _, err := allowedPrefix(a); err != nil {
				return fmt.Errorf("key %s: invalid allowed IP %q (an address or CIDR, e.g. 10.0.0.5 or 10.0.0.0/24)", k.ID, a)
			}
		}
		if len(k.RankGroups) > 0 && !slices.Contains(k.Scopes, "ranks:write") {
			return fmt.Errorf("key %s: rank groups need the ranks:write scope", k.ID)
		}
		if len(k.RankGroups) > 64 {
			return fmt.Errorf("key %s: at most 64 rank groups", k.ID)
		}
		for _, g := range k.RankGroups {
			if !rankGroup.MatchString(g) {
				return fmt.Errorf("key %s: invalid rank group %q (LuckPerms group name: a-z, 0-9, _ or -)", k.ID, g)
			}
		}
	}
	for _, n := range c.Nodes {
		if !validID.MatchString(n.ID) || nodes[n.ID] || n.TokenEnv == "" && !n.Fleet {
			return errors.New("duplicate or invalid node")
		}
		nodes[n.ID] = true
		if n.Fleet {
			if n.TokenEnv != "" || n.URL != fleet.AgentURL(n.ID) {
				return fmt.Errorf("invalid Fleet node %s", n.ID)
			}
			continue
		}
		u, e := url.Parse(n.URL)
		if e != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" || u.Hostname() == "" {
			return fmt.Errorf("invalid URL for node %s", n.ID)
		}
		ip := net.ParseIP(u.Hostname())
		local := ip != nil && ip.IsLoopback()
		if u.Scheme != "https" && !(u.Scheme == "http" && local) {
			return fmt.Errorf("node %s needs HTTPS or loopback HTTP", n.ID)
		}
		if len(os.Getenv(n.TokenEnv)) < 32 {
			return fmt.Errorf("node %s token must contain at least 32 characters", n.ID)
		}
	}
	return nil
}
func (s *server) authorize(r *http.Request, scope string) (string, bool) {
	if u := identity(r); u != nil {
		return "user:" + u.Name, u.Has(scope)
	}
	header := r.Header.Get("Authorization")
	if !strings.HasPrefix(header, "Bearer ") {
		return "", false
	}
	token := strings.TrimPrefix(header, "Bearer ")
	if len(token) < 32 {
		return "", false
	}
	hash := sha256.Sum256([]byte(token))
	for _, k := range s.cfg.Keys {
		expected, _ := hex.DecodeString(k.SHA256)
		if subtle.ConstantTimeCompare(hash[:], expected) == 1 {
			if k.Revoked || (k.ExpiresAt != nil && !time.Now().Before(*k.ExpiresAt)) || !k.ipAllowed(r) {
				return k.ID, false
			}
			for _, sc := range k.Scopes {
				if sc == scope {
					return k.ID, true
				}
			}
			return k.ID, false
		}
	}
	return "", false
}
func (s *server) allowedNode(key, node string) bool {
	// Human roles grant node scopes across the Panel. API keys may restrict node IDs.
	if strings.HasPrefix(key, "user:") {
		return true
	}
	for _, k := range s.cfg.Keys {
		if k.ID == key {
			if len(k.Nodes) == 0 {
				return true
			}
			for _, n := range k.Nodes {
				if n == node {
					return true
				}
			}
		}
	}
	return false
}
func (s *server) record(ev auditEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.auditFailed != nil {
		return s.auditFailed
	}
	ev.At = time.Now().UTC()
	data, e := json.Marshal(ev)
	if e != nil {
		return e
	}
	if s.audit == nil {
		s.auditFailed = errors.New("audit unavailable")
		return s.auditFailed
	}
	if _, e = s.audit.Write(append(data, '\n')); e != nil {
		s.auditFailed = e
		return e
	}
	s.auditFailed = s.audit.Sync()
	return s.auditFailed
}
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) error {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	d.DisallowUnknownFields()
	if e := d.Decode(v); e != nil {
		return e
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("trailing JSON")
	}
	return nil
}
func requestID() string {
	var b [16]byte
	if _, e := rand.Read(b[:]); e != nil {
		panic(e)
	}
	return hex.EncodeToString(b[:])
}
func (s *server) handleAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if strings.HasPrefix(r.URL.Path, "/v1/fleet/") {
		s.cfgMu.RLock()
		id, ok := s.authorize(r, "admin:fleet")
		s.cfgMu.RUnlock()
		if !ok {
			http.Error(w, "forbidden: admin:fleet required", 403)
			return
		}
		if r.URL.Path == "/v1/fleet/updates" || r.URL.Path == "/v1/fleet/update-targets" {
			s.releaseUpdates(w, r, id)
			return
		}
		if s.fleet == nil {
			http.Error(w, "fleet not configured", 503)
			return
		}
		s.fleet.Handle(w, r, id)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/v1/keys") || r.URL.Path == "/v1/audit" || (r.URL.Path == "/v1/nodes" && r.Method != "GET") || strings.HasPrefix(r.URL.Path, "/v1/registrations/") {
		s.admin(w, r)
		return
	}
	// Config generations are immutable: admin writes publish a deep-copied value.
	// Never hold this lock across request-body reads or a remote agent call.
	s.cfgMu.RLock()
	view := &server{cfg: s.cfg}
	s.cfgMu.RUnlock()
	event := auditEvent{RequestID: requestID(), Phase: "intent", Action: r.Method + " " + r.URL.Path, OnBehalfOf: r.Header.Get("X-MCM-On-Behalf-Of")}
	if event.OnBehalfOf != "" && !onBehalfOf.MatchString(event.OnBehalfOf) {
		http.Error(w, "X-MCM-On-Behalf-Of: 1-128 of A-Z a-z 0-9 _ . : @ / -", 400)
		return
	}
	w.Header().Set("X-Request-ID", event.RequestID)
	// The newest health sample of each node the caller may read (overview badges).
	if r.Method == "GET" && r.URL.Path == "/v1/health/latest" {
		id, ok := view.authorize(r, "metrics:read")
		if !ok || s.health == nil {
			http.Error(w, "forbidden: metrics:read required", 403)
			return
		}
		all, err := s.health.latest(time.Now())
		if err != nil {
			http.Error(w, "health history unavailable", 503)
			return
		}
		out := map[string]healthSample{}
		for node, sample := range all {
			if view.allowedNode(id, node) {
				out[node] = sample
			}
		}
		writeJSON(w, 200, out)
		return
	}
	if r.Method == "GET" && r.URL.Path == "/v1/nodes" {
		id, ok := view.authorize(r, "nodes:read")
		// Key administrators see every node (to restrict new keys); whitelist and RCON
		// credentials see the Fleet servers they may manage.
		fleetOnly := false
		if !ok {
			id, ok = view.authorize(r, "admin:keys")
		}
		if !ok {
			id, ok = view.authorize(r, "metrics:read")
		}
		for _, scope := range []string{"whitelist:read", "whitelist:write", "rcon:execute"} {
			if !ok {
				id, ok = view.authorize(r, scope)
				fleetOnly = ok
			}
		}
		event.KeyID = id
		if !ok {
			event.Status = 403
			_ = s.record(event)
			http.Error(w, "forbidden", 403)
			return
		}
		if e := s.record(event); e != nil {
			http.Error(w, "audit unavailable", 503)
			return
		}
		out := []map[string]any{}
		for _, n := range view.cfg.Nodes {
			if view.allowedNode(id, n.ID) && (!fleetOnly || n.Fleet) {
				out = append(out, map[string]any{"id": n.ID, "fleet": n.Fleet})
			}
		}
		writeJSON(w, 200, out)
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if len(parts) < 4 || parts[0] != "v1" || parts[1] != "nodes" || !validID.MatchString(parts[2]) {
		http.NotFound(w, r)
		return
	}
	nodeID := parts[2]
	endpoint := strings.Join(parts[3:], "/")
	scope := ""
	limit := int64(1 << 20)
	switch {
	case endpoint == "paper/players" && r.Method == "GET":
		scope = "players:read"
	case endpoint == "paper/resources" && r.Method == "GET":
		scope = "resources:read"
	case len(parts) == 7 && parts[3] == "paper" && parts[4] == "players" && parts[6] == "inventory" && r.Method == "GET":
		scope = "inventory:read"
	case len(parts) == 8 && parts[3] == "paper" && parts[4] == "players" && parts[6] == "inventory" && r.Method == "PUT":
		scope = "inventory:write"
		limit = 16384
	case endpoint == "status" && r.Method == "GET":
		scope = "nodes:read"
	case endpoint == "metrics" && r.Method == "GET":
		scope = "nodes:read"
	case endpoint == "files" && r.Method == "GET":
		scope = "nodes:read"
	case endpoint == "actions" && r.Method == "POST":
		scope = "nodes:control"
	case (endpoint == "plugins" || len(parts) == 5 && parts[3] == "plugins" || endpoint == "catalog") && r.Method == "GET":
		scope = "plugins:read"
	case endpoint == "catalog" && r.Method == "POST":
		scope = "plugins:write"
	case len(parts) == 5 && parts[3] == "plugins" && (r.Method == "PUT" || r.Method == "POST" || r.Method == "DELETE"):
		scope = "plugins:write"
		limit = 16 << 20
	case endpoint == "config" && r.Method == "GET":
		scope = "configs:read"
	case endpoint == "config" && (r.Method == "PUT" || r.Method == "POST"):
		scope = "configs:write"
	case (endpoint == "backup/manifest" || endpoint == "backups") && r.Method == "GET":
		scope = "backups:read"
	case endpoint == "backups" && r.Method == "POST":
		scope = "backups:write"
	case len(parts) == 6 && parts[3] == "backups" && parts[5] == "restore" && r.Method == "POST":
		scope = "backups:restore"
	case endpoint == "rcon" && r.Method == "POST":
		scope = "rcon:execute"
	case (endpoint == "health" || endpoint == "health/history") && r.Method == "GET":
		scope = "metrics:read"
	case endpoint == "ranks" && r.Method == "POST":
		scope = "ranks:write"
	case (endpoint == "ranks" || len(parts) == 5 && parts[3] == "ranks") && r.Method == "GET":
		scope = "ranks:read"
	case endpoint == "whitelist" && r.Method == "GET":
		scope = "whitelist:read"
	case endpoint == "whitelist" && r.Method == "POST" || len(parts) == 5 && parts[3] == "whitelist" && r.Method == "DELETE":
		scope = "whitelist:write"
	default:
		http.NotFound(w, r)
		return
	}
	id, ok := view.authorize(r, scope)
	if !ok && (scope == "whitelist:read" || scope == "ranks:read") {
		id, ok = view.authorize(r, strings.Replace(scope, ":read", ":write", 1))
	}
	event.KeyID = id
	event.NodeID = nodeID
	if endpoint == "config" {
		event.Action += " path=" + r.URL.Query().Get("path")
	}
	if !ok || !view.allowedNode(id, nodeID) {
		event.Status = 403
		_ = s.record(event)
		http.Error(w, "forbidden", 403)
		return
	}
	var node *nodeConfig
	for i := range view.cfg.Nodes {
		if view.cfg.Nodes[i].ID == nodeID {
			node = &view.cfg.Nodes[i]
			break
		}
	}
	if node == nil {
		http.NotFound(w, r)
		return
	}
	if endpoint == "catalog" {
		s.catalog(w, r, *node, event)
		return
	}
	// Health reads are frequent and read-only; like console polling they are not audited.
	if endpoint == "health" || endpoint == "health/history" {
		s.nodeHealth(w, r, *node, endpoint == "health/history")
		return
	}
	if endpoint == "rcon" {
		s.nodeRCON(w, r, *node, id, event)
		return
	}
	if parts[3] == "ranks" {
		s.nodeRanks(w, r, *node, parts, id, event)
		return
	}
	if parts[3] == "whitelist" {
		s.nodeWhitelist(w, r, *node, parts, id, event)
		return
	}
	var body io.Reader
	if r.Method != "GET" {
		b, e := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
		if e != nil {
			http.Error(w, "request too large", 413)
			return
		}
		if endpoint == "actions" {
			var v struct {
				Action string `json:"action"`
			}
			if json.Unmarshal(b, &v) != nil || (v.Action != "start" && v.Action != "stop" && v.Action != "restart") {
				http.Error(w, "invalid action", 400)
				return
			}
			event.Action = v.Action
		}
		body = strings.NewReader(string(b))
	}
	target := node.URL + "/v1/" + endpoint
	query := url.Values{}
	if endpoint == "config" || endpoint == "files" {
		query.Set("path", r.URL.Query().Get("path"))
	}
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, e := http.NewRequestWithContext(r.Context(), r.Method, target, body)
	if e != nil {
		http.Error(w, "request failed", 500)
		return
	}
	client, token, e := s.nodeAuth(*node)
	if e != nil {
		http.Error(w, "agent unavailable: "+e.Error(), 502)
		return
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", r.Header.Get("Content-Type"))
	req.Header.Set("If-Match", r.Header.Get("If-Match"))
	req.Header.Set("If-None-Match", r.Header.Get("If-None-Match"))
	req.Header.Set("X-Request-ID", event.RequestID)
	if e = s.record(event); e != nil {
		http.Error(w, "audit unavailable; request not dispatched", 503)
		return
	}
	resp, e := client.Do(req)
	event.Phase = "result"
	if e != nil {
		event.Status = 502
		_ = s.record(event)
		http.Error(w, "agent unavailable; mutation outcome may be unknown; inspect state before retry", 502)
		return
	}
	defer resp.Body.Close()
	b, e := io.ReadAll(io.LimitReader(resp.Body, 32<<20+1))
	if e != nil || len(b) > 32<<20 {
		event.Status = 502
		_ = s.record(event)
		http.Error(w, "invalid agent response; inspect state before retry", 502)
		return
	}
	event.Status = resp.StatusCode
	if e = s.record(event); e != nil {
		http.Error(w, "audit result failed; operation may have completed; inspect state before retry", 503)
		return
	}
	w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
	w.Header().Set("ETag", resp.Header.Get("ETag"))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(b)
}
func main() {
	if len(os.Args) > 1 && os.Args[1] == "init" {
		if e := initialize(); e != nil {
			log.Fatal(e)
		}
		return
	}
	path := os.Getenv("MCM_PANEL_CONFIG")
	if path == "" {
		log.Fatal("MCM_PANEL_CONFIG required")
	}
	lease, e := lock.Acquire(path + ".lock")
	if e != nil {
		log.Fatal(e)
	}
	defer lease.Close()
	data, e := os.ReadFile(path)
	if e != nil {
		log.Fatal(e)
	}
	var cfg config
	if e = json.Unmarshal(data, &cfg); e != nil {
		log.Fatal(e)
	}
	if e = validate(cfg); e != nil {
		log.Fatal(e)
	}
	auditPath := os.Getenv("MCM_AUDIT_PATH")
	if auditPath == "" {
		log.Fatal("MCM_AUDIT_PATH required")
	}
	f, e := openAudit(auditPath)
	if e != nil {
		log.Fatal(e)
	}
	defer f.Close()
	client, e := agentClient()
	if e != nil {
		log.Fatal(e)
	}
	dbPath := os.Getenv("MCM_ACCOUNTS_DB")
	if dbPath == "" {
		dbPath = filepath.Join(filepath.Dir(path), "accounts.sqlite3")
	}
	users, e := accounts.Open(dbPath, scopes)
	if e != nil {
		log.Fatal("open panel account database: ", e)
	}
	defer users.Close()
	s := &server{cfg: cfg, audit: f, configPath: path, client: client, accounts: users}
	// Health history lives next to the account database; the Panel works without it.
	if h, e := openHealthStore(filepath.Join(filepath.Dir(dbPath), "metrics.sqlite3")); e != nil {
		log.Printf("health history disabled: %v", e)
	} else {
		s.health = h
		go s.runHealth(context.Background())
	}
	if vaultPath := os.Getenv("MCM_FLEET_VAULT"); vaultPath != "" {
		key, e := os.ReadFile(os.Getenv("MCM_VAULT_KEY_FILE"))
		if e != nil {
			log.Fatal(e)
		}
		store, e := fleet.Open(vaultPath, key)
		if e != nil {
			log.Fatal(e)
		}
		s.fleet = &fleet.Service{Store: store, Runner: fleet.SSHRunner{}, Guard: s.fleetGuard, Audit: func(actor, host, action, phase string, status int) error {
			return s.record(auditEvent{RequestID: requestID(), KeyID: actor, NodeID: host, Action: action, Phase: phase, Status: status})
		}}
		s.fleet.OnAgent = s.registerFleetNode
		s.fleet.ActionGuard = s.fleetActionGuard
		// VM agents dial in here (mutual TLS with the vault CA). Without MCM_AGENT_URL the Panel
		// holds an SSH reverse tunnel per VM to this address, so it can stay on loopback.
		s.fleet.RequireAgent = true
		s.fleet.AgentURL = os.Getenv("MCM_AGENT_URL")
		s.fleet.AgentListen = os.Getenv("MCM_AGENT_LISTEN")
		if s.fleet.AgentListen == "" {
			s.fleet.AgentListen = "127.0.0.1:47811"
		}
		go func() {
			srv := &http.Server{Addr: s.fleet.AgentListen, Handler: http.HandlerFunc(s.fleet.ServeAgent), TLSConfig: s.fleet.AgentTLS(), ReadHeaderTimeout: 10 * time.Second, MaxHeaderBytes: 8192}
			log.Fatal(srv.ListenAndServeTLS("", ""))
		}()
		// Hosting: optional Cloudflare OAuth client and the cloudflared sidecar (compose.yaml).
		s.fleet.OAuthClientID = os.Getenv("MCM_CF_OAUTH_CLIENT_ID")
		s.fleet.OAuthScopes = os.Getenv("MCM_CF_OAUTH_SCOPES")
		s.fleet.OAuthRedirect = os.Getenv("MCM_CF_OAUTH_REDIRECT")
		s.fleet.TunnelTokenFile = os.Getenv("MCM_TUNNEL_TOKEN_FILE")
		s.fleet.TunnelOrigin = os.Getenv("MCM_TUNNEL_ORIGIN")
		go s.fleet.Run(context.Background())
	}
	mux := http.NewServeMux()
	mux.Handle("/v1/", noGatewayStatus(http.HandlerFunc(s.handle)))
	mux.HandleFunc("/", s.ui)
	// The tunnel listener takes traffic only from cloudflared, so it may trust Cf-Connecting-Ip
	// for the login limiter and audit; the main listener never does.
	if tl := os.Getenv("MCM_TUNNEL_LISTEN"); tl != "" {
		if s.fleet != nil && s.fleet.TunnelOrigin == "" {
			_, port, _ := net.SplitHostPort(tl)
			s.fleet.TunnelOrigin = "http://panel:" + port
		}
		go func() {
			log.Fatal((&http.Server{Addr: tl, Handler: viaTunnel(mux), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 120 * time.Second, WriteTimeout: 11 * time.Minute, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 8192}).ListenAndServe())
		}()
	}
	listen := os.Getenv("MCM_PANEL_LISTEN")
	if listen == "" {
		listen = "127.0.0.1:9080"
	}
	shown, rev := buildInfo()
	if rev != "" {
		shown += " (" + rev + ")"
	}
	log.Printf("MineCManager Panel %s listening on %s", shown, listen)
	log.Fatal((&http.Server{Addr: listen, Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 120 * time.Second, WriteTimeout: 11 * time.Minute, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 8192}).ListenAndServe())
}

// noGatewayStatus sends the Panel's 502 and 504 answers (VM, agent or Paper bridge failures) as
// 503 with an X-MCM-Upstream-Status header. Cloudflare's proxy replaces an origin's 502/504 with its
// own HTML error page, which would hide the Panel's explanation from the UI and API clients.
func noGatewayStatus(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(&gatewayWriter{ResponseWriter: w}, r)
	})
}

type gatewayWriter struct{ http.ResponseWriter }

func (g *gatewayWriter) WriteHeader(status int) {
	if status == http.StatusBadGateway || status == http.StatusGatewayTimeout {
		g.Header().Set("X-MCM-Upstream-Status", strconv.Itoa(status))
		status = http.StatusServiceUnavailable
	}
	g.ResponseWriter.WriteHeader(status)
}

// Unwrap lets http.ResponseController reach the underlying writer (stream deadlines).
func (g *gatewayWriter) Unwrap() http.ResponseWriter { return g.ResponseWriter }

// Flush keeps server-sent event streams (live logs, status) working through the wrapper.
func (g *gatewayWriter) Flush() {
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// viaTunnel replaces the peer address (the cloudflared container) with the visitor's IP.
func viaTunnel(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ip := net.ParseIP(r.Header.Get("Cf-Connecting-Ip")); ip != nil {
			r.RemoteAddr = net.JoinHostPort(ip.String(), "0")
		}
		next.ServeHTTP(w, r)
	})
}

func (s *server) fleetGuard(actor string) bool {
	if name, ok := strings.CutPrefix(actor, "user:"); ok {
		if s.accounts == nil {
			return false
		}
		u, err := s.accounts.User(context.Background(), name)
		return err == nil && u != nil && u.Has("admin:fleet")
	}
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	for _, k := range s.cfg.Keys {
		if k.ID == actor && !k.Revoked && (k.ExpiresAt == nil || time.Now().Before(*k.ExpiresAt)) {
			for _, scope := range k.Scopes {
				if scope == "admin:fleet" {
					return true
				}
			}
		}
	}
	return false
}
