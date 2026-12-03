package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestHostStatusFollowsLatestMetricsCheck(t *testing.T) {
	s, r := fixture(t)
	addHost(t, s)
	status := func() HostStatus {
		t.Helper()
		w := call(s, "GET", "status", "")
		var out []HostStatus
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || len(out) != 1 || strings.Contains(w.Body.String(), "super-secret") {
			t.Fatal(w.Code, w.Body)
		}
		return out[0]
	}
	if st := status(); st.State != "unknown" || st.Metrics != nil {
		t.Fatal(st)
	}
	call(s, "POST", "jobs", `{"host":"game","action":"metrics"}`)
	if st := status(); st.State != "checking" || st.Pending != 1 {
		t.Fatal(st)
	}
	s.tick(context.Background())
	if st := status(); st.State != "online" || st.Pending != 0 || !strings.Contains(string(st.Metrics), `"cpu_count":2`) || st.Checked == nil {
		t.Fatal(st)
	}
	r.servers = `[{"server":"survival","active":true}]`
	call(s, "POST", "jobs", `{"host":"game","action":"servers"}`)
	s.tick(context.Background())
	if st := status(); !strings.Contains(string(st.Servers), `"server":"survival"`) || st.ServersSeen == nil || st.State != "online" {
		t.Fatal("installed servers not reported", st)
	}
	r.err = errors.New("SSH network connection failed; check the IP and port")
	call(s, "POST", "jobs", `{"host":"game","action":"metrics"}`)
	s.tick(context.Background())
	// Offline, but the last successful reading is still shown with its time.
	if st := status(); st.State != "offline" || st.Error == "" || st.Metrics == nil || st.Seen == nil || !st.Checked.After(*st.Seen) && !st.Checked.Equal(*st.Seen) {
		t.Fatal(st)
	}
}
