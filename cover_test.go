package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// coverDevice is a device serving covers: /c<n>.jpg a JPEG, /none.jpg a 404, /page.jpg a web page; hits counts the
// requests per path, and while hold is set every request waits for it to close, to see the fetches at once.
type coverDevice struct {
	mu   sync.Mutex
	hits map[string]int
	hold chan struct{}
	now  atomic.Int32 // fetches under way
	most atomic.Int32 // the most at once
}

func (d *coverDevice) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	d.hits[r.URL.Path]++
	hold := d.hold
	d.mu.Unlock()
	n := d.now.Add(1)
	for m := d.most.Load(); n > m && !d.most.CompareAndSwap(m, n); m = d.most.Load() {
	}
	if hold != nil {
		<-hold
	}
	d.now.Add(-1)
	switch {
	case r.URL.Path == "/slow.jpg": // a speaker reading a library track's cover from its file
		time.Sleep(3500 * time.Millisecond)
		rw.Write([]byte("\xff\xd8\xff\xe0" + strings.Repeat("s", 1000)))
	case strings.HasPrefix(r.URL.Path, "/c"):
		rw.Write([]byte("\xff\xd8\xff\xe0" + strings.Repeat("j", 1000) + r.URL.Path))
	case r.URL.Path == "/page.jpg":
		rw.Write([]byte("<!doctype html><html><body>not a cover</body></html>"))
	case r.URL.Path == "/busy.jpg": // a device that can't just now
		rw.WriteHeader(http.StatusServiceUnavailable)
	default:
		http.NotFound(rw, r)
	}
}

func (d *coverDevice) count(path string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.hits[path]
}

func coverSetup(t *testing.T) (*coverDevice, *httptest.Server, *web, func(string) *httptest.ResponseRecorder) {
	t.Helper()
	d := &coverDevice{hits: map[string]int{}}
	srv := httptest.NewServer(d)
	t.Cleanup(srv.Close)
	restore := swapLAN(func(netip.Addr) bool { return true })
	t.Cleanup(restore)
	h := newHousehold()
	close(h.ready)
	h.servers = []*server{{Slug: "s", Name: "S", Host: srv.Listener.Addr().String()}}
	w := newWeb(h, testStore(t), pollDefault)
	w.covers.floor = 0 // whatever the test machine's drive has free
	app := w.routes()
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, artPath(srv.URL+path), nil))
		return rec
	}
	return d, srv, w, get
}

// TestArtSigned: /art fetches only the addresses Deck signed in its pages: not one without a signature, with a wrong
// one, or with another address's, even on a device Deck knows; and the device isn't asked.
func TestArtSigned(t *testing.T) {
	d, srv, w, get := coverSetup(t)
	if rec := get("/c1.jpg"); rec.Code != 200 {
		t.Fatalf("signed: %d", rec.Code)
	}
	app := w.routes()
	u, other := srv.URL+"/c2.jpg", srv.URL+"/c1.jpg"
	for name, path := range map[string]string{
		"unsigned":        "/art?u=" + url.QueryEscape(u),
		"wrong":           "/art?u=" + url.QueryEscape(u) + "&s=" + strings.Repeat("0", 32),
		"another address": "/art?u=" + url.QueryEscape(u) + "&s=" + artSign(other),
	} {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", name, rec.Code)
		}
	}
	if n := d.count("/c2.jpg"); n != 0 {
		t.Errorf("the device was asked %d times for an address Deck didn't sign", n)
	}
}

// TestCoverCache: a cover is fetched once, kept, and sent from the copy after; one the device hasn't got isn't asked
// for again; a web page passed off as a cover is a blank, not kept.
func TestCoverCache(t *testing.T) {
	d, srv, w, get := coverSetup(t)
	for range 3 {
		if rec := get("/c1.jpg"); rec.Code != 200 || rec.Header().Get("Content-Type") != "image/jpeg" ||
			rec.Header().Get("Cache-Control") != coverCache || !strings.HasSuffix(rec.Body.String(), "/c1.jpg") {
			t.Fatalf("cover: %d %q %q", rec.Code, rec.Header().Get("Content-Type"), rec.Header().Get("Cache-Control"))
		}
	}
	if n := d.count("/c1.jpg"); n != 1 {
		t.Errorf("the device was asked %d times, want once", n)
	}
	// A browser asking whether the copy changed gets a 304, without the cover.
	if modified := get("/c1.jpg").Header().Get("Last-Modified"); modified != "" {
		r := httptest.NewRequest(http.MethodGet, artPath(srv.URL+"/c1.jpg"), nil)
		r.Header.Set("If-Modified-Since", modified)
		rec := httptest.NewRecorder()
		w.routes().ServeHTTP(rec, r)
		if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
			t.Errorf("cover revalidation: %d, %d bytes", rec.Code, rec.Body.Len())
		}
	} else {
		t.Error("a kept cover has no Last-Modified")
	}
	if files, _ := filepath.Glob(filepath.Join(w.covers.dir, "*.jpg")); len(files) != 1 || len(w.covers.have) != 1 {
		t.Errorf("copies kept: %v", files)
	}
	get("/none.jpg")
	if rec := get("/none.jpg"); rec.Header().Get("Content-Type") != "image/gif" || d.count("/none.jpg") != 1 {
		t.Errorf("a missing cover: %q, asked %d times", rec.Header().Get("Content-Type"), d.count("/none.jpg"))
	}
	if rec := get("/page.jpg"); rec.Header().Get("Content-Type") != "image/gif" || len(w.covers.have) != 1 {
		t.Errorf("a page as a cover: %q, %d copies", rec.Header().Get("Content-Type"), len(w.covers.have))
	}
}

// TestCoverOldCopyGoesFirst: a copy past coverAge is dropped, file and all, before its cover is fetched again, so no
// trim or sweep meanwhile can remove the file the new copy is written to; fetched, it's kept anew.
func TestCoverOldCopyGoesFirst(t *testing.T) {
	d, srv, w, get := coverSetup(t)
	get("/c1.jpg")
	age := func() {
		for k, cp := range w.covers.have {
			cp.made = cp.made.Add(-coverAge)
			w.covers.have[k] = cp
		}
	}
	age()
	if rec := get("/c1.jpg"); rec.Code != 200 || d.count("/c1.jpg") != 2 || len(w.covers.have) != 1 {
		t.Fatalf("an old copy fetched anew: %d, asked %d times, %d copies", rec.Code, d.count("/c1.jpg"), len(w.covers.have))
	}
	age()
	srv.Close() // the device gone: the old copy is dropped all the same
	get("/c1.jpg")
	if files, _ := filepath.Glob(filepath.Join(w.covers.dir, "*.jpg")); len(files) != 0 || len(w.covers.have) != 0 ||
		w.covers.bytes != 0 {
		t.Errorf("the old copy stays: %v, %d copies, %d bytes", files, len(w.covers.have), w.covers.bytes)
	}
}

// TestCoverSoon: a cover its device didn't answer for isn't asked for again at once, by the next request for it or
// those waiting; it's a blank no browser keeps, and asked for again once coverSoon has passed.
func TestCoverSoon(t *testing.T) {
	d, _, w, get := coverSetup(t)
	for range 3 {
		if rec := get("/busy.jpg"); rec.Header().Get("Content-Type") != "image/gif" ||
			rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("a cover not answered for: %q %q", rec.Header().Get("Content-Type"), rec.Header().Get("Cache-Control"))
		}
	}
	if n := d.count("/busy.jpg"); n != 1 {
		t.Errorf("the device was asked %d times within coverSoon, want once", n)
	}
	w.covers.mu.Lock()
	for k, m := range w.covers.failed {
		w.covers.failed[k] = coverMiss{time.Now().Add(-time.Second), m.none} // coverSoon has passed
	}
	w.covers.mu.Unlock()
	if get("/busy.jpg"); d.count("/busy.jpg") != 2 {
		t.Errorf("the device was asked %d times after coverSoon, want twice", d.count("/busy.jpg"))
	}
}

// TestCoverEmpty: an empty copy in the folder, as a power cut leaves one, goes at the start: its cover is fetched
// again, not sent as nothing for a month.
func TestCoverEmpty(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, strings.Repeat("ab", 16)+".jpg")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cv, err := openCovers(dir, mustSize(coverLimit))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(empty); !errors.Is(err, os.ErrNotExist) || len(cv.have) != 0 {
		t.Errorf("an empty copy stays: %v, %d kept", err, len(cv.have))
	}
}

// TestCoverFetchesOnce: pages asking for the same cover together make one fetch; a page of covers, at most coverJobs
// at once.
func TestCoverFetchesOnce(t *testing.T) {
	d, _, _, get := coverSetup(t)
	hold := make(chan struct{})
	d.mu.Lock()
	d.hold = hold
	d.mu.Unlock()
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() { get("/c1.jpg") })
	}
	for i := range 20 {
		wg.Go(func() { get("/c" + strconv.Itoa(i+2) + ".jpg") })
	}
	time.Sleep(200 * time.Millisecond)
	close(hold)
	wg.Wait()
	if n := d.count("/c1.jpg"); n != 1 {
		t.Errorf("five pages at once made %d fetches, want one", n)
	}
	if m := d.most.Load(); m > coverPerDevice {
		t.Errorf("%d fetches at once from one device, want %d at most", m, coverPerDevice)
	}
}

// Waiting pages share the fetched image even when no copy can be kept.
func TestCoverFetchesOnceWithoutCopy(t *testing.T) {
	for _, why := range []string{"disabled", "too large", "no space", "write failed"} {
		t.Run(why, func(t *testing.T) {
			cv, err := openCovers(t.TempDir(), 1<<20)
			if err != nil {
				t.Fatal(err)
			}
			cv.floor = 0
			switch why {
			case "disabled":
				cv.limit = 0
			case "too large":
				cv.limit = 1
			case "no space":
				cv.floor = ^uint64(0)
			case "write failed":
				blocked := filepath.Join(cv.dir, "not-a-folder")
				if err := os.WriteFile(blocked, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				cv.dir = blocked
			}
			synctest.Test(t, func(t *testing.T) {
				hold := make(chan struct{})
				var hits atomic.Int32
				image := "\xff\xd8\xff\xe0" + strings.Repeat("j", 1000)
				c := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
					hits.Add(1)
					<-hold
					return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
						Body: io.NopCloser(strings.NewReader(image))}, nil
				})}
				var wg sync.WaitGroup
				for range 5 {
					wg.Go(func() {
						rec := httptest.NewRecorder()
						cv.serve(rec, httptest.NewRequest(http.MethodGet, "/art", nil), "http://192.168.8.10/c.jpg", c, nil)
						if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/jpeg" ||
							rec.Body.String() != image {
							t.Errorf("shared cover: %d %q, %d bytes", rec.Code, rec.Header().Get("Content-Type"), rec.Body.Len())
						}
					})
				}
				synctest.Wait()
				close(hold)
				wg.Wait()
				if n := hits.Load(); n != 1 {
					t.Errorf("five waiting pages made %d fetches, want one", n)
				}
				if len(cv.have) != 0 {
					t.Error("a copy was kept")
				}
			})
		})
	}
}

// TestCoverLimit: past the limit the oldest copies go; the folder is read again at start, anything else in it gone.
func TestCoverLimit(t *testing.T) {
	_, _, w, get := coverSetup(t)
	w.covers.mu.Lock()
	w.covers.limit = 2500 // two covers of ~1 kB
	w.covers.mu.Unlock()
	for i := range 4 {
		get("/c" + strconv.Itoa(i) + ".jpg")
		time.Sleep(10 * time.Millisecond) // their times apart
	}
	if n, b := len(w.covers.have), w.covers.bytes; n != 2 || b > 2500 {
		t.Errorf("%d copies, %d bytes, want 2 within 2500", n, b)
	}
	os.WriteFile(filepath.Join(w.covers.dir, ".tmp-123"), []byte("half"), 0o644)
	cv, err := openCovers(w.covers.dir, 1<<30)
	if err != nil || len(cv.have) != 2 {
		t.Fatalf("read again: %d copies, %v", len(cv.have), err)
	}
	if _, err := os.Stat(filepath.Join(w.covers.dir, ".tmp-123")); err == nil {
		t.Error("a half-written file stayed")
	}
}

// TestCoverTwoCopies: two copies of one cover at a start (a new one of another kind, the old one not removed): the
// newer stays, whichever the folder lists first, and only it counts toward the limit; the older goes.
func TestCoverTwoCopies(t *testing.T) {
	dir := t.TempDir()
	key := coverKey("http://speaker/cover")
	newer, older := filepath.Join(dir, key+".jpg"), filepath.Join(dir, key+".png") // listed first: the newer
	now := time.Now()
	for path, made := range map[string]time.Time{newer: now, older: now.Add(-time.Minute)} {
		if err := os.WriteFile(path, []byte(map[bool]string{true: "the newer cover", false: "old"}[path == newer]), 0o644); err != nil {
			t.Fatal(err)
		}
		os.Chtimes(path, made, made)
	}
	cv, err := openCovers(dir, 1_000)
	if err != nil {
		t.Fatal(err)
	}
	if f := cv.have[key]; f.ext != "jpg" || cv.bytes != int64(len("the newer cover")) {
		t.Errorf("the copy kept: %+v, %d bytes counted; want the jpg alone", f, cv.bytes)
	}
	if _, err := os.Stat(older); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the older copy stayed: %v", err)
	}
}

// TestCoverInfo: Settings' line is green while the copies take less than 90% of the limit, orange from there, and
// orange while the drive is short of room.
func TestCoverInfo(t *testing.T) {
	cv := &covers{dir: t.TempDir(), limit: 2e9, have: map[string]coverFile{}}
	for _, tc := range []struct {
		bytes       int64
		floor       uint64
		text, color string
	}{
		{1_799_999_999, 0, "0 covers · 1.7 GB of 2 GB used", "good"},
		{1_800_000_000, 0, "0 covers · 1.8 GB of 2 GB used · almost full: older covers are removed early, a larger -covers keeps more", "warn"},
		{1e9, 1e18, "0 covers · 1 GB of 2 GB used · drive almost full (less than 1000000000 GB free): new covers aren't saved", "warn"},
	} {
		cv.bytes, cv.floor = tc.bytes, tc.floor
		if text, color := cv.info(); text != tc.text || color != tc.color {
			t.Errorf("%d bytes: %q %q, want %q %q", tc.bytes, text, color, tc.text, tc.color)
		}
	}
}

func TestDecimal(t *testing.T) {
	for n, want := range map[int64]string{1e9: "1 GB", 1_001_770_003: "1 GB", 1_799_999_999: "1.7 GB", 1_500_000_000: "1.5 GB", 1_234_567: "1.2 MB", 52_400: "52 kB", 12: "12 bytes"} {
		if got := decimal(n); got != want {
			t.Errorf("decimal(%d) = %q, want %q", n, got, want)
		}
	}
}

// TestCoverLeaves: a page that leaves while its cover waits for a place among coverJobs stops waiting, fetches
// nothing, and leaves the cover free for the next page to fetch.
func TestCoverLeaves(t *testing.T) {
	d, srv, w, get := coverSetup(t)
	hold := make(chan struct{})
	d.mu.Lock()
	d.hold = hold
	d.mu.Unlock()
	var wg sync.WaitGroup
	for i := range coverJobs { // the device's places taken, by fetches it holds, and more waiting for them
		wg.Go(func() { get("/c" + strconv.Itoa(i+10) + ".jpg") })
	}
	time.Sleep(100 * time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	left := make(chan struct{})
	go func() {
		defer close(left)
		rec := httptest.NewRecorder()
		w.covers.serve(rec, httptest.NewRequest(http.MethodGet, "/art", nil).WithContext(ctx), srv.URL+"/c1.jpg", srv.Client(), nil)
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case <-left:
	case <-time.After(2 * time.Second):
		t.Fatal("a page that left still waits for its cover's turn")
	}
	w.covers.mu.Lock()
	_, busy := w.covers.busy[coverKey(srv.URL+"/c1.jpg")]
	w.covers.mu.Unlock()
	close(hold)
	wg.Wait()
	if busy || d.count("/c1.jpg") != 0 {
		t.Errorf("after it left: still busy %v, fetched %d times", busy, d.count("/c1.jpg"))
	}
	if rec := get("/c1.jpg"); rec.Code != 200 || d.count("/c1.jpg") != 1 {
		t.Errorf("the next page: %d, fetched %d times", rec.Code, d.count("/c1.jpg"))
	}
}

// TestCoverSlowDevice: a device that takes seconds to start its reply, as a speaker reading a library track's cover
// from its file, still gives its cover; and while one device's places are all taken, another's cover comes at once.
func TestCoverSlowDevice(t *testing.T) {
	d, _, w, get := coverSetup(t)
	if rec := get("/slow.jpg"); rec.Code != 200 || rec.Header().Get("Content-Type") != "image/jpeg" {
		t.Errorf("a cover 3.5 s in coming: %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	hold := make(chan struct{})
	d.mu.Lock()
	d.hold = hold
	d.mu.Unlock()
	var wg sync.WaitGroup
	for i := range coverJobs + 2 { // more than all places: without a limit per device, they would take them all
		wg.Go(func() { get("/c" + strconv.Itoa(i+20) + ".jpg") })
	}
	time.Sleep(100 * time.Millisecond)
	other := &coverDevice{hits: map[string]int{}}
	srv2 := httptest.NewServer(other)
	defer srv2.Close()
	w.h.mu.Lock()
	w.h.servers = append(w.h.servers, &server{Slug: "t", Name: "T", Host: srv2.Listener.Addr().String()})
	w.h.mu.Unlock()
	start := time.Now()
	rec := httptest.NewRecorder()
	w.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, artPath(srv2.URL+"/c1.jpg"), nil))
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/jpeg" || time.Since(start) > time.Second {
		t.Errorf("another device's cover while the first is busy: %d %s after %v", rec.Code,
			rec.Header().Get("Content-Type"), time.Since(start))
	}
	close(hold)
	wg.Wait()
}

// speakerFake is a speaker serving Music library covers (/getaa?u=x-file-cifs://nas/music/<a file>) and others,
// each after delay: those named in cut it breaks off midway, those in miss, and any named none…, it hasn't got. hits
// counts the requests per file; most is the most at once.
type speakerFake struct {
	mu    sync.Mutex
	delay time.Duration
	cut   []string
	miss  []string
	hits  map[string]int
	now   atomic.Int32
	most  atomic.Int32
}

func (f *speakerFake) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	n := f.now.Add(1)
	defer f.now.Add(-1)
	for m := f.most.Load(); n > m && !f.most.CompareAndSwap(m, n); m = f.most.Load() {
	}
	u := strings.TrimPrefix(r.URL.Query().Get("u"), "x-file-cifs://nas/music/")
	f.mu.Lock()
	f.hits[u]++
	f.mu.Unlock()
	time.Sleep(f.delay)
	switch {
	case slices.Contains(f.cut, u):
		conn, buf, _ := rw.(http.Hijacker).Hijack()
		buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: image/jpeg\r\nContent-Length: 5000\r\n\r\n\xff\xd8\xff\xe0jjj")
		buf.Flush()
		conn.Close()
	case strings.HasPrefix(u, "none") || slices.Contains(f.miss, u):
		http.NotFound(rw, r)
	default:
		rw.Write([]byte("\xff\xd8\xff\xe0" + strings.Repeat("j", 1000) + u))
	}
}

func (f *speakerFake) count(u string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	if u == "" {
		n := 0
		for _, v := range f.hits {
			n += v
		}
		return n
	}
	return f.hits[u]
}

// TestCoverSpread: a Music library file's cover comes from whichever of the household's speakers is quicker, two at a
// time at each, and is kept as one whichever served it. The speaker whose list gave the address has the last word:
// another's "none" is asked of it; its own "none" is kept at once; when it breaks off, another's "none" isn't kept. A
// broken-off cover comes from another speaker, which counts as slow until its average is older than coverFade. A
// service's cover stays at its own speaker.
func TestCoverSpread(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	slow := &speakerFake{delay: 400 * time.Millisecond, miss: []string{"cut-missing", "cut2"}, hits: map[string]int{}}
	fast := &speakerFake{delay: 20 * time.Millisecond, cut: []string{"cut", "cut-missing", "cut2"},
		miss: []string{"one-miss", "origin-miss"}, hits: map[string]int{}}
	ss, fs := httptest.NewServer(slow), httptest.NewServer(fast)
	defer ss.Close()
	defer fs.Close()
	sh, fh := ss.Listener.Addr().String(), fs.Listener.Addr().String()
	a, b := room{ID: "RINCON_A", Name: "Kitchen", Own: sh}, room{ID: "RINCON_B", Name: "Living Room", Own: fh}
	h := newHousehold()
	close(h.ready)
	h.topo, h.topoAt = topology{Groups: []room{a, b}, Rooms: []room{a, b}, GroupOf: map[string]string{a.ID: a.ID, b.ID: b.ID}}, time.Now()
	w := newWeb(h, testStore(t), pollDefault)
	w.covers.floor = 0
	app := w.routes()
	getURI := func(host, uri string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, artPath(coverCopy(host, uri)), nil))
		return rec
	}
	get := func(host, file string) *httptest.ResponseRecorder {
		return getURI(host, "x-file-cifs://nas/music/"+file)
	}
	both := func(file string) (int, int) { return slow.count(file), fast.count(file) }
	kept := func(rec *httptest.ResponseRecorder) string { return rec.Header().Get("Cache-Control") }

	var wg sync.WaitGroup
	recs := make([]*httptest.ResponseRecorder, 12)
	for i := range recs {
		wg.Go(func() { recs[i] = get(sh, "f"+strconv.Itoa(i)) })
	}
	wg.Wait()
	for i, rec := range recs {
		if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/jpeg" {
			t.Errorf("cover %d: %d %s", i, rec.Code, rec.Header().Get("Content-Type"))
		}
	}
	if s, f := slow.count(""), fast.count(""); f <= s || s+f != 12 || slow.most.Load() > coverPerDevice ||
		fast.most.Load() > coverPerDevice {
		t.Errorf("twelve covers: %d from the slow speaker, %d from the fast one, at most %d and %d at once", s, f,
			slow.most.Load(), fast.most.Load())
	}
	if rec := get(fh, "f3"); rec.Code != 200 || slow.count("")+fast.count("") != 12 {
		t.Errorf("a cover kept, asked of the other speaker: %d, fetched again", rec.Code)
	}
	// The quick one hasn't got it: its "none" is asked of the speaker the address came from, which has it.
	if rec := get(sh, "one-miss"); rec.Header().Get("Content-Type") != "image/jpeg" {
		t.Errorf("another's none, the own speaker has it: %s", rec.Header().Get("Content-Type"))
	}
	if get(sh, "one-miss"); fmt.Sprint(both("one-miss")) != "1 1" {
		t.Errorf("another's none: asked %v times (slow, fast), want once each, then kept", fmt.Sprint(both("one-miss")))
	}
	// A "none" from the speaker an address came from counts for that address alone, not another speaker's; once a
	// cover is found, every address has it.
	first, again := kept(get(fh, "origin-miss")), kept(get(fh, "origin-miss")) // asked twice: kept, so one request
	if first != "public, max-age=3600" || again != first || fmt.Sprint(both("origin-miss")) != "0 1" {
		t.Errorf("the own speaker's none, kept for its address: asked %v times", fmt.Sprint(both("origin-miss")))
	}
	if rec := get(sh, "origin-miss"); rec.Header().Get("Content-Type") != "image/jpeg" {
		t.Errorf("another speaker's address, which has it: %s, asked %v times", rec.Header().Get("Content-Type"),
			fmt.Sprint(both("origin-miss")))
	}
	if rec := get(fh, "origin-miss"); rec.Header().Get("Content-Type") != "image/jpeg" ||
		fmt.Sprint(both("origin-miss")) != "1 2" {
		t.Errorf("once found, the first address too: %s, asked %v times", rec.Header().Get("Content-Type"),
			fmt.Sprint(both("origin-miss")))
	}
	// The quick one breaks off: the own speaker sends it. The quick one counts as slow from then.
	if rec := get(sh, "cut"); rec.Header().Get("Content-Type") != "image/jpeg" || fmt.Sprint(both("cut")) != "1 1" {
		t.Errorf("broken off at the quick one: %s, asked %v times", rec.Header().Get("Content-Type"), fmt.Sprint(both("cut")))
	}
	// The own speaker, now the quicker, has none: final, kept, the other not asked.
	if rec := get(sh, "none"); kept(rec) != "public, max-age=3600" || fmt.Sprint(both("none")) != "1 0" {
		t.Errorf("the own speaker's none: %s, asked %v times", kept(rec), fmt.Sprint(both("none")))
	}
	// Another speaker's none, then the own speaker's: final, kept.
	if rec := getURI(fh, "x-file-cifs://nas/music/none2"); kept(rec) != "public, max-age=3600" ||
		fmt.Sprint(both("none2")) != "1 1" {
		t.Errorf("both none: %s, asked %v times", kept(rec), fmt.Sprint(both("none2")))
	}
	// Another's none, and the own speaker breaks off: not the last word, not kept.
	if rec := get(fh, "cut2"); kept(rec) != "no-store" || fmt.Sprint(both("cut2")) != "1 1" {
		t.Errorf("another's none, the own speaker broke off: %s, asked %v times", kept(rec), fmt.Sprint(both("cut2")))
	}
	get(sh, "f20") // the quick one broke covers off: it counts as slow, the other is asked
	w.covers.mu.Lock()
	w.covers.from[fh].at = time.Now().Add(-coverFade - time.Second)
	w.covers.mu.Unlock()
	get(sh, "f21") // its average faded: tried anew
	if slow.count("f20") != 1 || fast.count("f21") != 1 {
		t.Errorf("after the break-off, f20 from the other %d; after its average faded, f21 from it again %d",
			slow.count("f20"), fast.count("f21"))
	}
	// The quick one breaks off, the own speaker has none: its word is final.
	if rec := get(sh, "cut-missing"); kept(rec) != "public, max-age=3600" || fmt.Sprint(both("cut-missing")) != "1 1" {
		t.Errorf("broken off, then the own speaker's none: %s, asked %v times", kept(rec), fmt.Sprint(both("cut-missing")))
	}
	const service = "x-sonos-http:track.mp3?sid=9"
	getURI(sh, service)
	getURI(fh, service)
	if fmt.Sprint(both(service)) != "1 1" {
		t.Errorf("a service's cover, from each speaker by its own address: asked %v times", fmt.Sprint(both(service)))
	}
}

// TestCoverLeftFirst: a page gone before its cover's fetch starts starts none, places free or not.
func TestCoverLeftFirst(t *testing.T) {
	d, srv, w, _ := coverSetup(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := w.covers.fetch(ctx, srv.URL+"/c1.jpg", srv.Client(), nil); err != errLeft || d.count("/c1.jpg") != 0 {
		t.Errorf("a page gone: %v, fetched %d times", err, d.count("/c1.jpg"))
	}
}

// TestCoversKeepToTheLimitGiven: the folder is read with the limit -covers gave, not the default: copies past the
// default's 2 GB stay while the limit is higher, and go when it is lower.
func TestCoversKeepToTheLimitGiven(t *testing.T) {
	old := coverBytes
	defer func() { coverBytes = old }()
	for _, tc := range []struct {
		limit int64
		kept  int
	}{{3e9, 3}, {1e9, 1}} {
		coverBytes = tc.limit
		st := testStore(t)
		dir := filepath.Join(st.dir, "covers")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		for i, name := range []string{strings.Repeat("ab", 16), strings.Repeat("cd", 16), strings.Repeat("ef", 16)} {
			p := filepath.Join(dir, name+".jpg")
			if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(p, 8e8); err != nil { // a sparse file: 800 MB without the disk; the three past 2 GB
				t.Skip("no sparse files here:", err)
			}
			at := time.Now().Add(time.Duration(i-5) * time.Minute)
			os.Chtimes(p, at, at)
		}
		w := newWeb(newHousehold(), st, pollDefault)
		if n := len(w.covers.have); n != tc.kept {
			t.Errorf("limit %d: %d copies kept, want %d", tc.limit, n, tc.kept)
		}
	}
}
