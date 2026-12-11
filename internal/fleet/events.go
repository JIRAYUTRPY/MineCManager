package fleet

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// Server-sent events: the browser holds one stream per view and the Panel pushes changes.

type sse struct {
	w http.ResponseWriter
	f http.Flusher
}

func openSSE(w http.ResponseWriter) (*sse, bool) {
	f, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return nil, false
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no") // reverse proxies must not buffer the stream
	w.WriteHeader(http.StatusOK)
	f.Flush()
	return &sse{w, f}, true
}

func (e *sse) send(event string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, err = fmt.Fprintf(e.w, "event: %s\ndata: %s\n\n", event, b); err == nil {
		e.f.Flush()
	}
	return err
}

func (e *sse) comment() error {
	_, err := fmt.Fprint(e.w, ": keepalive\n\n")
	e.f.Flush()
	return err
}

// recentJobs is the job list the UI shows, newest first, without results (fetched per job).
// recentJobs is the live "jobs" summary: the newest 50 plus any still queued or running, with
// no input, result or log, and the error cut short (the full job is GET /v1/fleet/jobs/<id>).
func (s *Service) recentJobs() []Job {
	out := []Job{}
	for i := len(s.Store.data.Jobs) - 1; i >= 0; i-- {
		j := s.Store.data.Jobs[i]
		if len(out) >= 50 && j.Status != "queued" && j.Status != "running" {
			continue
		}
		j.Input, j.Result, j.Log = nil, nil, nil
		if r := []rune(j.Error); len(r) > 200 {
			j.Error = string(r[:200]) + "…"
		}
		out = append(out, j)
	}
	return out
}

// serveEvents streams "status" (every VM: agent, live metrics, servers) and "jobs" whenever
// either changes, coalesced to at most a few updates per second.
func (s *Service) serveEvents(w http.ResponseWriter, r *http.Request) {
	changed, stop := s.hub.subscribe()
	defer stop()
	out, ok := openSSE(w)
	if !ok {
		return
	}
	var lastStatus, lastJobs []byte
	push := func() error {
		s.Store.mu.Lock()
		status, _ := json.Marshal(s.statuses())
		jobs, _ := json.Marshal(s.recentJobs())
		s.Store.mu.Unlock()
		if string(status) != string(lastStatus) {
			if _, err := fmt.Fprintf(out.w, "event: status\ndata: %s\n\n", status); err != nil {
				return err
			}
			lastStatus = status
		}
		if string(jobs) != string(lastJobs) {
			if _, err := fmt.Fprintf(out.w, "event: jobs\ndata: %s\n\n", jobs); err != nil {
				return err
			}
			lastJobs = jobs
		}
		out.f.Flush()
		return nil
	}
	if push() != nil {
		return
	}
	keep := time.NewTicker(25 * time.Second)
	defer keep.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-changed:
			time.Sleep(250 * time.Millisecond) // coalesce bursts
			if push() != nil {
				return
			}
		case <-keep.C:
			if out.comment() != nil {
				return
			}
		}
	}
}

// serveTail streams a server's live journal through its VM agent.
func (s *Service) serveTail(w http.ResponseWriter, r *http.Request, actor string) {
	host, server := r.URL.Query().Get("host"), r.URL.Query().Get("server")
	if !idPattern.MatchString(host) || !idPattern.MatchString(server) {
		http.Error(w, "host and server required", 400)
		return
	}
	if e := s.Audit(actor, host, "GET fleet/tail "+server, "intent", 0); e != nil {
		http.Error(w, "audit unavailable", 503)
		return
	}
	lines, err := s.Tail(r.Context(), host, server)
	if err != nil {
		http.Error(w, err.Error(), 409)
		return
	}
	out, ok := openSSE(w)
	if !ok {
		return
	}
	keep := time.NewTicker(25 * time.Second)
	defer keep.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case l, open := <-lines:
			if !open {
				_ = out.send("end", "log stream ended")
				return
			}
			if out.send("line", l) != nil {
				return
			}
		case <-keep.C:
			if out.comment() != nil {
				return
			}
		}
	}
}

// serveLogStream streams a job console: "lines" batches as they arrive, then "done".
func (s *Service) serveLogStream(w http.ResponseWriter, r *http.Request, id, actor string) {
	since, _ := strconv.Atoi(r.URL.Query().Get("since"))
	if _, found := s.logPageFor(id, since, actor); !found {
		http.NotFound(w, r)
		return
	}
	out, ok := openSSE(w)
	if !ok {
		return
	}
	t := time.NewTicker(200 * time.Millisecond)
	defer t.Stop()
	idle := 0
	for {
		page, _ := s.logPageFor(id, since, actor)
		if len(page.Lines) > 0 || page.Done || idle%125 == 0 {
			if out.send("lines", page) != nil {
				return
			}
		}
		since = page.Next
		if page.Done {
			return
		}
		idle++
		select {
		case <-r.Context().Done():
			return
		case <-t.C:
		}
	}
}
