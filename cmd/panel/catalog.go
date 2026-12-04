package main

import (
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Plugin catalog for agent nodes: Modrinth projects that fit the node's platform and Minecraft
// release. The Panel searches, resolves the newest compatible file, downloads it (from the
// Modrinth CDN only, size-bounded, sha512-checked) and installs it through the node's own agent
// API, so the agent never fetches from the internet and every write keeps its usual checks
// (server stopped, JAR validation, rollback version).

var (
	modrinthAPI = "https://api.modrinth.com/v2"
	modrinthCDN = map[string]bool{"cdn.modrinth.com": true}
	catalogHTTP = &http.Client{Timeout: 3 * time.Minute}
	projectRef  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	jarName     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,127}\.jar$`)
)

const catalogUA = "MineCManager-Panel (github.com/JIRAYUTRPY/MineCManager)"

// catalogKind describes what a platform loads and how Modrinth names it.
type catalogKind struct {
	ProjectType string   // plugin or mod
	Categories  []string // any of these loaders matches
	Loaders     []string // loaders accepted when resolving a version
	Dir         string   // plugins or mods
	ServerSide  bool     // mods must run on the server
}

var catalogKinds = map[string]catalogKind{
	"paper":  {ProjectType: "plugin", Categories: []string{"paper", "spigot", "bukkit"}, Loaders: []string{"paper", "spigot", "bukkit"}, Dir: "plugins"},
	"purpur": {ProjectType: "plugin", Categories: []string{"purpur", "paper", "spigot", "bukkit"}, Loaders: []string{"purpur", "paper", "spigot", "bukkit"}, Dir: "plugins"},
	"fabric": {ProjectType: "mod", Categories: []string{"fabric"}, Loaders: []string{"fabric"}, Dir: "mods", ServerSide: true},
}

type catalogTarget struct {
	Platform string `json:"platform"`
	Version  string `json:"version"`
	Known    bool   `json:"known"` // false: the Panel assumed Paper with no release filter
	Kind     string `json:"kind"`
}

// target is the platform and release of a node: live from its VM agent for Fleet nodes; a
// self-installed agent is assumed to run Paper (as setup.py game requires).
func (s *server) catalogTarget(n nodeConfig) catalogTarget {
	if n.Fleet && s.fleet != nil {
		if sv, ok := s.fleet.NodeServer(n.ID); ok {
			return catalogTarget{Platform: sv.Platform, Version: sv.Version, Known: true}
		}
	}
	return catalogTarget{Platform: "paper"}
}

type catalogItem struct {
	ID          string `json:"id"`
	Slug        string `json:"slug"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Downloads   int    `json:"downloads"`
	Icon        string `json:"icon_url"`
}

type catalogCache struct {
	mu sync.Mutex
	m  map[string]struct {
		at    time.Time
		items []catalogItem
	}
}

var catalogResults catalogCache

func modrinthGet(ctx context.Context, path string, q url.Values, v any) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", modrinthAPI+path+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", catalogUA)
	resp, err := catalogHTTP.Do(req)
	if err != nil {
		return errors.New("plugin catalog (Modrinth) unreachable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("plugin catalog answered %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(v)
}

func quoteList(xs []string) string {
	b, _ := json.Marshal(xs)
	return string(b)
}

// search lists projects for a platform/release, most downloaded first (or by relevance to q).
func catalogSearch(ctx context.Context, t catalogTarget, query string) ([]catalogItem, error) {
	kind := catalogKinds[t.Platform]
	key := t.Platform + "|" + t.Version + "|" + query
	catalogResults.mu.Lock()
	if c, ok := catalogResults.m[key]; ok && time.Since(c.at) < 10*time.Minute {
		catalogResults.mu.Unlock()
		return c.items, nil
	}
	catalogResults.mu.Unlock()
	cats := []string{}
	for _, c := range kind.Categories {
		cats = append(cats, "categories:"+c)
	}
	facets := [][]string{{"project_type:" + kind.ProjectType}, cats}
	if t.Version != "" {
		facets = append(facets, []string{"versions:" + t.Version})
	}
	if kind.ServerSide {
		facets = append(facets, []string{"server_side:required", "server_side:optional"})
	}
	f, _ := json.Marshal(facets)
	q := url.Values{"facets": {string(f)}, "limit": {"60"}, "index": {"downloads"}}
	if query != "" {
		q.Set("query", query)
		q.Set("index", "relevance")
	}
	var res struct {
		Hits []struct {
			ProjectID   string `json:"project_id"`
			Slug        string `json:"slug"`
			Title       string `json:"title"`
			Description string `json:"description"`
			Downloads   int    `json:"downloads"`
			Icon        string `json:"icon_url"`
		} `json:"hits"`
	}
	if err := modrinthGet(ctx, "/search", q, &res); err != nil {
		return nil, err
	}
	items := []catalogItem{}
	for _, h := range res.Hits {
		items = append(items, catalogItem{ID: h.ProjectID, Slug: h.Slug, Title: h.Title, Description: h.Description, Downloads: h.Downloads, Icon: h.Icon})
	}
	catalogResults.mu.Lock()
	if catalogResults.m == nil {
		catalogResults.m = map[string]struct {
			at    time.Time
			items []catalogItem
		}{}
	}
	catalogResults.m[key] = struct {
		at    time.Time
		items []catalogItem
	}{time.Now(), items}
	catalogResults.mu.Unlock()
	return items, nil
}

type catalogFile struct {
	Project  string
	Name     string
	URL      string
	SHA512   string
	Size     int64
	Version  string
	Requires []string // required dependency project IDs
}

// resolve picks the newest version of a project that fits the platform and release.
func catalogResolve(ctx context.Context, t catalogTarget, project string) (catalogFile, error) {
	kind := catalogKinds[t.Platform]
	q := url.Values{"loaders": {quoteList(kind.Loaders)}}
	if t.Version != "" {
		q.Set("game_versions", quoteList([]string{t.Version}))
	}
	var versions []struct {
		VersionNumber string `json:"version_number"`
		Files         []struct {
			URL      string            `json:"url"`
			Filename string            `json:"filename"`
			Primary  bool              `json:"primary"`
			Size     int64             `json:"size"`
			Hashes   map[string]string `json:"hashes"`
		} `json:"files"`
		Dependencies []struct {
			ProjectID string `json:"project_id"`
			Type      string `json:"dependency_type"`
		} `json:"dependencies"`
	}
	if err := modrinthGet(ctx, "/project/"+url.PathEscape(project)+"/version", q, &versions); err != nil {
		return catalogFile{}, err
	}
	if len(versions) == 0 {
		return catalogFile{}, fmt.Errorf("%s has no version for %s %s", project, t.Platform, t.Version)
	}
	v := versions[0]
	for _, f := range v.Files {
		if !f.Primary && len(v.Files) > 1 {
			continue
		}
		out := catalogFile{Project: project, Name: f.Filename, URL: f.URL, SHA512: f.Hashes["sha512"], Size: f.Size, Version: v.VersionNumber}
		for _, d := range v.Dependencies {
			if d.Type == "required" && projectRef.MatchString(d.ProjectID) {
				out.Requires = append(out.Requires, d.ProjectID)
			}
		}
		return out, nil
	}
	return catalogFile{}, errors.New(project + " has no primary file")
}

// download fetches a resolved file from the Modrinth CDN and checks its size and sha512.
func catalogDownload(ctx context.Context, f catalogFile) ([]byte, error) {
	u, err := url.Parse(f.URL)
	if err != nil || u.Scheme != "https" || !modrinthCDN[u.Hostname()] {
		return nil, errors.New("refusing a download outside the Modrinth CDN")
	}
	if !jarName.MatchString(f.Name) || f.Size > 16<<20 || len(f.SHA512) != 128 {
		return nil, errors.New(f.Name + ": not an installable JAR (name, size or checksum)")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", f.URL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", catalogUA)
	resp, err := catalogHTTP.Do(req)
	if err != nil {
		return nil, errors.New("download failed: " + f.Name)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20+1))
	if err != nil || resp.StatusCode != 200 || len(b) > 16<<20 {
		return nil, errors.New("download failed: " + f.Name)
	}
	sum := sha512.Sum512(b)
	if hex.EncodeToString(sum[:]) != strings.ToLower(f.SHA512) {
		return nil, errors.New(f.Name + ": sha512 mismatch, not installed")
	}
	return b, nil
}

type catalogResult struct {
	Project string `json:"project"`
	File    string `json:"file"`
	Version string `json:"version,omitempty"`
	Status  string `json:"status"` // installed, present, failed
	Error   string `json:"error,omitempty"`
}

// catalog serves GET/POST /v1/nodes/<node>/catalog. Authorization and the node are checked.
func (s *server) catalog(w http.ResponseWriter, r *http.Request, n nodeConfig, event auditEvent) {
	t := s.catalogTarget(n)
	kind, ok := catalogKinds[t.Platform]
	if !ok {
		http.Error(w, t.Platform+" servers do not load plugins or mods", 400)
		return
	}
	t.Kind = kind.ProjectType
	if r.Method == http.MethodGet {
		items, err := catalogSearch(r.Context(), t, strings.TrimSpace(r.URL.Query().Get("q")))
		if err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		writeJSON(w, 200, map[string]any{"target": t, "items": items})
		return
	}
	var in struct {
		Project string `json:"project"`
	}
	if decodeJSON(w, r, &in) != nil || !projectRef.MatchString(in.Project) {
		http.Error(w, "project required", 400)
		return
	}
	event.Action += " " + in.Project
	if s.record(event) != nil {
		http.Error(w, "audit unavailable; nothing installed", 503)
		return
	}
	client, token, err := s.nodeAuth(n)
	if err != nil {
		http.Error(w, "agent unavailable: "+err.Error(), 502)
		return
	}
	results := []catalogResult{}
	seen := map[string]bool{}
	var install func(project string, depth int)
	install = func(project string, depth int) {
		if seen[project] || depth > 2 {
			return
		}
		seen[project] = true
		idx := len(results) // the requested project first, its dependencies after
		results = append(results, catalogResult{})
		res := catalogResult{Project: project, Status: "failed"}
		defer func() { results[idx] = res }()
		f, err := catalogResolve(r.Context(), t, project)
		if err != nil {
			res.Error = err.Error()
			return
		}
		res.File, res.Version = f.Name, f.Version
		b, err := catalogDownload(r.Context(), f)
		if err != nil {
			res.Error = err.Error()
			return
		}
		req, _ := http.NewRequestWithContext(r.Context(), "PUT", n.URL+"/v1/plugins/"+url.PathEscape(f.Name), bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/java-archive")
		req.Header.Set("X-Request-ID", event.RequestID)
		resp, err := client.Do(req)
		if err != nil {
			res.Error = "agent unavailable"
			return
		}
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		switch {
		case resp.StatusCode == 201 || resp.StatusCode == 200:
			res.Status = "installed"
		case resp.StatusCode == 412:
			res.Status, res.Error = "present", "a file with this name is already installed"
		default:
			res.Error = strings.TrimSpace(string(msg))
		}
		for _, dep := range f.Requires {
			install(dep, depth+1)
		}
	}
	install(in.Project, 0)
	status := 200
	if results[0].Status == "failed" {
		status = 502
	}
	event.Phase, event.Status = "result", status
	if s.record(event) != nil {
		http.Error(w, "audit result failed; inspect the plugin list", 503)
		return
	}
	writeJSON(w, status, map[string]any{"target": t, "results": results})
}
