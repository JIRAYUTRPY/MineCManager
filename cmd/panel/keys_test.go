package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestEditAPIKeys(t *testing.T) {
	s, _ := managementPanel(t, http.NotFoundHandler())
	call := func(method, path, token, ifMatch, body string) (int, string) {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		if ifMatch != "" {
			r.Header.Set("If-Match", ifMatch)
		}
		w := httptest.NewRecorder()
		s.handle(w, r)
		return w.Code, w.Body.String()
	}
	created := func(body string) string {
		code, out := call("POST", "/v1/keys", adminToken, "", body)
		if code != 201 {
			t.Fatalf("create %s: %d %s", body, code, out)
		}
		var v struct{ Token string }
		json.Unmarshal([]byte(out), &v)
		return v.Token
	}
	version := func(id string) string {
		_, out := call("GET", "/v1/keys", adminToken, "", "")
		var keys []map[string]any
		json.Unmarshal([]byte(out), &keys)
		for _, k := range keys {
			if k["id"] == id {
				return `"` + k["version"].(string) + `"`
			}
		}
		t.Fatal("no key", id)
		return ""
	}
	// Create: no escalation. The admin key lacks admin:fleet and inventory:write.
	if code, out := call("POST", "/v1/keys", adminToken, "", `{"id":"evil","scopes":["admin:fleet"]}`); code != 403 || !strings.Contains(out, "admin:fleet") {
		t.Fatal("escalation on create", code, out)
	}
	web := created(`{"id":"web","label":"Website backend","scopes":["nodes:read","plugins:write"],"nodes":["one"]}`)

	// The website key reads nodes before the edit.
	if code, _ := call("GET", "/v1/nodes", web, "", ""); code != 200 {
		t.Fatal("web key before edit", code)
	}
	// If-Match is required and must be current.
	if code, _ := call("PATCH", "/v1/keys/web", adminToken, "", `{"scopes":["plugins:write"]}`); code != 428 {
		t.Fatal("missing If-Match", code)
	}
	if code, _ := call("PATCH", "/v1/keys/web", adminToken, `"stale"`, `{"scopes":["plugins:write"]}`); code != 412 {
		t.Fatal("stale If-Match", code)
	}
	// Escalation on edit: adding a scope the editor lacks is refused.
	if code, out := call("PATCH", "/v1/keys/web", adminToken, version("web"), `{"scopes":["plugins:write","inventory:write"]}`); code != 403 || !strings.Contains(out, "inventory:write") {
		t.Fatal("escalation on edit", code, out)
	}
	// Unknown or immutable fields are refused.
	if code, _ := call("PATCH", "/v1/keys/web", adminToken, version("web"), `{"sha256":"00"}`); code != 400 {
		t.Fatal("immutable field", code)
	}
	// Narrow it: removing nodes:read takes effect on the very next request.
	code, out := call("PATCH", "/v1/keys/web", adminToken, version("web"), `{"scopes":["plugins:write"],"nodes":null,"label":"Web (narrowed)"}`)
	if code != 200 || !strings.Contains(out, `"label":"Web (narrowed)"`) || strings.Contains(out, "sha256") || strings.Contains(out, "token") {
		t.Fatal("narrow", code, out)
	}
	if code, _ := call("GET", "/v1/nodes", web, "", ""); code != 403 {
		t.Fatal("removed scope still works", code)
	}
	// Widen it back (the editor holds nodes:read): the same secret works again.
	if code, _ := call("PATCH", "/v1/keys/web", adminToken, version("web"), `{"scopes":["plugins:write","nodes:read"]}`); code != 200 {
		t.Fatal("widen", code)
	}
	if code, _ := call("GET", "/v1/nodes", web, "", ""); code != 200 {
		t.Fatal("secret changed by an edit", code)
	}
	// The audit holds the diff as an intent before the result.
	audit, _ := os.ReadFile(s.audit.Name())
	if !strings.Contains(string(audit), `"phase":"intent","key_id":"admin","node_id":"","action":"PATCH /v1/keys/web scopes -nodes:read; nodes one→all; label changed"`) {
		t.Fatalf("audit:\n%s", audit)
	}
	// A key cannot edit itself.
	created(`{"id":"keys2","scopes":["admin:keys","nodes:read"]}`)
	if code, _ := call("PATCH", "/v1/keys/admin", adminToken, version("admin"), `{"label":"me"}`); code != 403 {
		t.Fatal("self edit", code)
	}
	// A revoked key cannot be edited.
	call("DELETE", "/v1/keys/web", adminToken, "", "")
	if code, _ := call("PATCH", "/v1/keys/web", adminToken, version("web"), `{"label":"x"}`); code != 409 {
		t.Fatal("revoked edit", code)
	}
}
