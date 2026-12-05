package main

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"time"
)

var bareUUID = regexp.MustCompile(`^(?i)[0-9a-f]{32}$`)

// nodeWhitelist serves /v1/nodes/<node>/whitelist for Fleet servers: GET lists, POST {players}
// adds real Minecraft accounts (names or UUIDs, verified with Mojang), DELETE …/whitelist/<player>
// removes one. Each runs as a Fleet job through the VM agent and answers when it finishes (or
// 202 with the job after 60 s). Authorization (scope and node) already passed.
func (s *server) nodeWhitelist(w http.ResponseWriter, r *http.Request, node nodeConfig, parts []string, actor string, event auditEvent) {
	if s.fleet == nil || !node.Fleet {
		http.Error(w, "whitelist is managed for Fleet servers (installed from the Panel) only", 404)
		return
	}
	host, server, ok := s.fleet.NodeTarget(node.ID)
	if !ok {
		http.Error(w, "the VM agent has not reported this server yet", 503)
		return
	}
	action, input := "whitelist-list", map[string]any{"server": server}
	switch r.Method {
	case "POST":
		var q struct {
			Players []string `json:"players"`
		}
		if decodeJSON(w, r, &q) != nil || len(q.Players) == 0 || len(q.Players) > 100 {
			http.Error(w, `body {"players": ["name or UUID", …]} with 1-100 players required`, 400)
			return
		}
		players := []any{}
		for _, p := range q.Players {
			players = append(players, strings.TrimSpace(p))
		}
		action, input["op"], input["players"] = "whitelist", "add", players
	case "DELETE":
		who := parts[4]
		if bareUUID.MatchString(who) {
			who = who[:8] + "-" + who[8:12] + "-" + who[12:16] + "-" + who[16:20] + "-" + who[20:]
		}
		action, input["op"], input["players"] = "whitelist", "remove", []any{strings.ToLower(who)}
	}
	event.Action = r.Method + " /v1/nodes/" + node.ID + "/whitelist"
	if r.Method == "DELETE" {
		event.Action += " player=" + parts[4]
	}
	if e := s.record(event); e != nil {
		http.Error(w, "audit unavailable; request not dispatched", 503)
		return
	}
	event.Phase = "result"
	job, code, err := s.fleet.Submit(actor, host, action, input)
	if err != nil {
		event.Status = code
		_ = s.record(event)
		http.Error(w, err.Error(), code)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	done, finished := s.fleet.Await(ctx, job.ID)
	switch {
	case !finished:
		event.Status = 202
		_ = s.record(event)
		writeJSON(w, 202, map[string]any{"job": done.ID, "status": done.Status, "note": "still running; poll GET /v1/fleet/jobs/<job> (admin:fleet) or read the whitelist again"})
	case done.Status != "succeeded":
		event.Status = 502
		if strings.Contains(done.Error, "no Minecraft Java account") || strings.Contains(done.Error, "is not a Minecraft name") || strings.Contains(done.Error, "not on the whitelist") {
			event.Status = 422
		}
		_ = s.record(event)
		http.Error(w, done.Error, event.Status)
	default:
		event.Status = 200
		if e := s.record(event); e != nil {
			http.Error(w, "audit failed; change may be applied", 503)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		_, _ = w.Write(done.Result)
	}
}

// fleetActionGuard re-checks, at dispatch, an actor without admin:fleet for a whitelist job.
func (s *server) fleetActionGuard(actor, action, node string) bool {
	need := []string{"whitelist:write"}
	if action == "whitelist-list" {
		need = append(need, "whitelist:read")
	}
	if name, ok := strings.CutPrefix(actor, "user:"); ok {
		if s.accounts == nil {
			return false
		}
		u, err := s.accounts.User(context.Background(), name)
		if err != nil || u == nil {
			return false
		}
		for _, sc := range need {
			if u.Has(sc) {
				return true
			}
		}
		return false
	}
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	for _, k := range s.cfg.Keys {
		if k.ID != actor || k.Revoked || (k.ExpiresAt != nil && !time.Now().Before(*k.ExpiresAt)) {
			continue
		}
		for _, sc := range k.Scopes {
			for _, n := range need {
				if sc == n {
					return s.allowedNode(actor, node)
				}
			}
		}
	}
	return false
}
