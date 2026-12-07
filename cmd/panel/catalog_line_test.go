package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func pluginJar(t *testing.T, descriptor string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	f, _ := z.Create("plugin.yml")
	f.Write([]byte(descriptor))
	z.Close()
	return b.Bytes()
}

// fakeModrinth serves the tag list, a search over two projects and their versions/files.
func fakeModrinth(t *testing.T, jars map[string][]byte) (searched *url.Values) {
	t.Helper()
	searched = &url.Values{}
	var srv *httptest.Server
	file := func(name string, game []string, deps ...string) map[string]any {
		sum := sha512.Sum512(jars[name])
		d := []map[string]string{}
		for _, p := range deps {
			d = append(d, map[string]string{"project_id": p, "dependency_type": "required"})
		}
		return map[string]any{"version_number": "2.8.0", "game_versions": game, "files": []map[string]any{{"url": srv.URL + "/" + name, "filename": name, "primary": true, "size": len(jars[name]), "hashes": map[string]string{"sha512": hex.EncodeToString(sum[:])}}}, "dependencies": d}
	}
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/tag/game_version":
			json.NewEncoder(w).Encode([]map[string]string{{"version": "26.3", "version_type": "release"}, {"version": "26.3-rc-3", "version_type": "snapshot"}, {"version": "26.2", "version_type": "release"}, {"version": "26.1.2", "version_type": "release"}, {"version": "26.1", "version_type": "release"}, {"version": "1.21.11", "version_type": "release"}})
		case "/search":
			*searched = q
			json.NewEncoder(w).Encode(map[string]any{"hits": []map[string]any{
				{"project_id": "EEEEEEEE", "slug": "excellenteconomy", "title": "ExcellentEconomy", "versions": []string{"1.21.11", "26.1", "26.1.2"}},
				{"project_id": "VVVVVVVV", "slug": "veinminer", "title": "VeinMiner", "versions": []string{"26.2", "26.3"}},
			}})
		case "/project/excellenteconomy/version":
			if q.Get("game_versions") == "" || strings.Contains(q.Get("game_versions"), "26.1.2") {
				json.NewEncoder(w).Encode([]any{file("ExcellentEconomy.jar", []string{"26.1", "26.1.2"})})
			} else {
				json.NewEncoder(w).Encode([]any{}) // nothing lists 26.3
			}
		case "/ExcellentEconomy.jar":
			w.Write(jars["ExcellentEconomy.jar"])
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	old := []any{modrinthAPI, modrinthCDN, catalogHTTP}
	modrinthAPI, catalogHTTP = srv.URL, srv.Client()
	u, _ := url.Parse(srv.URL)
	modrinthCDN = map[string]bool{u.Hostname(): true}
	gameVersionTags.list = nil
	catalogResults.m = nil
	t.Cleanup(func() {
		modrinthAPI, modrinthCDN, catalogHTTP = old[0].(string), old[1].(map[string]bool), old[2].(*http.Client)
		gameVersionTags.list = nil
		catalogResults.m = nil
	})
	return searched
}

func TestVersionLine(t *testing.T) {
	for v, want := range map[string]string{"26.3": "26", "26.1.2": "26", "1.21.11": "1.21", "1.21": "1.21", "27.1": "27"} {
		if got := versionLine(v); got != want {
			t.Errorf("%s: got %s want %s", v, got, want)
		}
	}
}

func TestCatalogLineSearchAndResolve(t *testing.T) {
	searched := fakeModrinth(t, map[string][]byte{"ExcellentEconomy.jar": pluginJar(t, "name: ExcellentEconomy\nmain: x.Y\n")})
	ctx := context.Background()
	exact := catalogTarget{Platform: "paper", Version: "26.3"}
	if _, err := catalogSearch(ctx, exact, "eco"); err != nil {
		t.Fatal(err)
	}
	if f := searched.Get("facets"); !strings.Contains(f, `["versions:26.3"]`) {
		t.Fatal("exact search facets", f)
	}
	line := catalogTarget{Platform: "paper", Version: "26.3", Line: true}
	items, err := catalogSearch(ctx, line, "eco")
	if err != nil {
		t.Fatal(err)
	}
	if f := searched.Get("facets"); !strings.Contains(f, `["versions:26.3","versions:26.2","versions:26.1.2","versions:26.1"]`) || strings.Contains(f, "rc-3") || strings.Contains(f, "1.21.11") {
		t.Fatal("line search facets", f)
	}
	if items[0].Exact || items[0].Listed != "26.1.2" || !items[1].Exact || items[1].Listed != "" {
		t.Fatalf("badges: %+v", items)
	}
	// Exact mode does not install a file that does not list 26.3; line mode takes the newest of the line.
	if _, err := catalogResolve(ctx, exact, "excellenteconomy"); err == nil {
		t.Fatal("exact resolve accepted 26.1.2")
	}
	f, err := catalogResolve(ctx, line, "excellenteconomy")
	if err != nil || f.Exact || f.Listed != "26.1.2" || f.Name != "ExcellentEconomy.jar" {
		t.Fatalf("%+v %v", f, err)
	}
}

func TestCatalogDryRunChecksDependencies(t *testing.T) {
	fakeModrinth(t, map[string][]byte{"ExcellentEconomy.jar": pluginJar(t, "name: ExcellentEconomy\nmain: x.Y\ndepend: [NightCore]\nsoftdepend: [PlaceholderAPI, LuckPerms]\n")})
	list := `[{"name":"LuckPerms-Bukkit-5.5.71.jar","size":1,"sha256":"x","plugin":"LuckPerms"}]`
	put := 0
	s, _ := managementPanel(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/v1/plugins" {
			w.Write([]byte(list))
			return
		}
		put++
		w.WriteHeader(201)
	}))
	s.cfg.Keys[0].Scopes = append(s.cfg.Keys[0].Scopes, "plugins:read")
	plan := func() (int, map[string]any) {
		r := httptest.NewRequest("POST", "/v1/nodes/one/catalog", strings.NewReader(`{"project":"excellenteconomy","dry_run":true}`))
		r.Header.Set("Authorization", "Bearer "+adminToken)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.handle(w, r)
		var out map[string]any
		json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	// The node's release is unknown (not a Fleet node), so any release is accepted here.
	code, out := plan()
	deps, _ := out["dependencies"].(map[string]any)
	results, _ := out["results"].([]any)
	if code != 200 || deps["check"] != "ok" || !slices.Equal(toStrings(deps["missing"]), []string{"NightCore"}) || !slices.Equal(toStrings(deps["optional"]), []string{"PlaceholderAPI"}) || put != 0 {
		t.Fatalf("%d %v (uploads %d)", code, out, put)
	}
	if r0 := results[0].(map[string]any); r0["status"] != "planned" || r0["plugin"] != "ExcellentEconomy" {
		t.Fatal(results)
	}
	// An agent that predates the "plugin" field: the check is skipped with a note, nothing fails.
	list = `[{"name":"LuckPerms-Bukkit-5.5.71.jar","size":1,"sha256":"x"}]`
	code, out = plan()
	deps, _ = out["dependencies"].(map[string]any)
	if code != 200 || deps["check"] != "skipped" || !strings.Contains(deps["note"].(string), "update the agent") {
		t.Fatalf("%d %v", code, out)
	}
	// With NightCore installed nothing is missing.
	list = `[{"name":"NightCore.jar","size":1,"sha256":"x","plugin":"nightcore"},{"name":"LP.jar","size":1,"sha256":"x","plugin":"LuckPerms"}]`
	if _, out = plan(); len(toStrings(out["dependencies"].(map[string]any)["missing"])) != 0 {
		t.Fatal(out)
	}
}

func toStrings(v any) []string {
	out := []string{}
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}
