package agentproto

import (
	"encoding/json"
	"time"
)

// Message types. Agent → Panel: hello, state, job.log, job.done, tail, http.res.
// Panel → Agent: job.run, job.cancel, tail.start, tail.stop, http.req.
const (
	Hello     = "hello"
	StateMsg  = "state"
	JobRun    = "job.run"
	JobCancel = "job.cancel"
	JobLog    = "job.log"
	JobDone   = "job.done"
	TailStart = "tail.start"
	TailStop  = "tail.stop"
	TailLine  = "tail"
	HTTPReq   = "http.req"
	HTTPRes   = "http.res"
)

// Message is one frame. ID names the job, the tail stream or the HTTP exchange it belongs to.
type Message struct {
	Type   string          `json:"type"`
	ID     string          `json:"id,omitempty"`
	Server string          `json:"server,omitempty"`
	Text   string          `json:"text,omitempty"`
	Input  map[string]any  `json:"input,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
	Hello  *HelloInfo      `json:"hello,omitempty"`
	State  *State          `json:"state,omitempty"`
	HTTP   *HTTPExchange   `json:"http,omitempty"`
}

// HelloInfo is the first message an agent sends after connecting.
type HelloInfo struct {
	Version  string `json:"version"`
	Arch     string `json:"arch"`
	Hostname string `json:"hostname"`
}

// State is an agent's live view of its VM, sent when it changes and periodically.
type State struct {
	At      time.Time `json:"at"`
	Metrics Metrics   `json:"metrics"`
	Servers []Server  `json:"servers"`
}

// Metrics match the fields of the SSH metrics action, so the UI renders both alike.
type Metrics struct {
	OS            string  `json:"os"`
	Arch          string  `json:"arch"`
	CPUCount      int     `json:"cpu_count"`
	CPUPercent    float64 `json:"cpu_percent"`
	RAMTotal      uint64  `json:"ram_total"`
	RAMAvailable  uint64  `json:"ram_available"`
	DiskTotal     uint64  `json:"disk_total"`
	DiskFree      uint64  `json:"disk_free"`
	UptimeSeconds float64 `json:"uptime_seconds"`
	Load1         float64 `json:"load1"`
}

// Server is one Fleet Minecraft server as the deploy record describes it, plus its unit state.
type Server struct {
	Server    string `json:"server"`
	Platform  string `json:"platform"`
	Version   string `json:"version"`
	Build     string `json:"build,omitempty"`
	Port      int    `json:"port"`
	RAMMB     int    `json:"ram_mb"`
	Path      string `json:"path"`
	Active    bool   `json:"active"`
	UnitState string `json:"unit_state"`
	// Previous is what the last migration replaced; rolling back restores its archive.
	Previous *ServerPrevious `json:"previous,omitempty"`
}

// ServerPrevious names what a migration replaced and the archive that restores it.
type ServerPrevious struct {
	Platform string `json:"platform"`
	Version  string `json:"version"`
	Backup   string `json:"backup"`
}

// HTTPExchange carries one request to a server's agent API and its response.
type HTTPExchange struct {
	Method string            `json:"method,omitempty"`
	Path   string            `json:"path,omitempty"`
	Query  string            `json:"query,omitempty"`
	Header map[string]string `json:"header,omitempty"`
	Body   []byte            `json:"body,omitempty"`
	Status int               `json:"status,omitempty"`
}
