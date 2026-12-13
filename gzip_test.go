package main

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestGzipped: text answers go compressed to a browser that accepts it, and whole as they were once read; an event
// stream, an image, an error, a range request and a client that refuses it get the bytes as they are.
func TestGzipped(t *testing.T) {
	page := strings.Repeat("<p>Deck plays music.</p>\n", 200)
	h := gzipped(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/page":
			rw.Header().Set("Content-Type", "text/html; charset=utf-8")
		case "/events":
			rw.Header().Set("Content-Type", "text/event-stream")
		case "/image":
			rw.Header().Set("Content-Type", "image/png")
		case "/gone":
			rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
			rw.WriteHeader(http.StatusNotFound)
		case "/bare": // no type: it's sniffed at the first write
		}
		io.WriteString(rw, page)
	}))
	get := func(path string, hdr map[string]string) *http.Response {
		r := httptest.NewRequest(http.MethodGet, "http://deck"+path, nil)
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Result()
	}
	read := func(resp *http.Response) string {
		var body io.Reader = resp.Body
		if resp.Header.Get("Content-Encoding") == "gzip" {
			zr, err := gzip.NewReader(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			body = zr
		}
		b, _ := io.ReadAll(body)
		return string(b)
	}
	yes := map[string]string{"Accept-Encoding": "gzip, deflate, br"}
	for _, tc := range []struct {
		name, path string
		hdr        map[string]string
		gzip       bool
	}{
		{"html", "/page", yes, true},
		{"sniffed text", "/bare", yes, true},
		{"event stream", "/events", yes, false},
		{"image", "/image", yes, false},
		{"error", "/gone", yes, false},
		{"range", "/page", map[string]string{"Accept-Encoding": "gzip", "Range": "bytes=0-9"}, false},
		{"refused", "/page", map[string]string{"Accept-Encoding": "gzip;q=0"}, false},
		{"not asked", "/page", nil, false},
	} {
		resp := get(tc.path, tc.hdr)
		if got := resp.Header.Get("Content-Encoding") == "gzip"; got != tc.gzip {
			t.Errorf("%s: gzip %v, want %v", tc.name, got, tc.gzip)
		}
		if body := read(resp); body != page {
			t.Errorf("%s: the body came back as %d bytes, want %d", tc.name, len(body), len(page))
		}
		if !strings.Contains(resp.Header.Get("Vary"), "Accept-Encoding") {
			t.Errorf("%s: no Vary: Accept-Encoding", tc.name)
		}
		if tc.gzip && (resp.Header.Get("Content-Length") != "") {
			t.Errorf("%s: a Content-Length of the plain body", tc.name)
		}
	}
}

// TestCompressible, as Courant's and Pulse's: text goes compressed, an SVG logo too (it is text); a picture and a
// stream as they are.
func TestCompressible(t *testing.T) {
	for typ, want := range map[string]bool{"text/html; charset=utf-8": true, "text/css": true, "text/javascript": true,
		"application/manifest+json": true, "image/svg+xml": true, "image/png": false, "text/event-stream": false} {
		if got := compressible(typ); got != want {
			t.Errorf("%s: %v, want %v", typ, got, want)
		}
	}
}
