package fleet

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLogWriterSplitsConsoleFramesFromResult(t *testing.T) {
	var got []string
	ctx := withLog(context.Background(), func(s string) { got = append(got, s) })
	w := &logWriter{ctx: ctx, out: &boundedBuffer{max: 1 << 20}}
	for _, chunk := range []string{"MCM_LOG \"one\"\nMCM_L", "OG \"\\u0e44\"\n{\"ok\"", ":true}\n"} {
		if _, e := w.Write([]byte(chunk)); e != nil {
			t.Fatal(e)
		}
	}
	if e := w.flush(); e != nil {
		t.Fatal(e)
	}
	if strings.Join(got, "|") != "one|ไ" || strings.TrimSpace(w.out.data.String()) != `{"ok":true}` {
		t.Fatalf("%q %q", got, w.out.data.String())
	}
}

func readLog(t *testing.T, s *Service, id, since, actor string) logPage {
	t.Helper()
	w := httptest.NewRecorder()
	s.Handle(w, httptest.NewRequest("GET", "/v1/fleet/logs/"+id+"?since="+since, nil), actor)
	var p logPage
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &p) != nil {
		t.Fatal(w.Code, w.Body)
	}
	return p
}

func TestJobConsoleStreamsAndPersistsTail(t *testing.T) {
	s, _ := fixture(t)
	addHost(t, s)
	s.Runner = enrollmentProbe(func(ctx context.Context, _ Host, _ map[string]any) (json.RawMessage, error) {
		logf(ctx, "remote step")
		return json.RawMessage(`{"ok":true}`), nil
	})
	var j Job
	_ = json.Unmarshal(call(s, "POST", "jobs", `{"host":"game","action":"servers"}`).Body.Bytes(), &j)
	if p := readLog(t, s, j.ID, "0", "admin"); p.Done || p.Status != "queued" {
		t.Fatal(p)
	}
	s.tick(context.Background())
	p := readLog(t, s, j.ID, "0", "admin")
	if !p.Done || p.Status != "succeeded" || len(p.Lines) != 3 || p.Lines[1].Text != "remote step" || p.Next != 3 {
		t.Fatal(p)
	}
	if again := readLog(t, s, j.ID, "3", "admin"); len(again.Lines) != 0 || again.Next != 3 {
		t.Fatal(again)
	}
	// After eviction from memory the persisted vault tail still answers, but not in job listings.
	s.logs.m = nil
	if p := readLog(t, s, j.ID, "1", "admin"); !p.Done || len(p.Lines) != 2 || p.Lines[0].Text != "remote step" {
		t.Fatal(p)
	}
	if strings.Contains(call(s, "GET", "jobs", "").Body.String(), "remote step") {
		t.Fatal("job list leaked console log")
	}
}

func TestEnrollmentConsoleIsScopedToActor(t *testing.T) {
	s, _ := fixture(t)
	w := httptest.NewRecorder()
	s.Handle(w, httptest.NewRequest("POST", "/v1/fleet/hosts/test?log=0123456789abcdef", strings.NewReader(hostJSON())), "admin")
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	p := readLog(t, s, "enroll-0123456789abcdef", "0", "admin")
	if !p.Done || p.Status != "succeeded" || len(p.Lines) < 3 || strings.Contains(w.Body.String()+p.Lines[0].Text, "super-secret") {
		t.Fatal(p)
	}
	if other := readLog(t, s, "enroll-0123456789abcdef", "0", "other"); len(other.Lines) != 0 || other.Status != "waiting" {
		t.Fatal(other)
	}
}

func TestDiscoveryConsoleReportsEveryAttempt(t *testing.T) {
	s, _ := fixture(t)
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	port := l.Addr().(*net.TCPAddr).Port
	l.Close() // nothing listens: discovery must fail on every IP and say so
	w := httptest.NewRecorder()
	body := fmt.Sprintf(`{"private_ip":"127.0.0.1","public_ip":"127.0.0.3","port":%d}`, port)
	s.Handle(w, httptest.NewRequest("POST", "/v1/fleet/discover?log=fedcba9876543210", strings.NewReader(body)), "admin")
	if w.Code != 502 {
		t.Fatal(w.Code, w.Body)
	}
	p := readLog(t, s, "enroll-fedcba9876543210", "0", "admin")
	text := ""
	for _, l := range p.Lines {
		text += l.Text + "\n"
	}
	if !p.Done || p.Status != "failed" || !strings.Contains(text, "127.0.0.1: ") || !strings.Contains(text, "ลอง IP ถัดไป") || !strings.Contains(text, "127.0.0.3") {
		t.Fatal(p.Status, text)
	}
}
