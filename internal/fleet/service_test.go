package fleet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeRunner struct {
	calls   int
	input   map[string]any
	err     error
	servers string // JSON array returned by the servers action
	metrics string // JSON returned by the metrics action, when set
}

func (f *fakeRunner) Run(_ context.Context, _ Host, q map[string]any) (json.RawMessage, error) {
	f.calls++
	f.input = q
	if q["action"] == "metrics" && f.metrics != "" {
		return json.RawMessage(f.metrics), f.err
	}
	if q["action"] == "metrics" {
		return json.RawMessage(`{"cpu_count":2,"ram_total":1024,"disk_total":4096}`), f.err
	}
	if q["action"] == "servers" && f.servers != "" {
		return json.RawMessage(`{"servers":` + f.servers + `}`), f.err
	}
	return json.RawMessage(`{"ok":true}`), f.err
}
func fixture(t *testing.T) (*Service, *fakeRunner) {
	t.Helper()
	store, e := Open(filepath.Join(t.TempDir(), "state"), bytes.Repeat([]byte{1}, 32))
	if e != nil {
		t.Fatal(e)
	}
	runner := &fakeRunner{}
	return &Service{Store: store, Runner: runner, Guard: func(string) bool { return true }, Audit: func(string, string, string, string, int) error { return nil }}, runner
}
func call(s *Service, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, "/v1/fleet/"+path, strings.NewReader(body))
	s.Handle(w, r, "admin")
	return w
}
func hostJSON() string {
	return `{"id":"game","public_ip":"203.0.113.1","private_ip":"10.0.0.1","address":"10.0.0.1","port":22,"user":"root","fingerprint":"SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA","password":"super-secret"}`
}
func addHost(t *testing.T, s *Service) {
	t.Helper()
	if w := call(s, "POST", "hosts", hostJSON()); w.Code != 201 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}
func TestVaultEncryptsAndAuthenticates(t *testing.T) {
	s, _ := fixture(t)
	addHost(t, s)
	b, e := os.ReadFile(s.Store.path)
	if e != nil {
		t.Fatal(e)
	}
	if bytes.Contains(b, []byte("super-secret")) {
		t.Fatal("plaintext secret")
	}
	opened, e := Open(s.Store.path, bytes.Repeat([]byte{1}, 32))
	if e != nil || opened.data.Hosts["game"].Password != "super-secret" {
		t.Fatal("round trip", e)
	}
	if _, e = Open(s.Store.path, bytes.Repeat([]byte{2}, 32)); e == nil {
		t.Fatal("wrong key accepted")
	}
	b[len(b)-1] ^= 1
	os.WriteFile(s.Store.path, b, 0600)
	if _, e = Open(s.Store.path, bytes.Repeat([]byte{1}, 32)); e == nil {
		t.Fatal("tamper accepted")
	}
}
func TestPublicResponsesHideSecrets(t *testing.T) {
	s, _ := fixture(t)
	addHost(t, s)
	w := call(s, "GET", "hosts", "")
	if strings.Contains(w.Body.String(), "super-secret") || strings.Contains(w.Body.String(), "password") {
		t.Fatal(w.Body)
	}
	w = call(s, "POST", "jobs", `{"host":"game","action":"command","input":{"command":"secret-command","confirm":"ROOT"}}`)
	if w.Code != 202 || strings.Contains(w.Body.String(), "secret-command") {
		t.Fatal(w.Code, w.Body)
	}
	w = call(s, "GET", "jobs", "")
	if strings.Contains(w.Body.String(), "secret-command") {
		t.Fatal("job input leaked")
	}
}
func TestRevokePreventsQueuedDispatch(t *testing.T) {
	s, r := fixture(t)
	addHost(t, s)
	call(s, "POST", "jobs", `{"host":"game","action":"metrics"}`)
	s.Guard = func(string) bool { return false }
	s.tick(context.Background())
	if r.calls != 1 || s.Store.data.Jobs[0].Status != "failed" {
		t.Fatal("revoked job ran")
	}
}
func TestAuditFailurePreventsDispatch(t *testing.T) {
	s, r := fixture(t)
	addHost(t, s)
	call(s, "POST", "jobs", `{"host":"game","action":"metrics"}`)
	s.Audit = func(string, string, string, string, int) error { return errors.New("disk failed") }
	s.tick(context.Background())
	if r.calls != 1 {
		t.Fatal("unaudited command ran")
	}
}
func TestJobLifecycleAndUntrustedUploadURL(t *testing.T) {
	s, r := fixture(t)
	addHost(t, s)
	w := call(s, "POST", "jobs", `{"host":"game","action":"backup","input":{"server":"survival","upload_url":"https://attacker.invalid","r2_key":"bad"}}`)
	if w.Code != 202 {
		t.Fatal(w.Body)
	}
	s.tick(context.Background())
	if r.calls != 2 || r.input["upload_url"] != nil || s.Store.data.Jobs[0].Status != "succeeded" || s.Store.data.Jobs[0].Input != nil {
		t.Fatal("invalid lifecycle")
	}
}
func TestRestartDoesNotReplayRunningJobs(t *testing.T) {
	s, _ := fixture(t)
	s.Store.data.Jobs = []Job{{ID: "x", Status: "running"}, {ID: "y", Status: "queued"}}
	if e := s.Store.save(); e != nil {
		t.Fatal(e)
	}
	store, e := Open(s.Store.path, bytes.Repeat([]byte{1}, 32))
	if e != nil {
		t.Fatal(e)
	}
	if store.data.Jobs[0].Status != "interrupted" || store.data.Jobs[1].Status != "queued" {
		t.Fatal(store.data.Jobs)
	}
}
func TestScheduleAndRevocation(t *testing.T) {
	s, r := fixture(t)
	addHost(t, s)
	sc := Schedule{ID: "daily", Host: "game", Server: "survival", EveryHours: 24, Retain: 7, Enabled: true, Actor: "admin", Next: time.Now().Add(-time.Hour)}
	s.Store.data.Schedules[sc.ID] = sc
	s.tick(context.Background())
	if r.calls != 2 || r.input["action"] != "backup" {
		t.Fatal("schedule did not dispatch")
	}
	s.Guard = func(string) bool { return false }
	sc.Next = time.Now().Add(-time.Hour)
	s.Store.data.Schedules[sc.ID] = sc
	s.tick(context.Background())
	if s.Store.data.Schedules[sc.ID].Enabled {
		t.Fatal("revoked schedule not disabled")
	}
}
func TestHostValidationAndFailureLatch(t *testing.T) {
	s, _ := fixture(t)
	bad := strings.Replace(hostJSON(), "10.0.0.1", "$(touch /tmp/oops)", -1)
	if w := call(s, "POST", "hosts", bad); w.Code != 400 {
		t.Fatal("invalid address accepted")
	}
	noIP := strings.NewReplacer(`"public_ip":"203.0.113.1",`, "", `"private_ip":"10.0.0.1",`, "", `"address":"10.0.0.1",`, "").Replace(hostJSON())
	if w := call(s, "POST", "hosts/test", noIP); w.Code != 400 {
		t.Fatal("host without any IP accepted", w.Code)
	}
	privateOnly := strings.NewReplacer(`"public_ip":"203.0.113.1",`, "", `"address":"10.0.0.1",`, "").Replace(hostJSON())
	if w := call(s, "POST", "hosts/test", privateOnly); w.Code != 200 {
		t.Fatal("private IP alone rejected", w.Code, w.Body)
	}
	s.Store.path = filepath.Join(t.TempDir(), "missing", "vault")
	if w := call(s, "POST", "hosts", hostJSON()); w.Code != 503 {
		t.Fatal(w.Code)
	}
	if w := call(s, "GET", "hosts", ""); w.Code != 503 {
		t.Fatal("persistence failure not latched")
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestDNSDefaultsToUnproxiedAndRejectsBadIP(t *testing.T) {
	s, _ := fixture(t)
	s.Client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api.cloudflare.com" || r.Header.Get("Authorization") != "Bearer token" {
			t.Fatal("wrong endpoint/auth")
		}
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if body["proxied"] != false {
			t.Fatal("game proxied")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"success":true}`))}, nil
	})}
	q := map[string]any{"zone": strings.Repeat("a", 32), "name": "mc.example.com", "type": "A", "content": "203.0.113.1"}
	if _, e := s.dns(context.Background(), Cloud{Token: "token"}, q); e != nil {
		t.Fatal(e)
	}
	q["content"] = "bad"
	if _, e := s.dns(context.Background(), Cloud{Token: "token"}, q); e == nil {
		t.Fatal("bad IP accepted")
	}
}

func TestR2PresignDoesNotLeakAccountSecret(t *testing.T) {
	c := Cloud{Account: strings.Repeat("a", 32), Storage: Storage{Provider: "r2", Bucket: "backups", AccessKey: "access-key", SecretKey: "TOP-SECRET"}}
	u, e := uploadURL(context.Background(), c, "minecmanager/game/survival/job.tar.gz")
	if e != nil {
		t.Fatal(e)
	}
	if strings.Contains(u, c.Storage.SecretKey) || !strings.Contains(u, "r2.cloudflarestorage.com/backups/minecmanager/") || !strings.Contains(u, "X-Amz-SignedHeaders=host") {
		t.Fatal("unexpected signed upload URL", u)
	}
}

func TestSchedulesRespectQueueCapacity(t *testing.T) {
	s, r := fixture(t)
	for i := 0; i < 105; i++ {
		id := newID()
		s.Store.data.Hosts[id] = Host{ID: id}
		s.Store.data.Schedules[id] = Schedule{ID: id, Host: id, Server: "survival", Enabled: true, EveryHours: 24, Retain: 7, Actor: "admin", Next: time.Now().Add(-time.Hour)}
	}
	s.tick(context.Background())
	if len(s.Store.data.Jobs) != 100 || r.calls != 1 {
		t.Fatalf("jobs=%d calls=%d", len(s.Store.data.Jobs), r.calls)
	}
}

// Paged jobs: newest first, filtered, and pinned by upto while new jobs arrive.
func TestJobPagesFilterAndPin(t *testing.T) {
	s, _ := fixture(t)
	addHost(t, s)
	for i := 0; i < 7; i++ {
		action := []string{"metrics", "servers"}[i%2]
		s.Store.data.Jobs = append(s.Store.data.Jobs, Job{ID: "j" + string(rune('a'+i)), Host: "game", Action: action, Status: "succeeded", Input: map[string]any{"secret": "x"}})
	}
	s.Store.data.Jobs = append(s.Store.data.Jobs, Job{ID: "panel1", Action: "dns", Status: "failed"})
	var p struct {
		Items       []Job
		Total, Page int
		Upto        string
		Actions     []string
	}
	get := func(q string) {
		w := call(s, "GET", "jobs?"+q, "")
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &p) != nil {
			t.Fatal(w.Code, w.Body)
		}
	}
	get("page=1&limit=3")
	if p.Total != 8 || p.Items[0].ID != "panel1" || p.Items[1].ID != "jg" || p.Upto != "panel1" || len(p.Actions) != 3 || p.Items[1].Input != nil {
		t.Fatalf("%+v", p)
	}
	s.Store.data.Jobs = append(s.Store.data.Jobs, Job{ID: "late", Host: "game", Action: "metrics", Status: "queued"})
	get("page=2&limit=3&upto=panel1")
	if p.Total != 8 || p.Items[0].ID != "je" {
		t.Fatalf("page 2 shifted: %+v", p.Items[0])
	}
	get("page=1&action=metrics&host=game&status=succeeded")
	if p.Total != 4 || p.Items[0].ID != "jg" {
		t.Fatalf("%+v", p)
	}
	get("page=1&host=panel")
	if p.Total != 1 || p.Items[0].ID != "panel1" {
		t.Fatalf("%+v", p)
	}
	if w := call(s, "GET", "jobs", ""); !strings.HasPrefix(w.Body.String(), "[") {
		t.Fatal("old shape changed")
	}
}

// The live jobs summary: newest 50 plus older pending jobs, without input, result or log.
func TestLiveJobsSummary(t *testing.T) {
	s, _ := fixture(t)
	s.Store.data.Jobs = append(s.Store.data.Jobs, Job{ID: "old", Status: "queued"})
	for i := 0; i < 60; i++ {
		s.Store.data.Jobs = append(s.Store.data.Jobs, Job{ID: "x", Status: "succeeded", Result: json.RawMessage(`{"big":1}`), Log: []LogLine{{}}, Error: strings.Repeat("e", 300)})
	}
	got := s.recentJobs()
	if len(got) != 51 || got[50].ID != "old" || got[0].Result != nil || got[0].Log != nil || len([]rune(got[0].Error)) != 201 {
		t.Fatalf("%d %+v", len(got), got[50])
	}
}
