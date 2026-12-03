package fleet

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestReleaseListsAreFilteredSortedAndCached(t *testing.T) {
	s, _ := fixture(t)
	bodies := map[string]string{
		"fill.papermc.io":        `{"versions":{"26.1":["26.1.2","26.1.1"],"1.21":["1.21.11","1.21.11-rc3","1.21.9-pre4","1.21"],"1.17":["1.17.1"]}}`,
		"api.purpurmc.org":       `{"versions":["1.16.5","1.18","1.21.10","26.3"]}`,
		"meta.fabricmc.net":      `[{"version":"26.4-pre-3","stable":false},{"version":"26.3","stable":true},{"version":"1.20.1","stable":true}]`,
		"piston-meta.mojang.com": `{"versions":[{"id":"26.4-pre-3","type":"snapshot"},{"id":"26.3","type":"release"},{"id":"1.2.5","type":"release"}]}`,
	}
	calls, down := 0, false
	s.Client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if down {
			return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(bodies[r.URL.Host]))}, nil
	})}
	get := func(platform string, want int) []string {
		t.Helper()
		w := call(s, "GET", "versions?platform="+platform, "")
		if w.Code != want {
			t.Fatal(platform, w.Code, w.Body)
		}
		var out struct{ Versions []string }
		json.Unmarshal(w.Body.Bytes(), &out)
		return out.Versions
	}
	for platform, want := range map[string]string{
		"paper":   "26.1.2 26.1.1 1.21.11 1.21", // pre-releases, rc and pre-Java-17 releases dropped
		"purpur":  "26.3 1.21.10 1.18",
		"fabric":  "26.3 1.20.1",
		"vanilla": "26.3",
	} {
		if got := strings.Join(get(platform, 200), " "); got != want {
			t.Fatalf("%s: %q", platform, got)
		}
	}
	down = true
	if get("paper", 200) == nil || calls != 4 {
		t.Fatal("cached list was refetched", calls)
	}
	s.versions = versionCache{}
	get("paper", 502)
	get("bukkit", 400)
}
