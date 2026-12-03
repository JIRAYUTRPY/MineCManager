package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Minecraft release lists for the deploy form, fetched by the Panel from each platform's
// public API and cached. They only fill a picker: remote.py still resolves and verifies the
// chosen release on the VM, so a stale or wrong entry fails there, never silently.

// releasePattern matches remote.py's accepted release IDs (1.21.11, 26.3); it drops
// snapshots, pre-releases and release candidates.
var releasePattern = regexp.MustCompile(`^[0-9]+\.[0-9]+(?:\.[0-9]+)?$`)

// minRelease is the oldest release whose server runs on Java 17+, which remote.py requires.
var minRelease = []int{1, 18}

const versionsTTL = time.Hour

type versionCache struct {
	mu   sync.Mutex
	list map[string][]string
	at   map[string]time.Time
}

var versionSources = map[string]struct {
	url   string
	parse func([]byte) ([]string, error)
}{
	"vanilla": {"https://piston-meta.mojang.com/mc/game/version_manifest_v2.json", func(b []byte) ([]string, error) {
		var m struct {
			Versions []struct{ ID, Type string }
		}
		out := []string{}
		e := json.Unmarshal(b, &m)
		for _, v := range m.Versions {
			if v.Type == "release" {
				out = append(out, v.ID)
			}
		}
		return out, e
	}},
	"paper": {"https://fill.papermc.io/v3/projects/paper", func(b []byte) ([]string, error) {
		var m struct{ Versions map[string][]string }
		out := []string{}
		e := json.Unmarshal(b, &m)
		for _, group := range m.Versions {
			out = append(out, group...)
		}
		return out, e
	}},
	"purpur": {"https://api.purpurmc.org/v2/purpur", func(b []byte) ([]string, error) {
		var m struct{ Versions []string }
		e := json.Unmarshal(b, &m)
		return m.Versions, e
	}},
	"fabric": {"https://meta.fabricmc.net/v2/versions/game", func(b []byte) ([]string, error) {
		var m []struct {
			Version string
			Stable  bool
		}
		out := []string{}
		e := json.Unmarshal(b, &m)
		for _, v := range m {
			if v.Stable {
				out = append(out, v.Version)
			}
		}
		return out, e
	}},
}

func releaseParts(v string) []int {
	out := []int{}
	for _, p := range strings.Split(v, ".") {
		n, _ := strconv.Atoi(p)
		out = append(out, n)
	}
	return out
}

// supportedReleases keeps unique supported releases, newest first.
func supportedReleases(all []string) []string {
	out := []string{}
	for _, v := range all {
		if releasePattern.MatchString(v) && slices.Compare(releaseParts(v), minRelease) >= 0 && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b string) int { return slices.Compare(releaseParts(b), releaseParts(a)) })
	return out
}

func (s *Service) releases(ctx context.Context, platform string) ([]string, error) {
	src, ok := versionSources[platform]
	if !ok {
		return nil, errors.New("unsupported platform")
	}
	c := &s.versions
	c.mu.Lock()
	if list, at := c.list[platform], c.at[platform]; list != nil && time.Since(at) < versionsTTL {
		c.mu.Unlock()
		return list, nil
	}
	c.mu.Unlock()
	req, e := http.NewRequestWithContext(ctx, "GET", src.url, nil)
	if e != nil {
		return nil, e
	}
	req.Header.Set("User-Agent", "MineCManager-Panel")
	client := s.Client
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	resp, e := client.Do(req)
	if e != nil {
		return nil, errors.New(platform + " version list unavailable")
	}
	defer resp.Body.Close()
	b, e := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if e != nil || resp.StatusCode != 200 {
		return nil, errors.New(platform + " version list unavailable")
	}
	all, e := src.parse(b)
	list := supportedReleases(all)
	if e != nil || len(list) == 0 {
		return nil, errors.New(platform + " version list unreadable")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.list == nil {
		c.list, c.at = map[string][]string{}, map[string]time.Time{}
	}
	c.list[platform], c.at[platform] = list, time.Now()
	return list, nil
}
