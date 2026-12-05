package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
)

// nodeRanks serves the rank API (LuckPerms groups) of a node whose Paper server runs the bridge:
//
//	GET  /v1/nodes/<node>/ranks           every LuckPerms group (name, display_name, weight)
//	GET  /v1/nodes/<node>/ranks/<player>  the player's groups and primary group
//	POST /v1/nodes/<node>/ranks           {player, group, action: set|add|remove}, read back after
//
// The player is a Minecraft Java name or UUID that the Panel resolves with Mojang. The bridge uses
// the LuckPerms API (storage, not commands), so it works for offline players and every change is
// confirmed. Keys may be limited to some groups (rank_groups). Authorization already passed.
func (s *server) nodeRanks(w http.ResponseWriter, r *http.Request, node nodeConfig, parts []string, actor string, event auditEvent) {
	if s.fleet == nil {
		http.Error(w, "rank lookups need the Panel's Fleet service (Mojang player lookup)", 503)
		return
	}
	var method, path string
	var body []byte
	var player struct{ UUID, Name string }
	resolve := func(who string) bool {
		p, err := s.fleet.ResolvePlayer(r.Context(), who)
		if err != nil {
			event.Phase, event.Status = "result", 422
			_ = s.record(event)
			http.Error(w, err.Error(), 422)
			return false
		}
		player.UUID, player.Name = p.UUID, p.Name
		return true
	}
	switch {
	case r.Method == "GET" && len(parts) == 4:
		method, path = "GET", "groups"
		event.Action = "GET /v1/nodes/" + node.ID + "/ranks"
	case r.Method == "GET":
		event.Action = "GET /v1/nodes/" + node.ID + "/ranks player=" + parts[4]
		if !resolve(parts[4]) {
			return
		}
		method, path = "GET", "players/"+player.UUID+"/groups"
	default:
		var q struct {
			Player string `json:"player"`
			Group  string `json:"group"`
			Action string `json:"action"`
		}
		if decodeJSON(w, r, &q) != nil || strings.TrimSpace(q.Player) == "" || !rankGroup.MatchString(q.Group) || !slices.Contains([]string{"set", "add", "remove"}, q.Action) {
			http.Error(w, `body {"player": "name or UUID", "group": "vip", "action": "set|add|remove"} required (group: a-z, 0-9, _ or -)`, 400)
			return
		}
		event.Action = "POST /v1/nodes/" + node.ID + "/ranks " + q.Action + " group=" + q.Group + " player=" + strings.TrimSpace(q.Player)
		if !s.rankAllowed(actor, q.Group) {
			event.Status = 403
			_ = s.record(event)
			http.Error(w, "this key may not grant the group "+q.Group+" (rank_groups)", 403)
			return
		}
		if !resolve(strings.TrimSpace(q.Player)) {
			return
		}
		method, path = "POST", "players/"+player.UUID+"/groups"
		change := map[string]any{"group": q.Group, "action": q.Action, "name": player.Name}
		// A key limited to some groups may only replace those: set never strips mod or admin.
		if within := s.rankGroupsOf(actor); len(within) > 0 {
			change["within"] = within
		}
		body, _ = json.Marshal(change)
	}
	if e := s.record(event); e != nil {
		http.Error(w, "audit unavailable; request not dispatched", 503)
		return
	}
	event.Phase = "result"
	status, raw, err := s.bridgeCall(r.Context(), node, method, path, body)
	if err != nil {
		event.Status = 502
		_ = s.record(event)
		http.Error(w, "agent unavailable; for a change, read the player's ranks before retrying", 502)
		return
	}
	if status != 200 {
		// The bridge answers {"error": "..."}; LuckPerms missing (409) or an unknown group (422)
		// are the caller's to fix, so both are 422 here.
		var e struct{ Error string }
		msg := strings.TrimSpace(string(raw))
		if json.Unmarshal(raw, &e) == nil && e.Error != "" {
			msg = e.Error
		}
		if status == 409 || status == 422 {
			status = 422
		}
		event.Status = status
		_ = s.record(event)
		http.Error(w, msg, status)
		return
	}
	// The player's current Mojang name replaces LuckPerms' stored (lower-case) one.
	if player.UUID != "" {
		var out map[string]any
		if json.Unmarshal(raw, &out) == nil {
			out["name"] = player.Name
			raw, _ = json.Marshal(out)
		}
	}
	event.Status = 200
	if e := s.record(event); e != nil {
		http.Error(w, "audit failed; change may be applied", 503)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(200)
	_, _ = w.Write(raw)
}

// rankGroupsOf is a key's rank_groups limit (empty for accounts and unlimited keys).
func (s *server) rankGroupsOf(actor string) []string {
	if strings.HasPrefix(actor, "user:") {
		return nil
	}
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	for _, k := range s.cfg.Keys {
		if k.ID == actor {
			return slices.Clone(k.RankGroups)
		}
	}
	return nil
}

// bridgeCall sends one request to the node's Paper bridge through its agent (/v1/paper/<path>).
func (s *server) bridgeCall(ctx context.Context, node nodeConfig, method, path string, body []byte) (int, []byte, error) {
	client, token, err := s.nodeAuth(node)
	if err != nil {
		return 0, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, node.URL+"/v1/paper/"+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20+1))
	if err == nil && len(raw) > 1<<20 {
		err = errors.New("bridge response too large")
	}
	return resp.StatusCode, raw, err
}
