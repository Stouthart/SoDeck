package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"
)

// TestUnqueue: a queue track's ⊖ sends its place and the queue's change counter as read; a counter that isn't one
// is refused before the speaker; when the speaker refuses (the queue changed), the page says so.
func TestUnqueue(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	var got string
	refuse := false
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
		if action == "Browse" {
			rw.Write(reply("ContentDirectory", "Browse", "<UpdateID>42</UpdateID>"))
			return
		}
		if action == "RemoveAllTracksFromQueue" {
			got = action
		}
		if action == "Seek" || action == "SetAVTransportURI" || action == "Play" {
			got = action
		}
		if action == "RemoveTrackFromQueue" {
			got = string(b)
			if refuse {
				rw.WriteHeader(http.StatusInternalServerError)
				rw.Write([]byte(envelope + `<s:Fault><detail><UPnPError><errorCode>701</errorCode></UPnPError></detail>` +
					`</s:Fault></s:Body></s:Envelope>`))
				return
			}
		}
		rw.Write([]byte(envelope + "<u:" + action + `Response xmlns:u="urn:schemas-upnp-org:service:AVTransport:1">` +
			"</u:" + action + "Response></s:Body></s:Envelope>"))
	}))
	defer srv.Close()
	k := room{ID: "RINCON_K", Name: "Kitchen", Host: srv.Listener.Addr().String(), Own: srv.Listener.Addr().String()}
	h := newHousehold()
	close(h.ready)
	h.topo, h.topoAt = topology{Groups: []room{k}, Rooms: []room{k}, GroupOf: map[string]string{k.ID: k.ID}}, time.Now()
	app := newWeb(h, testStore(t), pollDefault).routes()
	rec := post(app, "/queue/remove", k.ID, url.Values{"n": {"3"}, "rev": {"42"}, "back": {"/queue"}})
	if rec.Code != http.StatusSeeOther || !strings.Contains(got, "<ObjectID>Q:0/3</ObjectID><UpdateID>42</UpdateID>") {
		t.Errorf("remove: %d, sent %s", rec.Code, got)
	}
	if rec := post(app, "/queue/remove", k.ID, url.Values{"n": {"3"}, "rev": {"0"}}); rec.Code != http.StatusBadRequest {
		t.Errorf("no counter: %d", rec.Code)
	}
	refuse = true
	rec = post(app, "/queue/remove", k.ID, url.Values{"n": {"3"}, "rev": {"41"}, "back": {"/queue"}})
	if n, _ := cookie(rec, "note"); !strings.Contains(n, "changed") {
		t.Errorf("refused: note %q", n)
	}
	refuse = false
	got = ""
	for _, path := range []string{"/queue/clear", "/queue/jump"} {
		rec := post(app, path, k.ID, url.Values{"n": {"3"}, "back": {"/queue"}})
		note, _ := cookie(rec, "note")
		note, _ = url.QueryUnescape(note)
		if !strings.Contains(note, "couldn't be checked") || got != "" {
			t.Errorf("%s without a revision: sent %q, note %q", path, got, note)
		}
	}
	rec = post(app, "/queue/clear", k.ID, url.Values{"back": {"/queue"}, "rev": {"42"}})
	if rec.Code != http.StatusSeeOther || got != "RemoveAllTracksFromQueue" {
		t.Errorf("clear: %d, sent %s", rec.Code, got)
	}
}

// TestClearRechecks: Clear queue reads the queue's change counter twice, before its turn and again under the
// queue's lock; when the second read fails, the queue isn't cleared and the page says why.
func TestClearRechecks(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	var browses int
	var cleared bool
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		_, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
		switch action {
		case "Browse":
			if browses++; browses > 1 {
				rw.WriteHeader(http.StatusInternalServerError)
				rw.Write([]byte(envelope + `<s:Fault><detail><UPnPError><errorCode>501</errorCode></UPnPError></detail>` +
					`</s:Fault></s:Body></s:Envelope>`))
				return
			}
			rw.Write([]byte(envelope + `<u:BrowseResponse xmlns:u="urn:schemas-upnp-org:service:ContentDirectory:1">` +
				"<Result>" + esc(`<DIDL-Lite xmlns:dc="http://purl.org/dc/elements/1.1/"></DIDL-Lite>`) +
				"</Result><NumberReturned>0</NumberReturned><TotalMatches>0</TotalMatches><UpdateID>7</UpdateID>" +
				"</u:BrowseResponse></s:Body></s:Envelope>"))
			return
		case "RemoveAllTracksFromQueue":
			cleared = true
		}
		rw.Write([]byte(envelope + "<u:" + action + `Response xmlns:u="urn:schemas-upnp-org:service:AVTransport:1">` +
			"</u:" + action + "Response></s:Body></s:Envelope>"))
	}))
	defer srv.Close()
	k := room{ID: "RINCON_K", Name: "Kitchen", Host: srv.Listener.Addr().String(), Own: srv.Listener.Addr().String()}
	h := newHousehold()
	close(h.ready)
	h.topo, h.topoAt = topology{Groups: []room{k}, Rooms: []room{k}, GroupOf: map[string]string{k.ID: k.ID}}, time.Now()
	app := newWeb(h, testStore(t), pollDefault).routes()
	rec := post(app, "/queue/clear", k.ID, url.Values{"rev": {"7"}, "back": {"/queue"}})
	n, _ := cookie(rec, "note")
	n, _ = url.QueryUnescape(n)
	if browses != 2 || cleared || !strings.Contains(n, "didn't answer") {
		t.Errorf("second read failed: %d reads, cleared %v, note %q", browses, cleared, n)
	}
}

// TestControlRefused: a speaker that answers a control with a refusal, as the TV input does Pause, says the source
// doesn't support it; one that doesn't answer says so.
func TestControlRefused(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body)
		_, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
		if action == "Next" { // an HTTP error alone, no UPnP fault
			rw.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if action == "Pause" || action == "Play" {
			rw.WriteHeader(http.StatusInternalServerError)
			rw.Write([]byte(envelope + `<s:Fault><detail><UPnPError><errorCode>701</errorCode></UPnPError></detail>` +
				`</s:Fault></s:Body></s:Envelope>`))
			return
		}
		rw.Write([]byte(envelope + "<u:" + action + `Response xmlns:u="urn:schemas-upnp-org:service:AVTransport:1">` +
			"<CurrentTransportState>PLAYING</CurrentTransportState></u:" + action + "Response></s:Body></s:Envelope>"))
	}))
	k := room{ID: "RINCON_K", Name: "Living Room", Host: srv.Listener.Addr().String(), Own: srv.Listener.Addr().String()}
	h := newHousehold()
	close(h.ready)
	h.topo, h.topoAt = topology{Groups: []room{k}, Rooms: []room{k}, GroupOf: map[string]string{k.ID: k.ID}}, time.Now()
	app := newWeb(h, testStore(t), pollDefault).routes()
	noteOf := func(do string) string {
		rec := post(app, "/control", k.ID, url.Values{"do": {do}, "back": {"/now"}})
		n, _ := cookie(rec, "note")
		n, _ = url.QueryUnescape(n)
		return n
	}
	note := func() string { return noteOf("toggle") }
	if n := note(); n != "Not supported on this source." {
		t.Errorf("refused: %q", n)
	}
	if n := noteOf("next"); n != "Living Room refused the command: HTTP 503." {
		t.Errorf("refused over HTTP: %q", n)
	}
	// Without the script, Now Playing shows it, as the page it went back to.
	req := httptest.NewRequest(http.MethodGet, "/now", nil)
	req.AddCookie(&http.Cookie{Name: "room", Value: k.ID})
	req.AddCookie(&http.Cookie{Name: "note", Value: url.QueryEscape("Not supported on this source.")})
	page := httptest.NewRecorder()
	app.ServeHTTP(page, req)
	if !strings.Contains(page.Body.String(), `<main class="now-page" id="main" tabindex="-1">
<div class="now-notes"><p class="note err" role="alert">Not supported on this source.</p>`) {
		t.Errorf("Now Playing without its note:\n%.600s", page.Body.String()[strings.Index(page.Body.String(), "<main"):])
	}
	srv.Close()
	if n := note(); !strings.Contains(n, "Living Room didn't answer") {
		t.Errorf("not answering: %q", n)
	}
}

// TestQueueReadFailureStays: a queue that couldn't be read says so in a standing note, which the script lets stay: a
// note that fades would leave the page empty, and the empty queue's own line isn't there to take its place.
func TestQueueReadFailureStays(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })() // the test server is on loopback: let it be asked
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body)
		rw.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	k := room{ID: "RINCON_K", Name: "Living Room", Host: srv.Listener.Addr().String(), Own: srv.Listener.Addr().String()}
	h := newHousehold()
	close(h.ready)
	h.topo, h.topoAt = topology{Groups: []room{k}, Rooms: []room{k}, GroupOf: map[string]string{k.ID: k.ID}}, time.Now()
	app := newWeb(h, testStore(t), pollDefault).routes()
	req := httptest.NewRequest(http.MethodGet, "/queue", nil)
	req.AddCookie(&http.Cookie{Name: "room", Value: k.ID})
	page := httptest.NewRecorder()
	app.ServeHTTP(page, req)
	body := page.Body.String()
	if !strings.Contains(body, `<p class="note err standing" role="alert">Living Room didn`) || !strings.Contains(body, "HTTP 503") {
		t.Errorf("no standing note that says HTTP 503:\n%.800s", body[strings.Index(body, "<main"):])
	}
	if strings.Contains(body, "The queue is empty.") {
		t.Error("the empty queue's line beside a queue that couldn't be read")
	}
}

// TestToggleStops: Play/Pause on a stream that takes Stop but not Pause stops it.
func TestToggleStops(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	var sent []string
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body)
		_, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
		sent = append(sent, action)
		out := map[string]string{
			"GetTransportInfo":           "<CurrentTransportState>PLAYING</CurrentTransportState>",
			"GetCurrentTransportActions": "<Actions>Set, Stop, Play</Actions>",
		}[action]
		rw.Write([]byte(envelope + "<u:" + action + `Response xmlns:u="urn:schemas-upnp-org:service:AVTransport:1">` + out +
			"</u:" + action + "Response></s:Body></s:Envelope>"))
	}))
	defer srv.Close()
	g := room{ID: "RINCON_K", Name: "Kitchen", Host: srv.Listener.Addr().String()}
	if err := toggle(t.Context(), g); err != nil || sent[len(sent)-1] != "Stop" {
		t.Errorf("toggle: %v, sent %v", err, sent)
	}
}
