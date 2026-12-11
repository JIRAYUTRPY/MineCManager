package fleet

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/JIRAYUTRPY/MineCManager/internal/paging"
)

// Guard is called again at job dispatch, so revoked credentials cannot run queued jobs.
type Guard func(actor string) bool

// ActionGuard lets actors without admin:fleet run a limited action (LimitedActions) on one node.
type ActionGuard func(actor, action, node string, input map[string]any) bool
type Audit func(actor, host, action, phase string, status int) error
type Service struct {
	Store  *Store
	Runner Runner
	Guard  Guard
	// ActionGuard is checked at dispatch for LimitedActions when Guard refuses.
	ActionGuard ActionGuard
	profiles    profileCache
	Audit       Audit
	Client      *http.Client
	logs        logBook
	versions    versionCache
	// OnAgent registers a Fleet node <host>-<server> with the Panel when its VM agent reports it.
	OnAgent func(node, url string) error
	// RequireAgent routes every job except vm-agent-install (and Cloudflare) through the VM's
	// agent and refuses jobs for VMs without a connected agent. Off in tests that use Runner alone.
	RequireAgent bool
	AgentURL     string // URL agents dial (MCM_AGENT_URL); empty: reverse SSH tunnel to AgentListen
	AgentListen  string // the Panel's local agent endpoint address, e.g. 127.0.0.1:47811
	tunnels      tunnels
	hub          hub
	nodeMu       sync.Mutex
	nodes        map[string][2]string // Fleet node ID → host, server
	// Hosting: optional Cloudflare OAuth client, and the cloudflared sidecar's token file and
	// the origin URL it forwards to (the Panel's tunnel listener).
	OAuthClientID, OAuthScopes, OAuthRedirect string
	TunnelTokenFile, TunnelOrigin             string
	TunnelPoll                                time.Duration
	caps                                      capCache
	oauth                                     oauthState
}

// cloudActions run on the Panel itself; every other action runs on a VM.
var cloudActions = map[string]bool{"dns": true, "r2-list": true, "r2-download": true, "dns-bind": true, "dns-unbind": true, "tunnel-setup": true, "tunnel-remove": true, "panel-dns": true, "storage-test": true}

var idPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
var actions = map[string]bool{"metrics": true, "servers": true, "deploy": true, "files": true, "read": true, "write": true, "service": true, "command": true, "backup": true, "backups": true, "restore": true, "migrate": true, "dns": true, "r2-list": true, "r2-download": true, "r2-restore": true, "vm-agent-install": true, "dns-bind": true, "dns-unbind": true, "tunnel-setup": true, "tunnel-remove": true, "panel-dns": true, "storage-test": true, "settings": true, "whitelist": true, "whitelist-list": true, "rcon": true}

func newID() string {
	b := make([]byte, 16)
	if _, e := rand.Read(b); e != nil {
		panic(e)
	}
	return hex.EncodeToString(b)
}
func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func decode(w http.ResponseWriter, r *http.Request, v any) error {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
	d.DisallowUnknownFields()
	if e := d.Decode(v); e != nil {
		return e
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("trailing data")
	}
	return nil
}
func validHost(h Host) error {
	switch {
	case !idPattern.MatchString(h.ID):
		return errors.New("VM ID: start with a-z, then only a-z, 0-9 or - (max 32), e.g. game-01")
	case len(h.addresses()) == 0:
		return errors.New("private or public IP required")
	case h.Port < 1 || h.Port > 65535:
		return errors.New("SSH port must be 1-65535")
	case !regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`).MatchString(h.User):
		return errors.New("SSH user: lowercase Linux username (a-z, 0-9, _ or -), e.g. root or ubuntu")
	}
	for _, ip := range h.addresses() {
		if net.ParseIP(ip) == nil {
			return errors.New("invalid public/private IP")
		}
	}
	fingerprint, hasPrefix := strings.CutPrefix(h.Fingerprint, "SHA256:")
	digest, err := base64.RawStdEncoding.Strict().DecodeString(fingerprint)
	if !hasPrefix || len(fingerprint) != 43 || err != nil || len(digest) != 32 {
		return errors.New("confirmed SHA256 SSH host fingerprint required")
	}
	if h.Password == "" && h.PrivateKey == "" {
		return errors.New("SSH password or private key required")
	}
	if strings.ContainsAny(h.Password, "\r\n") || len(h.PrivateKey) > 32768 || len(h.Password) > 4096 {
		return errors.New("invalid SSH credentials")
	}
	return nil
}
func (s *Service) Handle(w http.ResponseWriter, r *http.Request, actor string) {
	path := strings.TrimPrefix(r.URL.Path, "/v1/fleet/")
	if path == "hosts" && (r.Method == http.MethodPost || r.Method == http.MethodPut) || path == "hosts/test" && r.Method == http.MethodPost {
		s.enrollHost(w, r, actor, path == "hosts/test")
		return
	}
	// Console polling is read-only and frequent; it is not audited per request.
	if strings.HasPrefix(path, "logs/") && r.Method == http.MethodGet {
		if id, ok := strings.CutSuffix(strings.TrimPrefix(path, "logs/"), "/stream"); ok {
			s.serveLogStream(w, r, id, actor)
			return
		}
		s.serveLog(w, r, strings.TrimPrefix(path, "logs/"), actor)
		return
	}
	// Live streams (server-sent events): state and jobs are not audited per update; tails are.
	if path == "events" && r.Method == http.MethodGet {
		s.serveEvents(w, r)
		return
	}
	if path == "tail" && r.Method == http.MethodGet {
		s.serveTail(w, r, actor)
		return
	}
	if e := s.Audit(actor, "", r.Method+" fleet/"+path, "intent", 0); e != nil {
		http.Error(w, "audit unavailable", 503)
		return
	}
	if path == "discover" && r.Method == "POST" {
		var q Host
		valid := decode(w, r, &q) == nil && len(q.addresses()) > 0 && q.Port >= 1 && q.Port <= 65535
		for _, ip := range q.addresses() {
			valid = valid && net.ParseIP(ip) != nil
		}
		if !valid {
			http.Error(w, "private or public IP and port required", 400)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
		defer cancel()
		ctx, logID := s.startConsole(ctx, r, actor)
		logf(ctx, "ขอ SSH host key โดยไม่ส่ง credential")
		fp, addr, e := Discover(ctx, Host{PrivateIP: q.PrivateIP, PublicIP: q.PublicIP, Address: q.Address, Port: q.Port})
		if e != nil {
			logf(ctx, "ล้มเหลว: ไม่ได้รับ host key จากทุก IP")
		} else {
			logf(ctx, "สำเร็จ: %s ตอบ %s · เทียบกับ VM console ก่อนเชื่อถือ", addr, fp)
		}
		s.finishConsole(logID, e)
		if e != nil {
			http.Error(w, "SSH host key discovery failed on every IP", 502)
			return
		}
		reply(w, 200, map[string]string{"fingerprint": fp, "address": addr, "notice": "Compare with VM console before saving. Discovery alone is not identity verification."})
		return
	}
	// Release list for the deploy form; fetched upstream outside the store lock, not audited.
	if path == "versions" && r.Method == "GET" {
		platform := r.URL.Query().Get("platform")
		list, e := s.releases(r.Context(), platform)
		if e != nil {
			http.Error(w, e.Error(), map[bool]int{true: 400, false: 502}[e.Error() == "unsupported platform"])
			return
		}
		reply(w, 200, map[string]any{"platform": platform, "versions": list})
		return
	}
	if s.handleCloud(w, r, actor, path) {
		return
	}
	s.Store.mu.Lock()
	defer s.Store.mu.Unlock()
	if s.Store.failed != nil {
		http.Error(w, "vault persistence failed; restart after repair", 503)
		return
	}
	var result any
	status := 200
	mutate := false
	switch {
	case path == "hosts" && r.Method == "GET":
		out := []Host{}
		for _, h := range s.Store.data.Hosts {
			out = append(out, publicHost(h))
		}
		slices.SortFunc(out, func(a, b Host) int { return strings.Compare(a.ID, b.ID) })
		result = out
		if p, paged, e := paging.Parse(r); e != nil {
			http.Error(w, e.Error(), 400)
			return
		} else if paged {
			result = paging.Slice(p, out, nil)
		}
	case path == "status" && r.Method == "GET":
		result = s.statuses()
	case strings.HasPrefix(path, "hosts/") && r.Method == "DELETE":
		id := strings.TrimPrefix(path, "hosts/")
		if s.Store.data.hostBusy(id) {
			http.Error(w, "host has pending jobs", 409)
			return
		}
		delete(s.Store.data.Hosts, id)
		delete(s.Store.data.Agents, id)
		s.Store.data.queueDNS(id, "dns-unbind", actor)
		defer func() { s.hub.drop(id); go s.ensureTunnels() }()
		for k, sc := range s.Store.data.Schedules {
			if sc.Host == id {
				delete(s.Store.data.Schedules, k)
			}
		}
		result = map[string]bool{"removed": true}
		mutate = true
	case path == "jobs" && r.Method == "GET" && r.URL.Query().Get("page") != "":
		p, _, e := paging.Parse(r)
		if e != nil {
			http.Error(w, e.Error(), 400)
			return
		}
		result = s.jobPage(r.URL.Query(), p)
	case path == "jobs" && r.Method == "GET":
		out := []Job{}
		start := len(s.Store.data.Jobs) - 100
		if start < 0 {
			start = 0
		}
		for i := len(s.Store.data.Jobs) - 1; i >= start; i-- {
			out = append(out, publicJob(s.Store.data.Jobs[i]))
		}
		result = out
	case strings.HasPrefix(path, "jobs/") && r.Method == "GET":
		for _, j := range s.Store.data.Jobs {
			if j.ID == strings.TrimPrefix(path, "jobs/") {
				result = publicJob(j)
				break
			}
		}
		if result == nil {
			http.NotFound(w, r)
			return
		}
	case path == "jobs" && r.Method == "POST":
		var q struct {
			Host   string         `json:"host"`
			Action string         `json:"action"`
			Input  map[string]any `json:"input"`
		}
		if decode(w, r, &q) != nil || !actions[q.Action] {
			http.Error(w, "invalid action", 400)
			return
		}
		j, code, err := s.queueLocked(actor, q.Host, q.Action, q.Input)
		if err != nil {
			http.Error(w, err.Error(), code)
			return
		}
		result = publicJob(j)
		go s.hub.notify()
		mutate = true
		status = 202
	case path == "schedules" && r.Method == "GET":
		result = s.Store.data.Schedules
	case path == "schedules" && r.Method == "PUT":
		var sc Schedule
		if decode(w, r, &sc) != nil || !idPattern.MatchString(sc.ID) || !idPattern.MatchString(sc.Server) || sc.EveryHours < 1 || sc.EveryHours > 8760 || sc.Retain < 1 || sc.Retain > 365 {
			http.Error(w, "schedule requires ID, server, interval 1..8760 hours and retain 1..365", 400)
			return
		}
		if _, ok := s.Store.data.Hosts[sc.Host]; !ok {
			http.Error(w, "unknown host", 400)
			return
		}
		sc.Actor = actor
		sc.Next = time.Now().UTC().Add(time.Duration(sc.EveryHours) * time.Hour)
		s.Store.data.Schedules[sc.ID] = sc
		result = sc
		mutate = true
	case strings.HasPrefix(path, "schedules/") && r.Method == "DELETE":
		delete(s.Store.data.Schedules, strings.TrimPrefix(path, "schedules/"))
		result = map[string]bool{"removed": true}
		mutate = true
	default:
		http.NotFound(w, r)
		return
	}
	if mutate {
		if e := s.Store.save(); e != nil {
			http.Error(w, "vault persistence failed; inspect state before retry", 503)
			return
		}
	}
	if e := s.Audit(actor, "", r.Method+" fleet/"+path, "result", status); e != nil {
		http.Error(w, "audit failed; change may be persisted", 503)
		return
	}
	reply(w, status, result)
}

// queueLocked validates and appends a job; the caller holds Store.mu and saves the store.
func (s *Service) queueLocked(actor, host, action string, input map[string]any) (Job, int, error) {
	if cloudActions[action] {
		host = ""
	} else if _, ok := s.Store.data.Hosts[host]; !ok {
		return Job{}, 400, errors.New("unknown host")
	}
	pending := 0
	for _, j := range s.Store.data.Jobs {
		if j.Status == "queued" || j.Status == "running" {
			pending++
		}
	}
	if pending >= 100 {
		return Job{}, 429, errors.New("job queue full")
	}
	if input == nil {
		input = map[string]any{}
	}
	if s.RequireAgent && !cloudActions[action] && action != "vm-agent-install" && s.hub.get(host) == nil {
		return Job{}, 409, errors.New("install the VM agent first (or wait for it to reconnect): every operation after adding a VM runs through its agent")
	}
	delete(input, "upload_url")
	delete(input, "r2_key")
	delete(input, "download_url")
	input["action"] = action
	j := Job{ID: newID(), Host: host, Action: action, Input: input, Status: "queued", Actor: actor, Created: time.Now().UTC()}
	s.Store.data.Jobs = append(s.Store.data.Jobs, j)
	return j, 202, nil
}
func (s *Service) allowed(j Job) bool {
	if s.Guard(j.Actor) {
		return true
	}
	server, _ := j.Input["server"].(string)
	return LimitedActions[j.Action] && s.ActionGuard != nil && idPattern.MatchString(server) && s.ActionGuard(j.Actor, j.Action, agentNode(j.Host, server), j.Input)
}
func (s *Service) Run(ctx context.Context) {
	s.ensureTunnels()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.tick(ctx)
		}
	}
}
func (s *Service) tick(ctx context.Context) {
	s.Store.mu.Lock()
	if s.Store.failed != nil {
		s.Store.mu.Unlock()
		return
	}
	now := time.Now().UTC()
	dirty := false
	pending := 0
	for _, j := range s.Store.data.Jobs {
		if j.Status == "queued" || j.Status == "running" {
			pending++
		}
	}
	for id, sc := range s.Store.data.Schedules {
		if !sc.Enabled || now.Before(sc.Next) {
			continue
		}
		dirty = true
		sc.Next = now.Add(time.Duration(sc.EveryHours) * time.Hour)
		s.Store.data.Schedules[id] = sc
		if !s.Guard(sc.Actor) {
			sc.Enabled = false
			s.Store.data.Schedules[id] = sc
			continue
		}
		if pending >= 100 || s.Store.data.hostBusy(sc.Host) {
			continue
		}
		pending++
		s.Store.data.Jobs = append(s.Store.data.Jobs, Job{ID: newID(), Host: sc.Host, Action: "backup", Status: "queued", Actor: sc.Actor, Created: now, Input: map[string]any{"action": "backup", "server": sc.Server, "retain": sc.Retain, "r2": sc.R2}})
	}
	index := -1
	for i, j := range s.Store.data.Jobs {
		if j.Status == "queued" {
			index = i
			break
		}
	}
	if index < 0 {
		if dirty {
			_ = s.Store.save()
		}
		s.Store.mu.Unlock()
		return
	}
	s.Store.data.Jobs[index].Status = "running"
	j := s.Store.data.Jobs[index]
	h, exists := s.Store.data.Hosts[j.Host]
	cloud := s.Store.data.Cloud
	if e := s.Store.save(); e != nil {
		s.Store.mu.Unlock()
		return
	}
	s.Store.mu.Unlock()
	s.hub.notify()
	started := time.Now()
	s.logOpen(j.ID, "", "running")
	s.logAdd(j.ID, "เริ่มงาน "+j.Action+" บน "+firstNonEmpty(j.Host, "Panel")+" โดย "+j.Actor)
	var result json.RawMessage
	var e error
	if !s.allowed(j) {
		e = errors.New("job creator no longer has permission for this job (admin:fleet, or whitelist/rcon scopes on this node)")
	} else {
		e = s.Audit(j.Actor, j.Host, "job:"+j.ID+":"+j.Action, "intent", 0)
	}
	if e == nil {
		jobCtx, cancel := context.WithTimeout(ctx, 45*time.Minute)
		jobCtx = withLog(jobCtx, s.logSink(j.ID))
		if cloudActions[j.Action] || j.Action == "backup" || j.Action == "r2-restore" {
			cloud, e = s.freshCloud(jobCtx)
		}
		switch {
		case e != nil:
		case j.Action == "dns":
			result, e = s.dns(jobCtx, cloud, j.Input)
		case j.Action == "r2-list" || j.Action == "r2-download":
			result, e = s.r2Read(jobCtx, cloud, j.Input, j.Action)
		case j.Action == "dns-bind":
			result, e = s.dnsBind(jobCtx, cloud, j.Input)
		case j.Action == "dns-unbind":
			result, e = s.dnsUnbind(jobCtx, cloud, j.Input)
		case j.Action == "tunnel-setup":
			result, e = s.tunnelSetup(jobCtx, cloud, j.Input)
		case j.Action == "tunnel-remove":
			result, e = s.tunnelRemove(jobCtx, cloud)
		case j.Action == "panel-dns":
			result, e = s.panelDNS(jobCtx, cloud, j.Input)
		case j.Action == "storage-test":
			result, e = s.storageTest(jobCtx, cloud)
		default:
			if !exists {
				e = errors.New("host removed")
				break
			}
			input := map[string]any{}
			for k, v := range j.Input {
				input[k] = v
			}
			// The game domain is the Panel's business; the VM never sees it.
			delete(input, "dns_zone")
			delete(input, "dns_name")
			// Whitelist adds take only accounts Mojang knows; the VM gets verified {uuid, name}.
			if j.Action == "whitelist" && input["op"] == "add" {
				var players []Player
				if players, e = s.resolvePlayers(jobCtx, input["players"]); e != nil {
					break
				}
				input["players"] = players
			}
			if j.Action == "backup" && input["r2"] == true {
				server, _ := input["server"].(string)
				if !idPattern.MatchString(server) {
					e = errors.New("invalid server ID")
					break
				}
				key := "minecmanager/" + h.ID + "/" + server + "/" + j.ID + ".tar.gz"
				var u string
				logf(jobCtx, "สร้าง presigned upload URL ของ %s สำหรับ %s (ไม่แสดง URL)", storageProviderName(cloud.Storage.Provider), key)
				u, e = uploadURL(jobCtx, cloud, key)
				if e != nil {
					break
				}
				input["upload_url"] = u
				input["r2_key"] = key
			}
			if j.Action == "r2-restore" {
				var raw json.RawMessage
				logf(jobCtx, "สร้าง presigned download URL (ไม่แสดง URL)")
				raw, e = s.r2Read(jobCtx, cloud, input, "r2-download")
				if e != nil {
					break
				}
				var link map[string]string
				if e = json.Unmarshal(raw, &link); e != nil {
					break
				}
				input["download_url"] = link["url"]
			}
			switch {
			case j.Action == "vm-agent-install":
				// SSH installs the agent; binary, certificates and token are added to this copy only.
				for _, k := range []string{"agent", "agent_sha256", "ca_pem", "cert_pem", "key_pem", "token", "bridge", "bridge_sha256", "host", "panel_url"} {
					delete(input, k)
				}
				var node AgentNode
				if node, e = s.prepareAgentInstall(jobCtx, h, input); e != nil {
					break
				}
				if result, e = s.Runner.Run(jobCtx, h, input); e == nil {
					e = s.agentInstalled(jobCtx, node)
				}
			case s.RequireAgent:
				result, e = agentRunner{s}.Run(jobCtx, h, input)
			default:
				result, e = s.Runner.Run(jobCtx, h, input)
			}
		}
		cancel()
	}
	status := 200
	if e != nil {
		status = 502
	}
	if ae := s.Audit(j.Actor, j.Host, "job:"+j.ID+":"+j.Action, "result", status); ae != nil {
		e = errors.New("audit result failed; remote outcome may have succeeded")
	}
	final := "succeeded"
	if e != nil {
		final = "failed"
		s.logAdd(j.ID, "ล้มเหลว: "+e.Error())
	}
	s.logAdd(j.ID, fmt.Sprintf("จบงาน: %s (%.1fs)", final, time.Since(started).Seconds()))
	tail := s.logStatus(j.ID, final, true)
	s.Store.mu.Lock()
	defer s.Store.mu.Unlock()
	finished := time.Now().UTC()
	s.Store.data.Jobs[index].Finished = &finished
	s.Store.data.Jobs[index].Input = nil
	s.Store.data.Jobs[index].Log = tail
	s.Store.data.Jobs[index].Status = final
	if e != nil {
		s.Store.data.Jobs[index].Error = e.Error()
	} else {
		s.Store.data.Jobs[index].Result = result
		// A deploy with a domain chains its DNS job (a DNS failure never fails the deploy).
		if zone := stringField(j.Input, "dns_zone"); j.Action == "deploy" && zone != "" {
			in := map[string]any{"action": "dns-bind", "host": j.Host, "server": j.Input["server"], "zone": zone, "name": stringField(j.Input, "dns_name"), "port": j.Input["port"]}
			s.Store.data.Jobs = append(s.Store.data.Jobs, Job{ID: newID(), Action: "dns-bind", Input: in, Status: "queued", Actor: j.Actor, Created: finished})
		}
	}
	// Persisted console tails are kept only for recent jobs to bound the vault size.
	for i := 0; i < len(s.Store.data.Jobs)-200; i++ {
		s.Store.data.Jobs[i].Log = nil
	}
	// Keep a bounded recent history. Audit remains the durable operation ledger.
	for len(s.Store.data.Jobs) > 1000 && s.Store.data.Jobs[0].Status != "queued" && s.Store.data.Jobs[0].Status != "running" {
		s.Store.data.Jobs = s.Store.data.Jobs[1:]
	}
	_ = s.Store.save()
	go s.hub.notify()
}
func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
func stringField(m map[string]any, k string) string { v, _ := m[k].(string); return v }

// jobPage lists jobs newest first, filtered by ?action= ?status= ?host= (host "panel" = Panel
// jobs). ?upto=<job id> (the newest job when page 1 loaded) pins the pages while new jobs arrive.
// Holds s.Store.mu.
func (s *Service) jobPage(q url.Values, p paging.Req) map[string]any {
	jobs := s.Store.data.Jobs
	end := len(jobs)
	if upto := q.Get("upto"); upto != "" {
		if i := slices.IndexFunc(jobs, func(j Job) bool { return j.ID == upto }); i >= 0 {
			end = i + 1
		}
	}
	host := q.Get("host")
	match := []Job{}
	for i := end - 1; i >= 0; i-- {
		j := jobs[i]
		if (q.Get("action") == "" || j.Action == q.Get("action")) && (q.Get("status") == "" || j.Status == q.Get("status")) && (host == "" || j.Host == host || host == "panel" && j.Host == "") {
			match = append(match, publicJob(j))
		}
	}
	newest := ""
	if end > 0 {
		newest = jobs[end-1].ID
	}
	actions := []string{}
	for _, j := range jobs {
		if !slices.Contains(actions, j.Action) {
			actions = append(actions, j.Action)
		}
	}
	slices.Sort(actions)
	return paging.Slice(p, match, map[string]any{"upto": newest, "actions": actions})
}
