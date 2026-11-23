package main

import (
	"bytes"
	"crypto/tls"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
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

// testStore is a store in a folder of the test's own.
func testStore(t *testing.T) *store {
	t.Helper()
	st, err := openStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// TestLogo uploads a logo, shows and hides it in the sidebar, refuses what isn't an image, keeps an SVG's script
// from running, and removes it, file and all.
func TestLogo(t *testing.T) {
	h := newHousehold()
	close(h.ready)
	st := testStore(t)
	app := newWeb(h, st, pollDefault).routes()
	var jar []*http.Cookie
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
		jar = rec.Result().Cookies()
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
	sidebar := func() string {
		body := send(http.MethodGet, "/settings", nil, "").Body.String()
		i := strings.Index(body, `<div class="side-logo">`)
		if i < 0 {
			return ""
		}
		return body[i : i+80]
	}

	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00")
	if rec := upload(png); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings#logo" {
		t.Fatalf("upload: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if s := st.get(); s.Logo != "logo.png" || s.LogoType != "image/png" || sidebar() == "" {
		t.Fatalf("after the upload: %+v, sidebar %q", s, sidebar())
	}
	rec := send(http.MethodGet, "/logo?v="+st.get().LogoV, nil, "")
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/png" || !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Errorf("logo: %d %q %q", rec.Code, rec.Header().Get("Content-Type"), rec.Header().Get("Cache-Control"))
	}
	form("/settings/logo/show", url.Values{"logo": {"hide"}, "back": {"/settings"}})
	if !st.get().HideLogo || sidebar() != "" {
		t.Error("hidden, the logo still shows")
	}

	// An SVG replaces it, the PNG's file goes, and it's served in a sandbox.
	svg := []byte(`<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
	upload(svg)
	if s := st.get(); s.Logo != "logo.svg" || s.HideLogo {
		t.Errorf("after the SVG: %+v", s)
	}
	if _, err := os.Stat(filepath.Join(st.dir, "logo.png")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the PNG stayed: %v", err)
	}
	if csp := send(http.MethodGet, "/logo", nil, "").Header().Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") {
		t.Errorf("an SVG's CSP %q has no sandbox", csp)
	}

	// Not an image, an SVG with a DTD, too big: refused, the logo as it was.
	for name, b := range map[string][]byte{
		"text": []byte("hello"),
		"DTD":  []byte(`<!DOCTYPE svg [<!ENTITY a "b">]><svg xmlns="http://www.w3.org/2000/svg"/>`),
		"HTML": []byte(`<html><svg/></html>`),
		"big":  append(append([]byte{}, png...), make([]byte, maxLogo)...),
	} {
		if rec := upload(b); rec.Code != http.StatusSeeOther || st.get().Logo != "logo.svg" {
			t.Errorf("%s: %d, logo %q", name, rec.Code, st.get().Logo)
		}
	}

	form("/settings/logo/remove", url.Values{"back": {"/settings"}})
	if s := st.get(); s != (settings{}) {
		t.Errorf("after Remove: %+v", s)
	}
	if _, err := os.Stat(filepath.Join(st.dir, "logo.svg")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the SVG stayed: %v", err)
	}
	// Read again from the folder, as at a start: the same.
	if st2, err := openStore(st.dir); err != nil || st2.get() != (settings{}) {
		t.Errorf("reopened: %+v, %v", st2.get(), err)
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
	}
}
