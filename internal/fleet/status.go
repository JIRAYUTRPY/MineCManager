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

// AgentSummary is the public view of a VM's agent (never the token).
type AgentSummary struct {
	Connected   bool       `json:"connected"`
	Version     string     `json:"version,omitempty"`
	Arch        string     `json:"arch,omitempty"`
	ConnectedAt *time.Time `json:"connected_at,omitempty"`
	Bridge      bool       `json:"bridge"`
	Installed   time.Time  `json:"installed"`
}

// statuses overlays the live agent view on the job-derived status: a connected agent's state is
// the truth (online, its metrics and servers); without one, the last job results remain.
// The caller holds Store.mu.
func (s *Service) statuses() []HostStatus {
	out := s.Store.data.hostStatuses()
	for i := range out {
		a := out[i].Agent
		if a == nil {
			if s.RequireAgent {
				out[i].State, out[i].Error = "noagent", ""
			}
			continue
		}
		c := s.hub.get(out[i].Host.ID)
		if c == nil {
			if s.RequireAgent {
				out[i].State = "offline"
				out[i].Error = "agent not connected"
			}
			continue
		}
		at := c.connected
		a.Connected, a.Version, a.Arch, a.ConnectedAt = true, c.hello.Version, c.hello.Arch, &at
		if st, ok := s.hub.state(out[i].Host.ID); ok {
			metrics, _ := json.Marshal(st.Metrics)
			servers, _ := json.Marshal(st.Servers)
			seen := st.At
			out[i].State, out[i].Error = "online", ""
			out[i].Metrics, out[i].Seen, out[i].Checked = metrics, &seen, &seen
			out[i].Servers, out[i].ServersSeen = servers, &seen
		}
	}
	return out
}

func (s *state) hostStatuses() []HostStatus {
	out := []HostStatus{}
	for _, h := range s.Hosts {
		st := HostStatus{Host: publicHost(h), State: "unknown"}
		if n, ok := s.Agents[h.ID]; ok {
			st.Agent = &AgentSummary{Bridge: n.Bridge, Installed: n.Installed}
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
