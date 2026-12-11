package main

import (
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/JIRAYUTRPY/MineCManager/internal/pluginmeta"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/JIRAYUTRPY/MineCManager/internal/paging"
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
	// Line widens the release filter to the server's version line (any 26.x for 26.3, any 1.21.x
	// for 1.21.11): plugins whose authors have not listed the exact release yet.
	Line bool `json:"line"`
}

// versionLine is the release line a version belongs to: "1.21" for 1.21.x, "26" for 26.x.
func versionLine(v string) string {
	parts := strings.Split(v, ".")
	if parts[0] == "1" && len(parts) >= 2 {
		return "1." + parts[1]
	}
	return parts[0]
}

var gameVersionTags struct {
	mu   sync.Mutex
	at   time.Time
	list []string // release versions, newest first (Modrinth's order)
}

// lineVersions lists the releases of v's line, newest first, always including v itself.
func lineVersions(ctx context.Context, v string) ([]string, error) {
	gameVersionTags.mu.Lock()
	defer gameVersionTags.mu.Unlock()
	if gameVersionTags.list == nil || time.Since(gameVersionTags.at) > time.Hour {
		var tags []struct {
			Version string `json:"version"`
			Type    string `json:"version_type"`
		}
		if err := modrinthGet(ctx, "/tag/game_version", url.Values{}, &tags); err != nil {
			return nil, err
		}
		list := []string{}
		for _, t := range tags {
			if t.Type == "release" {
				list = append(list, t.Version)
			}
		}
		gameVersionTags.list, gameVersionTags.at = list, time.Now()
	}
	line := versionLine(v)
	out := []string{}
	for _, x := range gameVersionTags.list {
		if versionLine(x) == line {
			out = append(out, x)
		}
	}
	if !slices.Contains(out, v) {
		out = append([]string{v}, out...)
	}
	return out, nil
}

// newestListed is the newest of the project's versions (from the line, newest first) that it lists.
func newestListed(line, listed []string) string {
	for _, v := range line {
		if slices.Contains(listed, v) {
			return v
		}
	}
	return ""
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
	// Exact: the author lists the server's release. Otherwise Listed is the newest release of the
	// same line the author does list (only in line mode).
	Exact  bool   `json:"exact"`
	Listed string `json:"listed,omitempty"`
}

type catalogCache struct {
	mu sync.Mutex
	m  map[string]struct {
		at    time.Time
		items []catalogItem
		total int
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
	items, _, err := catalogSearchPage(ctx, t, query, 0, 60)
	return items, err
}

// catalogSearchPage is one page of search hits (offset, limit) and the total Modrinth reports.
func catalogSearchPage(ctx context.Context, t catalogTarget, query string, offset, limit int) ([]catalogItem, int, error) {
	kind := catalogKinds[t.Platform]
	key := t.Platform + "|" + t.Version + "|" + fmt.Sprint(t.Line) + "|" + query + "|" + fmt.Sprint(offset, limit)
	catalogResults.mu.Lock()
	if c, ok := catalogResults.m[key]; ok && time.Since(c.at) < 10*time.Minute {
		catalogResults.mu.Unlock()
		return c.items, c.total, nil
	}
	catalogResults.mu.Unlock()
	cats := []string{}
	for _, c := range kind.Categories {
		cats = append(cats, "categories:"+c)
	}
	facets := [][]string{{"project_type:" + kind.ProjectType}, cats}
	line := []string{t.Version}
	if t.Version != "" && t.Line {
		var err error
		if line, err = lineVersions(ctx, t.Version); err != nil {
			return nil, 0, err
		}
	}
	if t.Version != "" {
		vs := []string{}
		for _, v := range line {
			vs = append(vs, "versions:"+v)
		}
		facets = append(facets, vs)
	}
	if kind.ServerSide {
		facets = append(facets, []string{"server_side:required", "server_side:optional"})
	}
	f, _ := json.Marshal(facets)
	q := url.Values{"facets": {string(f)}, "limit": {fmt.Sprint(limit)}, "offset": {fmt.Sprint(offset)}, "index": {"downloads"}}
	if query != "" {
		q.Set("query", query)
		q.Set("index", "relevance")
	}
	var res struct {
		Hits []struct {
			ProjectID   string   `json:"project_id"`
			Slug        string   `json:"slug"`
			Title       string   `json:"title"`
			Description string   `json:"description"`
			Downloads   int      `json:"downloads"`
			Icon        string   `json:"icon_url"`
			Versions    []string `json:"versions"`
		} `json:"hits"`
		Total int `json:"total_hits"`
	}
	if err := modrinthGet(ctx, "/search", q, &res); err != nil {
		return nil, 0, err
	}
	items := []catalogItem{}
	for _, h := range res.Hits {
		it := catalogItem{ID: h.ProjectID, Slug: h.Slug, Title: h.Title, Description: h.Description, Downloads: h.Downloads, Icon: h.Icon, Exact: t.Version == "" || slices.Contains(h.Versions, t.Version)}
		if !it.Exact {
			it.Listed = newestListed(line, h.Versions)
		}
		items = append(items, it)
	}
	res.Total = max(res.Total, offset+len(items)) // a search mock or old API may omit total_hits
	catalogResults.mu.Lock()
	if catalogResults.m == nil {
		catalogResults.m = map[string]struct {
			at    time.Time
			items []catalogItem
			total int
		}{}
	}
	catalogResults.m[key] = struct {
		at    time.Time
		items []catalogItem
		total int
	}{time.Now(), items, res.Total}
	catalogResults.mu.Unlock()
	return items, res.Total, nil
}

type catalogFile struct {
	Project  string
	Name     string
	URL      string
	SHA512   string
	Size     int64
	Version  string
	Requires []string // required dependency project IDs
	Exact    bool     // the file lists the server's release
	Listed   string   // otherwise: the newest release of the line it lists
}

// resolve picks the newest version of a project that fits the platform's loaders and the release;
// in line mode, when none lists the exact release, the newest that lists a release of the same line.
func catalogResolve(ctx context.Context, t catalogTarget, project string) (catalogFile, error) {
	f, err := catalogResolveIn(ctx, t, project, []string{t.Version})
	if err == nil || t.Version == "" || !t.Line {
		f.Exact = err == nil
		return f, err
	}
	line, lerr := lineVersions(ctx, t.Version)
	if lerr != nil {
		return catalogFile{}, lerr
	}
	return catalogResolveIn(ctx, t, project, line)
}

func catalogResolveIn(ctx context.Context, t catalogTarget, project string, releases []string) (catalogFile, error) {
	kind := catalogKinds[t.Platform]
	q := url.Values{"loaders": {quoteList(kind.Loaders)}}
	if t.Version != "" {
		q.Set("game_versions", quoteList(releases))
	}
	var versions []struct {
		VersionNumber string   `json:"version_number"`
		GameVersions  []string `json:"game_versions"`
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
		out := catalogFile{Project: project, Name: f.Filename, URL: f.URL, SHA512: f.Hashes["sha512"], Size: f.Size, Version: v.VersionNumber, Exact: t.Version == "" || slices.Contains(v.GameVersions, t.Version)}
		if !out.Exact {
			out.Listed = newestListed(releases, v.GameVersions)
		}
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
	Status  string `json:"status"` // installed, present, failed; planned (dry run)
	Error   string `json:"error,omitempty"`
	Exact   bool   `json:"exact"`            // the file lists the server's release
	Listed  string `json:"listed,omitempty"` // otherwise the newest release of the line it lists
	Plugin  string `json:"plugin,omitempty"` // the name the JAR declares (dry run)
}

// catalogDeps is the dependency check of a dry run: plugins the JARs declare (plugin.yml depend /
// paper-plugin.yml required) that are neither installed nor part of the plan.
type catalogDeps struct {
	Check    string   `json:"check"`            // ok, skipped
	Reason   string   `json:"reason,omitempty"` // when skipped: fabric, old_agent, unavailable
	Note     string   `json:"note,omitempty"`
	Missing  []string `json:"missing"`
	Optional []string `json:"optional"` // softdepend not installed: information only
}

// installedPlugins lists the plugin names the node's JARs declare. ok is false for an agent that
// predates the "plugin" field, which cannot tell.
func (s *server) installedPlugins(ctx context.Context, n nodeConfig) (names []string, ok bool, err error) {
	client, token, err := s.nodeAuth(n)
	if err != nil {
		return nil, false, err
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", n.URL+"/v1/plugins", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return nil, false, errors.New("agent unavailable")
	}
	defer resp.Body.Close()
	var items []map[string]any
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&items) != nil {
		return nil, false, errors.New("cannot read the node's plugin list")
	}
	for _, it := range items {
		name, has := it["plugin"].(string)
		if !has {
			return nil, false, nil
		}
		if name != "" {
			names = append(names, name)
		}
	}
	return names, true, nil
}

func containsFold(list []string, name string) bool {
	return slices.ContainsFunc(list, func(x string) bool { return strings.EqualFold(x, name) })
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
		t.Line = r.URL.Query().Get("line") == "1"
		query := strings.TrimSpace(r.URL.Query().Get("q"))
		p, paged, err := paging.Parse(r)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		if !paged {
			items, err := catalogSearch(r.Context(), t, query)
			if err != nil {
				http.Error(w, err.Error(), 502)
				return
			}
			writeJSON(w, 200, map[string]any{"target": t, "items": items})
			return
		}
		lo, _ := p.Bounds(1 << 30)
		items, total, err := catalogSearchPage(r.Context(), t, query, lo, p.Limit)
		if err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		writeJSON(w, 200, p.Body(items, total, map[string]any{"target": t}))
		return
	}
	var in struct {
		Project string `json:"project"`
		Line    bool   `json:"line"`
		DryRun  bool   `json:"dry_run"`
	}
	if decodeJSON(w, r, &in) != nil || !projectRef.MatchString(in.Project) {
		http.Error(w, "project required", 400)
		return
	}
	t.Line = in.Line
	event.Action += " " + in.Project
	if in.Line {
		event.Action += " line"
	}
	if in.DryRun {
		event.Action += " dry-run"
	}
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
	var metas []pluginmeta.Meta // dry run: what each planned JAR declares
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
		res.File, res.Version, res.Exact, res.Listed = f.Name, f.Version, f.Exact, f.Listed
		b, err := catalogDownload(r.Context(), f)
		if err != nil {
			res.Error = err.Error()
			return
		}
		if in.DryRun {
			res.Status = "planned"
			if m, err := pluginmeta.Read(b); err == nil {
				res.Plugin = m.Name
				metas = append(metas, m)
			}
			for _, dep := range f.Requires {
				install(dep, depth+1)
			}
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
	if in.DryRun {
		deps := catalogDeps{Check: "ok", Missing: []string{}, Optional: []string{}}
		switch installed, ok, err := s.installedPlugins(r.Context(), n); {
		case t.Platform == "fabric":
			deps.Check, deps.Reason, deps.Note = "skipped", "fabric", "Fabric mods are not checked for dependencies"
		case err != nil:
			deps.Check, deps.Reason, deps.Note = "skipped", "unavailable", "could not read the installed plugins: "+err.Error()
		case !ok:
			deps.Check, deps.Reason, deps.Note = "skipped", "old_agent", "this node's agent is too old to report plugin names; update the agent to check dependencies"
		default:
			planned := []string{}
			for _, m := range metas {
				planned = append(planned, m.Name)
			}
			for _, m := range metas {
				for _, d := range m.Depend {
					if !containsFold(installed, d) && !containsFold(planned, d) && !containsFold(deps.Missing, d) {
						deps.Missing = append(deps.Missing, d)
					}
				}
				for _, d := range m.SoftDepend {
					if !containsFold(installed, d) && !containsFold(planned, d) && !containsFold(deps.Optional, d) {
						deps.Optional = append(deps.Optional, d)
					}
				}
			}
		}
		// A dry run always answers 200: a project that cannot be installed is results[0].status failed.
		event.Phase, event.Status = "result", status
		if s.record(event) != nil {
			http.Error(w, "audit result failed", 503)
			return
		}
		writeJSON(w, 200, map[string]any{"target": t, "results": results, "dependencies": deps})
		return
	}
	event.Phase, event.Status = "result", status
	if s.record(event) != nil {
		http.Error(w, "audit result failed; inspect the plugin list", 503)
		return
	}
	writeJSON(w, status, map[string]any{"target": t, "results": results})
}
