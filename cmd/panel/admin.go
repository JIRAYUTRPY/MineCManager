package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/JIRAYUTRPY/MineCManager/internal/paging"
)

func persist(path string, c config) error {
	if path == "" {
		return errors.New("persistent config not configured")
	}
	b, e := json.MarshalIndent(c, "", "  ")
	if e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(path), ".panel-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, e = f.Write(b); e != nil {
		return e
	}
	if e = f.Sync(); e != nil {
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	if e = os.Rename(f.Name(), path); e != nil {
		return e
	}
	d, e := os.Open(filepath.Dir(path))
	if e != nil {
		return e
	}
	defer d.Close()
	return d.Sync()
}
func (s *server) admin(w http.ResponseWriter, r *http.Request) {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	scope := "admin:keys"
	if r.URL.Path == "/v1/nodes" || strings.HasPrefix(r.URL.Path, "/v1/registrations/") {
		scope = "admin:nodes"
	}
	if r.URL.Path == "/v1/audit" {
		scope = "audit:read"
	}
	id, ok := s.authorize(r, scope)
	ev := auditEvent{RequestID: requestID(), Phase: "intent", KeyID: id, Action: r.Method + " " + r.URL.Path}
	w.Header().Set("X-Request-ID", ev.RequestID)
	if !ok {
		ev.Status = 403
		_ = s.record(ev)
		http.Error(w, "forbidden", 403)
		return
	}
	if e := s.record(ev); e != nil {
		http.Error(w, "audit unavailable", 503)
		return
	}
	if r.URL.Path == "/v1/audit" && r.Method == "GET" {
		s.auditPage(w, r)
		return
	}
	if r.URL.Path == "/v1/keys" && r.Method == "GET" {
		out := []map[string]any{}
		for _, k := range s.cfg.Keys {
			out = append(out, publicKey(k))
		}
		if p, paged, e := paging.Parse(r); e != nil {
			http.Error(w, e.Error(), 400)
		} else if paged {
			writeJSON(w, 200, paging.Slice(p, out, nil))
		} else {
			writeJSON(w, 200, out)
		}
		return
	}
	// Deep copy prevents failed writes from mutating live authorization state.
	raw, _ := json.Marshal(s.cfg)
	var next config
	_ = json.Unmarshal(raw, &next)
	var result any = map[string]bool{"updated": true}
	status := 200
	switch {
	case r.URL.Path == "/v1/keys" && r.Method == "POST":
		var input struct {
			ID        string     `json:"id"`
			Token     string     `json:"token"`
			Scopes    []string   `json:"scopes"`
			Nodes     []string   `json:"nodes"`
			ExpiresAt *time.Time `json:"expires_at"`
			RCON      []string   `json:"rcon_commands"`
			IPs       []string   `json:"allowed_ips"`
			Ranks     []string   `json:"rank_groups"`
			Label     string     `json:"label"`
		}
		if decodeJSON(w, r, &input) != nil {
			http.Error(w, "invalid key request", 400)
			return
		}
		if sc, ok := s.canGrant(r, id, input.Scopes); !ok {
			http.Error(w, "you cannot grant "+sc+": a key may only get scopes its creator holds", 403)
			return
		}
		if input.Token == "" {
			var b [32]byte
			if _, e := rand.Read(b[:]); e != nil {
				http.Error(w, "random source unavailable", 500)
				return
			}
			input.Token = hex.EncodeToString(b[:])
		}
		if len(input.Token) < 32 || len(input.Token) > 1024 || strings.TrimSpace(input.Token) != input.Token || input.ExpiresAt != nil && !time.Now().Before(*input.ExpiresAt) {
			http.Error(w, "invalid token length or expiration", 400)
			return
		}
		h := sha256.Sum256([]byte(input.Token))
		next.Keys = append(next.Keys, keyConfig{ID: input.ID, SHA256: hex.EncodeToString(h[:]), Scopes: input.Scopes, Nodes: input.Nodes, ExpiresAt: input.ExpiresAt, RCONCommands: input.RCON, AllowedIPs: input.IPs, RankGroups: input.Ranks, Label: input.Label})
		result = map[string]string{"id": input.ID, "token": input.Token}
		status = 201
	case strings.HasPrefix(r.URL.Path, "/v1/keys/") && r.Method == "DELETE":
		keyID := strings.TrimPrefix(r.URL.Path, "/v1/keys/")
		found := false
		for i := range next.Keys {
			if next.Keys[i].ID == keyID {
				next.Keys[i].Revoked = true
				found = true
			}
		}
		if !found {
			http.NotFound(w, r)
			return
		}
		if activeKeyAdmins(next) == 0 {
			http.Error(w, "cannot revoke last active key administrator", 409)
			return
		}
	case strings.HasPrefix(r.URL.Path, "/v1/keys/") && r.Method == "PATCH":
		keyID := strings.TrimPrefix(r.URL.Path, "/v1/keys/")
		i := slices.IndexFunc(next.Keys, func(k keyConfig) bool { return k.ID == keyID })
		switch {
		case i < 0:
			http.NotFound(w, r)
			return
		case next.Keys[i].Revoked:
			http.Error(w, "this key is revoked and cannot be edited", 409)
			return
		case keyID == id:
			http.Error(w, "a key cannot edit itself", 403)
			return
		case r.Header.Get("If-Match") == "":
			http.Error(w, "If-Match with the key's version is required", 428)
			return
		case r.Header.Get("If-Match") != `"`+keyVersion(next.Keys[i])+`"`:
			http.Error(w, "the key changed since it was read; read it again", 412)
			return
		}
		before := next.Keys[i]
		after, err := patchKey(before, w, r)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		added := []string{}
		for _, sc := range after.Scopes {
			if !slices.Contains(before.Scopes, sc) {
				added = append(added, sc)
			}
		}
		if sc, ok := s.canGrant(r, id, added); !ok {
			http.Error(w, "you cannot grant "+sc+": a key may only get scopes its editor holds", 403)
			return
		}
		next.Keys[i] = after
		if activeKeyAdmins(next) == 0 {
			http.Error(w, "this edit would leave no active key administrator", 409)
			return
		}
		if e := validate(next); e != nil {
			http.Error(w, e.Error(), 400)
			return
		}
		// The diff is audited (fsync) before anything is persisted; no secrets are in it.
		ev.Action = "PATCH /v1/keys/" + keyID + " " + keyDiff(before, after)
		if e := s.record(ev); e != nil {
			http.Error(w, "audit unavailable; nothing changed", 503)
			return
		}
		result = publicKey(after)
	case r.URL.Path == "/v1/nodes" && r.Method == "POST":
		var n nodeConfig
		if decodeJSON(w, r, &n) != nil {
			http.Error(w, "invalid node", 400)
			return
		}
		next.Nodes = append(next.Nodes, n)
		status = 201
	case strings.HasPrefix(r.URL.Path, "/v1/registrations/") && r.Method == "DELETE":
		nodeID := strings.TrimPrefix(r.URL.Path, "/v1/registrations/")
		found := false
		for i, n := range next.Nodes {
			if n.ID == nodeID {
				next.Nodes = append(next.Nodes[:i], next.Nodes[i+1:]...)
				found = true
				break
			}
		}
		if !found {
			http.NotFound(w, r)
			return
		}
	default:
		http.NotFound(w, r)
		return
	}
	if e := validate(next); e != nil {
		http.Error(w, e.Error(), 400)
		return
	}
	if e := persist(s.configPath, next); e != nil {
		// A rename may have succeeded before directory fsync failed. Reload disk state
		// rather than keep a revoked key usable in this process.
		if b, re := os.ReadFile(s.configPath); re == nil {
			var actual config
			if json.Unmarshal(b, &actual) == nil && validate(actual) == nil {
				s.cfg = actual
			}
		}
		http.Error(w, "config persistence failed; inspect current state", 503)
		return
	}
	s.cfg = next
	ev.Phase = "result"
	ev.Status = status
	if e := s.record(ev); e != nil {
		http.Error(w, "change persisted but audit result failed", 503)
		return
	}
	writeJSON(w, status, result)
}
func (s *server) auditPage(w http.ResponseWriter, r *http.Request) {
	if p, paged, err := paging.Parse(r); err != nil {
		http.Error(w, err.Error(), 400)
		return
	} else if paged {
		s.auditNewest(w, r, p)
		return
	}
	offset, e := strconv.Atoi(r.URL.Query().Get("offset"))
	if r.URL.Query().Get("offset") == "" {
		offset = 0
		e = nil
	}
	if e != nil || offset < 0 {
		http.Error(w, "invalid offset", 400)
		return
	}
	limit, e := strconv.Atoi(r.URL.Query().Get("limit"))
	if r.URL.Query().Get("limit") == "" {
		limit = 100
		e = nil
	}
	if e != nil || limit < 1 || limit > 1000 {
		http.Error(w, "limit must be 1..1000", 400)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, e := os.Open(s.audit.Name())
	if e != nil {
		http.Error(w, "audit unavailable", 503)
		return
	}
	defer f.Close()
	scan := bufio.NewScanner(f)
	scan.Buffer(make([]byte, 4096), 1<<20)
	records := []json.RawMessage{}
	line := 0
	for scan.Scan() {
		if line >= offset && len(records) < limit {
			b := append([]byte(nil), scan.Bytes()...)
			if !json.Valid(b) {
				http.Error(w, "audit contains incomplete record", 500)
				return
			}
			records = append(records, b)
		}
		line++
		if len(records) == limit {
			break
		}
	}
	if scan.Err() != nil {
		http.Error(w, "audit read failed", 500)
		return
	}
	writeJSON(w, 200, map[string]any{"records": records, "next_offset": offset + len(records)})
}

// auditNewest pages the audit log newest first. upto (the record count when page 1 loaded)
// pins the pages so records appended meanwhile never shift them; the scan runs outside the lock
// over the bytes already written, since records are appended whole under s.mu.
func (s *server) auditNewest(w http.ResponseWriter, r *http.Request, p paging.Req) {
	s.mu.Lock()
	var size int64 = -1
	if s.audit != nil {
		if st, e := s.audit.Stat(); e == nil {
			size = st.Size()
		}
	}
	name := ""
	if s.audit != nil {
		name = s.audit.Name()
	}
	s.mu.Unlock()
	f, e := os.Open(name)
	if size < 0 || e != nil {
		http.Error(w, "audit unavailable", 503)
		return
	}
	defer f.Close()
	// Count first (cheap), then collect only the wanted lines in a second pass.
	total, buf, sec := 0, make([]byte, 64<<10), io.NewSectionReader(f, 0, size)
	for {
		n, e := sec.Read(buf)
		total += bytes.Count(buf[:n], []byte{'\n'})
		if e == io.EOF {
			break
		} else if e != nil {
			http.Error(w, "audit read failed", 500)
			return
		}
	}
	upto := total
	if v := r.URL.Query().Get("upto"); v != "" {
		if n, e := strconv.Atoi(v); e != nil || n < 0 {
			http.Error(w, "invalid upto", 400)
			return
		} else if n < total {
			upto = n
		}
	}
	lo, hi := p.Bounds(upto) // positions counted from the newest record
	first, last := upto-hi, upto-lo
	records := make([]json.RawMessage, hi-lo)
	scan := bufio.NewScanner(io.NewSectionReader(f, 0, size))
	scan.Buffer(make([]byte, 4096), 1<<20)
	for line := 0; line < last && scan.Scan(); line++ {
		if line >= first {
			b := append([]byte(nil), scan.Bytes()...)
			if !json.Valid(b) {
				http.Error(w, "audit contains incomplete record", 500)
				return
			}
			records[last-1-line] = b
		}
	}
	if scan.Err() != nil {
		http.Error(w, "audit read failed", 500)
		return
	}
	writeJSON(w, 200, p.Body(records, upto, map[string]any{"upto": upto, "newest": total}))
}

// publicKey is a key as the API shows it: never its hash or secret.
func publicKey(k keyConfig) map[string]any {
	return map[string]any{"id": k.ID, "label": k.Label, "scopes": k.Scopes, "nodes": k.Nodes, "expires_at": k.ExpiresAt, "revoked": k.Revoked, "rcon_commands": k.RCONCommands, "allowed_ips": k.AllowedIPs, "rank_groups": k.RankGroups, "version": keyVersion(k)}
}

// keyVersion identifies a key's current settings (If-Match of PATCH); the hash is left out.
func keyVersion(k keyConfig) string {
	k.SHA256 = ""
	b, _ := json.Marshal(k)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

func activeKeyAdmins(c config) int {
	n := 0
	for _, k := range c.Keys {
		if !k.Revoked && (k.ExpiresAt == nil || time.Now().Before(*k.ExpiresAt)) && slices.Contains(k.Scopes, "admin:keys") {
			n++
		}
	}
	return n
}

// canGrant reports whether the caller holds every scope it wants to give a key (a session's role
// scopes, or the calling key's scopes); it returns the first scope it lacks.
func (s *server) canGrant(r *http.Request, caller string, scopes []string) (string, bool) {
	if u := identity(r); u != nil {
		for _, sc := range scopes {
			if !u.Has(sc) {
				return sc, false
			}
		}
		return "", true
	}
	i := slices.IndexFunc(s.cfg.Keys, func(k keyConfig) bool { return k.ID == caller })
	for _, sc := range scopes {
		if i < 0 || !slices.Contains(s.cfg.Keys[i].Scopes, sc) {
			return sc, false
		}
	}
	return "", true
}

// patchKey applies a JSON merge of the editable fields; absent fields stay, null clears.
func patchKey(k keyConfig, w http.ResponseWriter, r *http.Request) (keyConfig, error) {
	var in map[string]json.RawMessage
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if d.Decode(&in) != nil || len(in) == 0 {
		return k, errors.New("a JSON object with the fields to change is required")
	}
	list := func(raw json.RawMessage) ([]string, error) {
		var v []string
		if string(raw) == "null" {
			return nil, nil
		}
		err := json.Unmarshal(raw, &v)
		if len(v) == 0 {
			v = nil
		}
		return v, err
	}
	for field, raw := range in {
		var err error
		switch field {
		case "label":
			k.Label = ""
			if string(raw) != "null" {
				err = json.Unmarshal(raw, &k.Label)
			}
		case "scopes":
			k.Scopes, err = list(raw)
		case "nodes":
			k.Nodes, err = list(raw)
		case "rank_groups":
			k.RankGroups, err = list(raw)
		case "rcon_commands":
			k.RCONCommands, err = list(raw)
		case "allowed_ips":
			k.AllowedIPs, err = list(raw)
		case "expires_at":
			k.ExpiresAt = nil
			if string(raw) != "null" {
				var t time.Time
				if err = json.Unmarshal(raw, &t); err == nil && !time.Now().Before(t) {
					err = errors.New("expires_at is in the past")
				}
				k.ExpiresAt = &t
			}
		default:
			return k, errors.New(field + " cannot be edited (editable: label, scopes, nodes, rank_groups, rcon_commands, allowed_ips, expires_at)")
		}
		if err != nil {
			return k, fmt.Errorf("%s: %v", field, err)
		}
	}
	return k, nil
}

// keyDiff summarises an edit for the audit, e.g. "scopes +inventory:write -ranks:write nodes all→game-survival".
func keyDiff(a, b keyConfig) string {
	parts := []string{}
	list := func(name string, x, y []string, empty string) {
		if slices.Equal(x, y) {
			return
		}
		if name == "scopes" || name == "rank_groups" || name == "rcon_commands" {
			d := []string{}
			for _, v := range y {
				if !slices.Contains(x, v) {
					d = append(d, "+"+v)
				}
			}
			for _, v := range x {
				if !slices.Contains(y, v) {
					d = append(d, "-"+v)
				}
			}
			parts = append(parts, name+" "+strings.Join(d, " "))
			return
		}
		show := func(v []string) string {
			if len(v) == 0 {
				return empty
			}
			return strings.Join(v, ",")
		}
		parts = append(parts, name+" "+show(x)+"→"+show(y))
	}
	list("scopes", a.Scopes, b.Scopes, "")
	list("nodes", a.Nodes, b.Nodes, "all")
	list("rank_groups", a.RankGroups, b.RankGroups, "")
	list("rcon_commands", a.RCONCommands, b.RCONCommands, "")
	list("allowed_ips", a.AllowedIPs, b.AllowedIPs, "any")
	exp := func(t *time.Time) string {
		if t == nil {
			return "never"
		}
		return t.UTC().Format(time.RFC3339)
	}
	if exp(a.ExpiresAt) != exp(b.ExpiresAt) {
		parts = append(parts, "expires "+exp(a.ExpiresAt)+"→"+exp(b.ExpiresAt))
	}
	if a.Label != b.Label {
		parts = append(parts, "label changed")
	}
	if len(parts) == 0 {
		return "no change"
	}
	return strings.Join(parts, "; ")
}
