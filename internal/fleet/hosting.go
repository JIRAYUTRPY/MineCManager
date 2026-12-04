package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// Hosting jobs run on the Panel: game-server DNS, the Panel's own domain (Tunnel or A record).

const minecraftPort = 25565

type cfRecord struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
}

// upsertRecord updates the record of this type and name, or creates it.
func (s *Service) upsertRecord(ctx context.Context, c Cloud, zone string, body map[string]any) (string, error) {
	name, kind := body["name"].(string), body["type"].(string)
	var found []cfRecord
	if e := s.cfResult(ctx, c, "GET", "/zones/"+zone+"/dns_records?"+url.Values{"type": {kind}, "name": {name}}.Encode(), nil, &found); e != nil {
		return "", e
	}
	var out cfRecord
	method, path := "POST", "/zones/"+zone+"/dns_records"
	if len(found) > 0 {
		method, path = "PUT", path+"/"+found[0].ID
	}
	if e := s.cfResult(ctx, c, method, path, body, &out); e != nil {
		return "", e
	}
	return out.ID, nil
}
func (s *Service) deleteRecord(ctx context.Context, c Cloud, zone, id string) error {
	if id == "" || zone == "" {
		return nil
	}
	_, e := s.cfCall(ctx, c, "DELETE", "/zones/"+zone+"/dns_records/"+id, nil)
	return e
}

// addressRecord builds the A/AAAA body for an IP.
func addressRecord(name, ip string, proxied bool) (map[string]any, error) {
	addr := net.ParseIP(ip)
	if addr == nil {
		return nil, errors.New("invalid IP " + ip)
	}
	kind := "AAAA"
	if addr.To4() != nil {
		kind = "A"
	}
	return map[string]any{"type": kind, "name": name, "content": ip, "ttl": 300, "proxied": proxied, "comment": "MineCManager"}, nil
}
func intField(m map[string]any, k string) int {
	switch v := m[k].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case string:
		n, _ := strconv.Atoi(v)
		return n
	}
	return 0
}

// serverPort is the game port from the VM agent's live state, else from the job input.
func (s *Service) serverPort(host, server string, fallback int) int {
	if st, ok := s.hub.state(host); ok {
		for _, sv := range st.Servers {
			if sv.Server == server && sv.Port > 0 {
				return sv.Port
			}
		}
	}
	return fallback
}

// dnsBind points <name>.<zone> at the VM's public IP (DNS only) and, for a non-default port, adds
// the _minecraft._tcp SRV record so players type the name without a port.
func (s *Service) dnsBind(ctx context.Context, c Cloud, q map[string]any) (json.RawMessage, error) {
	host, server, zone := stringField(q, "host"), stringField(q, "server"), stringField(q, "zone")
	if !idPattern.MatchString(host) || !idPattern.MatchString(server) {
		return nil, errors.New("VM and server required")
	}
	key := host + "/" + server
	s.Store.mu.Lock()
	h, ok := s.Store.data.Hosts[host]
	old := s.Store.data.Cloud.Domains[key]
	s.Store.mu.Unlock()
	if !ok {
		return nil, errors.New("unknown VM")
	}
	if zone == "" { // rebind (IP change): keep the stored name
		zone = old.Zone
	}
	zoneName, e := s.zoneName(ctx, c, zone)
	if e != nil {
		return nil, e
	}
	name := old.Name
	if sub, set := q["name"].(string); set || name == "" {
		if name, e = fqdn(sub, zoneName); e != nil {
			return nil, e
		}
	}
	ip := h.PublicIP
	if ip == "" {
		return nil, errors.New("this VM has no public IP; add it on the VM page first")
	}
	if a := net.ParseIP(ip); a != nil && (a.IsPrivate() || a.IsLoopback()) {
		logf(ctx, "คำเตือน: %s เป็น IP ภายใน ผู้เล่นนอกเครือข่ายจะต่อไม่ได้", ip)
	}
	port := s.serverPort(host, server, intField(q, "port"))
	if port < 1 || port > 65535 {
		return nil, errors.New("server port unknown; wait for the VM agent to report the server")
	}
	// A renamed binding drops the old records first.
	if old.Name != "" && (old.Name != name || old.Zone != zone) {
		logf(ctx, "ลบ record เดิมของ %s", old.Name)
		_ = s.deleteRecord(ctx, c, old.Zone, old.Record)
		_ = s.deleteRecord(ctx, c, old.Zone, old.SRVRecord)
		old = DNSBinding{}
	}
	body, e := addressRecord(name, ip, false)
	if e != nil {
		return nil, e
	}
	logf(ctx, "ตั้ง %s %s → %s (DNS only)", body["type"], name, ip)
	b := DNSBinding{Zone: zone, Name: name, IP: ip, Port: port}
	if b.Record, e = s.upsertRecord(ctx, c, zone, body); e != nil {
		return nil, e
	}
	if port != minecraftPort {
		logf(ctx, "ตั้ง SRV _minecraft._tcp.%s → %s:%d", name, name, port)
		srv := map[string]any{"type": "SRV", "name": "_minecraft._tcp." + name, "ttl": 300, "comment": "MineCManager",
			"data": map[string]any{"priority": 0, "weight": 5, "port": port, "target": name}}
		if b.SRVRecord, e = s.upsertRecord(ctx, c, zone, srv); e != nil {
			return nil, e
		}
	} else if old.SRVRecord != "" {
		logf(ctx, "พอร์ตเป็น 25565 แล้ว ลบ SRV เดิม")
		_ = s.deleteRecord(ctx, c, zone, old.SRVRecord)
	}
	s.Store.mu.Lock()
	if s.Store.data.Cloud.Domains == nil {
		s.Store.data.Cloud.Domains = map[string]DNSBinding{}
	}
	s.Store.data.Cloud.Domains[key] = b
	e = s.Store.save()
	s.Store.mu.Unlock()
	if e != nil {
		return nil, errors.New("records set but vault persistence failed")
	}
	address := name
	if port != minecraftPort {
		logf(ctx, "ผู้เล่นใช้ %s (หรือ %s:%d)", name, name, port)
	} else {
		logf(ctx, "ผู้เล่นใช้ %s", name)
	}
	return json.Marshal(map[string]any{"address": address, "ip": ip, "port": port, "srv": b.SRVRecord != ""})
}
func (s *Service) dnsUnbind(ctx context.Context, c Cloud, q map[string]any) (json.RawMessage, error) {
	key := stringField(q, "host") + "/" + stringField(q, "server")
	s.Store.mu.Lock()
	b, ok := s.Store.data.Cloud.Domains[key]
	s.Store.mu.Unlock()
	if !ok {
		return nil, errors.New("this server has no domain")
	}
	logf(ctx, "ลบ DNS ของ %s", b.Name)
	if e := s.deleteRecord(ctx, c, b.Zone, b.Record); e != nil {
		return nil, e
	}
	if e := s.deleteRecord(ctx, c, b.Zone, b.SRVRecord); e != nil {
		return nil, e
	}
	s.Store.mu.Lock()
	delete(s.Store.data.Cloud.Domains, key)
	e := s.Store.save()
	s.Store.mu.Unlock()
	if e != nil {
		return nil, errors.New("records removed but vault persistence failed")
	}
	return json.Marshal(map[string]any{"removed": b.Name})
}

// queueDNS adds a hosting job for every domain bound to a VM (rebind on IP change, unbind on removal).
func (st *state) queueDNS(host, action, actor string) {
	for key, b := range st.Cloud.Domains {
		h, server, _ := cutKey(key)
		if h != host {
			continue
		}
		in := map[string]any{"action": action, "host": h, "server": server, "port": b.Port}
		st.Jobs = append(st.Jobs, Job{ID: newID(), Action: action, Input: in, Status: "queued", Actor: actor, Created: time.Now().UTC()})
	}
}
func cutKey(k string) (string, string, bool) {
	for i := range k {
		if k[i] == '/' {
			return k[:i], k[i+1:], true
		}
	}
	return k, "", false
}

// tunnelSetup creates (or reuses) a remotely managed tunnel routing <name>.<zone> to the Panel and
// hands its token to the cloudflared sidecar through TunnelTokenFile.
func (s *Service) tunnelSetup(ctx context.Context, c Cloud, q map[string]any) (json.RawMessage, error) {
	if s.TunnelTokenFile == "" {
		return nil, errors.New("the cloudflared sidecar is not configured (MCM_TUNNEL_TOKEN_FILE); use compose.yaml")
	}
	if !cfID.MatchString(c.Account) {
		return nil, errors.New("connect a Cloudflare account first")
	}
	zone := stringField(q, "zone")
	zoneName, e := s.zoneName(ctx, c, zone)
	if e != nil {
		return nil, e
	}
	name, e := fqdn(stringField(q, "name"), zoneName)
	if e != nil {
		return nil, e
	}
	if c.PanelDNS.Name == name {
		return nil, errors.New(name + " already points at the Panel by A record; remove it first")
	}
	base := "/accounts/" + c.Account + "/cfd_tunnel"
	t := c.Tunnel
	if t.ID == "" {
		logf(ctx, "สร้าง Cloudflare Tunnel")
		var created struct {
			ID string `json:"id"`
		}
		if e = s.cfResult(ctx, c, "POST", base, map[string]any{"name": "minecmanager-" + newID()[:8], "config_src": "cloudflare"}, &created); e != nil {
			return nil, e
		}
		t.ID = created.ID
		s.saveTunnel(t) // remembered at once so a later failure can still remove it
	}
	if t.Hostname != "" && t.Hostname != name {
		logf(ctx, "ลบ CNAME เดิม %s", t.Hostname)
		_ = s.deleteRecord(ctx, c, t.Zone, t.RecordID)
	}
	logf(ctx, "ตั้ง ingress %s → %s", name, s.TunnelOrigin)
	ingress := map[string]any{"config": map[string]any{"ingress": []map[string]any{{"hostname": name, "service": s.TunnelOrigin}, {"service": "http_status:404"}}}}
	if e = s.cfResult(ctx, c, "PUT", base+"/"+t.ID+"/configurations", ingress, nil); e != nil {
		return nil, e
	}
	logf(ctx, "ตั้ง CNAME %s → tunnel (proxied)", name)
	cname := map[string]any{"type": "CNAME", "name": name, "content": t.ID + ".cfargotunnel.com", "ttl": 1, "proxied": true, "comment": "MineCManager Panel"}
	if t.RecordID, e = s.upsertRecord(ctx, c, zone, cname); e != nil {
		return nil, e
	}
	t.Hostname, t.Zone = name, zone
	s.saveTunnel(t)
	var token string
	if e = s.cfResult(ctx, c, "GET", base+"/"+t.ID+"/token", nil, &token); e != nil || token == "" {
		return nil, errors.New("could not read the tunnel token")
	}
	logf(ctx, "ส่ง token ให้ cloudflared (ไม่แสดง token)")
	if e = writeSecret(s.TunnelTokenFile, token); e != nil {
		return nil, errors.New("could not write the tunnel token file")
	}
	status := s.waitTunnel(ctx, c, t.ID, 90*time.Second)
	if status != "healthy" {
		logf(ctx, "tunnel ยัง %s: ตรวจว่า service cloudflared ใน docker compose รันอยู่", firstNonEmpty(status, "ไม่ตอบ"))
	} else {
		logf(ctx, "Tunnel พร้อม: https://%s", name)
	}
	return json.Marshal(map[string]any{"url": "https://" + name, "status": status})
}
func (s *Service) saveTunnel(t Tunnel) {
	s.Store.mu.Lock()
	s.Store.data.Cloud.Tunnel = t
	_ = s.Store.save()
	s.Store.mu.Unlock()
}

type tunnelInfo struct {
	Status      string `json:"status"`
	Connections []struct {
		ColoName string `json:"colo_name"`
	} `json:"connections"`
}

func (s *Service) tunnelStatus(ctx context.Context, c Cloud, id string) (tunnelInfo, error) {
	var t tunnelInfo
	e := s.cfResult(ctx, c, "GET", "/accounts/"+c.Account+"/cfd_tunnel/"+id, nil, &t)
	return t, e
}
func (s *Service) waitTunnel(ctx context.Context, c Cloud, id string, limit time.Duration) string {
	deadline := time.Now().Add(limit)
	last := ""
	for {
		if t, e := s.tunnelStatus(ctx, c, id); e == nil {
			if t.Status != last {
				logf(ctx, "สถานะ tunnel: %s (%d connection)", t.Status, len(t.Connections))
				last = t.Status
			}
			if t.Status == "healthy" {
				return last
			}
		}
		if time.Now().After(deadline) {
			return last
		}
		select {
		case <-ctx.Done():
			return last
		case <-time.After(s.tunnelPoll()):
		}
	}
}
func (s *Service) tunnelPoll() time.Duration {
	if s.TunnelPoll > 0 {
		return s.TunnelPoll
	}
	return 3 * time.Second
}
func (s *Service) tunnelRemove(ctx context.Context, c Cloud) (json.RawMessage, error) {
	t := c.Tunnel
	if t.ID == "" {
		return nil, errors.New("the Panel has no tunnel")
	}
	if s.TunnelTokenFile != "" {
		logf(ctx, "หยุดส่ง token ให้ cloudflared")
		if e := os.Remove(s.TunnelTokenFile); e != nil && !os.IsNotExist(e) {
			return nil, errors.New("could not remove the tunnel token file")
		}
	}
	if e := s.deleteRecord(ctx, c, t.Zone, t.RecordID); e != nil {
		return nil, e
	}
	base := "/accounts/" + c.Account + "/cfd_tunnel/" + t.ID
	logf(ctx, "ตัดการเชื่อมต่อและลบ tunnel")
	_, _ = s.cfCall(ctx, c, "DELETE", base+"/connections", nil)
	if _, e := s.cfCall(ctx, c, "DELETE", base, nil); e != nil {
		return nil, e
	}
	s.saveTunnel(Tunnel{})
	return json.Marshal(map[string]any{"removed": t.Hostname})
}

// panelDNS points <name>.<zone> at the Panel's own public IP (for a Panel on a public server).
func (s *Service) panelDNS(ctx context.Context, c Cloud, q map[string]any) (json.RawMessage, error) {
	old := c.PanelDNS
	if q["remove"] == true {
		if old.Name == "" {
			return nil, errors.New("no Panel domain set")
		}
		logf(ctx, "ลบ %s", old.Name)
		if e := s.deleteRecord(ctx, c, old.Zone, old.Record); e != nil {
			return nil, e
		}
		s.setPanelDNS(DNSBinding{})
		return json.Marshal(map[string]any{"removed": old.Name})
	}
	zone := stringField(q, "zone")
	zoneName, e := s.zoneName(ctx, c, zone)
	if e != nil {
		return nil, e
	}
	name, e := fqdn(stringField(q, "name"), zoneName)
	if e != nil {
		return nil, e
	}
	if c.Tunnel.Hostname == name {
		return nil, errors.New(name + " is served by the tunnel already")
	}
	body, e := addressRecord(name, stringField(q, "ip"), q["proxied"] == true)
	if e != nil {
		return nil, e
	}
	if old.Name != "" && old.Name != name {
		_ = s.deleteRecord(ctx, c, old.Zone, old.Record)
	}
	logf(ctx, "ตั้ง %s %s → %s", body["type"], name, body["content"])
	b := DNSBinding{Zone: zone, Name: name, IP: body["content"].(string), Proxied: q["proxied"] == true}
	if b.Record, e = s.upsertRecord(ctx, c, zone, body); e != nil {
		return nil, e
	}
	s.setPanelDNS(b)
	return json.Marshal(map[string]any{"url": "https://" + name})
}
func (s *Service) setPanelDNS(b DNSBinding) {
	s.Store.mu.Lock()
	s.Store.data.Cloud.PanelDNS = b
	_ = s.Store.save()
	s.Store.mu.Unlock()
}

// writeSecret replaces a file atomically with mode 0600.
func writeSecret(path, value string) error {
	f, e := os.CreateTemp(filepath.Dir(path), ".token-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if e = f.Chmod(0o600); e == nil {
		_, e = f.WriteString(value)
	}
	if e == nil {
		e = f.Sync()
	}
	if ce := f.Close(); e == nil {
		e = ce
	}
	if e == nil {
		e = os.Rename(f.Name(), path)
	}
	return e
}
