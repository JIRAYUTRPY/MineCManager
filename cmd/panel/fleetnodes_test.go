package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JIRAYUTRPY/MineCManager/internal/fleet"
)

func TestFleetNodeValidationAndRegistration(t *testing.T) {
	keys := []keyConfig{{ID: "admin", SHA256: strings.Repeat("a", 64), Scopes: []string{"admin:keys"}}}
	good := nodeConfig{ID: "game-survival", URL: fleet.AgentURL("game-survival"), Fleet: true}
	if e := validate(config{Keys: keys, Nodes: []nodeConfig{good}}); e != nil {
		t.Fatal("fleet node rejected:", e)
	}
	for _, bad := range []nodeConfig{
		{ID: "game-survival", URL: "https://203.0.113.1:9081", Fleet: true},                         // tunnel name only
		{ID: "game-survival", URL: fleet.AgentURL("game-survival"), Fleet: true, TokenEnv: "MCM_X"}, // token lives in the vault
		{ID: "game-survival", URL: fleet.AgentURL("game-survival")},                                 // non-fleet needs a token env
	} {
		if validate(config{Keys: keys, Nodes: []nodeConfig{bad}}) == nil {
			t.Fatal("accepted", bad)
		}
	}
	audit, _ := os.CreateTemp(t.TempDir(), "audit")
	s := &server{cfg: config{Keys: keys}, configPath: filepath.Join(t.TempDir(), "panel.json"), audit: audit}
	if e := s.registerFleetNode("game-survival", fleet.AgentURL("game-survival")); e != nil || len(s.cfg.Nodes) != 1 || !s.cfg.Nodes[0].Fleet {
		t.Fatal(e, s.cfg.Nodes)
	}
	if e := s.registerFleetNode("game-survival", fleet.AgentURL("game-survival")); e != nil || len(s.cfg.Nodes) != 1 {
		t.Fatal("re-registration not idempotent", e)
	}
	if _, _, e := s.nodeAuth(s.cfg.Nodes[0]); e == nil {
		t.Fatal("fleet node authenticated without a Fleet service")
	}
}
