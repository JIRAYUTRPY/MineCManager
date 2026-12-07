package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const bridgeHealthJSON = `{"tps":[19.5,19.8,20.0],"mspt":{"avg":12.5,"p95":31.0,"max":48.0},"players":{"online":3,"max":20,"list":[{"uuid":"069a79f4-44e9-4726-a5be-fca90e38aaf5","name":"Notch","ping":42}]},"heap":{"used":1073741824,"committed":2147483648,"max":4294967296},"worlds":[{"name":"world","chunks":400,"entities":120,"tile_entities":30},{"name":"world_nether","chunks":50,"entities":10,"tile_entities":2}],"uptime_seconds":3600,"version":"Paper 26.3"}`

func TestHealthStoreRollupHistoryAndPrune(t *testing.T) {
	st, err := openHealthStore(filepath.Join(t.TempDir(), "metrics.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0) // a bucket boundary
	for i, x := range []struct{ tps, p95 float64 }{{20, 10}, {15, 60}, {19, 20}} {
		if err := st.add("one", healthSample{At: now.Unix() + int64(i*60), OK: true, TPS: x.tps, MSPT: 10, MSPTMax: x.p95, Players: 2, HeapUsed: 100, HeapMax: 400, Chunks: 10, Entities: 5}); err != nil {
			t.Fatal(err)
		}
	}
	st.add("one", healthSample{At: now.Unix() + 180}) // bridge down
	later := now.Add(10 * time.Minute)
	raw, _ := st.history("one", "24h", later)
	if len(raw) != 4 || raw[3].OK || raw[1].MSPTMax != 60 {
		t.Fatalf("raw %+v", raw)
	}
	roll, _ := st.history("one", "7d", later)
	if len(roll) != 1 || !roll[0].OK || roll[0].TPS != 18 || roll[0].TPSMin != 15 || roll[0].MSPTMax != 60 || roll[0].Players != 2 {
		t.Fatalf("rollup keeps averages and the worst: %+v", roll)
	}
	if !st.seen("one", later) || st.seen("two", later) {
		t.Fatal("seen")
	}
	if l, _ := st.latest(now.Add(4 * time.Minute)); l["one"].OK || l["one"].At != now.Unix()+180 {
		t.Fatalf("latest %+v", l)
	}
	// After 24 h the samples go; the rollup stays for 7 days, then goes too.
	st.prune(now.Add(25 * time.Hour))
	if raw, _ = st.history("one", "24h", now.Add(25*time.Hour)); len(raw) != 0 {
		t.Fatal("raw not pruned")
	}
	if roll, _ = st.history("one", "7d", now.Add(25*time.Hour)); len(roll) != 1 {
		t.Fatal("rollup pruned too early")
	}
	st.prune(now.Add(8 * 24 * time.Hour))
	if roll, _ = st.history("one", "7d", now.Add(8*24*time.Hour)); len(roll) != 0 {
		t.Fatal("rollup not pruned")
	}
}

func TestHealthSamplingAndRoutes(t *testing.T) {
	up := true
	s, _ := managementPanel(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/paper/health":
			if !up {
				http.Error(w, "Paper bridge unavailable; inspect inventory before retrying writes", 502)
				return
			}
			w.Write([]byte(bridgeHealthJSON))
		case "/v1/metrics":
			w.Write([]byte(`{"logical_cpus":4,"loadavg":"0.1 0.2 0.3 1/100 1"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	var err error
	if s.health, err = openHealthStore(filepath.Join(t.TempDir(), "metrics.sqlite3")); err != nil {
		t.Fatal(err)
	}
	s.cfg.Keys[0].Scopes = append(s.cfg.Keys[0].Scopes, "metrics:read")
	get := func(path string) (int, map[string]any) {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Authorization", "Bearer "+adminToken)
		w := httptest.NewRecorder()
		s.handle(w, r)
		var out map[string]any
		json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	now := time.Now()
	s.sampleHealth(context.Background(), now)
	code, live := get("/v1/nodes/one/health")
	bridge, _ := live["bridge"].(map[string]any)
	if code != 200 || bridge == nil || live["vm"] == nil || bridge["version"] != "Paper 26.3" {
		t.Fatal(code, live)
	}
	_, hist := get("/v1/nodes/one/health/history?range=24h")
	points, _ := hist["points"].([]any)
	if len(points) != 1 || points[0].(map[string]any)["chunks"].(float64) != 450 || points[0].(map[string]any)["tps"].(float64) != 19.5 {
		t.Fatal(hist)
	}
	_, latest := get("/v1/health/latest")
	if one, _ := latest["one"].(map[string]any); one == nil || one["ok"] != true {
		t.Fatal(latest)
	}
	// Bridge down: the live answer says why and still carries the VM metrics; the sample is a gap.
	up = false
	s.sampleHealth(context.Background(), now.Add(time.Minute))
	_, live = get("/v1/nodes/one/health")
	if live["bridge"] != nil || !strings.Contains(live["bridge_error"].(string), "Paper bridge unavailable") || live["vm"] == nil {
		t.Fatal(live)
	}
	_, hist = get("/v1/nodes/one/health/history")
	if points, _ = hist["points"].([]any); len(points) != 2 || points[1].(map[string]any)["ok"] != false {
		t.Fatal(hist)
	}
	// Without metrics:read the routes are refused.
	s.cfg.Keys[0].Scopes = []string{"nodes:read"}
	if code, _ = get("/v1/nodes/one/health"); code != 403 {
		t.Fatal("health without metrics:read", code)
	}
	if code, _ = get("/v1/health/latest"); code != 403 {
		t.Fatal("latest without metrics:read", code)
	}
}
