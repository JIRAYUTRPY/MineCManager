package fleet

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Live operation logs, polled by offset like Jenkins progressive console text.
// Lines come only from deliberate MCM_LOG output of remote.py and Panel-side
// steps. Raw remote stderr stays discarded: it may contain secrets.

type LogLine struct {
	N    int       `json:"n"`
	T    time.Time `json:"t"`
	Text string    `json:"text"`
}

type opLog struct {
	actor  string // set for enrollment logs: only the requesting actor may read them
	lines  []LogLine
	next   int
	done   bool
	status string
}

type logBook struct {
	mu sync.Mutex
	m  map[string]*opLog
}

const (
	maxLogLines   = 5000
	maxLineBytes  = 1000
	keepLogs      = 50
	persistedTail = 100
)

var enrollLogPattern = regexp.MustCompile(`^[a-f0-9]{16,64}$`)

type logKey struct{}

func withLog(ctx context.Context, f func(string)) context.Context {
	return context.WithValue(ctx, logKey{}, f)
}

func logf(ctx context.Context, format string, a ...any) {
	if f, ok := ctx.Value(logKey{}).(func(string)); ok {
		f(fmt.Sprintf(format, a...))
	}
}

func (s *Service) logOpen(id, actor, status string) {
	s.logs.mu.Lock()
	defer s.logs.mu.Unlock()
	if s.logs.m == nil {
		s.logs.m = map[string]*opLog{}
	}
	s.logs.m[id] = &opLog{actor: actor, status: status}
	if len(s.logs.m) <= keepLogs {
		return
	}
	// Evict finished logs first; finished job logs keep a persisted tail.
	for k, l := range s.logs.m {
		if l.done && k != id {
			delete(s.logs.m, k)
			if len(s.logs.m) <= keepLogs {
				return
			}
		}
	}
}

func (s *Service) logAdd(id, text string) {
	s.logs.mu.Lock()
	defer s.logs.mu.Unlock()
	l := s.logs.m[id]
	if l == nil || l.done {
		return
	}
	now := time.Now().UTC()
	for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		line = strings.TrimRight(line, "\r")
		if len(line) > maxLineBytes {
			line = line[:maxLineBytes] + " …"
		}
		l.lines = append(l.lines, LogLine{N: l.next, T: now, Text: line})
		l.next++
	}
	if extra := len(l.lines) - maxLogLines; extra > 0 {
		l.lines = append([]LogLine(nil), l.lines[extra:]...)
	}
}

func (s *Service) logSink(id string) func(string) { return func(t string) { s.logAdd(id, t) } }

// startConsole opens the console of a synchronous request when the client asked for one with
// ?log=<random id>. It returns the log ID ("" when none) for finishConsole.
func (s *Service) startConsole(ctx context.Context, r *http.Request, actor string) (context.Context, string) {
	q := r.URL.Query().Get("log")
	if !enrollLogPattern.MatchString(q) {
		return ctx, ""
	}
	id := "enroll-" + q
	s.logOpen(id, actor, "running")
	return withLog(ctx, s.logSink(id)), id
}

func (s *Service) finishConsole(id string, err error) {
	if id == "" {
		return
	}
	status := "succeeded"
	if err != nil {
		status = "failed"
	}
	s.logStatus(id, status, true)
}

func (s *Service) logStatus(id, status string, done bool) []LogLine {
	s.logs.mu.Lock()
	defer s.logs.mu.Unlock()
	l := s.logs.m[id]
	if l == nil {
		return nil
	}
	l.status, l.done = status, done
	tail := l.lines
	if len(tail) > persistedTail {
		tail = tail[len(tail)-persistedTail:]
	}
	return append([]LogLine(nil), tail...)
}

type logPage struct {
	Lines  []LogLine `json:"lines"`
	Next   int       `json:"next"`
	Done   bool      `json:"done"`
	Status string    `json:"status"`
}

// serveLog answers GET /v1/fleet/logs/<id>?since=N. The caller already holds admin:fleet.
func (s *Service) serveLog(w http.ResponseWriter, r *http.Request, id, actor string) {
	since, _ := strconv.Atoi(r.URL.Query().Get("since"))
	page, found := s.logPageFor(id, since, actor)
	if !found {
		http.NotFound(w, r)
		return
	}
	reply(w, 200, page)
}

// logPageFor returns the console lines of a job or synchronous request from line `since` on.
func (s *Service) logPageFor(id string, since int, actor string) (logPage, bool) {
	page := logPage{Lines: []LogLine{}, Next: since}
	s.logs.mu.Lock()
	l := s.logs.m[id]
	if l != nil && (l.actor == "" || l.actor == actor) {
		for _, line := range l.lines {
			if line.N >= since {
				page.Lines = append(page.Lines, line)
			}
		}
		page.Next = max(since, l.next)
		page.Done, page.Status = l.done, l.status
		s.logs.mu.Unlock()
		return page, true
	}
	s.logs.mu.Unlock()
	if strings.HasPrefix(id, "enroll-") {
		// Not started yet (or not this actor's): the client stops polling once its request settles.
		page.Status = "waiting"
		return page, true
	}
	s.Store.mu.Lock()
	defer s.Store.mu.Unlock()
	for _, j := range s.Store.data.Jobs {
		if j.ID != id {
			continue
		}
		page.Status = j.Status
		page.Done = j.Status != "queued" && j.Status != "running"
		for _, line := range j.Log {
			if line.N >= since {
				page.Lines = append(page.Lines, line)
			}
			page.Next = max(page.Next, line.N+1)
		}
		return page, true
	}
	return page, false
}
