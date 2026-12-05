package main

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// A website backend's key: usable only from its addresses, its audit events say whom it acted for.
func TestBackendKeyIPsAndOnBehalfOf(t *testing.T) {
	dir := t.TempDir()
	f, err := openAudit(filepath.Join(dir, "audit"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	token := "website-backend-key-0123456789abcdef"
	sum := sha256.Sum256([]byte(token))
	s := &server{audit: f, cfg: config{Keys: []keyConfig{{ID: "web", SHA256: hex.EncodeToString(sum[:]), Scopes: []string{"nodes:read"}, AllowedIPs: []string{"10.0.0.5", "192.168.10.0/24", "2001:db8::/32"}}}}}
	call := func(remote, behalf string) int {
		r := httptest.NewRequest("GET", "/v1/nodes", nil)
		r.RemoteAddr = remote
		r.Header.Set("Authorization", "Bearer "+token)
		if behalf != "" {
			r.Header.Set("X-MCM-On-Behalf-Of", behalf)
		}
		w := httptest.NewRecorder()
		s.handleAPI(w, r)
		return w.Code
	}
	for remote, want := range map[string]int{"10.0.0.5:4000": 200, "192.168.10.77:1": 200, "[::ffff:10.0.0.5]:1": 200, "[2001:db8::1]:1": 200, "10.0.0.6:4000": 403, "203.0.113.9:1": 403} {
		if got := call(remote, ""); got != want {
			t.Errorf("%s: got %d want %d", remote, got, want)
		}
	}
	if got := call("10.0.0.5:1", "web:user/1234"); got != 200 {
		t.Fatalf("on-behalf-of request: %d", got)
	}
	if got := call("10.0.0.5:1", "bad value with spaces"); got != 400 {
		t.Fatalf("invalid on-behalf-of: %d", got)
	}
	audit, _ := os.ReadFile(filepath.Join(dir, "audit"))
	if !strings.Contains(string(audit), `"on_behalf_of":"web:user/1234"`) || !strings.Contains(string(audit), `"key_id":"web","node_id":"","action":"GET /v1/nodes","status":403`) {
		t.Fatalf("audit:\n%s", audit)
	}
	for _, bad := range [][]string{{"10.0.0.300"}, {"10.0.0.0/33"}, {"example.com"}} {
		c := config{Keys: []keyConfig{{ID: "k", SHA256: strings.Repeat("a", 64), Scopes: []string{"nodes:read"}, AllowedIPs: bad}}}
		if validate(c) == nil {
			t.Errorf("allowed_ips %v accepted", bad)
		}
	}
}

func TestRankKeysAreLimitedByGroup(t *testing.T) {
	s := &server{cfg: config{Keys: []keyConfig{
		{ID: "shop", Scopes: []string{"ranks:write"}, Nodes: []string{"game-survival"}, RankGroups: []string{"vip", "mvp"}},
		{ID: "viewer", Scopes: []string{"ranks:read"}},
	}}}
	in := func(op, group string) map[string]any { return map[string]any{"op": op, "group": group} }
	for _, c := range []struct {
		actor, node, op, group string
		want                   bool
	}{{"shop", "game-survival", "set", "vip", true}, {"shop", "game-survival", "set", "admin", false}, {"shop", "game-creative", "set", "vip", false}, {"shop", "game-survival", "info", "", true}, {"viewer", "game-survival", "info", "", true}, {"viewer", "game-survival", "add", "vip", false}, {"shop", "game-survival", "add", "vip; op me", false}} {
		if got := s.fleetActionGuard(c.actor, "rank", c.node, in(c.op, c.group)); got != c.want {
			t.Errorf("%+v: got %v", c, got)
		}
	}
	bad := config{Keys: []keyConfig{{ID: "k", SHA256: strings.Repeat("a", 64), Scopes: []string{"ranks:read"}, RankGroups: []string{"vip"}}}}
	if validate(bad) == nil {
		t.Fatal("rank_groups accepted without ranks:write")
	}
	bad.Keys[0].Scopes, bad.Keys[0].RankGroups = []string{"ranks:write"}, []string{"VIP"}
	if validate(bad) == nil {
		t.Fatal("upper-case group accepted")
	}
}

// Behind Cloudflare an origin 502/504 becomes Cloudflare's HTML page, so the Panel sends 503.
func TestGatewayStatusesBecome503(t *testing.T) {
	for status, want := range map[int]int{502: 503, 504: 503, 503: 503, 500: 500, 200: 200} {
		h := noGatewayStatus(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "agent unavailable", status) }))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/v1/nodes/x/status", nil))
		if w.Code != want || !strings.Contains(w.Body.String(), "agent unavailable") {
			t.Errorf("%d: got %d %q", status, w.Code, w.Body)
		}
		if up := w.Header().Get("X-MCM-Upstream-Status"); (status == 502 || status == 504) != (up == strconv.Itoa(status)) {
			t.Errorf("%d: upstream header %q", status, up)
		}
	}
}

func TestBuildInfoShowsReleaseAndShortCommit(t *testing.T) {
	oldV, oldC := version, commit
	defer func() { version, commit = oldV, oldC }()
	version, commit = "0.5.1", "702a1945f3c1d2e8"
	if v, c := buildInfo(); v != "v0.5.1" || c != "702a194" {
		t.Fatalf("got %q %q", v, c)
	}
	version, commit = "dev-202612061200", "abc"
	if v, c := buildInfo(); v != "dev-202612061200" || c != "abc" {
		t.Fatalf("dev build: got %q %q", v, c)
	}
}
