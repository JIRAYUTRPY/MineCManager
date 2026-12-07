package agentapi

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPluginUploadAndList(t *testing.T) {
	a := testAgent(t)
	req := httptest.NewRequest(http.MethodPut, "/v1/plugins/Test.jar", bytes.NewReader(jarBytes(t, "1")))
	req.Header.Set("Content-Type", "application/java-archive")
	rec := httptest.NewRecorder()
	a.plugin(rec, req)
	if rec.Code != 201 {
		t.Fatalf("upload %d: %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	a.plugin(rec, req)
	if rec.Code != 412 {
		t.Fatalf("overwrite got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	a.plugins(rec, httptest.NewRequest(http.MethodGet, "/v1/plugins", nil))
	var items []pluginInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil || len(items) != 1 || items[0].Name != "Test.jar" || items[0].Plugin != "Example" {
		t.Fatalf("bad list: %s, %v", rec.Body.String(), err)
	}
	// The declared name is always sent (the Panel tells old agents apart by its absence).
	if !strings.Contains(rec.Body.String(), `"plugin":"Example"`) {
		t.Fatalf("plugin field missing: %s", rec.Body.String())
	}
}
func TestPluginRejectsTraversalAndSymlinks(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "plugins")
	if err := os.Mkdir(dir, 0750); err != nil {
		t.Fatal(err)
	}
	a := agent{root: root}
	for _, name := range []string{"../evil.jar", "bad.txt", ".hidden.jar"} {
		rec := httptest.NewRecorder()
		a.plugin(rec, httptest.NewRequest(http.MethodGet, "/v1/plugins/"+name, nil))
		if rec.Code != 400 {
			t.Errorf("%s got %d", name, rec.Code)
		}
	}
	if err := os.Symlink(filepath.Join(root, "elsewhere"), filepath.Join(dir, "Evil.jar")); err != nil {
		t.Fatal(err)
	}
	if _, err := inspectPlugin(dir, "Evil.jar"); err == nil {
		t.Fatal("accepted symlink")
	}
}

// A Fabric server keeps mods in mods/ and takes only fabric.mod.json JARs there.
func TestFabricModsDirectory(t *testing.T) {
	a := testAgent(t)
	a.pluginDir = "mods"
	if e := os.Mkdir(filepath.Join(a.root, "mods"), 0750); e != nil {
		t.Fatal(e)
	}
	put := func(b []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, "/v1/plugins/Mod.jar", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/java-archive")
		rec := httptest.NewRecorder()
		a.plugin(rec, req)
		return rec
	}
	if rec := put(jarBytes(t, "1")); rec.Code != 400 || !strings.Contains(rec.Body.String(), "fabric.mod.json") {
		t.Fatal("Bukkit plugin accepted as a Fabric mod", rec.Code, rec.Body)
	}
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	f, _ := z.Create("fabric.mod.json")
	f.Write([]byte(`{"schemaVersion":1,"id":"example","version":"1.0.0"}`))
	z.Close()
	if rec := put(b.Bytes()); rec.Code != 201 {
		t.Fatal(rec.Code, rec.Body)
	}
	if _, e := os.Stat(filepath.Join(a.root, "mods", "Mod.jar")); e != nil {
		t.Fatal("mod not in mods/", e)
	}
}
