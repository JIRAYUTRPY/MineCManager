package main

import (
	"compress/gzip"
	"net/http"
	"strings"
)

// gzipJSON compresses JSON answers to GET requests when the client accepts gzip. Other answers
// (event streams, downloads, already encoded bodies) pass through untouched. Mutations are never
// compressed: their bodies may carry a one-time secret next to reflected input.
type gzipJSON struct {
	http.ResponseWriter
	zw      *gzip.Writer
	decided bool
}

func withGzipJSON(w http.ResponseWriter, r *http.Request) (http.ResponseWriter, func()) {
	if r.Method != "GET" || !acceptsGzip(r) {
		return w, func() {}
	}
	g := &gzipJSON{ResponseWriter: w}
	w.Header().Add("Vary", "Accept-Encoding")
	return g, func() {
		if g.zw != nil {
			g.zw.Close()
		}
	}
}
func (g *gzipJSON) WriteHeader(code int) {
	if !g.decided {
		g.decided = true
		h := g.Header()
		if strings.HasPrefix(h.Get("Content-Type"), "application/json") && h.Get("Content-Encoding") == "" && code != 204 && code != 304 {
			h.Set("Content-Encoding", "gzip")
			h.Del("Content-Length")
			g.zw = gzip.NewWriter(g.ResponseWriter)
		}
	}
	g.ResponseWriter.WriteHeader(code)
}
func (g *gzipJSON) Write(b []byte) (int, error) {
	if !g.decided {
		g.WriteHeader(200)
	}
	if g.zw != nil {
		return g.zw.Write(b)
	}
	return g.ResponseWriter.Write(b)
}
func (g *gzipJSON) Flush() {
	if g.zw != nil {
		g.zw.Flush()
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
func (g *gzipJSON) Unwrap() http.ResponseWriter { return g.ResponseWriter }
