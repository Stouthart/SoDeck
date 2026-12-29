package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestFormsOverPlainHTTP: a form sent from a page over plain HTTP to a LAN address comes without Sec-Fetch-Site,
// with its Origin (which the same-origin referrer policy lets the browser send), and is taken; one from elsewhere
// isn't.
func TestFormsOverPlainHTTP(t *testing.T) {
	h := newHousehold()
	close(h.ready)
	app := newWeb(h, testStore(t), pollDefault).routes()
	post := func(origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "http://192.168.8.147:8788/room",
			strings.NewReader(url.Values{"id": {"RINCON_K"}, "back": {"/now"}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", origin)
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, r)
		return rec
	}
	rec := post("http://192.168.8.147:8788")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/now" ||
		!strings.HasPrefix(rec.Header().Get("Set-Cookie"), "room=RINCON_K") {
		t.Errorf("own form: %d %q %q", rec.Code, rec.Header().Get("Location"), rec.Header().Get("Set-Cookie"))
	}
	if rec := post("http://elsewhere.example"); rec.Code != http.StatusForbidden {
		t.Errorf("a form from elsewhere: %d, want 403", rec.Code)
	}
	// The policy that makes the browser send the Origin above; no-referrer makes it null.
	if p := rec.Header().Get("Referrer-Policy"); p != "same-origin" {
		t.Errorf("Referrer-Policy %q, want same-origin", p)
	}
}

// TestArt: a cover passes through; one the device doesn't have is a transparent pixel, kept an hour; one from a
// device Deck doesn't know is refused.
func TestArt(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	dev := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/cover.jpg" {
			rw.Header().Set("Content-Type", "image/jpeg")
			rw.Write([]byte("\xff\xd8\xff\xe0jpeg"))
			return
		}
		http.NotFound(rw, r)
	}))
	defer dev.Close()
	h := newHousehold()
	close(h.ready)
	h.servers = []*server{{Slug: "s", Name: "S", Host: dev.Listener.Addr().String()}}
	app := newWeb(h, testStore(t), pollDefault).routes()
	get := func(u string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, artPath(u), nil))
		return rec
	}
	if rec := get(dev.URL + "/cover.jpg"); rec.Code != 200 || rec.Header().Get("Content-Type") != "image/jpeg" {
		t.Errorf("cover: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if rec := get(dev.URL + "/none.jpg"); rec.Code != 200 || rec.Header().Get("Content-Type") != "image/gif" ||
		rec.Header().Get("Cache-Control") != "public, max-age=3600" {
		t.Errorf("no cover: %d %q %q", rec.Code, rec.Header().Get("Content-Type"), rec.Header().Get("Cache-Control"))
	}
	if rec := get("http://10.9.9.9:1400/x.jpg"); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown device: %d, want 404", rec.Code)
	}
}

// TestNowhere: an address that leads nowhere goes to the favorites, not to a browser's bare "404 page not found": an
// unknown page, a source Deck doesn't have (now), which says so once, a form's address asked for as a page. A cover or
// a static file that isn't there stays a 404.
func TestNowhere(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	h := newHousehold()
	close(h.ready)
	app := newWeb(h, testStore(t), pollDefault).routes()
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://192.168.8.147:8788"+path, nil))
		return rec
	}
	for _, path := range []string{"/nope", "/a/b/c", "/rooms/x", "/library/scan", "/music-library"} {
		rec := get(path)
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/" {
			t.Errorf("%s: %d to %q, want 302 to /", path, rec.Code, rec.Header().Get("Location"))
		}
		if strings.Contains(rec.Body.String(), "404 page not found") {
			t.Errorf("%s: the bare 404", path)
		}
	}
	if note, ok := cookie(get("/music-library"), "note"); !ok || !strings.Contains(note, "find") {
		t.Errorf("a source that's gone: note %q, want it said", note)
	}
	if _, ok := cookie(get("/a/b/c"), "note"); ok {
		t.Error("an unknown address leaves a note")
	}
	for _, path := range []string{"/static/nope.css", "/art?u=x&s=y"} {
		if rec := get(path); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", path, rec.Code)
		}
	}
}

func TestNowWithoutRoomsIgnoresOldChoice(t *testing.T) {
	h := newHousehold()
	h.scanned = time.Now()
	close(h.ready)
	app := newWeb(h, testStore(t), pollDefault).routes()
	r := httptest.NewRequest(http.MethodGet, "/now", nil)
	r.AddCookie(&http.Cookie{Name: "room", Value: "OLD"})
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, r)
	if b := rec.Body.String(); rec.Code != http.StatusOK ||
		!strings.Contains(b, `data-room=""`) || !strings.Contains(b, "No rooms found.") {
		t.Errorf("Now Playing without a room: status %d, advertises old room: %t", rec.Code, strings.Contains(b, `data-room="OLD"`))
	}
}

// testStore is a store in a folder of the test's own.
func testStore(t *testing.T) *store {
	t.Helper()
	st, err := openStore(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(aside.Wait) // the favorites' reads and covers aside are done before the folder goes
	return st
}

// TestSkipToContent: every page starts with Skip to content, to its one main, which can take the focus.
func TestSkipToContent(t *testing.T) {
	_, app, _ := newFakeHouse(t)
	for _, target := range []string{"/", "/now", "/queue", "/settings", "/rooms?room=RINCON_L"} {
		r := httptest.NewRequest(http.MethodGet, "http://192.168.8.147:8788"+target, nil)
		r.AddCookie(&http.Cookie{Name: "room", Value: "RINCON_L"})
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, r)
		page := rec.Body.String()
		if rec.Code != http.StatusOK || !strings.Contains(page, "<body>\n<a class=\"skip pill primary\" href=\"#main\">Skip to content</a>\n") ||
			strings.Count(page, "<main") != 1 || strings.Count(page, `<main class="`) != strings.Count(page, `" id="main" tabindex="-1"`) {
			t.Errorf("%s (%d): Skip to content isn't first, or not to the page's one main", target, rec.Code)
		}
		// Home (⌃⌥H) on every page, on a link of its own right after it, never seen; the icon and the name only name it.
		if !strings.Contains(page, "Skip to content</a>\n<a class=\"shortcut\" href=\"/\" accesskey=\"h\" tabindex=\"-1\">Home</a>\n") ||
			strings.Count(page, `accesskey="h"`) != 1 || strings.Contains(page, "⌥⇧H") || strings.Contains(page, "Alt+Shift+H") {
			t.Errorf("%s: home's key (⌃⌥H) isn't on a link of its own alone, or ⌥⇧H is still named", target)
		}
		// No keys for Rooms (⌥⇧R) or Room settings (⌃⌥R): each room has its own settings, and the pill opens the rooms.
		if strings.Contains(page, `accesskey="r"`) || strings.Contains(page, "⌥⇧R") || strings.Contains(page, "⌃⌥R") ||
			strings.Contains(page, "Alt+Shift+R") || strings.Contains(page, `class="tune`) {
			t.Errorf("%s: a key for Rooms or Room settings is still there", target)
		}
	}
}

// TestSmallForms: a posted form is read whole before its handler, 64 KB at most: one too large is refused (413), and
// one that isn't well-formed (400), nothing done for either; also a multipart one, whose file part would otherwise
// go to the disk, and one with more after its closing boundary: the whole body counts. The uploads keep their own
// limits.
func TestSmallForms(t *testing.T) {
	h := func() http.Handler {
		hh := newHousehold()
		close(hh.ready)
		return newWeb(hh, testStore(t), pollDefault).routes()
	}()
	file := "--b\r\nContent-Disposition: form-data; name=\"theme\"\r\n\r\ndark\r\n" +
		"--b\r\nContent-Disposition: form-data; name=\"x\"; filename=\"x\"\r\n\r\n" + strings.Repeat("x", maxForm) + "\r\n--b--\r\n"
	// A small form, and after its closing boundary more than the rest of the 64 KB, which the parser stops before.
	tail := "--b\r\nContent-Disposition: form-data; name=\"theme\"\r\n\r\ndark\r\n--b--\r\n" + strings.Repeat("x", maxForm)
	for _, c := range []struct {
		body, contentType string
		want              int
	}{
		{"theme=dark", "application/x-www-form-urlencoded", http.StatusSeeOther},
		{"theme=dark&x=%", "application/x-www-form-urlencoded", http.StatusBadRequest},
		{"theme=dark&x=" + strings.Repeat("x", maxForm), "application/x-www-form-urlencoded", http.StatusRequestEntityTooLarge},
		{file, "multipart/form-data; boundary=b", http.StatusRequestEntityTooLarge},
		{tail, "multipart/form-data; boundary=b", http.StatusRequestEntityTooLarge},
	} {
		r := httptest.NewRequest(http.MethodPost, "/settings/theme", strings.NewReader(c.body))
		r.Header.Set("Content-Type", c.contentType)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if got := rec.Header().Get("Set-Cookie"); rec.Code != c.want || (got != "") != (c.want == http.StatusSeeOther) {
			t.Errorf("%.24q…: %d, cookie %q; want %d, and a cookie only when taken", c.body, rec.Code, got, c.want)
		}
	}
}

// TestLogo uploads a logo, shows and hides it in this device's sidebar alone, refuses what isn't an image, keeps an
// SVG's script from running, and removes it, file and all.
func TestLogo(t *testing.T) {
	h := newHousehold()
	close(h.ready)
	st := testStore(t)
	app := newWeb(h, st, pollDefault).routes()
	jar := map[string]*http.Cookie{} // this device's cookies, as its browser keeps them
	send := func(method, target string, body io.Reader, ct string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://deck"+target, body)
		r.Header.Set("Origin", "http://deck")
		if ct != "" {
			r.Header.Set("Content-Type", ct)
		}
		for _, c := range jar {
			r.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, r)
		for _, c := range rec.Result().Cookies() {
			if c.MaxAge < 0 {
				delete(jar, c.Name)
			} else {
				jar[c.Name] = c
			}
		}
		return rec
	}
	upload := func(b []byte) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		mw.WriteField("back", "/settings")
		fw, _ := mw.CreateFormFile("logo", "logo")
		fw.Write(b)
		mw.Close()
		return send(http.MethodPost, "/settings/logo", &buf, mw.FormDataContentType())
	}
	form := func(target string, v url.Values) *httptest.ResponseRecorder {
		return send(http.MethodPost, target, strings.NewReader(v.Encode()), "application/x-www-form-urlencoded")
	}
	// Settings' last line: the version in a part that shows only without the sidebar, which has it at its foot.
	if page := send(http.MethodGet, "/settings", nil, "").Body.String(); !strings.Contains(page,
		`<p class="copyright"><span class="phone">SoDeck `+version+` · </span>Copyright © `) ||
		!strings.Contains(page, `<span class="meta">SoDeck `+version+`</span>`) {
		t.Error("Settings' last line doesn't keep the version to the layout without the sidebar, or the sidebar lost it")
	}
	sidebar := func() string {
		body := send(http.MethodGet, "/settings", nil, "").Body.String()
		i := strings.Index(body, `<div class="side-logo">`)
		if i < 0 {
			return ""
		}
		return body[i : i+80]
	}
	another := func() bool { // another device's sidebar, without its cookies
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://deck/settings", nil))
		return strings.Contains(rec.Body.String(), `<div class="side-logo">`)
	}

	png := wholePNG
	if rec := upload(png); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings#logo" {
		t.Fatalf("upload: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	pngName := "logo-" + logoHash(png) + ".png"
	if s, _ := st.logo(); s.File != pngName || s.Type != "image/png" || sidebar() == "" {
		t.Fatalf("after the upload: %+v, sidebar %q", s, sidebar())
	}
	lg, _ := st.logo()
	rec := send(http.MethodGet, "/logo?v="+lg.V, nil, "")
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/png" || !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Errorf("logo: %d %q %q", rec.Code, rec.Header().Get("Content-Type"), rec.Header().Get("Cache-Control"))
	}
	if rec.Body.String() != string(png) {
		t.Error("the logo's address doesn't have its bytes")
	}
	r := httptest.NewRequest(http.MethodGet, "http://deck/logo", nil)
	r.Header.Set("If-None-Match", rec.Header().Get("ETag"))
	same := httptest.NewRecorder()
	app.ServeHTTP(same, r)
	if same.Code != http.StatusNotModified {
		t.Errorf("asked whether it changed, with its ETag %q: %d, want 304", rec.Header().Get("ETag"), same.Code)
	}
	// Hide: this device's alone, by its cookie; another still shows it.
	form("/settings/logo/show", url.Values{"logo": {"hide"}, "back": {"/settings"}})
	if c := jar["logo"]; c == nil || c.Value != "hide" || sidebar() != "" || !another() {
		t.Errorf("hidden: cookie %v, in this sidebar %q, in another's %v", c, sidebar(), another())
	}

	// An SVG replaces it, shown again on the device that sent it; the PNG's file goes, and it's served in a sandbox.
	svg := []byte(`<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
	svgName := "logo-" + logoHash(svg) + ".svg"
	upload(svg)
	if s, _ := st.logo(); s.File != svgName || jar["logo"] != nil || sidebar() == "" {
		t.Errorf("after the SVG: %+v, cookie %v, sidebar %q", s, jar["logo"], sidebar())
	}
	if _, err := os.Stat(filepath.Join(st.dir, pngName)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the PNG stayed: %v", err)
	}
	if csp := send(http.MethodGet, "/logo", nil, "").Header().Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Errorf("an SVG's CSP %q has no sandbox, or lets a page frame it", csp)
	}

	// Compressed on the way, the SVG has a weak ETag: a download resumed with If-Range gets the whole logo again,
	// rather than the uncompressed bytes after compressed ones; asking whether it changed still gets a 304.
	logoWith := func(hdr ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "http://deck/logo", nil)
		for i := 0; i+1 < len(hdr); i += 2 {
			r.Header.Set(hdr[i], hdr[i+1])
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, r)
		return rec
	}
	zipped := logoWith("Accept-Encoding", "gzip")
	etag := zipped.Header().Get("ETag")
	if zipped.Header().Get("Content-Encoding") != "gzip" {
		t.Errorf("the SVG went %q, want gzip", zipped.Header().Get("Content-Encoding"))
	}
	if rec := logoWith("Accept-Encoding", "gzip", "Range", "bytes=10-", "If-Range", etag); rec.Code != http.StatusOK ||
		rec.Body.Len() != len(svg) {
		t.Errorf("resumed with If-Range %s: %d, %d bytes; want 200, the whole %d", etag, rec.Code, rec.Body.Len(), len(svg))
	}
	if rec := logoWith("Accept-Encoding", "gzip", "If-None-Match", etag); rec.Code != http.StatusNotModified {
		t.Errorf("asked whether it changed, with %s: %d, want 304", etag, rec.Code)
	}

	// Not an image, an SVG with a DTD, too big: refused, the logo as it was.
	for name, b := range map[string][]byte{
		"text": []byte("hello"),
		"DTD":  []byte(`<!DOCTYPE svg [<!ENTITY a "b">]><svg xmlns="http://www.w3.org/2000/svg"/>`),
		"HTML": []byte(`<html><svg/></html>`),
		"big":  append(append([]byte{}, png...), make([]byte, maxLogo)...),
	} {
		if rec := upload(b); rec.Code != http.StatusSeeOther {
			t.Errorf("%s: %d", name, rec.Code)
		}
		if s, _ := st.logo(); s.File != svgName {
			t.Errorf("%s: the logo became %q", name, s.File)
		}
	}

	form("/settings/logo/remove", url.Values{"back": {"/settings"}})
	if s, _ := st.logo(); s != (logoInfo{}) {
		t.Errorf("after Remove: %+v", s)
	}
	if _, err := os.Stat(filepath.Join(st.dir, svgName)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the SVG stayed: %v", err)
	}
	if _, b := st.logo(); b != nil {
		t.Error("after Remove, the logo's image is still in memory")
	}
	// Read again from the folder, as at a start: the same.
	if st2, err := openStore(st.dir, ""); err != nil {
		t.Fatal(err)
	} else if s, _ := st2.logo(); s != (logoInfo{}) {
		t.Errorf("reopened: %+v", s)
	}
}

// TestLogoTooBigKeepsItsWay: a logo far over the limit cuts the form off before its end, and what came with the form
// after it is lost: the way back to Settings is in the form's address, so the page it was sent from still shows the
// refusal, not the favorites.
func TestLogoTooBigKeepsItsWay(t *testing.T) {
	h := newHousehold()
	close(h.ready)
	app := newWeb(h, testStore(t), pollDefault).routes()
	send := func(method, target string, body io.Reader, ct string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://deck"+target, body)
		r.Header.Set("Origin", "http://deck")
		if ct != "" {
			r.Header.Set("Content-Type", ct)
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, r)
		return rec
	}
	page := send(http.MethodGet, "/settings", nil, "").Body.String()
	m := regexp.MustCompile(`action="(/settings/logo\?back=[^"]+)"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatal("Settings' upload form doesn't carry its way back in its address")
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("logo", "logo")
	fw.Write(make([]byte, maxLogo*2))
	mw.Close()
	rec := send(http.MethodPost, html.UnescapeString(m[1]), &buf, mw.FormDataContentType())
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/settings" {
		t.Errorf("a logo far too large: %d to %q, want Settings", rec.Code, loc)
	}
}

// TestLogoKept opens a logo saved before the hashed names, logo.svg, with the settings of before naming it and hiding
// it: the logo, its details read from the image, and the settings' logo left out; a new upload replaces it and
// removes the old file.
func TestLogoKept(t *testing.T) {
	dir := t.TempDir()
	svg := []byte("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<!-- Generated by an editor -->\n" +
		`<svg width="650" height="229" viewBox="0 0 650 229" xmlns="http://www.w3.org/2000/svg"><g id="Layer"><path d="M0 0h1v1z"/></g></svg>` + "\n")
	os.WriteFile(filepath.Join(dir, "logo.svg"), svg, 0o600)
	os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"logo": "logo.svg", "logoType": "image/png", "logoSize": 1, "logoV": "0", "hideLogo": true, "artKey": "k"}`), 0o600)
	st, err := openStore(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if s, b := st.logo(); s.File != "logo.svg" || s.Type != "image/svg+xml" || s.Size != len(svg) || s.V != logoHash(svg) ||
		string(b) != string(svg) || st.get().ArtKey != "k" {
		t.Fatalf("the old logo: %+v, settings %+v", s, st.get())
	}
	png := wholePNG
	if err := st.setLogo(png, "image/png"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "logo.svg")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the old logo.svg stayed: %v", err)
	}
}

// TestLogoFound: at a start the newest logo file is the logo, and an older one, left by an upload that couldn't
// remove it, goes; other files stay as they are, and a logo file that isn't an image is no logo.
func TestLogoFound(t *testing.T) {
	dir := t.TempDir()
	png := wholePNG
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)
	older, newer := "logo-"+logoHash(png)+".png", "logo-"+logoHash(svg)+".svg"
	os.WriteFile(filepath.Join(dir, older), png, 0o600)
	os.WriteFile(filepath.Join(dir, newer), svg, 0o600)
	os.WriteFile(filepath.Join(dir, "logo.txt"), []byte("mine"), 0o600)
	hour := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(dir, older), hour, hour)
	st, err := openStore(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := st.logo(); s.File != newer {
		t.Errorf("the logo: %+v; want %s, the newest", s, newer)
	}
	if _, err := os.Stat(filepath.Join(dir, older)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the older logo stayed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "logo.txt")); err != nil {
		t.Errorf("another file went: %v", err)
	}
	// Newer files that aren't whole images, an SVG that isn't one and a PNG cut short: the older logo, and they go.
	dir = t.TempDir()
	broken, cut := "logo-0123456789abcdef.svg", "logo-fedcba9876543210.png"
	os.WriteFile(filepath.Join(dir, older), png, 0o600)
	os.WriteFile(filepath.Join(dir, broken), []byte("<html><svg/></html>"), 0o600)
	os.WriteFile(filepath.Join(dir, cut), png[:33], 0o600)
	os.Chtimes(filepath.Join(dir, older), hour, hour)
	if st, err := openStore(dir, ""); err != nil {
		t.Fatal(err)
	} else if s, _ := st.logo(); s.File != older {
		t.Errorf("beside a broken newer file: %+v; want %s", s, older)
	}
	for _, name := range []string{broken, cut} {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s stayed: %v", name, err)
		}
	}
	// No image at all: no logo, and nothing goes.
	dir = t.TempDir()
	os.WriteFile(filepath.Join(dir, "logo.svg"), []byte("<html><svg/></html>"), 0o600)
	if st, err := openStore(dir, ""); err != nil {
		t.Fatal(err)
	} else if s, _ := st.logo(); s != (logoInfo{}) {
		t.Errorf("a logo.svg that isn't one: %+v; want no logo", s)
	}
	if _, err := os.Stat(filepath.Join(dir, "logo.svg")); err != nil {
		t.Errorf("with no logo found, a file went: %v", err)
	}
}

// TestLogoRemoveAll: Remove removes every logo file, an older one an upload left behind too, so none comes back at the
// next start.
func TestLogoRemoveAll(t *testing.T) {
	dir := t.TempDir()
	st, err := openStore(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	png := wholePNG
	if err := st.setLogo(png, "image/png"); err != nil {
		t.Fatal(err)
	}
	left := filepath.Join(dir, "logo.svg") // an older logo an upload couldn't remove
	os.WriteFile(left, []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), 0o600)
	hour := time.Now().Add(-time.Hour)
	os.Chtimes(left, hour, hour)
	if err := st.removeLogo(); err != nil {
		t.Fatal(err)
	}
	if files, _ := logoFiles(dir); len(files) > 0 {
		t.Errorf("after Remove: %v left", files)
	}
	if again, err := openStore(dir, ""); err != nil {
		t.Fatal(err)
	} else if s, _ := again.logo(); s != (logoInfo{}) {
		t.Errorf("after Remove, at a start: %+v; want no logo", s)
	}
}

// TestLogoFailsWhole: an upload that can't be written leaves the logo as it was, and a Remove that can't remove the
// file says so, the logo staying, as it would come back at the next start.
func TestLogoFailsWhole(t *testing.T) {
	dir := t.TempDir()
	st, err := openStore(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	png := wholePNG
	if err := st.setLogo(png, "image/png"); err != nil {
		t.Fatal(err)
	}
	was, _ := st.logo()
	os.Chmod(dir, 0o500) // the folder can't be written: nothing new in it, nothing out of it
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	if err := st.setLogo([]byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), "image/svg+xml"); err == nil {
		t.Error("an upload that can't be written went through")
	}
	if s, _ := st.logo(); s != was {
		t.Errorf("after a failed upload: %+v; want %+v", s, was)
	}
	if err := st.removeLogo(); err == nil {
		t.Error("a Remove that can't remove went through")
	}
	if s, _ := st.logo(); s != was {
		t.Errorf("after a failed Remove: %+v; want %+v", s, was)
	}
}

// wholePNG is a whole PNG, of one pixel, as a logo.
var wholePNG = func() []byte {
	var b bytes.Buffer
	png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, 1, 1)))
	return b.Bytes()
}()

// TestLogoWhole: a PNG, JPEG or WebP is a logo only when it's whole: not cut short, as at its signature alone, nor
// with a checksum that's off, nor with lengths that don't add up; never a panic. A JPEG may carry more after its end,
// as a phone's moving photo does, but its end must be one, not the same bytes inside a segment; and a scan's
// restarts are part of it, also after a fill byte. Stray bytes between segments, also a 0xFF 0x00, are passed over,
// as browsers and Go's decoder do; every JPEG taken here, Go's decoder takes too.
func TestLogoWhole(t *testing.T) {
	var j bytes.Buffer
	if err := jpeg.Encode(&j, image.NewGray(image.Rect(0, 0, 8, 8)), nil); err != nil {
		t.Fatal(err)
	}
	jpg := j.Bytes()
	comment := []byte("\xff\xfe\x00\x04\xff\xd9") // a comment whose text is the end marker's bytes
	restarts := restartJPEG(t)
	sof := bytes.Index(jpg, []byte{0xFF, 0xC0})
	webp := []byte("RIFF\x1a\x00\x00\x00WEBPVP8L\x0d\x00\x00\x00\x2f\x00\x00\x00\x10\x07\x10\x11\x11\x88\x88\xfe\x07\x00")
	flipped := bytes.Clone(wholePNG)
	flipped[len(flipped)-14] ^= 1 // in the IDAT's checksum, before IEND
	// A tEXt chunk after IHDR, its checksum off: a browser shows the image all the same.
	textOff := slices.Concat(wholePNG[:33], []byte("\x00\x00\x00\x01tEXta\x00\x00\x00\x00"), wholePNG[33:])
	for _, c := range []struct {
		name string
		in   []byte
		want string
	}{
		{"PNG", wholePNG, "image/png"},
		{"PNG signature alone", wholePNG[:8], ""},
		{"PNG up to its IHDR", wholePNG[:33], ""},
		{"PNG without IEND", wholePNG[:len(wholePNG)-12], ""},
		{"PNG with a checksum off", flipped, ""},
		{"PNG with an extra's checksum off", textOff, "image/png"},
		{"JPEG", jpg, "image/jpeg"},
		{"JPEG with more after its end", append(bytes.Clone(jpg), "a moving photo"...), "image/jpeg"},
		{"JPEG cut short", jpg[:len(jpg)-2], ""},
		{"JPEG with its end in a segment after the scan", slices.Concat(jpg[:len(jpg)-2], comment), ""},
		{"JPEG with a segment after the scan", slices.Concat(jpg[:len(jpg)-2], comment, jpg[len(jpg)-2:]), "image/jpeg"},
		{"JPEG with restarts, a fill byte before one", restarts, "image/jpeg"},
		{"JPEG with restarts cut short", restarts[:len(restarts)-2], ""},
		{"JPEG with stray bytes before a segment", slices.Concat(jpg[:sof], []byte{0, 0x12}, jpg[sof:]), "image/jpeg"},
		{"JPEG with a stray 0xFF 0x00 before a segment", slices.Concat(jpg[:sof], []byte{0xFF, 0}, jpg[sof:]), "image/jpeg"},
		{"WebP", webp, "image/webp"},
		{"WebP cut short", webp[:len(webp)-4], ""},
		{"WebP shorter than its own header", slices.Concat(webp[:4], []byte{0, 0, 0, 0}, webp[8:]), ""},
	} {
		if got := logoType(c.in); got != c.want {
			t.Errorf("%s: logoType = %q, want %q", c.name, got, c.want)
		}
		if _, err := jpeg.Decode(bytes.NewReader(c.in)); c.want == "image/jpeg" && err != nil {
			t.Errorf("%s: Go's decoder refuses it: %v", c.name, err) // then it's no JPEG to take
		}
	}
}

// restartJPEG is a JPEG of two 8×8 blocks with a restart after each, and a fill byte before its marker, as an encoder
// may write. A restart starts the data afresh, so each block's data is as it is alone; Go's decoder takes it.
func restartJPEG(t *testing.T) []byte {
	t.Helper()
	encode := func(m image.Image) (head, data []byte) {
		var b bytes.Buffer
		if err := jpeg.Encode(&b, m, nil); err != nil {
			t.Fatal(err)
		}
		j := b.Bytes()
		sos := bytes.Index(j, []byte{0xFF, 0xDA})
		end := sos + 2 + (int(j[sos+2])<<8 | int(j[sos+3]))
		return j[:end], j[end : len(j)-2]
	}
	head, _ := encode(image.NewGray(image.Rect(0, 0, 16, 8)))
	_, dark := encode(image.NewGray(image.Rect(0, 0, 8, 8)))
	white := image.NewGray(image.Rect(0, 0, 8, 8))
	for i := range white.Pix {
		white.Pix[i] = 0xFF
	}
	_, light := encode(white)
	sos := bytes.Index(head, []byte{0xFF, 0xDA})
	dri := []byte{0xFF, 0xDD, 0, 4, 0, 1} // a restart after every block
	b := slices.Concat(head[:sos], dri, head[sos:], dark, []byte{0xFF, 0xFF, 0xD0}, light, []byte{0xFF, 0xD9})
	if _, err := jpeg.Decode(bytes.NewReader(b)); err != nil {
		t.Fatalf("Go's decoder refuses the JPEG with restarts: %v", err)
	}
	return b
}

// TestLogoType takes a PNG, JPEG, WebP or a plain SVG document, and refuses anything else as an SVG.
func TestLogoType(t *testing.T) {
	const ns = `xmlns="http://www.w3.org/2000/svg"`
	for in, want := range map[string]string{
		`<?xml version="1.0"?><!-- c --><svg ` + ns + `><g/></svg>` + "\n": "image/svg+xml",
		`<svg ` + ns + `/>`:                  "image/svg+xml",
		`<svg/>`:                             "", // no namespace
		`<svg xmlns="http://example.com"/>`:  "",
		`<svg ` + ns + `/><svg ` + ns + `/>`: "", // two roots
		`<svg ` + ns + `/>and text`:          "",
		`<svg ` + ns + `><g></svg>`:          "", // not well-formed
		`<svg ` + ns + `>`:                   "", // unfinished
		`<!DOCTYPE svg><svg ` + ns + `/>`:    "",
		`<html><svg ` + ns + `/></html>`:     "",
	} {
		if got := logoType([]byte(in)); got != want {
			t.Errorf("logoType(%.40q) = %q, want %q", in, got, want)
		}
	}
}

// TestAlbumLevel: a level shows its track numbers when its tracks are one album's, every one numbered; not a podcast
// playlist's episodes (each its own album, all "1"), nor a mix, nor a level of containers alone.
func TestAlbumLevel(t *testing.T) {
	tr := func(album string, n int) entry { return entry{Album: album, Track: n} }
	for _, c := range []struct {
		name string
		es   []entry
		want bool
	}{
		{"album", []entry{tr("LP", 1), tr("LP", 2), tr("LP", 3)}, true},
		{"podcasts", []entry{tr("Show A", 1), tr("Show B", 1)}, false},
		{"one unnumbered", []entry{tr("LP", 1), tr("LP", 0)}, false},
		{"no album name", []entry{tr("", 1), tr("", 2)}, false},
		{"containers only", []entry{{Container: true}, {Container: true}}, false},
		{"containers beside an album", []entry{{Container: true}, tr("LP", 1)}, true},
	} {
		if got := albumLevel(c.es); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// TestHSTS: over HTTPS the browser is told to keep to it; over plain HTTP (the Mac's development copy) not.
func TestHSTS(t *testing.T) {
	h := headers(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for _, secure := range []bool{false, true} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		if secure {
			r.TLS = &tls.ConnectionState{}
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if got, want := rec.Header().Get("Strict-Transport-Security"), map[bool]string{true: "max-age=31536000"}[secure]; got != want {
			t.Errorf("TLS %v: %q, want %q", secure, got, want)
		}
		// Deck's own pages alone.
		for _, name := range []string{"Cross-Origin-Resource-Policy", "Cross-Origin-Opener-Policy"} {
			if got := rec.Header().Get(name); got != "same-origin" {
				t.Errorf("TLS %v: %s %q, want same-origin", secure, name, got)
			}
		}
	}
}

// TestOwnHost: over plain HTTP, Deck answers its IP address and names of the home network's own; a name from
// outside, as another site would point at Deck's address, gets 421. Over HTTPS the certificate already says.
func TestOwnHost(t *testing.T) {
	h := ownHost(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for host, want := range map[string]int{
		"192.168.8.2:8788": 200, "192.168.8.2": 200, "[fd00::2]:8788": 200, "[fe80::1%25en0]:8788": 200,
		"localhost:8788": 200, "deck:8788": 200, "Deck.local:8788": 200, "deck.lan": 200, "deck.home.arpa.": 200,
		"router.home:8788": 200, "deck.internal": 200,
		"rebind.evil.example:8788": 421, "deck.home.stouthart.com:8788": 421, "192.168.8.2.nip.io:8788": 421,
		"evil.lan.example:8788": 421, "": 421,
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Host = host
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != want {
			t.Errorf("%q: %d, want %d", host, rec.Code, want)
		}
		r.TLS = &tls.ConnectionState{}
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != 200 {
			t.Errorf("%q over HTTPS: %d, want 200", host, rec.Code)
		}
	}
}

// TestSettingsSetAside: a settings file that isn't one, as an empty one a power cut left, doesn't keep Deck from
// starting: it's set aside, the defaults serve, and the next settings are kept as ever.
func TestSettingsSetAside(t *testing.T) {
	for _, bad := range []string{"", `{"spotify": {"token": "abc`} {
		dir := t.TempDir()
		name := filepath.Join(dir, "settings.json")
		if err := os.WriteFile(name, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		log.SetOutput(&buf)
		st, err := openStore(dir, "")
		log.SetOutput(os.Stderr)
		if err != nil {
			t.Fatalf("%q: %v", bad, err)
		}
		b, err := os.ReadFile(name + ".bad")
		if err != nil || string(b) != bad || !strings.Contains(buf.String(), "set aside") {
			t.Errorf("%q: set aside as %q, %v; log %q", bad, b, err, buf.String())
		}
		if s := st.get(); s.Spotify != nil || s.ArtKey != "" {
			t.Errorf("%q: not the defaults: %+v", bad, s)
		}
		if err := st.update(func(s *settings) { s.ArtKey = "k" }); err != nil {
			t.Fatal(err)
		}
		if again, err := openStore(dir, ""); err != nil || again.get().ArtKey != "k" {
			t.Errorf("%q: the next settings: %v", bad, err)
		}
	}
}

// TestRemembered: what browsing has seen, and the stations, are kept up to a number, not without end.
func TestRemembered(t *testing.T) {
	h, s := newHousehold(), &server{Slug: "s"}
	for i := range maxTitles + 5 {
		h.remember(s, []entry{{ID: strconv.Itoa(i), Title: "T", Container: true}})
	}
	if _, ok := h.title(s, strconv.Itoa(maxTitles+4)); !ok || len(h.titles) > maxTitles {
		t.Errorf("%d titles remembered, the last among them: %v", len(h.titles), ok)
	}
	for i := range maxStations + 5 {
		keepStation("x-rincon-mp3radio://s.example/"+strconv.Itoa(i), station{Name: "S"})
	}
	_, ok := stationOf("x-rincon-mp3radio://s.example/" + strconv.Itoa(maxStations+4))
	if !ok || len(stations.of) > maxStations {
		t.Errorf("%d stations kept, the last among them: %v", len(stations.of), ok)
	}
}

// TestDropFile says in the log when a file that's no longer needed can't be removed, and nothing for one already gone.
func TestDropFile(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	dir := t.TempDir()
	dropFile(filepath.Join(dir, "gone.png"))
	if buf.Len() != 0 {
		t.Errorf("a file already gone: %q", buf.String())
	}
	os.MkdirAll(filepath.Join(dir, "full", "x"), 0o700) // a folder with something in it can't be removed
	dropFile(filepath.Join(dir, "full"))
	if !strings.Contains(buf.String(), "full") {
		t.Errorf("a file that stays: %q; want it in the log", buf.String())
	}
}

// TestSavedUnflushed: settings that have their name, but whose folder couldn't be flushed to the drive after, are
// saved all the same: said in the log, not a failure, so what Deck goes by is what the drive, and the next start,
// have.
func TestSavedUnflushed(t *testing.T) {
	st := testStore(t)
	real := syncDir
	syncDir = func(string) error { return errors.New("no flush for folders here") }
	defer func() { syncDir = real }()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	if err := st.update(func(s *settings) { s.ArtKey = "new" }); err != nil {
		t.Fatalf("settings saved, their folder not flushed: %v", err)
	}
	again, err := openStore(st.dir, "")
	now, next := st.get().ArtKey, again.get().ArtKey
	if err != nil || now != "new" || next != "new" || !strings.Contains(buf.String(), "is saved, but") {
		t.Errorf("settings now %q, at the next start %q, %v; log %q", now, next, err, buf.String())
	}
}

// plays says which of a list's rows, by their keys, markPlaying marks for the room's key now.
func plays(now string, keys ...string) []bool {
	items := make([]item, len(keys))
	for i, k := range keys {
		items[i].Key = k
	}
	markPlaying(items, now)
	out := make([]bool, len(keys))
	for i, it := range items {
		out[i] = it.Plays
	}
	return out
}

// TestTrackPlays checks how a list of tracks marks the one that plays in the room: by its address in short, the
// same for a space and its %20 and for a Spotify track whatever its link's numbers, or by its title, artist and album
// where a server gives a track another address each time (trackKeys, markPlaying); on its row or tile, with the keys
// the script follows the room by; and no container, favorite or other track.
func TestTrackPlays(t *testing.T) {
	for name, c := range map[string]struct {
		a, b [4]string
		same bool
	}{
		"a space and its %20":       {[4]string{"http://nas:9790/music/A B/01 One.flac"}, [4]string{"http://nas:9790/music/A%20B/01%20One.flac"}, true},
		"Spotify, other numbers":    {[4]string{"x-sonos-spotify:spotify%3atrack%3aAbC123?sid=9&flags=8224&sn=7"}, [4]string{"x-sonos-spotify:spotify%3Atrack%3AAbC123?sid=12&flags=8232&sn=1"}, true},
		"another address, one name": {[4]string{"http://mac:9365/Resources/AAA/Media.mp3", "Africa", "Toto", "Toto IV"}, [4]string{"http://mac:9365/Resources/BBB/Media.mp3", " africa", "Toto ", "Toto IV"}, true},
		"one address, other names":  {[4]string{"http://nas/1.flac", "One", "A", "X"}, [4]string{"http://nas/1.flac", "Uno", "A", "X"}, true},
		"two tracks":                {[4]string{"x-file-cifs://nas/music/1.flac", "One", "A", "X"}, [4]string{"x-file-cifs://nas/music/2.flac", "Two", "A", "X"}, false},
		"one title, two albums":     {[4]string{"http://nas/1.flac", "One", "A", "X"}, [4]string{"http://nas/9.flac", "One", "A", "Best of"}, false},
		"nothing":                   {[4]string{}, [4]string{}, false},
		"no title: its address":     {[4]string{"http://nas/1.flac", "", "A", "X"}, [4]string{"http://nas/2.flac", "", "A", "X"}, false},
	} {
		a, b := trackKeys(c.a[0], c.a[1], c.a[2], c.a[3]), trackKeys(c.b[0], c.b[1], c.b[2], c.b[3])
		if plays(b, a)[0] != c.same {
			t.Errorf("%s: keys %q and %q; the same track: want %t", name, a, b, c.same)
		}
	}
	if k := trackKeys("", "", "A", "X"); k != "" {
		t.Errorf("a track without an address or a title has the key %q", k)
	}

	const one, two = "x-file-cifs://nas/music/A B/1.flac", "x-file-cifs://nas/music/A B/2.flac"
	// Two tracks of one name: the one with the address alone; by the name, neither, as it could be either. A list
	// that has the playing address twice marks both, and with it no row of that name at another address.
	same1, same2 := trackKeys(one, "Same", "A", "B"), trackKeys(two, "Same", "A", "B")
	other := trackKeys("http://nas/other", "Same", "A", "B")
	if got := plays(same2, same1, same2); got[0] || !got[1] {
		t.Errorf("two tracks of one name, the second playing: marked %v", got)
	}
	if got := plays(other, same1, same2); got[0] || got[1] {
		t.Errorf("two tracks of one name, by the name alone: marked %v, want neither", got)
	}
	if got := plays(other, same1); !got[0] {
		t.Error("one track of that name, at another address: not marked")
	}
	if got := plays(same1, same1, other, same1); !got[0] || got[1] || !got[2] {
		t.Errorf("a list with the playing address twice: marked %v, want the first and the third", got)
	}
	if got := plays("", same1, ""); got[0] || got[1] {
		t.Errorf("nothing playing: marked %v", got)
	}
	track := func(id, title, addr string) entry {
		return entry{ID: id, Title: title, Artist: "Artist", Album: "Album", Class: "object.item.audioItem.musicTrack",
			Res: &res{URL: addr, ProtocolInfo: "x-file-cifs:*:audio/flac:*", Hz: 44100}}
	}
	high := track("hi", "Second", "x-file-cifs://nas/music/A B/2 hi-res.flac")
	high.Res.Hz = 2 * maxHz
	v := view{Page: "browse", Slug: "library", Here: "/library?id=A", Entries: []entry{
		{ID: "al", Title: "An album", Container: true, Class: "object.container.album.musicAlbum"},
		track("t1", "First", one), track("t2", "Second", two),
		{ID: "fv", Title: "Second", Artist: "Artist", Album: "Album", Fav: &favorite{URI: two}},
		high, // the second track's names, too high to play: no key on its row, so it doesn't stand in the names' way
	}}
	tpl := newWeb(newHousehold(), testStore(t), pollDefault).tpl
	for name, now := range map[string]string{ // as the queue keeps its address; or another address, by its names
		"by its address": trackKeys(strings.ReplaceAll(two, " ", "%20"), "Something else", "", ""),
		"by its names":   trackKeys("http://mac:9365/Resources/ZZZ/Media.flac", "Second", "Artist", "Album"),
	} {
		v.Now = nowPlaying{Index: 7, Key: now}
		for _, class := range []string{"row", "tile"} {
			var b strings.Builder
			for _, it := range v.items(class) {
				if err := tpl.ExecuteTemplate(&b, "entry", it); err != nil {
					t.Fatal(err)
				}
				b.WriteString("\n")
			}
			page := b.String()
			key := ` data-k="` + trackKeys(two, "Second", "Artist", "Album") + `"`
			if n := strings.Count(page, "data-k="); n != 2 || strings.Count(page, key) != 1 || strings.Count(page, `aria-current="true"`) != 1 {
				t.Errorf("%s, %s: %d entries carry keys, want the two tracks, the second's once:\n%s", name, class, n, page)
			}
			lines := strings.Split(page, "\n")
			if !strings.Contains(lines[2], class+" split on\""+key) || !strings.Contains(lines[2], `aria-current="true">`) ||
				strings.Contains(lines[0]+lines[1]+lines[3]+lines[4], " on\"") ||
				strings.Contains(lines[0]+lines[1]+lines[3]+lines[4], "aria-current") || !strings.Contains(lines[4], " off\"") {
				t.Errorf("%s, %s: not the second track alone marked as playing:\n%s", name, class, page)
			}
		}
	}
	v.Now.Key = ""
	for _, it := range v.items("row") {
		if it.Plays {
			t.Errorf("%s plays, with nothing playing", it.E.Title)
		}
	}
	if s := stateOf(nowPlaying{Index: 3, Key: "k1.k2"}); s.Key != "k1.k2" || s.Index != 3 {
		t.Errorf("the page's state has key %q, index %d; want both keys, 3", s.Key, s.Index)
	}
}

// TestFlashCookiesLastTheSession: a note and the rooms panel to open again are said once, so they last the browser's
// session; a device's choice is kept for ten years.
func TestFlashCookiesLastTheSession(t *testing.T) {
	for _, tc := range []struct {
		name string
		want int
	}{{"note", 0}, {"pop", 0}, {"room", 10 * 365 * 24 * 60 * 60}, {"theme", 10 * 365 * 24 * 60 * 60}} {
		rec := httptest.NewRecorder()
		setChoice(rec, httptest.NewRequest(http.MethodGet, "http://deck/", nil), tc.name, "x")
		cs := rec.Result().Cookies()
		if len(cs) != 1 || cs[0].MaxAge != tc.want {
			t.Errorf("%s: %+v, want max age %d", tc.name, cs, tc.want)
		}
		rec = httptest.NewRecorder()
		setChoice(rec, httptest.NewRequest(http.MethodGet, "http://deck/", nil), tc.name, "")
		if cs := rec.Result().Cookies(); len(cs) != 1 || cs[0].MaxAge >= 0 {
			t.Errorf("%s: not forgotten: %+v", tc.name, cs)
		}
	}
}

// counted counts what is read through it.
type counted struct {
	r io.Reader
	n int64
}

func (c *counted) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// TestLogoBusyReadsNothing: a logo sent while another is on its way is refused without its form being read at all:
// its way back is in the form's address. Without the script, back there with the note; with it, the note as text.
func TestLogoBusyReadsNothing(t *testing.T) {
	h := newHousehold()
	close(h.ready)
	w := newWeb(h, testStore(t), pollDefault)
	app := w.routes()
	w.uploading.Lock() // another logo is on its way
	defer w.uploading.Unlock()
	for _, script := range []bool{false, true} {
		body := &counted{r: strings.NewReader("--logo\r\nContent-Disposition: form-data; name=\"logo\"; filename=\"a.png\"\r\n\r\n" +
			"PNG\r\n--logo--\r\n")}
		r := httptest.NewRequest(http.MethodPost, "http://deck/settings/logo?back=/settings", body)
		r.Header.Set("Origin", "http://deck")
		r.Header.Set("Content-Type", "multipart/form-data; boundary=logo")
		if script {
			r.Header.Set("X-Deck", "1")
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, r)
		back := script && rec.Code == http.StatusBadGateway && strings.Contains(rec.Body.String(), "Another logo") ||
			!script && rec.Code == http.StatusSeeOther && rec.Header().Get("Location") == "/settings"
		if body.n != 0 || !back {
			t.Errorf("script %t: %d bytes read, %d to %q", script, body.n, rec.Code, rec.Header().Get("Location"))
		}
	}
}

// TestCrossSiteFetch: a page of another site can link to Deck, but not have the browser fetch from it as an image or
// a script would; a speaker or SoPlay sends no such header, and Deck's own pages say same-origin.
func TestCrossSiteFetch(t *testing.T) {
	h := newHousehold()
	close(h.ready)
	app := newWeb(h, testStore(t), pollDefault).routes()
	for _, c := range []struct {
		site, mode string
		refused    bool
	}{
		{"cross-site", "no-cors", true},
		{"cross-site", "cors", true},
		{"cross-site", "navigate", false},
		{"same-origin", "no-cors", false},
		{"", "", false},
	} {
		r := httptest.NewRequest(http.MethodGet, "http://192.168.8.2:8788/settings", nil)
		if c.site != "" {
			r.Header.Set("Sec-Fetch-Site", c.site)
			r.Header.Set("Sec-Fetch-Mode", c.mode)
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, r)
		if (rec.Code == http.StatusForbidden) != c.refused {
			t.Errorf("%s %s: %d", c.site, c.mode, rec.Code)
		}
	}
}

// TestHostCookies: over HTTPS a setting's cookie has the __Host- prefix, which only this host's own pages can set,
// and is read by that name only; over plain HTTP, the plain name.
func TestHostCookies(t *testing.T) {
	for _, tls := range []bool{false, true} {
		r := httptest.NewRequest(http.MethodGet, "http://deck/", nil)
		name := "theme"
		if tls {
			r = httptest.NewRequest(http.MethodGet, "https://deck/", nil)
			name = "__Host-theme"
		}
		rec := httptest.NewRecorder()
		setChoice(rec, r, "theme", "dark")
		c := rec.Result().Cookies()
		if len(c) != 1 || c[0].Name != name || c[0].Path != "/" || c[0].Domain != "" || c[0].Secure != tls {
			t.Errorf("TLS %t: set %v", tls, c)
		}
		r.AddCookie(&http.Cookie{Name: "theme", Value: "light"})
		if got := theme(r); tls && got != "" || !tls && got != "light" {
			t.Errorf("TLS %t: the plain cookie gave %q", tls, got)
		}
		if tls {
			r.AddCookie(&http.Cookie{Name: "__Host-theme", Value: "dark"})
			if got := theme(r); got != "dark" {
				t.Errorf("the __Host- cookie gave %q", got)
			}
		}
	}
}

// TestArtSignPooled: a pooled signer, used again, signs as a fresh one does.
func TestArtSignPooled(t *testing.T) {
	for range 3 {
		for _, u := range []string{"", "http://192.168.8.10:1400/getaa?s=1&u=x", "https://example.com/a.jpg"} {
			m := hmac.New(sha256.New, artKey)
			io.WriteString(m, u)
			if want := hex.EncodeToString(m.Sum(nil)[:16]); artSign(u) != want {
				t.Errorf("artSign(%q) = %q, want %q", u, artSign(u), want)
			}
		}
	}
}

// TestPagesAbove: a level's links carry the page each level above was on, and its way back opens the page it was
// opened from, two levels up too; first pages, as nearly every link's are, add nothing to an address.
func TestPagesAbove(t *testing.T) {
	for s, want := range map[string][]int{"": nil, "200": {200}, "200.0": {200, 0}, "a": nil, "-1": nil, "+5": nil,
		"01": nil, "1.": nil, strings.Repeat("1.", maxAbove) + "1": nil} {
		if got := pagesAbove(s); !slices.Equal(got, want) {
			t.Errorf("pagesAbove(%q): %v, want %v", s, got, want)
		}
	}
	long := make([]int, maxAbove+5)
	long[0], long[len(long)-1] = 100, 300
	for _, c := range []struct {
		pages []int
		want  string
	}{
		{nil, ""}, {[]int{0, 0}, ""}, {[]int{0, 100}, "&from=100"}, {[]int{200, 0}, "&from=200.0"},
		{long, "&from=300"}, // the nearest maxAbove alone: the 100 beyond them is taken as a first page
	} {
		if got := fromQuery(c.pages); got != c.want {
			t.Errorf("fromQuery(%v): %q, want %q", c.pages, got, c.want)
		}
	}
	for _, c := range []struct {
		up    string
		above []int
		want  string
	}{
		{"/library?id=A", nil, "/library?id=A"}, {"/library?id=A", []int{0}, "/library?id=A"},
		{"/library?id=A", []int{200}, "/library?id=A&start=200"}, {"/spotify", []int{200}, "/spotify?start=200"},
		{"/library?id=A", []int{300, 0}, "/library?id=A&from=300"},
		{"/server", []int{300, 100}, "/server?start=100&from=300"},
	} {
		if got := backTo(c.up, c.above); got != c.want {
			t.Errorf("backTo(%q, %v): %q, want %q", c.up, c.above, got, c.want)
		}
	}
	// Artists, page 3 → an artist → an album → Back → Back: Artists, page 3.
	artists := view{Slug: "library", Start: 200}
	artists.down = fromQuery([]int{artists.Start})
	toArtist := artists.Link(entry{ID: "A:ALBUMARTIST/Band", Container: true}, 205)
	u, _ := url.Parse(toArtist)
	artist := view{Slug: "library", down: fromQuery(append(pagesAbove(u.Query().Get("from")), 0))}
	toAlbum := artist.Link(entry{ID: "A:ALBUMARTIST/Band/LP", Container: true}, 0)
	if toArtist != "/library?id=A%3AALBUMARTIST%2FBand&from=200" || !strings.HasSuffix(toAlbum, "&from=200.0") {
		t.Fatalf("links %q, %q", toArtist, toAlbum)
	}
	u, _ = url.Parse(toAlbum)
	backToArtist := backTo(levelPath("library", "A:ALBUMARTIST/Band"), pagesAbove(u.Query().Get("from")))
	u, _ = url.Parse(backToArtist)
	if got := backTo(levelPath("library", "A:ALBUMARTIST"), pagesAbove(u.Query().Get("from"))); backToArtist !=
		"/library?id=A%3AALBUMARTIST%2FBand&from=200" || got != "/library?id=A%3AALBUMARTIST&start=200" {
		t.Errorf("back %q, then %q", backToArtist, got)
	}
}

// TestBackAPage: on a level's later page the header's arrow, and with it Esc, goes to the page before, as the pager's
// Previous page, and the trail's name to the level above, at the page the level was opened from; on the first page both
// go to the level above. A source's own top has the arrow on its later pages alone. So on a music service, sorted or
// not, and on a server, also when they give fewer entries at a time than asked: every page is whole, one after the other.
func TestBackAPage(t *testing.T) {
	_, _, h := newFakeHouse(t)
	w := newWeb(h, testStore(t), pollDefault)
	app := w.routes()
	linkSpotify(t, w, nil)
	var most atomic.Int32 // entries a reply has at most
	internet = &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		f := fields(body, "id", "index", "count")
		from, _ := strconv.Atoi(f["index"])
		count, _ := strconv.Atoi(f["count"])
		to, id := min(from+min(count, int(most.Load())), 250), "list"
		if f["id"] != serviceRoot {
			id = f["id"] + "-"
		}
		out := fmt.Sprintf("<index>%d</index><count>%d</count><total>250</total>", from, to-from)
		for i := from; i < to; i++ {
			out += fmt.Sprintf("<mediaCollection><id>%s%d</id><itemType>container</itemType><title>List %03d</title>"+
				"</mediaCollection>", id, i, i)
		}
		b := `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><getMetadataResponse ` +
			`xmlns="http://www.sonos.com/Services/1.1"><getMetadataResult>` + out + `</getMetadataResult>` +
			`</getMetadataResponse></s:Body></s:Envelope>`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(b)), Header: http.Header{},
			Request: r}, nil
	})}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		id, parent := "list", "0"
		if strings.Contains(string(b), "<ObjectID>list") {
			id, parent = "list120-", "list120"
		}
		shortQueueBrowse(rw, string(b), 250, int(most.Load()), func(i int) string {
			return fmt.Sprintf(`<container id="%s%d" parentID="%s" restricted="1"><dc:title>List %03d</dc:title>`+
				`<upnp:class>object.container</upnp:class></container>`, id, i, parent, i)
		})
	}))
	defer srv.Close()
	at := srv.Listener.Addr().String()
	h.servers = append(h.servers, &server{Name: "MinimServer", Slug: "minimserver", Kind: kindServer, Host: at,
		Control: "http://" + at + "/ctl"})
	link := func(page, class string) (href, label string) {
		if m := regexp.MustCompile(`<a class="` + class + `" href="([^"]*)"(?: title="([^"]*)")?`).FindStringSubmatch(page); m != nil {
			return html.UnescapeString(m[1]), m[2]
		}
		return "", ""
	}
	title := regexp.MustCompile(`>List (\d+)<`)
	for _, c := range []struct{ top, path, order string }{
		{"/spotify", "&p=120%3Alist120", "custom"}, {"/spotify", "&p=120%3Alist120", "title"}, {"/minimserver", "", "custom"},
	} {
		list := c.top + "?id=list120" + c.path + "&from=100" // opened from the top's second page
		page := c.top + "?from=100&id=list120" + c.path      // the same, as the pager writes it
		for _, give := range []int32{100, 47, 25} {
			most.Store(give)
			w.svcs[0].mu.Lock()
			w.svcs[0].levels = nil // read anew, this many at a time
			w.svcs[0].mu.Unlock()
			for _, p := range []struct {
				path                       string
				start                      int
				arrow, label, trail, older string
			}{
				{c.top, 0, "", "", "", c.top + "?start=100"},
				{c.top + "?start=100", 100, c.top, "Previous page · Esc", "", c.top + "?start=200"},
				{c.top + "?start=200", 200, c.top + "?start=100", "Previous page · Esc", "", ""},
				{list, 0, c.top + "?start=100", "Up · Esc", c.top + "?start=100", page + "&start=100"},
				{list + "&start=100", 100, page, "Previous page · Esc", c.top + "?start=100", page + "&start=200"},
				{list + "&start=200", 200, page + "&start=100", "Previous page · Esc", c.top + "?start=100", ""},
			} {
				r := httptest.NewRequest(http.MethodGet, "http://192.168.8.147:8788"+p.path, nil)
				r.AddCookie(&http.Cookie{Name: "order-items", Value: c.order})
				rec := httptest.NewRecorder()
				app.ServeHTTP(rec, r)
				body := rec.Body.String()
				arrow, label := link(body, "icon desk up")
				trail, _ := link(body, "parent wide up")
				older := ""
				if m := regexp.MustCompile(`href="([^"]*)" title="Next page"`).FindStringSubmatch(body); m != nil {
					older = html.UnescapeString(m[1])
				}
				if rec.Code != http.StatusOK || arrow != p.arrow || label != p.label || trail != p.trail || older != p.older {
					t.Errorf("%s, %s, %d at a time: %d, the arrow %q (%q), the trail %q, the next page %q; want %q (%q), %q, %q",
						p.path, c.order, give, rec.Code, arrow, label, trail, older, p.arrow, p.label, p.trail, p.older)
				}
				var got, want []string
				for _, m := range title.FindAllStringSubmatch(body[strings.Index(body, "<main"):], -1) {
					got = append(got, m[1])
				}
				for i := p.start; i < min(p.start+100, 250); i++ {
					want = append(want, fmt.Sprintf("%03d", i))
				}
				if !slices.Equal(got, want) {
					t.Errorf("%s, %s, %d at a time: %d entries, %v; want %d", p.path, c.order, give, len(got), got, len(want))
				}
			}
		}
	}
}

// TestFullPage: a page is read on from where a reply ended till it's whole, and no further: a source that gives more
// than asked, says it has more than it gives, doesn't tell its size or fails half way.
func TestFullPage(t *testing.T) {
	for _, c := range []struct {
		name          string
		start         int
		replies       [][3]int // entries, as said, of how many
		got, returned int
		total, asked  int
		fails         bool
	}{
		{"whole", 0, [][3]int{{100, 100, 250}}, 100, 100, 250, 1, false},
		{"uneven", 100, [][3]int{{48, 48, 250}, {46, 46, 250}, {6, 6, 250}}, 100, 100, 250, 3, false},
		{"the last", 200, [][3]int{{25, 25, 250}, {25, 25, 250}}, 50, 50, 250, 2, false},
		{"more than asked", 0, [][3]int{{100, 500, 500}}, 100, 100, 500, 1, false},
		{"more on the way", 0, [][3]int{{60, 60, 500}, {100, 100, 500}}, 100, 100, 500, 2, false},
		{"more said than asked, on the way", 0, [][3]int{{60, 60, 500}, {40, 500, 500}}, 100, 100, 500, 2, false},
		{"fewer than it says", 0, [][3]int{{47, 47, 90}, {40, 40, 90}, {0, 0, 90}}, 87, 87, 87, 3, false},
		{"some left out", 0, [][3]int{{40, 50, 150}, {45, 50, 150}}, 85, 100, 150, 2, false},
		{"no size", 0, [][3]int{{50, 50, 0}}, 50, 50, 0, 1, false},
		{"empty", 0, [][3]int{{0, 0, 0}}, 0, 0, 0, 1, false},
		{"fails", 0, [][3]int{{50, 50, 100}}, 0, 0, 0, 2, true},
	} {
		asked, at := 0, c.start
		p, err := fullPage(t.Context(), c.start, 100, func(ctx context.Context, start, count int) (page, error) {
			if _, ok := ctx.Deadline(); !ok || start != at || count != 100-(at-c.start) {
				t.Errorf("%s: asked %d from %d, want %d from %d; within a time %v", c.name, count, start, 100-(at-c.start), at, ok)
			}
			if asked++; asked > len(c.replies) {
				return page{}, errors.New("no answer")
			}
			r := c.replies[asked-1]
			at += r[1]
			return page{Entries: make([]entry, r[0]), Returned: r[1], Total: r[2], Update: strconv.Itoa(asked)}, nil
		})
		if (err != nil) != c.fails || len(p.Entries) != c.got || p.Returned != c.returned || p.Total != c.total || asked != c.asked ||
			!c.fails && p.Update != "1" {
			t.Errorf("%s: %d entries, %d of %d, asked %d times, as of %q, %v", c.name, len(p.Entries), p.Returned, p.Total, asked,
				p.Update, err)
		}
	}
}

// TestServiceAlbumNumbers: a service's album, which sends no track numbers, shows its tracks numbered by their place
// on it, on any page of it; its way back opens the page it was opened from.
func TestServiceAlbumNumbers(t *testing.T) {
	_, _, h := newFakeHouse(t)
	w := newWeb(h, testStore(t), pollDefault)
	app := w.routes()
	linkSpotify(t, w, nil)
	internet = &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		f := fields(body, "id", "index")
		out := `<index>` + f["index"] + `</index><count>1</count><total>1</total><mediaCollection><id>spotify:album:A` +
			`</id><itemType>album</itemType><title>LP</title></mediaCollection>`
		if f["id"] == "spotify:album:A" {
			out = `<index>` + f["index"] + `</index><count>3</count><total>103</total>`
			for _, name := range []string{"One", "Two", "Three"} {
				out += `<mediaMetadata><id>spotify:track:` + name + `</id><itemType>track</itemType><title>` + name +
					`</title><trackMetadata><artist>Band</artist><album>LP</album><duration>200</duration>` +
					`</trackMetadata></mediaMetadata>`
			}
		}
		b := `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><getMetadataResponse ` +
			`xmlns="http://www.sonos.com/Services/1.1"><getMetadataResult>` + out + `</getMetadataResult>` +
			`</getMetadataResponse></s:Body></s:Envelope>`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(b)), Header: http.Header{},
			Request: r}, nil
	})}
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
		"http://192.168.8.147:8788/spotify?id=spotify%3Aalbum%3AA&p=207%3Aspotify%3Aalbum%3AA&start=100&from=200", nil))
	page := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("%d", rec.Code)
	}
	for _, want := range []string{`<span class="no">101</span>One`, `<span class="no">103</span>Three`,
		`class="parent wide up" href="/spotify?start=200"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the album's page lacks %s", want)
		}
	}
	// Past its end, as a way back to a smaller level than the one it came from: its first page.
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
		"http://192.168.8.147:8788/spotify?id=spotify%3Aalbum%3AA&start=200&from=300", nil))
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || strings.Contains(loc, "start=") ||
		!strings.Contains(loc, "from=300") {
		t.Errorf("past the end: %d %q", rec.Code, loc)
	}
}

// TestTrackNumbers: a Music library album keeps its tags' numbers where they tell its tracks apart, discs too, and is
// numbered by place where they don't, as a podcast's episodes; a list of more than one album, or another source's
// level, gets none of its own; a service's album is numbered by place, from the page's start.
func TestTrackNumbers(t *testing.T) {
	tr := func(album string, disc, n int) entry { return entry{Album: album, Disc: disc, Track: n} }
	library, minim := &server{Kind: kindLibrary}, &server{Kind: kindServer}
	spotify := &server{Kind: kindService, sv: spotifyOf(nil)}
	numbers := func(es []entry) []int {
		var out []int
		for _, e := range es {
			out = append(out, e.Track)
		}
		return out
	}
	for _, c := range []struct {
		name  string
		s     *server
		id    string
		es    []entry
		start int
		album bool
		want  []int
	}{
		{"an album's own", library, "A:ALBUM/LP", []entry{tr("LP", 0, 3), tr("LP", 0, 1)}, 0, true, []int{3, 1}},
		{"two discs", library, "A:ALBUM/LP", []entry{tr("LP", 1, 1), tr("LP", 2, 1)}, 0, true, []int{1, 1}},
		{"episodes all 1", library, "A:ALBUM/Show", []entry{tr("Show", 0, 1), tr("Show", 0, 1)}, 0, true, []int{1, 2}},
		{"episodes, none", library, "A:ALBUM/Show", []entry{tr("Show", 0, 0), tr("Show", 0, 0)}, 100, true,
			[]int{101, 102}},
		{"songs of two albums", library, "A:TRACKS", []entry{tr("A", 0, 0), tr("B", 0, 0)}, 0, false, []int{0, 0}},
		{"a server's", minim, "1$2", []entry{tr("Show", 0, 0), tr("Show", 0, 0)}, 0, false, []int{0, 0}},
		{"a service's album", spotify, "spotify:album:A", []entry{{}, {}}, 50, true, []int{51, 52}},
		{"a service's playlist", spotify, "spotify:playlist:P", []entry{{}, {}}, 0, false, []int{0, 0}},
	} {
		es := slices.Clone(c.es)
		if album := trackNumbers(c.s, c.id, es, c.start); album != c.album || !slices.Equal(numbers(es), c.want) {
			t.Errorf("%s: album %v, numbers %v; want %v, %v", c.name, album, numbers(es), c.album, c.want)
		}
	}
}

// TestStaticNotModified checks that a static file asked for again with its own ETag gets a 304 with no body, gzipped
// or not; that each file has its own, so a build that changes one file leaves the others a 304; that text is gzipped
// on the way and a picture isn't; that another ETag gets the whole file; and that a missing file is a plain 404.
func TestStaticNotModified(t *testing.T) {
	hh := newHousehold()
	close(hh.ready)
	wb := newWeb(hh, testStore(t), pollDefault)
	h := wb.routes()
	get := func(path, etag string, gz bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if etag != "" {
			r.Header.Set("If-None-Match", etag)
		}
		if gz {
			r.Header.Set("Accept-Encoding", "gzip")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}
	seen := map[string]string{}
	for _, c := range []struct {
		path, file string
		text       bool
	}{{"/static/manifest.json", "manifest.json", true}, {"/static/icon-192.png", "icon-192.png", false},
		{"/static/style.css?v=" + wb.assetHash, "style.css", true}} {
		for _, gz := range []bool{false, true} {
			first := get(c.path, "", gz)
			etag := first.Header().Get("ETag")
			if first.Code != http.StatusOK || wb.etags[c.file] == "" || etag != `W/"`+wb.etags[c.file]+`"` {
				t.Fatalf("%s (gzip %v): %d, ETag %q", c.path, gz, first.Code, etag)
			}
			if enc, want := first.Header().Get("Content-Encoding"), map[bool]string{true: "gzip"}[gz && c.text]; enc != want {
				t.Errorf("%s (gzip %v): Content-Encoding %q, want %q", c.path, gz, enc, want)
			}
			if rec := get(c.path, etag, gz); rec.Code != http.StatusNotModified || rec.Body.Len() != 0 ||
				rec.Header().Get("Content-Encoding") != "" {
				t.Errorf("%s (gzip %v) asked again: %d, %d bytes, %q", c.path, gz, rec.Code, rec.Body.Len(), rec.Header().Get("Content-Encoding"))
			}
			if rec := get(c.path, `W/"`+wb.assetHash+`"`, gz); rec.Code != http.StatusOK || rec.Body.Len() == 0 {
				t.Errorf("%s (gzip %v) with another ETag: %d, %d bytes", c.path, gz, rec.Code, rec.Body.Len())
			}
		}
		if other, ok := seen[wb.etags[c.file]]; ok {
			t.Errorf("%s has the ETag of %s", c.file, other)
		}
		seen[wb.etags[c.file]] = c.file
	}
	if rec := get("/favicon.ico", "", false); rec.Header().Get("ETag") != `"`+wb.etags["favicon.png"]+`"` {
		t.Errorf("/favicon.ico: ETag %q, want favicon.png's", rec.Header().Get("ETag"))
	}
	if rec := get("/static/nothing.css", `W/"`+wb.assetHash+`"`, false); rec.Code != http.StatusNotFound || rec.Header().Get("ETag") != "" {
		t.Errorf("a missing file: %d, ETag %q", rec.Code, rec.Header().Get("ETag"))
	}
}
