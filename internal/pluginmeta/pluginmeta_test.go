package pluginmeta

import (
	"archive/zip"
	"bytes"
	"slices"
	"testing"
)

// Jar builds a JAR (zip) holding the given files; tests elsewhere use it too.
func Jar(t testing.TB, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(body))
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestPluginYML(t *testing.T) {
	m, err := Read(Jar(t, map[string]string{"plugin.yml": "name: ExcellentEconomy\nmain: x.Y\ndepend: [NightCore]\nsoftdepend:\n  - PlaceholderAPI\n  - Vault\n"}))
	if err != nil || m.Name != "ExcellentEconomy" || !slices.Equal(m.Depend, []string{"NightCore"}) || !slices.Equal(m.SoftDepend, []string{"PlaceholderAPI", "Vault"}) {
		t.Fatalf("%+v %v", m, err)
	}
}

func TestPaperPluginYMLWins(t *testing.T) {
	m, err := Read(Jar(t, map[string]string{
		"plugin.yml":       "name: Old\ndepend: [Nothing]\n",
		"paper-plugin.yml": "name: Modern\ndependencies:\n  server:\n    NightCore: {load: BEFORE}\n    Vault: {required: false}\n    LuckPerms: {required: true}\n",
	}))
	slices.Sort(m.Depend)
	if err != nil || m.Name != "Modern" || !slices.Equal(m.Depend, []string{"LuckPerms", "NightCore"}) || !slices.Equal(m.SoftDepend, []string{"Vault"}) {
		t.Fatalf("%+v %v", m, err)
	}
}

func TestNotAPlugin(t *testing.T) {
	if _, err := Read([]byte("not a zip")); err == nil {
		t.Fatal("garbage accepted")
	}
	if _, err := Read(Jar(t, map[string]string{"fabric.mod.json": "{}"})); err == nil {
		t.Fatal("a Fabric mod has no plugin descriptor")
	}
	if _, err := Read(Jar(t, map[string]string{"plugin.yml": "name: [unclosed"})); err == nil {
		t.Fatal("invalid YAML accepted")
	}
}
