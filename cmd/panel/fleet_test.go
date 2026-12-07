package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/JIRAYUTRPY/MineCManager/internal/accounts"
	"github.com/JIRAYUTRPY/MineCManager/internal/agentproto"
	"github.com/JIRAYUTRPY/MineCManager/internal/fleet"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// releaseLists stands in for the platform APIs behind the release picker.
type releaseLists struct{}

func (releaseLists) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host == "api.cloudflare.com" {
		rec := httptest.NewRecorder()
		browserCloudflare.ServeHTTP(rec, r)
		res := rec.Result()
		res.Request = r
		return res, nil
	}
	// Mojang: two real accounts by name or UUID; anything else is not found.
	if r.URL.Host == "api.mojang.com" || r.URL.Host == "sessionserver.mojang.com" {
		known := map[string]string{"notch": `{"id":"069a79f444e94726a5befca90e38aaf5","name":"Notch"}`, "jeb_": `{"id":"853c80ef3c3749fdaa49938b674adae6","name":"jeb_"}`}
		known["069a79f444e94726a5befca90e38aaf5"], known["853c80ef3c3749fdaa49938b674adae6"] = known["notch"], known["jeb_"]
		who := strings.ToLower(r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
		if body, ok := known[who]; ok {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
		}
		return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	}
	body := `{"versions":{"1.21":["1.21.11","1.21.10","1.21.11-rc3"],"26.1":["26.1.2"]}}`
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// browserCloudflare is a minimal Cloudflare API for the Hosting page: one account, one zone,
// DNS records in memory, R2 and Tunnel listings.
var browserCloudflare = func() http.Handler {
	var mu sync.Mutex
	records := map[string]map[string]any{}
	zone := strings.Repeat("e", 32)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		ok := func(v any) { json.NewEncoder(w).Encode(map[string]any{"success": true, "result": v}) }
		if r.Header.Get("Authorization") != "Bearer browser-cloudflare-token-123" {
			w.WriteHeader(403)
			json.NewEncoder(w).Encode(map[string]any{"success": false, "errors": []map[string]any{{"code": 9109, "message": "Invalid access token"}}})
			return
		}
		p := strings.TrimPrefix(r.URL.Path, "/client/v4")
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		switch {
		case p == "/accounts":
			ok([]map[string]string{{"id": strings.Repeat("a", 32), "name": "Browser Co"}})
		case p == "/user/tokens/verify":
			ok(map[string]string{"id": "tokid", "status": "active"})
		case p == "/zones":
			ok([]map[string]string{{"id": zone, "name": "example.net"}})
		case p == "/zones/"+zone:
			ok(map[string]string{"id": zone, "name": "example.net"})
		case strings.HasPrefix(p, "/zones/"+zone+"/dns_records") && r.Method == "GET":
			out := []map[string]any{}
			for _, rec := range records {
				if rec["type"] == r.URL.Query().Get("type") && rec["name"] == r.URL.Query().Get("name") {
					out = append(out, rec)
				}
			}
			ok(out)
		case strings.HasPrefix(p, "/zones/"+zone+"/dns_records"):
			body["id"] = fmt.Sprintf("%032d", len(records)+1)
			records[body["id"].(string)] = body
			ok(body)
		case strings.HasSuffix(p, "/cfd_tunnel"), strings.HasSuffix(p, "/r2/buckets"):
			ok(map[string]any{"buckets": []map[string]string{{"name": "mc-backups"}}})
		default:
			w.WriteHeader(404)
			json.NewEncoder(w).Encode(map[string]any{"success": false})
		}
	})
}()

type browserRunner struct {
	mu        sync.Mutex
	content   string
	servers   []map[string]any // what deploy has "installed"
	props     map[string]any   // server.properties as the settings form sees it
	eula      bool
	whitelist []any
	ranks     map[string][]string // the fake bridge's LuckPerms parent groups by UUID
	ctx       context.Context
}

// fakeAgent plays mcm-vm-agent after the mocked SSH install: it dials the Panel's agent endpoint
// with the issued credentials, publishes live state, and runs jobs with the same mock.
func (b *browserRunner) fakeAgent(q map[string]any) {
	pair, e := tls.X509KeyPair([]byte(q["cert_pem"].(string)), []byte(q["key_pem"].(string)))
	if e != nil {
		return
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(q["ca_pem"].(string)))
	c, e := agentproto.Dial(b.ctx, q["panel_url"].(string)+agentproto.Path, &tls.Config{RootCAs: roots, Certificates: []tls.Certificate{pair}, ServerName: "mcm-panel"}, http.Header{"Authorization": {"Bearer " + q["token"].(string)}, "X-Mcm-Host": {q["host"].(string)}})
	if e != nil {
		return
	}
	defer c.Close()
	c.WriteMessage(agentproto.Message{Type: agentproto.Hello, Hello: &agentproto.HelloInfo{Version: "test", Arch: "x86_64"}})
	go func() {
		for {
			b.mu.Lock()
			servers := []agentproto.Server{}
			for _, sv := range b.servers {
				one := agentproto.Server{Server: sv["server"].(string), Platform: sv["platform"].(string), Version: sv["version"].(string), Port: 25565, RAMMB: 2048, Active: true, UnitState: "active"}
				if prev, ok := sv["previous"].(*agentproto.ServerPrevious); ok {
					one.Previous = prev
				}
				servers = append(servers, one)
			}
			b.mu.Unlock()
			st := &agentproto.State{At: time.Now(), Metrics: agentproto.Metrics{CPUCount: 4, CPUPercent: 12, RAMTotal: 8 << 30, RAMAvailable: 6 << 30, DiskTotal: 80 << 30, DiskFree: 60 << 30, UptimeSeconds: 3600}, Servers: servers}
			if c.WriteMessage(agentproto.Message{Type: agentproto.StateMsg, State: st}) != nil {
				return
			}
			select {
			case <-b.ctx.Done():
				return
			case <-c.Done():
				return
			case <-time.After(300 * time.Millisecond):
			}
		}
	}()
	for {
		m, e := c.ReadMessage(time.Minute)
		if e != nil {
			return
		}
		switch m.Type {
		case agentproto.JobRun:
			go func(m agentproto.Message) {
				c.WriteMessage(agentproto.Message{Type: agentproto.JobLog, ID: m.ID, Text: "agent: " + m.Input["action"].(string)})
				out, e := b.Run(b.ctx, fleet.Host{}, m.Input)
				done := agentproto.Message{Type: agentproto.JobDone, ID: m.ID, Result: out}
				if e != nil {
					done.Error = e.Error()
				}
				c.WriteMessage(done)
			}(m)
		case agentproto.TailStart:
			c.WriteMessage(agentproto.Message{Type: agentproto.TailLine, ID: m.ID, Text: "[Server thread/INFO]: Done (1.0s)! For help, type \"help\""})
		case agentproto.HTTPReq:
			status, body := 200, []byte(`[{"name":"Fake.jar","size":1,"sha256":"`+strings.Repeat("a", 64)+`","plugin":"Fake"}]`)
			if strings.HasPrefix(m.HTTP.Path, "/v1/paper/") && strings.HasSuffix(m.HTTP.Path, "groups") {
				status, body = b.bridgeGroups(m.HTTP)
			}
			switch m.HTTP.Path {
			case "/v1/paper/health":
				body = []byte(bridgeHealthJSON)
			case "/v1/metrics":
				body = []byte(`{"logical_cpus":4,"loadavg":"0.10 0.20 0.30 1/100 1","disk_available_bytes":64424509440,"disk_total_bytes":85899345920}`)
			}
			c.WriteMessage(agentproto.Message{Type: agentproto.HTTPRes, ID: m.ID, HTTP: &agentproto.HTTPExchange{Status: status, Header: map[string]string{"Content-Type": "application/json"}, Body: body}})
		}
	}
}

// zipJar builds a JAR holding the given files.
func zipJar(files map[string]string) []byte {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, body := range files {
		f, _ := z.Create(name)
		f.Write([]byte(body))
	}
	z.Close()
	return b.Bytes()
}

// bridgeGroups plays the Paper bridge's LuckPerms API: groups default, vip and mvp.
func (b *browserRunner) bridgeGroups(h *agentproto.HTTPExchange) (int, []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if h.Path == "/v1/paper/groups" {
		return 200, []byte(`{"groups":[{"name":"mvp","display_name":"MVP","weight":20},{"name":"vip","display_name":"VIP","weight":10},{"name":"default","display_name":"default","weight":0}]}`)
	}
	uuid := strings.TrimSuffix(strings.TrimPrefix(h.Path, "/v1/paper/players/"), "/groups")
	if b.ranks == nil {
		b.ranks = map[string][]string{}
	}
	groups := b.ranks[uuid]
	if groups == nil {
		groups = []string{"default"}
	}
	out := map[string]any{}
	if h.Method == "POST" {
		var q struct {
			Group, Action, Name string
			Within              []string
		}
		json.Unmarshal(h.Body, &q)
		if q.Group != "default" && q.Group != "vip" && q.Group != "mvp" {
			return 422, []byte(`{"error":"group ` + q.Group + ` does not exist in LuckPerms"}`)
		}
		switch q.Action {
		case "set":
			if len(q.Within) > 0 {
				groups = append(slices.DeleteFunc(slices.Clone(groups), func(g string) bool { return g == "default" || slices.Contains(q.Within, g) }), q.Group)
			} else {
				groups = []string{q.Group}
			}
		case "add":
			groups = append(slices.DeleteFunc(slices.Clone(groups), func(g string) bool { return g == q.Group }), q.Group)
		case "remove":
			groups = slices.DeleteFunc(slices.Clone(groups), func(g string) bool { return g == q.Group })
		}
		b.ranks[uuid] = groups
		out["op"], out["group"] = q.Action, q.Group
	}
	out["uuid"], out["name"], out["groups"], out["primary_group"] = uuid, "notch", groups, groups[len(groups)-1]
	raw, _ := json.Marshal(out)
	return 200, raw
}

func (b *browserRunner) Run(_ context.Context, _ fleet.Host, q map[string]any) (json.RawMessage, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := map[string]any{"ok": true}
	switch q["action"] {
	case "metrics":
		out = map[string]any{"cpu_count": 4, "cpu_percent": 12, "ram_total": 8 << 30, "ram_available": 6 << 30, "disk_total": 80 << 30, "disk_free": 60 << 30, "uptime_seconds": 3600, "arch": "x86_64", "servers": append([]map[string]any{}, b.servers...)}
	case "servers":
		out = map[string]any{"servers": append([]map[string]any{}, b.servers...)}
	case "read":
		h := sha256.Sum256([]byte(b.content))
		out = map[string]any{"content": base64.StdEncoding.EncodeToString([]byte(b.content)), "sha256": hex.EncodeToString(h[:])}
	case "write":
		raw, _ := base64.StdEncoding.DecodeString(q["content"].(string))
		b.content = string(raw)
		out = map[string]any{"sha256": "updated", "previous_copy": "/var/lib/minecmanager/file-history/test"}
	case "vm-agent-install":
		go b.fakeAgent(q)
		out = map[string]any{"agent": "started", "host": q["host"]}
	case "deploy":
		b.servers = append(b.servers, map[string]any{"server": q["server"], "platform": q["platform"], "version": q["version"], "port": q["port"], "ram_mb": q["ram_mb"], "active": true})
		out = map[string]any{"server": q["server"], "platform": q["platform"], "note": "service started"}
	case "backup":
		out = map[string]any{"backup": "20261116T010000Z-12345678.tar.gz", "sha256": "test-checksum"}
	case "settings":
		if b.props == nil {
			b.props = map[string]any{"motd": "A Minecraft Server", "max-players": 20, "difficulty": "easy", "gamemode": "survival", "pvp": true, "online-mode": true, "white-list": true, "enforce-whitelist": false, "view-distance": 10, "simulation-distance": 10, "spawn-protection": 16}
		}
		restart := []string{}
		if set, ok := q["set"].(map[string]any); ok {
			for k, v := range set {
				if k == "eula" {
					b.eula = v == true
					continue
				}
				b.props[k] = v
				restart = append(restart, k)
			}
		}
		out = map[string]any{"eula": b.eula, "properties": b.props, "port": "25565", "rcon": true, "restart_required": restart, "applied_live": []string{}}
	case "rank":
		out = map[string]any{"uuid": q["uuid"], "name": q["name"], "op": q["op"], "group": q["group"], "output": "ok"}
		if q["op"] == "info" {
			out = map[string]any{"uuid": q["uuid"], "name": q["name"], "op": "info", "groups": []string{"vip"}, "output": "Notch's parent groups:\n> vip"}
		}
	case "rcon":
		reply := map[string]string{"list": "There are 0 of a max of 20 players online: "}[q["command"].(string)]
		out = map[string]any{"command": q["command"], "output": reply}
	case "whitelist", "whitelist-list":
		switch q["op"] {
		case "add":
			b.whitelist = append(b.whitelist, q["players"].([]any)...)
		case "remove":
			keep := []any{}
			for _, p := range b.whitelist {
				pm := p.(map[string]any)
				if pm["uuid"] != q["players"].([]any)[0] && strings.ToLower(pm["name"].(string)) != q["players"].([]any)[0] {
					keep = append(keep, p)
				}
			}
			b.whitelist = keep
		}
		out = map[string]any{"players": append([]any{}, b.whitelist...), "applied": "live", "enabled": true, "enforce": true, "online_mode": true}
	case "migrate":
		for _, sv := range b.servers {
			if sv["server"] != q["server"] || q["confirm"] != q["server"] {
				continue
			}
			if prev, ok := sv["previous"].(*agentproto.ServerPrevious); ok && q["rollback"] == true {
				sv["platform"], sv["version"] = prev.Platform, prev.Version
				delete(sv, "previous")
			} else if q["rollback"] != true {
				sv["previous"] = &agentproto.ServerPrevious{Platform: sv["platform"].(string), Version: sv["version"].(string), Backup: "20261116T020000Z-87654321.tar.gz"}
				sv["platform"], sv["version"] = q["platform"], q["version"]
			}
			out = map[string]any{"server": sv["server"], "version": sv["version"]}
		}
	}
	raw, e := json.Marshal(out)
	return raw, e
}
func TestFleetRequiresSeparatePrivilege(t *testing.T) {
	token := "12345678901234567890123456789012"
	digest := sha256.Sum256([]byte(token))
	s := &server{cfg: config{Keys: []keyConfig{{ID: "legacy", SHA256: hex.EncodeToString(digest[:]), Scopes: []string{"admin:nodes", "nodes:control"}}}}}
	r := httptest.NewRequest("GET", "/v1/fleet/hosts", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	s.handle(w, r)
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
}
func TestInitializePreservesSecrets(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MCM_PANEL_CONFIG", filepath.Join(dir, "panel.json"))
	t.Setenv("MCM_VAULT_KEY_FILE", filepath.Join(dir, "vault.key"))
	if e := initialize(); e != nil {
		t.Fatal(e)
	}
	before, _ := os.ReadFile(filepath.Join(dir, "vault.key"))
	if e := initialize(); e != nil {
		t.Fatal(e)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "vault.key"))
	if !bytes.Equal(before, after) {
		t.Fatal("key regenerated")
	}
	os.Remove(filepath.Join(dir, "vault.key"))
	if e := initialize(); e == nil {
		t.Fatal("missing original vault key accepted")
	}
}
func TestAdminKeyFromEnvironment(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "panel.json")
	t.Setenv("MCM_PANEL_CONFIG", cfgPath)
	t.Setenv("MCM_VAULT_KEY_FILE", filepath.Join(dir, "vault.key"))
	bootstrap := func() keyConfig {
		var cfg config
		b, _ := os.ReadFile(cfgPath)
		json.Unmarshal(b, &cfg)
		for _, k := range cfg.Keys {
			if k.ID == "bootstrap" {
				return k
			}
		}
		t.Fatal("no bootstrap key", string(b))
		return keyConfig{}
	}
	hash := func(s string) string { d := sha256.Sum256([]byte(s)); return hex.EncodeToString(d[:]) }
	t.Setenv("MCM_ADMIN_KEY", "short")
	if e := initialize(); e == nil {
		t.Fatal("short key accepted")
	}
	// A new Panel takes the key from the environment and writes no admin-key.txt.
	first := strings.Repeat("a", 64)
	t.Setenv("MCM_ADMIN_KEY", first)
	if e := initialize(); e != nil {
		t.Fatal(e)
	}
	if _, e := os.Stat(filepath.Join(dir, "admin-key.txt")); !os.IsNotExist(e) || bootstrap().SHA256 != hash(first) {
		t.Fatal("env key not used at init")
	}
	// An existing Panel (key file from a plain init) switches to the env key, even a revoked one.
	os.Remove(cfgPath)
	os.Remove(filepath.Join(dir, "vault.key"))
	t.Setenv("MCM_ADMIN_KEY", "")
	if e := initialize(); e != nil {
		t.Fatal(e)
	}
	var cfg config
	b, _ := os.ReadFile(cfgPath)
	json.Unmarshal(b, &cfg)
	cfg.Keys[0].Revoked = true
	persist(cfgPath, cfg)
	second := strings.Repeat("b", 40)
	t.Setenv("MCM_ADMIN_KEY", second)
	if e := initialize(); e != nil {
		t.Fatal(e)
	}
	k := bootstrap()
	if k.SHA256 != hash(second) || k.Revoked || len(k.Scopes) != len(scopes) {
		t.Fatal("env key not applied", k)
	}
	if _, e := os.Stat(filepath.Join(dir, "admin-key.txt")); !os.IsNotExist(e) {
		t.Fatal("stale admin-key.txt kept")
	}
}
func TestFleetBrowser(t *testing.T) {
	if os.Getenv("MCM_FLEET_UI_TEST") == "" {
		t.Skip("set MCM_FLEET_UI_TEST=1 with Playwright installed")
	}
	dir := t.TempDir()
	// Run as a release, so the sidebar shows it and the fake agent ("test") is flagged as behind.
	oldVersion, oldCommit := version, commit
	version, commit = "0.5.1", "702a1945f3c1d2e8"
	defer func() { version, commit = oldVersion, oldCommit }()
	store, e := fleet.Open(filepath.Join(dir, "fleet.vault"), bytes.Repeat([]byte{3}, 32))
	if e != nil {
		t.Fatal(e)
	}
	f, e := openAudit(filepath.Join(dir, "audit"))
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	token := "browser-admin-key-12345678901234567890"
	digest := sha256.Sum256([]byte(token))
	users, e := accounts.Open(filepath.Join(dir, "accounts.sqlite3"), scopes)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { users.Close() })
	s := &server{accounts: users, audit: f, configPath: filepath.Join(dir, "panel.json"), cfg: config{Keys: []keyConfig{{ID: "bootstrap", SHA256: hex.EncodeToString(digest[:]), Scopes: []string{"admin:keys", "admin:fleet", "nodes:read", "plugins:read", "plugins:write"}}}}}
	bundle := t.TempDir()
	os.WriteFile(filepath.Join(bundle, "mcm-vm-agent-linux-amd64"), []byte("agent"), 0o755)
	t.Setenv("MCM_AGENT_BUNDLE", bundle)
	runner := &browserRunner{content: "motd=before\n"}
	s.fleet = &fleet.Service{Store: store, Runner: runner, Guard: s.fleetGuard, Client: &http.Client{Transport: releaseLists{}}, Audit: func(actor, host, action, phase string, status int) error {
		return s.record(auditEvent{KeyID: actor, NodeID: host, Action: action, Phase: phase, Status: status})
	}}
	// A stand-in for Modrinth (search, versions and its CDN) behind the plugin catalog.
	// ExcellentEconomy lists only 1.21.10 (the server runs 1.21.11) and needs NightCore, which it
	// declares only in its plugin.yml.
	jars := map[string][]byte{"LuckPerms.jar": []byte("catalog jar"), "NightCore.jar": []byte("nightcore jar"), "ExcellentEconomy.jar": zipJar(map[string]string{"plugin.yml": "name: ExcellentEconomy\nmain: x.Y\ndepend: [NightCore]\nsoftdepend: [PlaceholderAPI]\n"})}
	projects := map[string]struct {
		file, title string
		versions    []string
	}{"luckperms": {"LuckPerms.jar", "LuckPerms", []string{"1.21.11"}}, "nightcore": {"NightCore.jar", "NightCore", []string{"1.21.11"}}, "excellenteconomy": {"ExcellentEconomy.jar", "ExcellentEconomy", []string{"1.21.10"}}}
	var catalogSrv *httptest.Server
	catalogSrv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch {
		case r.URL.Path == "/tag/game_version":
			json.NewEncoder(w).Encode([]map[string]string{{"version": "1.21.11", "version_type": "release"}, {"version": "1.21.10", "version_type": "release"}, {"version": "26.1", "version_type": "release"}})
		case r.URL.Path == "/search":
			hits := []map[string]any{}
			for slug, p := range projects {
				listed := false
				for _, v := range p.versions {
					listed = listed || strings.Contains(q.Get("facets"), "versions:"+v)
				}
				if listed && (q.Get("query") == "" && slug == "luckperms" || q.Get("query") != "" && strings.Contains(strings.ToLower(p.title), strings.ToLower(q.Get("query")))) {
					hits = append(hits, map[string]any{"project_id": strings.ToUpper(slug[:8]), "slug": slug, "title": p.title, "description": p.title + " plugin", "downloads": 1234, "versions": p.versions})
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"hits": hits})
		case strings.HasSuffix(r.URL.Path, "/version"):
			p := projects[strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/project/"), "/version")]
			out := []any{}
			for _, v := range p.versions {
				if strings.Contains(q.Get("game_versions"), v) {
					sum := sha512.Sum512(jars[p.file])
					out = append(out, map[string]any{"version_number": "5.5", "game_versions": p.versions, "files": []map[string]any{{"url": catalogSrv.URL + "/" + p.file, "filename": p.file, "primary": true, "size": len(jars[p.file]), "hashes": map[string]string{"sha512": hex.EncodeToString(sum[:])}}}})
				}
			}
			json.NewEncoder(w).Encode(out)
		default:
			w.Write(jars[strings.TrimPrefix(r.URL.Path, "/")])
		}
	}))
	defer catalogSrv.Close()
	oldAPI, oldCDN, oldHTTP := modrinthAPI, modrinthCDN, catalogHTTP
	catalogURL, _ := url.Parse(catalogSrv.URL)
	modrinthAPI, modrinthCDN, catalogHTTP = catalogSrv.URL, map[string]bool{catalogURL.Hostname(): true}, catalogSrv.Client()
	defer func() { modrinthAPI, modrinthCDN, catalogHTTP = oldAPI, oldCDN, oldHTTP }()
	s.fleet.OnAgent = s.registerFleetNode
	s.fleet.ActionGuard = s.fleetActionGuard
	if s.health, e = openHealthStore(filepath.Join(dir, "metrics.sqlite3")); e != nil {
		t.Fatal(e)
	}
	s.fleet.RequireAgent = true
	endpoint := httptest.NewUnstartedServer(http.HandlerFunc(s.fleet.ServeAgent))
	endpoint.TLS = s.fleet.AgentTLS()
	endpoint.StartTLS()
	defer endpoint.Close()
	s.fleet.AgentURL = endpoint.URL
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runner.ctx = ctx
	go s.fleet.Run(ctx)
	mux := http.NewServeMux()
	mux.Handle("/v1/", noGatewayStatus(http.HandlerFunc(s.handle)))
	mux.HandleFunc("/", s.ui)
	httpServer := httptest.NewServer(mux)
	defer httpServer.Close()
	cmd := exec.Command("node", "../../scripts/fleet-ui-smoke.cjs")
	cmd.Env = append(os.Environ(), "MCM_FLEET_URL="+httpServer.URL, "MCM_UI_KEY="+token)
	if out, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("%v\n%s", e, out)
	} else {
		t.Log(string(out))
	}
}
