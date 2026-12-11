package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// Server health: the Panel samples every node's Paper bridge (GET /v1/paper/health through the
// agent) once a minute into metrics.sqlite3 next to accounts.sqlite3. It keeps 24 h of samples and
// 7 days of 5-minute rollups (average and worst), pruned every hour, so the file stays bounded
// (about 1 MB per node). Reads are not audited (like console polling); they need metrics:read.

const (
	healthEvery  = 60 * time.Second
	healthRaw    = 24 * time.Hour
	healthRollup = 7 * 24 * time.Hour
	healthBucket = 300 // seconds per rollup bucket
)

type healthStore struct {
	mu sync.Mutex
	db *sql.DB
}

// healthSample is one minute of a node: ok false means the bridge did not answer.
type healthSample struct {
	At       int64   `json:"at"`
	OK       bool    `json:"ok"`
	TPS      float64 `json:"tps"`
	TPSMin   float64 `json:"tps_min,omitempty"`
	MSPT     float64 `json:"mspt"`
	MSPTMax  float64 `json:"mspt_max,omitempty"` // 24 h: p95 of the last 100 ticks; 7 d: worst p95 of the bucket
	Players  float64 `json:"players"`
	HeapUsed int64   `json:"heap_used"`
	HeapMax  int64   `json:"heap_max"`
	Chunks   float64 `json:"chunks"`
	Entities float64 `json:"entities"`
}

// bridgeHealth is the bridge's /v1/health answer (only the fields the Panel stores or checks).
type bridgeHealth struct {
	TPS  []float64 `json:"tps"`
	MSPT struct {
		Avg float64 `json:"avg"`
		P95 float64 `json:"p95"`
	} `json:"mspt"`
	Players struct {
		Online int `json:"online"`
	} `json:"players"`
	Heap struct {
		Used int64 `json:"used"`
		Max  int64 `json:"max"`
	} `json:"heap"`
	Worlds []struct {
		Chunks   int `json:"chunks"`
		Entities int `json:"entities"`
	} `json:"worlds"`
}

func openHealthStore(path string) (*healthStore, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS raw(node TEXT NOT NULL, at INTEGER NOT NULL, ok INTEGER NOT NULL, tps REAL, mspt REAL, mspt_p95 REAL, players INTEGER, heap_used INTEGER, heap_max INTEGER, chunks INTEGER, entities INTEGER, PRIMARY KEY(node, at));
CREATE TABLE IF NOT EXISTS rollup(node TEXT NOT NULL, bucket INTEGER NOT NULL, n INTEGER NOT NULL, ok INTEGER NOT NULL, tps_sum REAL NOT NULL, tps_min REAL, mspt_sum REAL NOT NULL, mspt_max REAL, players_sum REAL NOT NULL, heap_sum REAL NOT NULL, heap_max INTEGER, chunks_sum REAL NOT NULL, entities_sum REAL NOT NULL, PRIMARY KEY(node, bucket));`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &healthStore{db: db}, nil
}

func (h bridgeHealth) sample(at int64) healthSample {
	s := healthSample{At: at, OK: true, MSPT: h.MSPT.Avg, MSPTMax: h.MSPT.P95, Players: float64(h.Players.Online), HeapUsed: h.Heap.Used, HeapMax: h.Heap.Max}
	if len(h.TPS) > 0 {
		s.TPS = h.TPS[0]
	}
	for _, w := range h.Worlds {
		s.Chunks += float64(w.Chunks)
		s.Entities += float64(w.Entities)
	}
	return s
}

// add stores a sample and folds it into its 5-minute rollup bucket.
func (st *healthStore) add(node string, s healthSample) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	tx, err := st.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`INSERT OR REPLACE INTO raw VALUES(?,?,?,?,?,?,?,?,?,?,?)`, node, s.At, s.OK, s.TPS, s.MSPT, s.MSPTMax, s.Players, s.HeapUsed, s.HeapMax, s.Chunks, s.Entities); err != nil {
		return err
	}
	ok := 0
	if s.OK {
		ok = 1
	}
	// Down samples count in n but add nothing to the sums or extremes.
	if _, err = tx.Exec(`INSERT INTO rollup VALUES(?,?,1,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(node, bucket) DO UPDATE SET n=n+1, ok=ok+excluded.ok, tps_sum=tps_sum+excluded.tps_sum,
 tps_min=CASE WHEN excluded.ok=0 THEN tps_min WHEN tps_min IS NULL OR excluded.tps_min<tps_min THEN excluded.tps_min ELSE tps_min END,
 mspt_sum=mspt_sum+excluded.mspt_sum,
 mspt_max=CASE WHEN excluded.ok=0 THEN mspt_max WHEN mspt_max IS NULL OR excluded.mspt_max>mspt_max THEN excluded.mspt_max ELSE mspt_max END,
 players_sum=players_sum+excluded.players_sum, heap_sum=heap_sum+excluded.heap_sum,
 heap_max=CASE WHEN excluded.ok=0 THEN heap_max ELSE excluded.heap_max END,
 chunks_sum=chunks_sum+excluded.chunks_sum, entities_sum=entities_sum+excluded.entities_sum`,
		node, s.At/healthBucket*healthBucket, ok, nz(ok, s.TPS), nullIf(ok, s.TPS), nz(ok, s.MSPT), nullIf(ok, s.MSPTMax), nz(ok, s.Players), nz(ok, float64(s.HeapUsed)), nullIfInt(ok, s.HeapMax), nz(ok, s.Chunks), nz(ok, s.Entities)); err != nil {
		return err
	}
	return tx.Commit()
}

func nz(ok int, v float64) float64 { return float64(ok) * v }
func nullIf(ok int, v float64) any {
	if ok == 0 {
		return nil
	}
	return v
}
func nullIfInt(ok int, v int64) any {
	if ok == 0 {
		return nil
	}
	return v
}

// prune drops samples older than 24 h and rollups older than 7 days.
func (st *healthStore) prune(now time.Time) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if _, err := st.db.Exec(`DELETE FROM raw WHERE at < ?`, now.Add(-healthRaw).Unix()); err != nil {
		return err
	}
	_, err := st.db.Exec(`DELETE FROM rollup WHERE bucket < ?`, now.Add(-healthRollup).Unix())
	return err
}

// history is 24 h of samples, or 7 days of rollups (averages with the worst TPS and MSPT p95).
func (st *healthStore) history(node, span string, now time.Time) ([]healthSample, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := []healthSample{}
	if span == "7d" {
		rows, err := st.db.Query(`SELECT bucket, n, ok, tps_sum, tps_min, mspt_sum, mspt_max, players_sum, heap_sum, heap_max, chunks_sum, entities_sum FROM rollup WHERE node=? AND bucket>=? ORDER BY bucket`, node, now.Add(-healthRollup).Unix())
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var s healthSample
			var n, ok int
			var tps, mspt, players, heap, chunks, entities float64
			var tpsMin, msptMax sql.NullFloat64
			var heapMax sql.NullInt64
			if err := rows.Scan(&s.At, &n, &ok, &tps, &tpsMin, &mspt, &msptMax, &players, &heap, &heapMax, &chunks, &entities); err != nil {
				return nil, err
			}
			if s.OK = ok > 0; s.OK {
				d := float64(ok)
				s.TPS, s.TPSMin, s.MSPT, s.MSPTMax = tps/d, tpsMin.Float64, mspt/d, msptMax.Float64
				s.Players, s.HeapUsed, s.HeapMax, s.Chunks, s.Entities = players/d, int64(heap/d), heapMax.Int64, chunks/d, entities/d
			}
			out = append(out, s)
		}
		return out, rows.Err()
	}
	rows, err := st.db.Query(`SELECT at, ok, tps, mspt, mspt_p95, players, heap_used, heap_max, chunks, entities FROM raw WHERE node=? AND at>=? ORDER BY at`, node, now.Add(-healthRaw).Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var s healthSample
		if err := rows.Scan(&s.At, &s.OK, &s.TPS, &s.MSPT, &s.MSPTMax, &s.Players, &s.HeapUsed, &s.HeapMax, &s.Chunks, &s.Entities); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// latest is each node's newest sample of the last 3 minutes.
func (st *healthStore) latest(now time.Time) (map[string]healthSample, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	rows, err := st.db.Query(`SELECT r.node, r.at, r.ok, r.tps, r.mspt, r.mspt_p95, r.players, r.heap_used, r.heap_max, r.chunks, r.entities FROM raw r JOIN (SELECT node, MAX(at) at FROM raw WHERE at>=? GROUP BY node) l ON r.node=l.node AND r.at=l.at`, now.Add(-3*time.Minute).Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]healthSample{}
	for rows.Next() {
		var node string
		var s healthSample
		if err := rows.Scan(&node, &s.At, &s.OK, &s.TPS, &s.MSPT, &s.MSPTMax, &s.Players, &s.HeapUsed, &s.HeapMax, &s.Chunks, &s.Entities); err != nil {
			return nil, err
		}
		out[node] = s
	}
	return out, rows.Err()
}

// seen reports whether the node's bridge answered in the last 7 days (down samples are kept only
// for such nodes, so a node that never had a bridge adds nothing).
func (st *healthStore) seen(node string, now time.Time) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	var n int
	_ = st.db.QueryRow(`SELECT COUNT(*) FROM rollup WHERE node=? AND ok>0 AND bucket>=?`, node, now.Add(-healthRollup).Unix()).Scan(&n)
	return n > 0
}

// fetchHealth asks a node's bridge for its health.
func (s *server) fetchHealth(ctx context.Context, n nodeConfig) (json.RawMessage, *bridgeHealth, error) {
	status, raw, err := s.bridgeCall(ctx, n, "GET", "health", nil)
	if err != nil {
		return nil, nil, errors.New("agent unavailable")
	}
	if status != 200 {
		var e struct{ Error string }
		if json.Unmarshal(raw, &e) == nil && e.Error != "" {
			return nil, nil, errors.New(e.Error)
		}
		if status == 404 {
			return nil, nil, errors.New("the Paper bridge on this server is too old for health data; update the VM agent and restart the server")
		}
		return nil, nil, errors.New(http.StatusText(status) + ": " + string(raw))
	}
	var h bridgeHealth
	if err := json.Unmarshal(raw, &h); err != nil {
		return nil, nil, errors.New("invalid bridge health")
	}
	return raw, &h, nil
}

// sampleHealth records one sample per node, four nodes at a time.
func (s *server) sampleHealth(ctx context.Context, now time.Time) {
	s.cfgMu.RLock()
	nodes := append([]nodeConfig{}, s.cfg.Nodes...)
	s.cfgMu.RUnlock()
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, n := range nodes {
		wg.Add(1)
		sem <- struct{}{}
		go func(n nodeConfig) {
			defer func() { <-sem; wg.Done() }()
			c, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			_, h, err := s.fetchHealth(c, n)
			switch {
			case err == nil:
				err = s.health.add(n.ID, h.sample(now.Unix()))
			case s.health.seen(n.ID, now):
				err = s.health.add(n.ID, healthSample{At: now.Unix()})
			default:
				err = nil
			}
			if err != nil {
				log.Printf("health: %s: %v", n.ID, err)
			}
		}(n)
	}
	wg.Wait()
}

// runHealth samples every minute and prunes every hour until ctx ends.
func (s *server) runHealth(ctx context.Context) {
	tick, pruned := time.NewTicker(healthEvery), time.Time{}
	defer tick.Stop()
	for {
		now := time.Now()
		if now.Sub(pruned) >= time.Hour {
			if err := s.health.prune(now); err != nil {
				log.Printf("health: prune: %v", err)
			}
			pruned = now
		}
		s.sampleHealth(ctx, now)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// nodeHealth serves GET /v1/nodes/<node>/health (live: bridge + VM metrics) and
// GET /v1/nodes/<node>/health/history?range=24h|7d. Authorization already passed.
func (s *server) nodeHealth(w http.ResponseWriter, r *http.Request, n nodeConfig, history bool) {
	if s.health == nil {
		http.Error(w, "health history unavailable", 503)
		return
	}
	if history {
		span := r.URL.Query().Get("range")
		if span != "7d" {
			span = "24h"
		}
		points, err := s.health.history(n.ID, span, time.Now())
		if err != nil {
			http.Error(w, "health history unavailable", 503)
			return
		}
		// ?since=<unix> answers only newer points, so a polling chart fetches a delta.
		if v := r.URL.Query().Get("since"); v != "" {
			since, e := strconv.ParseInt(v, 10, 64)
			if e != nil {
				http.Error(w, "invalid since", 400)
				return
			}
			points = slices.DeleteFunc(points, func(p healthSample) bool { return p.At <= since })
		}
		step := 60
		if span == "7d" {
			step = healthBucket
		}
		writeJSON(w, 200, map[string]any{"node": n.ID, "range": span, "step": step, "points": points})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	out := map[string]any{"node": n.ID, "bridge": nil}
	if raw, _, err := s.fetchHealth(ctx, n); err != nil {
		out["bridge_error"] = err.Error()
	} else {
		out["bridge"] = raw
	}
	if vm, err := s.nodeGet(ctx, n, "/v1/metrics"); err == nil {
		out["vm"] = vm
	}
	writeJSON(w, 200, out)
}

// nodeGet reads one JSON document from a node's agent.
func (s *server) nodeGet(ctx context.Context, n nodeConfig, path string) (json.RawMessage, error) {
	client, token, err := s.nodeAuth(n)
	if err != nil {
		return nil, err
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", n.URL+path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil || resp.StatusCode != 200 || !json.Valid(b) {
		return nil, errors.New("metrics unavailable")
	}
	return b, nil
}
