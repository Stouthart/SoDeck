package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	if !strings.Contains(page.Body.String(), `<div class="cover-fit"><div class="now-notes"><p class="note err" role="alert">`+
		`Not supported on this source.</p>`) {
		t.Errorf("Now Playing without its note:\n%.600s", page.Body.String()[strings.Index(page.Body.String(), "<main"):])
	}
	srv.Close()
	if n := note(); !strings.Contains(n, "Living Room didn't answer") {
		t.Errorf("not answering: %q", n)
	}
}

// TestQueueReadFailureStays: a queue that couldn't be read says so in a standing note, which the script lets stay: a
// note that fades would leave the page empty, and the empty queue's own line isn't there to take its place. The page
// is the queue's all the same, without a counter, so the stream's next one reads it again.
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
	if !strings.Contains(body, `<main class="rows" id="main" tabindex="-1" data-queue="">`) {
		t.Error("a queue that couldn't be read isn't marked as the queue's page: the stream's counter can't read it again")
	}
}

// TestQueueShorterThanThePage: a page past the queue's end, as an open last page reads itself again after a removal
// elsewhere took the queue from 101 tracks to 100, shows the queue's last page rather than "The queue is empty"; and
// so it does when the queue shrinks on between those reads.
func TestQueueShorterThanThePage(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	var mu sync.Mutex
	var totals []int // the queue's length at each read, the last one kept
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
		if action != "Browse" {
			rw.Write(reply("AVTransport", action, "<CurrentURI></CurrentURI>"))
			return
		}
		_, from, _ := strings.Cut(string(b), "<StartingIndex>")
		from, _, _ = strings.Cut(from, "<")
		n, _ := strconv.Atoi(from)
		mu.Lock()
		total := totals[0]
		if len(totals) > 1 {
			totals = totals[1:]
		}
		mu.Unlock()
		var items strings.Builder
		for i := n; i < min(n+pageSize, total); i++ {
			fmt.Fprintf(&items, `<item id="Q:0/%d" parentID="Q:0" restricted="true"><dc:title>Track %d</dc:title>`+
				`<upnp:class>object.item.audioItem.musicTrack</upnp:class></item>`, i+1, i+1)
		}
		rw.Write(reply("ContentDirectory", "Browse", "<Result>"+esc(didlHead+items.String()+"</DIDL-Lite>")+
			"</Result><NumberReturned>"+strconv.Itoa(max(min(n+pageSize, total)-n, 0))+"</NumberReturned><TotalMatches>"+
			strconv.Itoa(total)+"</TotalMatches><UpdateID>7</UpdateID>"))
	}))
	defer srv.Close()
	k := room{ID: "RINCON_K", Name: "Living Room", Host: srv.Listener.Addr().String(), Own: srv.Listener.Addr().String()}
	h := newHousehold()
	close(h.ready)
	h.topo, h.topoAt = topology{Groups: []room{k}, Rooms: []room{k}, GroupOf: map[string]string{k.ID: k.ID}}, time.Now()
	app := newWeb(h, testStore(t), pollDefault).routes()
	for _, c := range []struct {
		totals    []int
		target    string
		has, hasn []string
	}{
		{[]int{100}, "/queue?start=100", []string{">Track 1<", ">Track 100<"}, []string{"The queue is empty.", `class="pager"`}},
		{[]int{200, 100}, "/queue?start=200", []string{">Track 1<", ">Track 100<"}, []string{"The queue is empty.", `class="pager"`}},
		{[]int{150}, "/queue?start=200", []string{">Track 101<", ">Track 150<", `href="/queue?start=0" title="Previous page"`},
			[]string{">Track 100<", "The queue is empty.", `title="Next page"`}},
		{[]int{150}, "/queue?start=100", []string{">Track 101<", ">Track 150<", `href="/queue?start=0" title="Previous page"`},
			[]string{">Track 100<", "The queue is empty.", `title="Next page"`}},
		{[]int{0}, "/queue?start=100", []string{"The queue is empty."}, []string{`class="pager"`}},
	} {
		mu.Lock()
		totals = c.totals
		mu.Unlock()
		req := httptest.NewRequest(http.MethodGet, c.target, nil)
		req.AddCookie(&http.Cookie{Name: "room", Value: k.ID})
		page := httptest.NewRecorder()
		app.ServeHTTP(page, req)
		body := page.Body.String()
		body = body[strings.Index(body, "<main"):]
		for _, s := range c.has {
			if !strings.Contains(body, s) {
				t.Errorf("%v tracks, %s: no %q in\n%.1500s", c.totals, c.target, s, body)
			}
		}
		for _, s := range c.hasn {
			if strings.Contains(body, s) {
				t.Errorf("%v tracks, %s: %q in\n%.1500s", c.totals, c.target, s, body)
			}
		}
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

// TestQueueOpensWhereItPlays: the queue's address without a start opens the page that has the track that plays, its
// row #now, as the Queue link and ⌥⇧Q go to it; a page asked for by its start, 0 too, is that page; the pager names
// the first page's start; and a queue that doesn't play opens at its start.
func TestQueueOpensWhereItPlays(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	var mu sync.Mutex
	var totals []int // the queue's length at each read, the last one kept
	var plays atomic.Bool
	plays.Store(true)
	k := room{ID: "RINCON_K", Name: "Living Room"}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
		svc := strings.Split(r.URL.Path, "/")[2]
		switch action {
		case "Browse":
			_, from, _ := strings.Cut(string(b), "<StartingIndex>")
			from, _, _ = strings.Cut(from, "<")
			n, _ := strconv.Atoi(from)
			mu.Lock()
			total := totals[0]
			if len(totals) > 1 {
				totals = totals[1:]
			}
			mu.Unlock()
			var items strings.Builder
			for i := n; i < min(n+pageSize, total); i++ {
				fmt.Fprintf(&items, `<item id="Q:0/%d" parentID="Q:0" restricted="true"><dc:title>Track %d</dc:title>`+
					`<upnp:class>object.item.audioItem.musicTrack</upnp:class></item>`, i+1, i+1)
			}
			rw.Write(reply(svc, action, "<Result>"+esc(didlHead+items.String()+"</DIDL-Lite>")+"</Result><NumberReturned>"+
				strconv.Itoa(max(min(n+pageSize, total)-n, 0))+"</NumberReturned><TotalMatches>"+strconv.Itoa(total)+
				"</TotalMatches><UpdateID>7</UpdateID>"))
		case "GetMediaInfo":
			uri := "x-sonos-http:station.mp3"
			if plays.Load() {
				uri = queueURI(k)
			}
			rw.Write(reply(svc, action, "<CurrentURI>"+esc(uri)+"</CurrentURI>"))
		case "GetPositionInfo":
			rw.Write(reply(svc, action, "<Track>150</Track><TrackMetaData></TrackMetaData><TrackDuration>0:03:00</TrackDuration>"+
				"<RelTime>0:00:10</RelTime><TrackURI>x-file-cifs://nas/Music/a.flac</TrackURI>"))
		case "GetTransportInfo":
			rw.Write(reply(svc, action, "<CurrentTransportState>PLAYING</CurrentTransportState>"+
				"<CurrentTransportStatus>OK</CurrentTransportStatus>"))
		default:
			rw.Write(reply(svc, action, ""))
		}
	}))
	defer srv.Close()
	k.Host, k.Own = srv.Listener.Addr().String(), srv.Listener.Addr().String()
	h := newHousehold()
	close(h.ready)
	h.topo, h.topoAt = topology{Groups: []room{k}, Rooms: []room{k}, GroupOf: map[string]string{k.ID: k.ID}}, time.Now()
	app := newWeb(h, testStore(t), pollDefault).routes()
	now := `id="now"><button class="pick" name="n" value="150"`
	for _, c := range []struct {
		target    string
		plays     bool
		totals    []int
		has, hasn []string
	}{
		{"/queue", true, []int{250}, []string{">Track 101<", ">Track 200<", now, `href="/queue?start=0" title="Previous page"`,
			`href="/queue?start=200" title="Next page"`}, []string{">Track 100<", ">Track 201<"}},
		{"/queue?start=0", true, []int{250}, []string{">Track 1<", ">Track 100<", `href="/queue?start=100" title="Next page"`},
			[]string{">Track 101<", `id="now"`}},
		{"/queue?start=200", true, []int{250}, []string{">Track 201<", ">Track 250<", `href="/queue?start=100" title="Previous page"`},
			[]string{">Track 200<", `id="now"`}},
		{"/queue", false, []int{250}, []string{">Track 1<", ">Track 100<"}, []string{">Track 101<", `id="now"`}},
		// Shorter by the second read (150 tracks, then 90): its last page, not "The queue is empty."
		{"/queue", true, []int{150, 90}, []string{">Track 1<", ">Track 90<"}, []string{"The queue is empty.", `id="now"`}},
	} {
		plays.Store(c.plays)
		mu.Lock()
		totals = c.totals
		mu.Unlock()
		req := httptest.NewRequest(http.MethodGet, c.target, nil)
		req.AddCookie(&http.Cookie{Name: "room", Value: k.ID})
		page := httptest.NewRecorder()
		app.ServeHTTP(page, req)
		body := page.Body.String()
		body = body[strings.Index(body, "<main"):]
		for _, s := range c.has {
			if !strings.Contains(body, s) {
				t.Errorf("%s (plays %v, %v tracks): no %q in\n%.1500s", c.target, c.plays, c.totals, s, body)
			}
		}
		for _, s := range c.hasn {
			if strings.Contains(body, s) {
				t.Errorf("%s (plays %v, %v tracks): %q in\n%.1500s", c.target, c.plays, c.totals, s, body)
			}
		}
	}
}

// shortQueue is a fake room's queue Browse that sends at most most tracks per page, whatever was asked, as SoPlay
// does when the escaped reply would pass its cap; NumberReturned says how many, TotalMatches the queue's length.
// item gives track i's (from 0) DIDL item.
func shortQueueBrowse(rw http.ResponseWriter, body string, total, most int, item func(i int) string) {
	arg := func(name string) int {
		_, v, _ := strings.Cut(body, "<"+name+">")
		v, _, _ = strings.Cut(v, "<")
		n, _ := strconv.Atoi(v)
		return n
	}
	from, count := arg("StartingIndex"), arg("RequestedCount")
	to := min(from+min(count, most), total)
	var items strings.Builder
	for i := from; i < to; i++ {
		items.WriteString(item(i))
	}
	rw.Write(reply("ContentDirectory", "Browse", "<Result>"+esc(didlHead+items.String()+"</DIDL-Lite>")+
		"</Result><NumberReturned>"+strconv.Itoa(max(to-from, 0))+"</NumberReturned><TotalMatches>"+
		strconv.Itoa(total)+"</TotalMatches><UpdateID>7</UpdateID>"))
}

// TestQueueOpensWhereItPlaysShortPages: a room that sends fewer tracks per page than asked (31 of 100) still opens
// the Queue on the page holding the track that plays, its row #now; with full pages, no more reads than before.
func TestQueueOpensWhereItPlaysShortPages(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	k := room{ID: "RINCON_K", Name: "Legion"}
	var mu sync.Mutex
	most, playing, browses := 31, 50, 0
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
		svc := strings.Split(r.URL.Path, "/")[2]
		mu.Lock()
		defer mu.Unlock()
		switch action {
		case "Browse":
			browses++
			shortQueueBrowse(rw, string(b), 250, most, func(i int) string {
				return fmt.Sprintf(`<item id="Q:0/%d" parentID="Q:0" restricted="true"><dc:title>Track %d</dc:title>`+
					`<upnp:class>object.item.audioItem.musicTrack</upnp:class></item>`, i+1, i+1)
			})
		case "GetMediaInfo":
			rw.Write(reply(svc, action, "<CurrentURI>"+esc(queueURI(k))+"</CurrentURI>"))
		case "GetPositionInfo":
			rw.Write(reply(svc, action, "<Track>"+strconv.Itoa(playing)+"</Track><TrackMetaData></TrackMetaData>"+
				"<TrackDuration>0:03:00</TrackDuration><RelTime>0:00:10</RelTime><TrackURI>x-file-cifs://nas/Music/a.flac</TrackURI>"))
		case "GetTransportInfo":
			rw.Write(reply(svc, action, "<CurrentTransportState>PLAYING</CurrentTransportState>"+
				"<CurrentTransportStatus>OK</CurrentTransportStatus>"))
		default:
			rw.Write(reply(svc, action, ""))
		}
	}))
	defer srv.Close()
	k.Host, k.Own = srv.Listener.Addr().String(), srv.Listener.Addr().String()
	h := newHousehold()
	close(h.ready)
	h.topo, h.topoAt = topology{Groups: []room{k}, Rooms: []room{k}, GroupOf: map[string]string{k.ID: k.ID}}, time.Now()
	app := newWeb(h, testStore(t), pollDefault).routes()
	for _, c := range []struct {
		most, playing, browses int
	}{
		{31, 50, 0},  // past the first short page, before the second full page would start
		{31, 150, 0}, // past the full page's start: the page from 100 holds 101-131
		{100, 150, 2},
		{100, 50, 1},
	} {
		mu.Lock()
		most, playing, browses = c.most, c.playing, 0
		mu.Unlock()
		req := httptest.NewRequest(http.MethodGet, "/queue", nil)
		req.AddCookie(&http.Cookie{Name: "room", Value: k.ID})
		page := httptest.NewRecorder()
		app.ServeHTTP(page, req)
		body := page.Body.String()
		if want := `id="now"><button class="pick" name="n" value="` + strconv.Itoa(c.playing) + `"`; !strings.Contains(body, want) {
			t.Errorf("%d a page, playing %d: no row #now for it", c.most, c.playing)
		}
		// The page is whole, from a hundred on, and Previous page goes to the one before.
		first := (c.playing - 1) / 100 * 100
		if n := strings.Count(body, `class="pick" name="n"`); n != 100 || !strings.Contains(body, ">Track "+strconv.Itoa(first+1)+"<") ||
			strings.Contains(body, `href="/queue?start=0" title="Previous page"`) != (first == 100) {
			t.Errorf("%d a page, playing %d: %d rows, want a hundred from %d, with a way to the page before it", c.most, c.playing, n, first+1)
		}
		mu.Lock()
		if c.browses > 0 && browses != c.browses {
			t.Errorf("%d a page, playing %d: %d Browses, want %d", c.most, c.playing, browses, c.browses)
		}
		mu.Unlock()
	}
}

// TestQueuedAtShortPages: the tapped track, not at its place in the list (the speaker left one out), is found among
// those that came though the room sends fewer per page than asked.
func TestQueuedAtShortPages(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	link := func(i int) string {
		return "x-sonos-spotify:spotify%3atrack%3aT" + strconv.Itoa(i) + "?sid=9&flags=8224&sn=2"
	}
	var queue []string // T1…T100 but T3, which the speaker left out
	for i := 1; i <= 100; i++ {
		if i != 3 {
			queue = append(queue, link(i))
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		shortQueueBrowse(rw, string(b), len(queue), 31, func(i int) string {
			return "<item><res>" + esc(queue[i]) + "</res></item>"
		})
	}))
	defer srv.Close()
	g := room{ID: "RINCON_K", Name: "Kitchen", Host: srv.Listener.Addr().String()}
	// T60 was the 60th of the list (place 59), and is the 59th in the queue: queue place 59.
	if got := queuedAt(t.Context(), g, 1, len(queue), 59, "spotify:track:T60", nil); got != 59 {
		t.Errorf("tapped T60: queue place %d, want 59", got)
	}
}

// TestQueuedAtCopyPagesBack: a song a playlist has twice, after a page's worth of tracks the speaker left out: both
// copies are in the queue further back than a page before their places, or one of them is, and the tapped one is found.
func TestQueuedAtCopyPagesBack(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	link := func(id string) string { return "x-sonos-spotify:spotify%3atrack%3a" + id + "?sid=9&flags=8224&sn=2" }
	queue := []string{link("A"), link("A")} // the list's 101st and 102nd, and what follows them
	for i := range 2 * pageSize {
		queue = append(queue, link("T"+strconv.Itoa(i)))
	}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		shortQueueBrowse(rw, string(b), len(queue), pageSize, func(i int) string {
			return "<item><res>" + esc(queue[i]) + "</res></item>"
		})
	}))
	defer srv.Close()
	g := room{ID: "RINCON_K", Name: "Kitchen", Host: srv.Listener.Addr().String()}
	for before, want := range []int{1, 2} {
		got := queuedAt(t.Context(), g, 1, len(queue), pageSize+before, "spotify:track:A", func() int { return before })
		if got != want {
			t.Errorf("tapped copy %d: queue place %d, want %d", before+1, got, want)
		}
	}
	if got := queuedAt(t.Context(), g, 1, len(queue), -5, "spotify:track:T0", nil); got != 3 {
		t.Errorf("a place that isn't one: queue place %d, want 3", got)
	}
}

// TestLoneQueueServiceDetail: a Qobuz track in a SoPlay room's queue, by Deck's own address as the room gives it back,
// shows no format on the Queue page, over HTTPS as over HTTP: Deck hands a room on its own its own scheme and name
// (forRoom), so over HTTPS the link comes back https://<Deck's name>/file?….
func TestLoneQueueServiceDetail(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	link := "x-sonos-http:track%3a1%3a5.mp3?sid=31&flags=8232&sn=6"
	for _, base := range []string{"https://deck.home.example:8788", "http://192.168.8.2:8788"} {
		file := base + "/file?u=" + url.QueryEscape(link) + "&s=" + fileSign(link)
		srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			_, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
			svc := strings.Split(r.URL.Path, "/")[2]
			switch action {
			case "Browse":
				shortQueueBrowse(rw, string(b), 1, 100, func(int) string {
					return `<item id="Q:0/1" parentID="Q:0" restricted="true"><dc:title>Song</dc:title><dc:creator>Someone</dc:creator>` +
						`<upnp:class>object.item.audioItem.musicTrack</upnp:class><res protocolInfo="http-get:*:audio/mpeg:*" ` +
						`duration="0:03:00">` + esc(file) + `</res></item>`
				})
			default:
				rw.Write(reply(svc, action, ""))
			}
		}))
		host := srv.Listener.Addr().String()
		k := room{ID: "SOPLAY_1", Name: "Legion", Own: host}
		h := newHousehold()
		close(h.ready)
		h.topo, h.topoAt, h.player = topology{GroupOf: map[string]string{}}, time.Now(), ""
		h.lone = []room{k}
		app := newWeb(h, testStore(t), pollDefault).routes()
		req := httptest.NewRequest(http.MethodGet, "/queue?start=0", nil)
		req.AddCookie(&http.Cookie{Name: "room", Value: k.ID})
		page := httptest.NewRecorder()
		app.ServeHTTP(page, req)
		body := page.Body.String()
		if !strings.Contains(body, `<span class="meta">Someone · 3:00</span>`) {
			i := strings.Index(body, `<span class="t">Song</span>`)
			t.Errorf("%s: the Qobuz row's line isn't \"Someone · 3:00\": %.120s", base, body[max(i, 0):])
		}
		srv.Close()
	}
}

// TestUnqueueSoPlayStale: a SoPlay room takes RemoveTrackFromQueue by place alone, its UpdateID passed over, so a ⊖
// from a page whose queue changed since must be refused by Deck itself: here a track put in at place 2 by another
// device moved the row the page showed at 3 to 4, and the ⊖ of that row must not take the track now at 3.
func TestUnqueueSoPlayStale(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	var mu sync.Mutex
	queue, version := []string{"A", "X", "B", "C"}, 6 // the page read A, B, C at version 5; X went in after
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
		mu.Lock()
		defer mu.Unlock()
		switch action {
		case "Browse":
			rw.Write(reply("ContentDirectory", "Browse", "<Result>"+esc(`<DIDL-Lite xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/"></DIDL-Lite>`)+
				"</Result><NumberReturned>0</NumberReturned><TotalMatches>"+strconv.Itoa(len(queue))+
				"</TotalMatches><UpdateID>"+strconv.Itoa(version)+"</UpdateID>"))
			return
		case "RemoveTrackFromQueue": // SoPlay: the place alone, whatever UpdateID says
			m := tagRE.FindAllStringSubmatch(string(b), -1)
			for _, x := range m {
				if x[1] == "ObjectID" {
					n, _ := strconv.Atoi(strings.TrimPrefix(x[2], "Q:0/"))
					if n >= 1 && n <= len(queue) {
						queue = slices.Delete(queue, n-1, n)
						version++
					}
				}
			}
		}
		rw.Write(reply("AVTransport", action, ""))
	}))
	defer srv.Close()
	k := room{ID: "soplay-legion", Name: "Legion Tab", Lone: true, Host: srv.Listener.Addr().String(),
		Own: srv.Listener.Addr().String()}
	h := newHousehold()
	close(h.ready)
	h.topo, h.topoAt = topology{Groups: []room{k}, Rooms: []room{k}, GroupOf: map[string]string{k.ID: k.ID}}, time.Now()
	app := newWeb(h, testStore(t), pollDefault).routes()
	rec := post(app, "/queue/remove", k.ID, url.Values{"n": {"3"}, "rev": {"5"}, "back": {"/queue"}})
	note, _ := cookie(rec, "note")
	note, _ = url.QueryUnescape(note)
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(queue, []string{"A", "X", "B", "C"}) || !strings.Contains(note, "changed") {
		t.Errorf("a stale ⊖ on a SoPlay room: queue now %v, note %q (want it untouched, and told why)", queue, note)
	}
}
