package fleet

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testAccount = "acc0000000000000000000000000000a"
	testZone    = "f00d000000000000000000000000000b"
	testToken   = "cf-api-token-value-0123456789"
)

// fakeCloudflare implements the slice of the Cloudflare API the Hosting page uses.
type fakeCloudflare struct {
	mu      sync.Mutex
	records map[string]map[string]any // id → record
	tunnels map[string]string         // id → status
	ingress any
	next    int
	calls   []string
}

func (f *fakeCloudflare) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	ok := func(v any) {
		json.NewEncoder(w).Encode(map[string]any{"success": true, "result": v, "result_info": map[string]int{"total_pages": 1}})
	}
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		w.WriteHeader(403)
		json.NewEncoder(w).Encode(map[string]any{"success": false, "errors": []map[string]any{{"code": 9109, "message": "Invalid access token"}}})
		return
	}
	var body map[string]any
	json.NewDecoder(r.Body).Decode(&body)
	p := r.URL.Path
	recs := "/zones/" + testZone + "/dns_records"
	tun := "/accounts/" + testAccount + "/cfd_tunnel"
	switch {
	case p == "/accounts":
		ok([]map[string]string{{"id": testAccount, "name": "Acme"}})
	case p == "/user/tokens/verify":
		ok(map[string]string{"id": "tok-id", "status": "active"})
	case p == "/zones":
		ok([]map[string]string{{"id": testZone, "name": "example.com", "status": "active"}})
	case p == "/zones/"+testZone:
		ok(map[string]string{"id": testZone, "name": "example.com"})
	case p == recs && r.Method == "GET":
		out := []map[string]any{}
		for _, rec := range f.records {
			if rec["type"] == r.URL.Query().Get("type") && rec["name"] == r.URL.Query().Get("name") {
				out = append(out, rec)
			}
		}
		ok(out)
	case p == recs && r.Method == "POST":
		f.next++
		id := fmt.Sprintf("%032d", f.next)
		body["id"] = id
		f.records[id] = body
		ok(body)
	case strings.HasPrefix(p, recs+"/") && r.Method == "PUT":
		id := strings.TrimPrefix(p, recs+"/")
		body["id"] = id
		f.records[id] = body
		ok(body)
	case strings.HasPrefix(p, recs+"/") && r.Method == "DELETE":
		delete(f.records, strings.TrimPrefix(p, recs+"/"))
		ok(map[string]string{})
	case p == tun && r.Method == "GET", p == "/accounts/"+testAccount+"/r2/buckets":
		ok(map[string]any{"buckets": []map[string]string{{"name": "mc-backups"}}})
	case p == tun && r.Method == "POST":
		if body["config_src"] != "cloudflare" {
			w.WriteHeader(400)
			return
		}
		f.tunnels["tun1"] = "inactive"
		ok(map[string]string{"id": "tun1"})
	case p == tun+"/tun1/configurations":
		f.ingress = body
		ok(map[string]any{})
	case p == tun+"/tun1/token":
		f.tunnels["tun1"] = "healthy" // the sidecar picks the token up
		ok("tunnel-token-secret")
	case p == tun+"/tun1" && r.Method == "GET":
		ok(map[string]any{"status": f.tunnels["tun1"], "connections": []map[string]string{{"colo_name": "bkk01"}}})
	case p == tun+"/tun1/connections":
		ok(map[string]any{})
	case p == tun+"/tun1" && r.Method == "DELETE":
		delete(f.tunnels, "tun1")
		ok(map[string]any{})
	default:
		w.WriteHeader(404)
		json.NewEncoder(w).Encode(map[string]any{"success": false})
	}
}
func (f *fakeCloudflare) find(kind, name string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var found map[string]any
	n := 0
	for _, r := range f.records {
		if r["type"] == kind && r["name"] == name {
			found = r
			n++
		}
	}
	if n > 1 {
		return map[string]any{"duplicate": n}
	}
	return found
}
func hostingFixture(t *testing.T) (*Service, *fakeRunner, *fakeCloudflare) {
	s, r := fixture(t)
	f := &fakeCloudflare{records: map[string]map[string]any{}, tunnels: map[string]string{}}
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	old := cloudflareAPI
	cloudflareAPI = srv.URL
	t.Cleanup(func() { cloudflareAPI = old })
	s.Client = srv.Client()
	s.TunnelTokenFile = filepath.Join(t.TempDir(), "token")
	s.TunnelOrigin = "http://panel:9090"
	s.TunnelPoll = time.Millisecond
	return s, r, f
}
func runJobs(s *Service) {
	for i := 0; i < 10; i++ {
		s.tick(context.Background())
	}
}
func lastJob(s *Service) Job { return s.Store.data.Jobs[len(s.Store.data.Jobs)-1] }

func TestHostingConnectsTokenWithoutLeakingIt(t *testing.T) {
	s, _, _ := hostingFixture(t)
	if w := call(s, "PUT", "cloud/token", `{"token":"wrong-token-value-000000000"}`); w.Code != 400 {
		t.Fatal(w.Code, w.Body)
	}
	if w := call(s, "PUT", "cloud/token", `{"token":"`+testToken+`"}`); w.Code != 200 || !strings.Contains(w.Body.String(), "Acme") {
		t.Fatal(w.Code, w.Body)
	}
	w := call(s, "GET", "cloud", "")
	var st struct {
		Connected    bool
		Capabilities map[string]bool
		Storage      struct {
			Provider string
			Derived  bool
		}
	}
	json.Unmarshal(w.Body.Bytes(), &st)
	if strings.Contains(w.Body.String(), testToken) || !st.Connected || !st.Capabilities["zones"] || !st.Capabilities["tunnel"] || !st.Capabilities["r2"] || st.Storage.Provider != "r2" || !st.Storage.Derived {
		t.Fatal(w.Body)
	}
	// R2 S3 keys come from the token: access key = token ID, secret = SHA-256(token).
	ak, sk := storageKeys(s.Store.data.Cloud)
	if ak != "tok-id" || len(sk) != 64 || sk == testToken {
		t.Fatal(ak, sk)
	}
	if w = call(s, "GET", "zones", ""); !strings.Contains(w.Body.String(), "example.com") {
		t.Fatal(w.Body)
	}
	if w = call(s, "GET", "cloud/buckets", ""); !strings.Contains(w.Body.String(), "mc-backups") {
		t.Fatal(w.Body)
	}
	if w = call(s, "PUT", "cloud/storage", `{"provider":"r2","bucket":"mc-backups"}`); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if w = call(s, "PUT", "cloud/storage", `{"provider":"s3","bucket":"mc-backups","region":"ap-southeast-1"}`); w.Code != 400 {
		t.Fatal("S3 without keys accepted", w.Body)
	}
	if w = call(s, "PUT", "cloud/storage", `{"provider":"custom","endpoint":"https://minio.lan:9000/x","bucket":"b1x","access_key":"a","secret_key":"b"}`); w.Code != 400 {
		t.Fatal("endpoint with path accepted")
	}
	if w = call(s, "PUT", "cloud/storage", `{"provider":"custom","endpoint":"https://minio.lan:9000","bucket":"b1x","access_key":"a","secret_key":"b"}`); w.Code != 200 {
		t.Fatal(w.Body)
	}
	// Leaving the secret empty keeps it.
	if w = call(s, "PUT", "cloud/storage", `{"provider":"custom","endpoint":"https://minio.lan:9000","bucket":"b2x","access_key":"a"}`); w.Code != 200 || s.Store.data.Cloud.Storage.SecretKey != "b" {
		t.Fatal(w.Body)
	}
	if w = call(s, "DELETE", "cloud/token", ""); w.Code != 200 || s.Store.data.Cloud.Token != "" {
		t.Fatal(w.Body)
	}
}

func TestGameDomainBindRebindAndUnbind(t *testing.T) {
	s, _, f := hostingFixture(t)
	addHost(t, s)
	call(s, "PUT", "cloud/token", `{"token":"`+testToken+`"}`)
	if w := call(s, "POST", "jobs", `{"action":"dns-bind","input":{"host":"game","server":"survival","zone":"`+testZone+`","name":"mc","port":25570}}`); w.Code != 202 {
		t.Fatal(w.Body)
	}
	runJobs(s)
	if j := lastJob(s); j.Status != "succeeded" || j.Host != "" {
		t.Fatal(j.Status, j.Error)
	}
	a, srv := f.find("A", "mc.example.com"), f.find("SRV", "_minecraft._tcp.mc.example.com")
	if a == nil || a["content"] != "203.0.113.1" || a["proxied"] != false || srv == nil || srv["data"].(map[string]any)["port"] != float64(25570) {
		t.Fatal(a, srv)
	}
	// Binding again updates in place.
	call(s, "POST", "jobs", `{"action":"dns-bind","input":{"host":"game","server":"survival","zone":"`+testZone+`","name":"mc","port":25570}}`)
	runJobs(s)
	if f.find("A", "mc.example.com")["duplicate"] != nil {
		t.Fatal("duplicate record")
	}
	// A new public IP rebinds every domain of the VM.
	h := strings.Replace(hostJSON(), "203.0.113.1", "198.51.100.7", 1)
	if w := call(s, "PUT", "hosts", h); w.Code != 201 {
		t.Fatal(w.Code, w.Body)
	}
	runJobs(s)
	if a = f.find("A", "mc.example.com"); a["content"] != "198.51.100.7" {
		t.Fatal("not rebound", a, lastJob(s).Error)
	}
	if w := call(s, "GET", "cloud", ""); !strings.Contains(w.Body.String(), `"name":"mc.example.com"`) {
		t.Fatal(w.Body)
	}
	call(s, "POST", "jobs", `{"action":"dns-unbind","input":{"host":"game","server":"survival"}}`)
	runJobs(s)
	if f.find("A", "mc.example.com") != nil || f.find("SRV", "_minecraft._tcp.mc.example.com") != nil || len(s.Store.data.Cloud.Domains) != 0 {
		t.Fatal("unbind left records")
	}
}

func TestDeployWithDomainChainsDNSJob(t *testing.T) {
	s, r, f := hostingFixture(t)
	addHost(t, s)
	call(s, "PUT", "cloud/token", `{"token":"`+testToken+`"}`)
	call(s, "POST", "jobs", `{"host":"game","action":"deploy","input":{"server":"survival","port":25565,"dns_zone":"`+testZone+`","dns_name":"play"}}`)
	runJobs(s)
	if _, leaked := r.input["dns_zone"]; leaked {
		t.Fatal("domain sent to the VM")
	}
	if j := lastJob(s); j.Action != "dns-bind" || j.Status != "succeeded" {
		t.Fatal(j.Action, j.Status, j.Error)
	}
	if f.find("A", "play.example.com") == nil || f.find("SRV", "_minecraft._tcp.play.example.com") != nil {
		t.Fatal("expected A only for the default port")
	}
	// Removing the VM removes its domains.
	if w := call(s, "DELETE", "hosts/game", ""); w.Code != 200 {
		t.Fatal(w.Body)
	}
	runJobs(s)
	if f.find("A", "play.example.com") != nil {
		t.Fatal("domain kept after VM removal")
	}
}

func TestPanelTunnelSetupAndRemove(t *testing.T) {
	s, _, f := hostingFixture(t)
	call(s, "PUT", "cloud/token", `{"token":"`+testToken+`"}`)
	call(s, "POST", "jobs", `{"action":"tunnel-setup","input":{"zone":"`+testZone+`","name":"panel"}}`)
	runJobs(s)
	if j := lastJob(s); j.Status != "succeeded" || !strings.Contains(string(j.Result), "https://panel.example.com") || !strings.Contains(string(j.Result), "healthy") {
		t.Fatal(j.Status, j.Error, string(j.Result))
	}
	if b, _ := os.ReadFile(s.TunnelTokenFile); string(b) != "tunnel-token-secret" {
		t.Fatal("token file", string(b))
	}
	if info, _ := os.Stat(s.TunnelTokenFile); info.Mode().Perm() != 0o600 {
		t.Fatal(info.Mode())
	}
	c := f.find("CNAME", "panel.example.com")
	if c == nil || c["content"] != "tun1.cfargotunnel.com" || c["proxied"] != true || !strings.Contains(fmt.Sprint(f.ingress), "http://panel:9090") {
		t.Fatal(c, f.ingress)
	}
	w := call(s, "GET", "cloud", "")
	if !strings.Contains(w.Body.String(), `"status":"healthy"`) || strings.Contains(w.Body.String(), "tunnel-token-secret") {
		t.Fatal(w.Body)
	}
	if w = call(s, "DELETE", "cloud/token", ""); w.Code != 409 {
		t.Fatal("disconnect allowed with a live tunnel")
	}
	call(s, "POST", "jobs", `{"action":"tunnel-remove"}`)
	runJobs(s)
	if _, e := os.Stat(s.TunnelTokenFile); !os.IsNotExist(e) || f.find("CNAME", "panel.example.com") != nil || s.Store.data.Cloud.Tunnel.ID != "" {
		t.Fatal("tunnel not removed", lastJob(s).Error)
	}
}

func TestLegacyCloudMigratesToR2Storage(t *testing.T) {
	var c Cloud
	if e := json.Unmarshal([]byte(`{"token":"t","account":"a","access_key":"k","secret_key":"s","bucket":"b"}`), &c); e != nil {
		t.Fatal(e)
	}
	if c.Storage != (Storage{Provider: "r2", Bucket: "b", AccessKey: "k", SecretKey: "s"}) || c.Token != "t" {
		t.Fatal(c)
	}
}

func TestOAuthRejectsUnknownStateAndOtherActor(t *testing.T) {
	s, _, _ := hostingFixture(t)
	if _, e := s.oauthStart("admin", "https://p/fleet/hosting"); e == nil {
		t.Fatal("OAuth without a client ID")
	}
	s.OAuthClientID = "client"
	u, e := s.oauthStart("admin", "https://p/fleet/hosting")
	if e != nil || !strings.Contains(u, "code_challenge_method=S256") {
		t.Fatal(u, e)
	}
	state := u[strings.Index(u, "state=")+6:]
	state = state[:strings.IndexByte(state+"&", '&')]
	if _, e = s.oauthFinish(context.Background(), "mallory", "code", state, ""); e == nil {
		t.Fatal("another actor finished the sign-in")
	}
	if _, e = s.oauthFinish(context.Background(), "admin", "code", state, ""); e == nil || !strings.Contains(e.Error(), "expired") {
		t.Fatal("state was reusable", e)
	}
}
