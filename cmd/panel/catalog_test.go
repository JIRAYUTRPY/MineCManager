package main

import (
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

func TestPluginCatalogSearchesAndInstallsWithDependencies(t *testing.T) {
	jar := []byte("fake jar bytes")
	sum := sha512.Sum512(jar)
	var mu sync.Mutex
	installed := []string{}
	s, _ := managementPanel(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/v1/plugins/")
		b, _ := io.ReadAll(r.Body)
		if r.Method != "PUT" || r.Header.Get("Content-Type") != "application/java-archive" || string(b) != string(jar) {
			http.Error(w, "bad upload", 400)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		for _, have := range installed {
			if have == name {
				http.Error(w, "existing plugin requires matching If-Match", 412)
				return
			}
		}
		installed = append(installed, name)
		w.WriteHeader(201)
	}))
	s.cfg.Keys[0].Scopes = append(s.cfg.Keys[0].Scopes, "plugins:read")
	var cdn *httptest.Server
	var searched url.Values
	modrinth := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		file := func(name string, deps ...string) map[string]any {
			d := []map[string]string{}
			for _, p := range deps {
				d = append(d, map[string]string{"project_id": p, "dependency_type": "required"})
			}
			return map[string]any{"version_number": "1.0", "files": []map[string]any{{"url": cdn.URL + "/" + name, "filename": name, "primary": true, "size": len(jar), "hashes": map[string]string{"sha512": hex.EncodeToString(sum[:])}}}, "dependencies": d}
		}
		switch r.URL.Path {
		case "/search":
			searched = r.URL.Query()
			json.NewEncoder(w).Encode(map[string]any{"hits": []map[string]any{{"project_id": "AAAAAAAA", "slug": "luckperms", "title": "LuckPerms", "downloads": 9}}})
		case "/project/luckperms/version":
			json.NewEncoder(w).Encode([]any{file("LuckPerms.jar", "vault")})
		case "/project/vault/version":
			json.NewEncoder(w).Encode([]any{file("Vault.jar")})
		case "/project/evil/version":
			v := file("Evil.jar")
			v["files"].([]map[string]any)[0]["hashes"] = map[string]string{"sha512": strings.Repeat("0", 128)}
			json.NewEncoder(w).Encode([]any{v})
		case "/LuckPerms.jar", "/Vault.jar", "/Evil.jar":
			w.Write(jar)
		default:
			http.NotFound(w, r)
		}
	}))
	defer modrinth.Close()
	cdn = modrinth
	old := []any{modrinthAPI, modrinthCDN, catalogHTTP}
	modrinthAPI, catalogHTTP = modrinth.URL, modrinth.Client()
	u, _ := url.Parse(modrinth.URL)
	modrinthCDN = map[string]bool{u.Hostname(): true}
	defer func() {
		modrinthAPI, modrinthCDN, catalogHTTP = old[0].(string), old[1].(map[string]bool), old[2].(*http.Client)
	}()
	do := func(method, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/v1/nodes/one/catalog?q=perm", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+adminToken)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.handle(w, r)
		return w
	}
	w := do("GET", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"slug":"luckperms"`) || !strings.Contains(w.Body.String(), `"platform":"paper"`) {
		t.Fatal(w.Code, w.Body)
	}
	if !strings.Contains(searched.Get("facets"), "project_type:plugin") || searched.Get("query") != "perm" {
		t.Fatal("search facets", searched)
	}
	// The requested plugin comes first; its required dependency is installed after it.
	w = do("POST", `{"project":"luckperms"}`)
	var res struct{ Results []catalogResult }
	json.Unmarshal(w.Body.Bytes(), &res)
	if w.Code != 200 || len(res.Results) != 2 || res.Results[0].File != "LuckPerms.jar" || res.Results[0].Status != "installed" || res.Results[1].File != "Vault.jar" {
		t.Fatal(w.Code, w.Body)
	}
	// Installing again reports it present instead of overwriting.
	w = do("POST", `{"project":"luckperms"}`)
	json.Unmarshal(w.Body.Bytes(), &res)
	if res.Results[0].Status != "present" {
		t.Fatal(w.Body)
	}
	// A file whose sha512 does not match is never sent to the agent.
	w = do("POST", `{"project":"evil"}`)
	if w.Code != 502 || !strings.Contains(w.Body.String(), "sha512 mismatch") || len(installed) != 2 {
		t.Fatal(w.Code, w.Body, installed)
	}
	// Downloads outside the Modrinth CDN are refused.
	modrinthCDN = map[string]bool{"cdn.modrinth.com": true}
	if w = do("POST", `{"project":"vault"}`); !strings.Contains(w.Body.String(), "outside the Modrinth CDN") {
		t.Fatal(w.Body)
	}
}
