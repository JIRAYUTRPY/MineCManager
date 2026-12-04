package fleet

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"
)

// handleCloud serves the Hosting API (/v1/fleet/cloud…, /v1/fleet/zones). Calls to Cloudflare are
// made without holding the vault lock. The caller has audited the intent.
func (s *Service) handleCloud(w http.ResponseWriter, r *http.Request, actor, path string) bool {
	if path != "zones" && path != "cloud" && !strings.HasPrefix(path, "cloud/") {
		return false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	status, result := 200, any(nil)
	fail := func(code int, e error) { status, result = code, e }
	c, e := s.freshCloud(ctx)
	if e != nil && path != "cloud/token" {
		fail(502, e)
	}
	switch {
	case e != nil && path != "cloud/token":
	case path == "zones" && r.Method == "GET":
		if z, e := s.zones(ctx, c); e != nil {
			fail(502, e)
		} else {
			result = map[string]any{"zones": z}
		}
	case path == "cloud" && r.Method == "GET":
		result = s.cloudStatus(ctx, c)
	case path == "cloud/token" && r.Method == "PUT":
		var q struct{ Token, Account string }
		if decode(w, r, &q) != nil {
			fail(400, errString("token required"))
		} else if out, e := s.connectToken(ctx, strings.TrimSpace(q.Token), q.Account, nil); e != nil {
			fail(400, e)
		} else {
			result = out
		}
	case path == "cloud/token" && r.Method == "DELETE":
		s.Store.mu.Lock()
		cl := &s.Store.data.Cloud
		if cl.Tunnel.ID != "" {
			s.Store.mu.Unlock()
			fail(409, errString("remove the Panel tunnel first"))
			break
		}
		cl.Token, cl.TokenID, cl.OAuth = "", "", nil
		if cl.Storage.Derived {
			cl.Storage.Derived = false
		}
		e := s.Store.save()
		s.Store.mu.Unlock()
		s.caps.reset()
		if e != nil {
			fail(503, errString("vault persistence failed"))
		} else {
			result = map[string]bool{"disconnected": true}
		}
	case path == "cloud/storage" && r.Method == "PUT":
		var st Storage
		if decode(w, r, &st) != nil {
			fail(400, errString("invalid storage settings"))
			break
		}
		s.Store.mu.Lock()
		old := s.Store.data.Cloud.Storage
		if st.Provider == old.Provider && st.SecretKey == "" && st.AccessKey == old.AccessKey {
			st.SecretKey = old.SecretKey // a form never echoes the secret
		}
		if st.Provider == "r2" && st.AccessKey == "" {
			st.SecretKey, st.Derived = "", true
		} else {
			st.Derived = false
		}
		if st.Provider != "custom" {
			st.Endpoint = ""
		}
		if e := validStorage(st); e != nil {
			s.Store.mu.Unlock()
			fail(400, e)
			break
		}
		if st.Derived && (s.Store.data.Cloud.TokenID == "" || s.Store.data.Cloud.OAuth != nil) {
			s.Store.mu.Unlock()
			fail(400, errString("R2 keys can be derived only from a Cloudflare API token; enter S3 keys instead"))
			break
		}
		if st.Provider != "s3" && st.Provider != "custom" {
			st.Region = ""
		}
		s.Store.data.Cloud.Storage = st
		e := s.Store.save()
		s.Store.mu.Unlock()
		if e != nil {
			fail(503, errString("vault persistence failed"))
		} else {
			result = map[string]bool{"saved": true}
		}
	case path == "cloud/buckets" && r.Method == "GET":
		if b, e := s.r2Buckets(ctx, c); e != nil {
			fail(502, e)
		} else {
			result = map[string]any{"buckets": b}
		}
	case path == "cloud/buckets" && r.Method == "POST":
		var q struct{ Name string }
		if decode(w, r, &q) != nil || !bucketName.MatchString(q.Name) {
			fail(400, errString("bucket: 3-63 lowercase letters, digits, . or -"))
		} else if e := s.cfResult(ctx, c, "POST", "/accounts/"+c.Account+"/r2/buckets", map[string]string{"name": q.Name}, nil); e != nil {
			fail(502, e)
		} else {
			result = map[string]string{"created": q.Name}
		}
	case path == "cloud/oauth/start" && r.Method == "POST":
		var q struct{ Redirect string }
		if decode(w, r, &q) != nil || !strings.HasSuffix(q.Redirect, "/fleet/hosting") || !(strings.HasPrefix(q.Redirect, "https://") || strings.HasPrefix(q.Redirect, "http://")) {
			fail(400, errString("redirect must be this Panel's /fleet/hosting URL"))
		} else if u, e := s.oauthStart(actor, firstNonEmpty(s.OAuthRedirect, q.Redirect)); e != nil {
			fail(400, e)
		} else {
			result = map[string]string{"url": u}
		}
	case path == "cloud/oauth/callback" && r.Method == "POST":
		var q struct{ Code, State, Account string }
		if decode(w, r, &q) != nil {
			fail(400, errString("invalid callback"))
		} else if out, e := s.oauthFinish(ctx, actor, q.Code, q.State, q.Account); e != nil {
			fail(400, e)
		} else {
			result = out
		}
	default:
		http.NotFound(w, r)
		return true
	}
	if e := s.Audit(actor, "", r.Method+" fleet/"+path, "result", status); e != nil {
		http.Error(w, "audit failed; change may be persisted", 503)
		return true
	}
	if err, ok := result.(error); ok {
		http.Error(w, err.Error(), status)
		return true
	}
	reply(w, status, result)
	return true
}

type errString string

func (e errString) Error() string { return string(e) }

// cloudStatus is the Hosting page's view: never secrets, live checks where cheap.
func (s *Service) cloudStatus(ctx context.Context, c Cloud) map[string]any {
	s.Store.mu.Lock()
	domains := []map[string]any{}
	for k, b := range s.Store.data.Cloud.Domains {
		host, server, _ := cutKey(k)
		domains = append(domains, map[string]any{"host": host, "server": server, "name": b.Name, "zone": b.Zone, "ip": b.IP, "port": b.Port, "srv": b.SRVRecord != ""})
	}
	s.Store.mu.Unlock()
	sort.Slice(domains, func(i, j int) bool { return domains[i]["name"].(string) < domains[j]["name"].(string) })
	access, _ := storageKeys(c)
	st := c.Storage
	out := map[string]any{
		"connected": c.Token != "", "auth": map[bool]string{true: "oauth", false: "token"}[c.OAuth != nil],
		"account": c.Account, "account_name": c.AccountName, "token_template": TokenTemplate, "oauth_available": s.OAuthClientID != "",
		"tunnel_available": s.TunnelTokenFile != "",
		"storage": map[string]any{"provider": st.Provider, "provider_name": storageProviderName(st.Provider), "bucket": st.Bucket, "region": st.Region, "endpoint": st.Endpoint,
			"access_key": st.AccessKey, "secret_set": st.SecretKey != "", "derived": st.Derived, "ready": st.Bucket != "" && access != ""},
		"panel_dns": map[string]any{"name": c.PanelDNS.Name, "ip": c.PanelDNS.IP, "proxied": c.PanelDNS.Proxied},
		"domains":   domains,
	}
	if c.Token == "" {
		return out
	}
	out["capabilities"] = s.capabilities(ctx, c)
	if c.Tunnel.ID != "" {
		t := map[string]any{"hostname": c.Tunnel.Hostname, "status": "unknown", "connections": 0}
		if info, e := s.tunnelStatus(ctx, c, c.Tunnel.ID); e == nil {
			t["status"], t["connections"] = info.Status, len(info.Connections)
		}
		out["tunnel"] = t
	}
	return out
}
