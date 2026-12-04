package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTunnelListenerTrustsCloudflareVisitorIP(t *testing.T) {
	var seen string
	h := viaTunnel(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { seen = r.RemoteAddr }))
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "172.18.0.3:5555" // the cloudflared container
	r.Header.Set("Cf-Connecting-Ip", "203.0.113.9")
	h.ServeHTTP(httptest.NewRecorder(), r)
	if seen != "203.0.113.9:0" {
		t.Fatal(seen)
	}
	r.Header.Set("Cf-Connecting-Ip", "not-an-ip")
	r.RemoteAddr = "172.18.0.3:5555"
	h.ServeHTTP(httptest.NewRecorder(), r)
	if seen != "172.18.0.3:5555" {
		t.Fatal("invalid header trusted", seen)
	}
}
