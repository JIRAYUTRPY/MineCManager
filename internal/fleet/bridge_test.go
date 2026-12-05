package fleet

import "testing"

func TestBridgeReleases(t *testing.T) {
	for version, want := range map[string]bool{"1.21": true, "1.21.11": true, "26.1": true, "26.1.2": true, "26.3": true, "27.1": true, "1.20.6": false, "1.22": false, "26": false, "25.1": false, "26.3-rc-3": false} {
		if got := bridgeRelease.MatchString(version); got != want {
			t.Errorf("%s: got %v want %v", version, got, want)
		}
	}
}
