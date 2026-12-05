package main

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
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
	s.answerJob(w, r, event, actor, host, action, input)
}

// rconCommandName is one allowed console command for a key (its first word).
var rconCommandName = regexp.MustCompile(`^[a-z0-9_:.-]{1,32}$`)

// rconCommand normalizes a console command: one line, no leading slash, at most 1000 bytes.
func rconCommand(raw string) (cmd, name string, err error) {
	cmd = strings.TrimPrefix(strings.TrimSpace(raw), "/")
	if cmd == "" || len(cmd) > 1000 || strings.ContainsFunc(cmd, func(r rune) bool { return r < 32 || r == 127 }) {
		return "", "", errors.New("command: one line of 1-1000 characters")
	}
	name, _, _ = strings.Cut(cmd, " ")
	return cmd, strings.ToLower(name), nil
}

// nodeRCON serves POST /v1/nodes/<node>/rcon {command}: one console command over RCON on the
// server's VM (loopback only), answered with the server's reply. Keys may be limited to some
// commands (rcon_commands); the limit is checked here and again at dispatch.
func (s *server) nodeRCON(w http.ResponseWriter, r *http.Request, node nodeConfig, actor string, event auditEvent) {
	if s.fleet == nil || !node.Fleet {
		http.Error(w, "RCON is available for Fleet servers (installed from the Panel) only", 404)
		return
	}
	host, server, ok := s.fleet.NodeTarget(node.ID)
	if !ok {
		http.Error(w, "the VM agent has not reported this server yet", 503)
		return
	}
	var q struct {
		Command string `json:"command"`
	}
	if decodeJSON(w, r, &q) != nil {
		http.Error(w, `body {"command": "list"} required`, 400)
		return
	}
	cmd, name, err := rconCommand(q.Command)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	// Only the command name is audited: arguments may carry private text (e.g. tell, say).
	event.Action = "POST /v1/nodes/" + node.ID + "/rcon command=" + name
	if !s.rconAllowed(actor, name) {
		event.Status = 403
		_ = s.record(event)
		http.Error(w, "this key may not run "+name+" (rcon_commands)", 403)
		return
	}
	if e := s.record(event); e != nil {
		http.Error(w, "audit unavailable; request not dispatched", 503)
		return
	}
	event.Phase = "result"
	s.answerJob(w, r, event, actor, host, "rcon", map[string]any{"server": server, "command": cmd})
}

// rconAllowed applies a key's rcon_commands limit; accounts (roles) have no per-command limit.
func (s *server) rconAllowed(actor, name string) bool {
	if strings.HasPrefix(actor, "user:") {
		return true
	}
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	for _, k := range s.cfg.Keys {
		if k.ID == actor {
			return len(k.RCONCommands) == 0 || slices.Contains(k.RCONCommands, name)
		}
	}
	return false
}

// answerJob queues a limited Fleet job, waits up to 60 s and answers with its result.
func (s *server) answerJob(w http.ResponseWriter, r *http.Request, event auditEvent, actor, host, action string, input map[string]any) {
	job, code, err := s.fleet.Submit(actor, host, action, input)
	event.Job = job.ID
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
		writeJSON(w, 202, map[string]any{"job": done.ID, "status": done.Status, "note": "still running on the VM; try again shortly"})
	case done.Status != "succeeded":
		// Errors about the request itself (unknown account, RCON off, server stopped) are 422.
		event.Status = 502
		for _, user := range []string{"no Minecraft Java account", "is not a Minecraft name", "not on the whitelist", "RCON", "not running", "LuckPerms"} {
			if strings.Contains(done.Error, user) {
				event.Status = 422
			}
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

// nodeRanks serves the rank API of a Fleet server (LuckPerms through RCON):
// POST /v1/nodes/<node>/ranks {player, group, action: set|add|remove} and
// GET /v1/nodes/<node>/ranks/<player> (the player's groups). The player is a name or UUID that the
// Panel resolves with Mojang; the Panel builds the lp command, so callers never send raw commands.
// Keys may be limited to some groups (rank_groups).
func (s *server) nodeRanks(w http.ResponseWriter, r *http.Request, node nodeConfig, parts []string, actor string, event auditEvent) {
	if s.fleet == nil || !node.Fleet {
		http.Error(w, "ranks are available for Fleet servers (installed from the Panel) only", 404)
		return
	}
	host, server, ok := s.fleet.NodeTarget(node.ID)
	if !ok {
		http.Error(w, "the VM agent has not reported this server yet", 503)
		return
	}
	input := map[string]any{"server": server, "op": "info"}
	if r.Method == "POST" {
		var q struct {
			Player string `json:"player"`
			Group  string `json:"group"`
			Action string `json:"action"`
		}
		if decodeJSON(w, r, &q) != nil || q.Player == "" || !rankGroup.MatchString(q.Group) || !slices.Contains([]string{"set", "add", "remove"}, q.Action) {
			http.Error(w, `body {"player": "name or UUID", "group": "vip", "action": "set|add|remove"} required (group: a-z, 0-9, _ or -)`, 400)
			return
		}
		if !s.rankAllowed(actor, q.Group) {
			event.Status = 403
			_ = s.record(event)
			http.Error(w, "this key may not grant the group "+q.Group+" (rank_groups)", 403)
			return
		}
		input["player"], input["group"], input["op"] = strings.TrimSpace(q.Player), q.Group, q.Action
		event.Action = "POST /v1/nodes/" + node.ID + "/ranks " + q.Action + " group=" + q.Group + " player=" + strings.TrimSpace(q.Player)
	} else {
		input["player"] = parts[4]
		event.Action = "GET /v1/nodes/" + node.ID + "/ranks player=" + parts[4]
	}
	if e := s.record(event); e != nil {
		http.Error(w, "audit unavailable; request not dispatched", 503)
		return
	}
	event.Phase = "result"
	s.answerJob(w, r, event, actor, host, "rank", input)
}

// rankAllowed applies a key's rank_groups limit; accounts (roles) have no per-group limit.
func (s *server) rankAllowed(actor, group string) bool {
	if strings.HasPrefix(actor, "user:") {
		return true
	}
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	for _, k := range s.cfg.Keys {
		if k.ID == actor {
			return len(k.RankGroups) == 0 || slices.Contains(k.RankGroups, group)
		}
	}
	return false
}

// fleetActionGuard re-checks, at dispatch, an actor without admin:fleet for a limited job:
// whitelist jobs need whitelist scopes, rcon jobs rcon:execute and the key's command limit, rank
// jobs ranks scopes and the key's group limit.
func (s *server) fleetActionGuard(actor, action, node string, input map[string]any) bool {
	need := map[string][]string{"whitelist": {"whitelist:write"}, "whitelist-list": {"whitelist:read", "whitelist:write"}, "rcon": {"rcon:execute"}, "rank": {"ranks:write"}}[action]
	if action == "rcon" {
		cmd, _ := input["command"].(string)
		_, name, err := rconCommand(cmd)
		if err != nil || !s.rconAllowed(actor, name) {
			return false
		}
	}
	if action == "rank" {
		if input["op"] == "info" {
			need = []string{"ranks:read", "ranks:write"}
		} else if group, _ := input["group"].(string); !rankGroup.MatchString(group) || !s.rankAllowed(actor, group) {
			return false
		}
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
			if slices.Contains(need, sc) {
				return s.allowedNode(actor, node)
			}
		}
	}
	return false
}
