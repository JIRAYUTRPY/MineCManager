package fleet

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// HostStatus summarises a host from its recent metrics jobs, without contacting it.
// State: online (latest check succeeded), offline (it failed), checking (one is queued or
// running) or unknown (never checked in the retained job history).
type HostStatus struct {
	Host    Host            `json:"host"`
	State   string          `json:"state"`
	Checked *time.Time      `json:"checked,omitempty"` // when the latest finished check ended
	Error   string          `json:"error,omitempty"`   // of that check, when it failed
	Metrics json.RawMessage `json:"metrics,omitempty"` // latest successful reading
	Seen    *time.Time      `json:"seen,omitempty"`    // when Metrics were read
	Pending int             `json:"pending"`           // queued or running jobs of any action
	// Installed Minecraft servers from the latest successful metrics or servers job.
	Servers     json.RawMessage `json:"servers,omitempty"`
	ServersSeen *time.Time      `json:"servers_seen,omitempty"`
	Agent       *AgentSummary   `json:"agent,omitempty"`
}

// AgentSummary is the public view of a VM's agent node (never the token).
type AgentSummary struct {
	Node      string    `json:"node"`
	Server    string    `json:"server"`
	Bridge    bool      `json:"bridge"`
	Installed time.Time `json:"installed"`
}

func (s *state) hostStatuses() []HostStatus {
	out := []HostStatus{}
	for _, h := range s.Hosts {
		st := HostStatus{Host: publicHost(h), State: "unknown"}
		if n, ok := s.Agents[h.ID]; ok {
			st.Agent = &AgentSummary{Node: n.Node, Server: n.Server, Bridge: n.Bridge, Installed: n.Installed}
		}
		for i := len(s.Jobs) - 1; i >= 0; i-- {
			j := s.Jobs[i]
			if j.Host != h.ID {
				continue
			}
			active := j.Status == "queued" || j.Status == "running"
			if active {
				st.Pending++
			}
			if st.Servers == nil && j.Status == "succeeded" && (j.Action == "metrics" || j.Action == "servers") {
				var r struct{ Servers json.RawMessage }
				if json.Unmarshal(j.Result, &r) == nil && r.Servers != nil {
					st.Servers, st.ServersSeen = r.Servers, j.Finished
				}
			}
			if j.Action != "metrics" {
				continue
			}
			if active {
				st.State = "checking"
			} else if st.Checked == nil {
				st.Checked = j.Finished
				if st.State == "unknown" {
					st.State = map[bool]string{true: "online", false: "offline"}[j.Status == "succeeded"]
				}
				if j.Status != "succeeded" {
					st.Error = j.Error
				}
			}
			if j.Status == "succeeded" && st.Metrics == nil {
				st.Metrics, st.Seen = j.Result, j.Finished
			}
		}
		out = append(out, st)
	}
	slices.SortFunc(out, func(a, b HostStatus) int { return strings.Compare(a.Host.ID, b.Host.ID) })
	return out
}
