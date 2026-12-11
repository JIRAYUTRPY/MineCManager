package main

import (
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
)

// The audit pages newest first; upto pins the pages while records keep arriving.
func TestAuditPagesNewestFirstAndStayPinned(t *testing.T) {
	s, _ := managementPanel(t, nil)
	for i := 0; i < 120; i++ {
		if s.record(auditEvent{Action: "a" + strings.Repeat("x", i%3), Status: i}) != nil {
			t.Fatal("record")
		}
	}
	type page struct {
		Items                    []auditEvent
		Total, Page, Pages, Upto int
		Newest                   int
	}
	get := func(path string) page {
		w := panelRequest(s, "GET", path, adminToken, "")
		var p page
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &p) != nil {
			t.Fatal(w.Code, w.Body)
		}
		return p
	}
	// The listing itself is audited (intent), so the log grows with every read.
	first := get("/v1/audit?page=1")
	if first.Pages < 3 || len(first.Items) != 50 || first.Items[0].Action != "GET /v1/audit" || first.Items[1].Status != 119 {
		t.Fatalf("%+v", first.Items[:2])
	}
	second := get("/v1/audit?page=2&upto=" + itoa(first.Upto))
	if second.Upto != first.Upto || second.Newest <= first.Upto || second.Items[0].Status != first.Items[49].Status-1 {
		t.Fatalf("page 2 shifted: %d after %d", second.Items[0].Status, first.Items[49].Status)
	}
	last := get("/v1/audit?page=3&upto=" + itoa(first.Upto))
	if len(last.Items) != first.Upto-100 || last.Items[len(last.Items)-1].Status != 0 {
		t.Fatalf("last page %d items", len(last.Items))
	}
	// No page: the old oldest-first answer.
	w := panelRequest(s, "GET", "/v1/audit?limit=2", adminToken, "")
	if !strings.Contains(w.Body.String(), `"next_offset":2`) || !strings.Contains(w.Body.String(), `"status":0`) {
		t.Fatal(w.Body)
	}
	if w := panelRequest(s, "GET", "/v1/audit?page=1&limit=500", adminToken, ""); w.Code != 400 {
		t.Fatal(w.Code)
	}
}
func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestKeysPageAndOldShape(t *testing.T) {
	s, _ := managementPanel(t, nil)
	if w := panelRequest(s, "GET", "/v1/keys", adminToken, ""); !strings.HasPrefix(w.Body.String(), "[") {
		t.Fatal(w.Body)
	}
	w := panelRequest(s, "GET", "/v1/keys?page=1&limit=1", adminToken, "")
	if !strings.Contains(w.Body.String(), `"total":1`) || !strings.Contains(w.Body.String(), `"items":[{`) {
		t.Fatal(w.Body)
	}
}

// JSON answers to GET are gzipped for clients that accept it; mutations never are.
func TestGzipOnlyForJSONGets(t *testing.T) {
	s, _ := managementPanel(t, nil)
	r := httptest.NewRequest("GET", "/v1/keys", nil)
	r.Header.Set("Authorization", "Bearer "+adminToken)
	r.Header.Set("Accept-Encoding", "gzip, br")
	w := httptest.NewRecorder()
	s.handle(w, r)
	if w.Header().Get("Content-Encoding") != "gzip" {
		t.Fatal("not compressed")
	}
	zr, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(zr); !strings.HasPrefix(string(b), `[{"allowed_ips"`) {
		t.Fatal(string(b))
	}
	r = httptest.NewRequest("POST", "/v1/keys", strings.NewReader(`{"id":"x","scopes":["nodes:read"]}`))
	r.Header.Set("Authorization", "Bearer "+adminToken)
	r.Header.Set("Accept-Encoding", "gzip")
	w = httptest.NewRecorder()
	s.handle(w, r)
	if w.Header().Get("Content-Encoding") != "" {
		t.Fatal("mutation compressed")
	}
}

// Assets: fingerprinted URLs are immutable, ETag revalidates, gzip when accepted.
func TestAssetsCacheAndCompress(t *testing.T) {
	s := &server{}
	a := webAssets["app.js"]
	get := func(url string, hdr ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", url, nil)
		for i := 0; i+1 < len(hdr); i += 2 {
			r.Header.Set(hdr[i], hdr[i+1])
		}
		w := httptest.NewRecorder()
		s.ui(w, r)
		return w
	}
	w := get(assetURL("app.js"), "Accept-Encoding", "gzip")
	if w.Code != 200 || !strings.Contains(w.Header().Get("Cache-Control"), "immutable") || w.Header().Get("Content-Encoding") != "gzip" || w.Body.Len() != len(a.gz) || len(a.gz) >= len(a.raw) {
		t.Fatal(w.Code, w.Header())
	}
	if w := get("/assets/app.js"); w.Header().Get("Cache-Control") != "no-cache" || w.Body.Len() != len(a.raw) {
		t.Fatal("unversioned URL must revalidate", w.Header())
	}
	if w := get("/assets/app.js", "If-None-Match", a.etag); w.Code != 304 || w.Body.Len() != 0 {
		t.Fatal(w.Code)
	}
	if w := get("/assets/evil.js"); w.Code != 404 {
		t.Fatal(w.Code)
	}
}
