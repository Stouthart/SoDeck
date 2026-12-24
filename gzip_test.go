package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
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

// readFromRecorder is a connection that says when its ReadFrom is used, as net/http's is for a file it can send whole.
type readFromRecorder struct {
	*httptest.ResponseRecorder
	used bool
}

func (r *readFromRecorder) ReadFrom(src io.Reader) (int64, error) {
	r.used = true
	return io.Copy(r.ResponseRecorder, src)
}

// TestGzipReadFrom checks that what isn't compressed, such as a cover's copy, reaches the connection's own ReadFrom,
// which copies with net/http's pooled buffer (or sendfile) rather than a new one; and that text is still compressed.
func TestGzipReadFrom(t *testing.T) {
	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{7}, 40_000)...)
	css := strings.Repeat("body { color: red; }\n", 2000)
	for _, c := range []struct {
		name, body string
		gzipped    bool
	}{{"image.png", string(png), false}, {"style.css", css, true}} {
		h := gzipped(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			http.ServeContent(rw, r, c.name, time.Time{}, strings.NewReader(c.body))
		}))
		r := httptest.NewRequest(http.MethodGet, "/"+c.name, nil)
		r.Header.Set("Accept-Encoding", "gzip")
		rec := &readFromRecorder{ResponseRecorder: httptest.NewRecorder()}
		h.ServeHTTP(rec, r)
		got := rec.Body.Bytes()
		encoding := ""
		if c.gzipped {
			encoding = "gzip"
			zr, err := gzip.NewReader(rec.Body)
			if err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			if got, err = io.ReadAll(zr); err != nil {
				t.Fatalf("%s: not a whole gzip stream: %v", c.name, err)
			}
		}
		if e := rec.Header().Get("Content-Encoding"); e != encoding {
			t.Errorf("%s: Content-Encoding %q, want %q", c.name, e, encoding)
		}
		if string(got) != c.body || rec.used == c.gzipped {
			t.Errorf("%s: %d bytes of %d, connection's ReadFrom used: %v; want all, %v", c.name, len(got), len(c.body),
				rec.used, !c.gzipped)
		}
	}
}

// discardWriter is a connection without a ReadFrom of its own, as HTTP/2's, that keeps nothing it's sent.
type discardWriter struct{ h http.Header }

func (d discardWriter) Header() http.Header         { return d.h }
func (d discardWriter) Write(b []byte) (int, error) { return len(b), nil }
func (d discardWriter) WriteHeader(int)             {}

// TestGzipCopyBuffer checks that what isn't compressed, sent over such a connection, is copied with a kept buffer
// (copyBufs), not a new one of 32 KB for each answer.
func TestGzipCopyBuffer(t *testing.T) {
	body := strings.Repeat("x", 180_000)
	h := gzipped(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "image/jpeg")
		io.Copy(rw, io.LimitReader(strings.NewReader(body), int64(len(body)))) // a file, as ServeContent sends it
	}))
	r := httptest.NewRequest(http.MethodGet, "/i.jpg", nil)
	r.Header.Set("Accept-Encoding", "gzip")
	res := testing.Benchmark(func(b *testing.B) {
		for b.Loop() {
			h.ServeHTTP(discardWriter{http.Header{}}, r)
		}
	})
	if n := res.AllocedBytesPerOp(); n > 24<<10 { // a new buffer is 32 KB; the race detector adds some of its own
		t.Errorf("%d bytes taken for each cover", n)
	}
}
