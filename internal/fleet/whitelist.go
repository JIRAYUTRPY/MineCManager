package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Whitelist entries are real Minecraft (Java) accounts: the Panel resolves every name or UUID
// with Mojang before the VM writes whitelist.json, so a typo or an offline-mode name never lands.
var (
	mojangNameURL    = "https://api.mojang.com/users/profiles/minecraft/"
	mojangProfileURL = "https://sessionserver.mojang.com/session/minecraft/profile/"
	playerName       = regexp.MustCompile(`^[A-Za-z0-9_]{3,16}$`)
	playerUUID       = regexp.MustCompile(`^(?i)[0-9a-f]{8}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{12}$`)
)

// LimitedActions may also run for actors without admin:fleet that hold a narrower scope on the
// server's node (whitelist:read/write, rcon:execute); ActionGuard decides at dispatch. Ranks go
// through the node's Paper bridge (LuckPerms API) instead of a job.
var LimitedActions = map[string]bool{"whitelist": true, "whitelist-list": true, "rcon": true}

// Player is a verified Mojang profile.
type Player struct {
	UUID string `json:"uuid"`
	Name string `json:"name"`
}

type profileCache struct {
	mu sync.Mutex
	m  map[string]profileEntry
}
type profileEntry struct {
	p  Player
	at time.Time
}

func dashed(id string) string {
	id = strings.ToLower(strings.ReplaceAll(id, "-", ""))
	return id[:8] + "-" + id[8:12] + "-" + id[12:16] + "-" + id[16:20] + "-" + id[20:]
}

// resolvePlayer looks a name or UUID up with Mojang. Unknown accounts are an error.
func (s *Service) resolvePlayer(ctx context.Context, who string) (Player, error) {
	who = strings.TrimSpace(who)
	var url string
	switch {
	case playerUUID.MatchString(who):
		url = mojangProfileURL + strings.ReplaceAll(strings.ToLower(who), "-", "")
	case playerName.MatchString(who):
		url = mojangNameURL + who
	default:
		return Player{}, fmt.Errorf("%q is not a Minecraft name (3-16 letters, digits or _) or UUID", who)
	}
	key := strings.ToLower(who)
	s.profiles.mu.Lock()
	if e, ok := s.profiles.m[key]; ok && time.Since(e.at) < 10*time.Minute {
		s.profiles.mu.Unlock()
		return e.p, nil
	}
	s.profiles.mu.Unlock()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return Player{}, err
	}
	resp, err := s.httpClient().Do(req)
	if err != nil {
		return Player{}, errors.New("Mojang API unreachable; try again")
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	switch {
	case resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusBadRequest:
		return Player{}, fmt.Errorf("no Minecraft Java account %q (whitelist takes real accounts only)", who)
	case resp.StatusCode == http.StatusTooManyRequests:
		return Player{}, errors.New("Mojang API rate limit; try again in a minute")
	case resp.StatusCode != http.StatusOK:
		return Player{}, fmt.Errorf("Mojang API returned %d", resp.StatusCode)
	}
	var p struct{ ID, Name string }
	if json.Unmarshal(body, &p) != nil || len(strings.ReplaceAll(p.ID, "-", "")) != 32 || !playerUUID.MatchString(p.ID) || !playerName.MatchString(p.Name) {
		return Player{}, errors.New("unexpected Mojang API response")
	}
	out := Player{UUID: dashed(p.ID), Name: p.Name}
	s.profiles.mu.Lock()
	if s.profiles.m == nil || len(s.profiles.m) > 5000 {
		s.profiles.m = map[string]profileEntry{}
	}
	s.profiles.m[key] = profileEntry{out, time.Now()}
	s.profiles.m[out.UUID] = profileEntry{out, time.Now()}
	s.profiles.mu.Unlock()
	return out, nil
}

// ResolvePlayer looks a Minecraft Java name or UUID up with Mojang (cached); unknown accounts fail.
func (s *Service) ResolvePlayer(ctx context.Context, who string) (Player, error) {
	return s.resolvePlayer(ctx, who)
}

// resolvePlayers turns the job's "players" (names or UUIDs) into verified {uuid, name} entries.
func (s *Service) resolvePlayers(ctx context.Context, raw any) ([]Player, error) {
	list, ok := raw.([]any)
	if !ok || len(list) == 0 || len(list) > 100 {
		return nil, errors.New("1-100 players (names or UUIDs) required")
	}
	out := []Player{}
	for _, v := range list {
		who, ok := v.(string)
		if !ok {
			return nil, errors.New("players must be names or UUIDs")
		}
		p, err := s.resolvePlayer(ctx, who)
		if err != nil {
			return nil, err
		}
		logf(ctx, "ยืนยันบัญชี Mojang: %s → %s", p.Name, p.UUID)
		out = append(out, p)
	}
	return out, nil
}

// NodeTarget maps a Fleet node ID (<vm>-<server>) to its VM and server.
func (s *Service) NodeTarget(node string) (host, server string, ok bool) {
	s.nodeMu.Lock()
	defer s.nodeMu.Unlock()
	t, ok := s.nodes[node]
	return t[0], t[1], ok
}

// FleetNodes lists every Fleet node the VM agents report, sorted by ID.
func (s *Service) FleetNodes() []map[string]string {
	s.nodeMu.Lock()
	defer s.nodeMu.Unlock()
	out := []map[string]string{}
	for id, t := range s.nodes {
		out = append(out, map[string]string{"node": id, "host": t[0], "server": t[1]})
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j]["node"] < out[j-1]["node"]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// Submit queues a VM job for an actor outside the /v1/fleet API (the whitelist API).
func (s *Service) Submit(actor, host, action string, input map[string]any) (Job, int, error) {
	s.Store.mu.Lock()
	defer s.Store.mu.Unlock()
	if s.Store.failed != nil {
		return Job{}, 503, errors.New("vault persistence failed; restart after repair")
	}
	j, status, err := s.queueLocked(actor, host, action, input)
	if err != nil {
		return j, status, err
	}
	if e := s.Store.save(); e != nil {
		return Job{}, 503, errors.New("vault persistence failed; inspect state before retry")
	}
	go s.hub.notify()
	return publicJob(j), 202, nil
}

// Await waits for a job to finish, or for ctx to end (the job keeps running then).
func (s *Service) Await(ctx context.Context, id string) (Job, bool) {
	for {
		s.Store.mu.Lock()
		var found Job
		for _, j := range s.Store.data.Jobs {
			if j.ID == id {
				found = publicJob(j)
				break
			}
		}
		s.Store.mu.Unlock()
		if found.Status != "queued" && found.Status != "running" {
			return found, true
		}
		select {
		case <-ctx.Done():
			return found, false
		case <-time.After(200 * time.Millisecond):
		}
	}
}
