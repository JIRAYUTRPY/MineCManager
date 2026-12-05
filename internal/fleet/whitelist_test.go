package fleet

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type mojang struct{}

func (mojang) RoundTrip(r *http.Request) (*http.Response, error) {
	known := map[string]string{"notch": `{"id":"069a79f444e94726a5befca90e38aaf5","name":"Notch"}`, "069a79f444e94726a5befca90e38aaf5": `{"id":"069a79f444e94726a5befca90e38aaf5","name":"Notch"}`}
	who := strings.ToLower(r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
	if body, ok := known[who]; ok {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}
	return &http.Response{StatusCode: 204, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
}

func TestWhitelistJobsVerifyAccountsAndAllowLimitedActors(t *testing.T) {
	s, runner := fixture(t)
	addHost(t, s)
	s.Client = &http.Client{Transport: mojang{}}
	// The actor has no admin:fleet, only whitelist rights on node game-survival.
	s.Guard = func(string) bool { return false }
	s.ActionGuard = func(actor, action, node string, _ map[string]any) bool {
		return actor == "bot" && (action == "whitelist" || action == "whitelist-list") && node == "game-survival"
	}
	run := func(actor, action string, input map[string]any) Job {
		t.Helper()
		j, code, err := s.Submit(actor, "game", action, input)
		if err != nil {
			t.Fatal(code, err)
		}
		s.tick(context.Background())
		done, finished := s.Await(context.Background(), j.ID)
		if !finished {
			t.Fatal("job did not finish")
		}
		return done
	}
	done := run("bot", "whitelist", map[string]any{"server": "survival", "op": "add", "players": []any{"notch", "069a79f4-44e9-4726-a5be-fca90e38aaf5"}})
	if done.Status != "succeeded" {
		t.Fatal(done.Error)
	}
	players, _ := runner.input["players"].([]Player)
	if len(players) != 2 || players[0] != (Player{UUID: "069a79f4-44e9-4726-a5be-fca90e38aaf5", Name: "Notch"}) || players[1] != players[0] {
		t.Fatalf("players sent to the VM: %#v", runner.input["players"])
	}
	calls := runner.calls
	if done = run("bot", "whitelist", map[string]any{"server": "survival", "op": "add", "players": []any{"NotAPlayer"}}); done.Status != "failed" || !strings.Contains(done.Error, "no Minecraft Java account") || runner.calls != calls {
		t.Fatalf("unknown account: %s %s (VM calls %d→%d)", done.Status, done.Error, calls, runner.calls)
	}
	for _, c := range []struct{ actor, action, server string }{{"bot", "whitelist", "creative"}, {"bot", "settings", "survival"}, {"other", "whitelist-list", "survival"}} {
		if done = run(c.actor, c.action, map[string]any{"server": c.server}); done.Status != "failed" || runner.calls != calls {
			t.Fatalf("%v ran: %s", c, done.Status)
		}
	}
}

func TestRankJobsSendTheVerifiedUUID(t *testing.T) {
	s, runner := fixture(t)
	addHost(t, s)
	s.Client = &http.Client{Transport: mojang{}}
	j, _, err := s.Submit("admin", "game", "rank", map[string]any{"server": "survival", "player": "Notch", "group": "vip", "op": "set"})
	if err != nil {
		t.Fatal(err)
	}
	s.tick(context.Background())
	if done, _ := s.Await(context.Background(), j.ID); done.Status != "succeeded" {
		t.Fatal(done.Error)
	}
	if runner.input["uuid"] != "069a79f4-44e9-4726-a5be-fca90e38aaf5" || runner.input["name"] != "Notch" || runner.input["player"] != nil {
		t.Fatalf("VM input: %v", runner.input)
	}
}
