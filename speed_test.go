package main

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// twin is a fake Sonos player of a household of two, Kitchen on the first and Living Room on the second: it answers
// the grouping after pause, its description, and a library with one shared folder.
type twin struct {
	mu    sync.Mutex
	name  string
	topo  string
	pause time.Duration
	asked map[string]int
}

func (f *twin) setPause(d time.Duration) {
	f.mu.Lock()
	f.pause = d
	f.mu.Unlock()
}

func (f *twin) count(action string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked[action]
}

func (f *twin) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/device_description.xml") {
		rw.Write([]byte(`<?xml version="1.0"?><root xmlns="urn:schemas-upnp-org:device-1-0"><device><friendlyName>` + f.name +
			`</friendlyName><UDN>uuid:RINCON_` + f.name + `</UDN><serviceList><service><serviceType>` +
			`urn:schemas-upnp-org:service:ContentDirectory:1</serviceType><controlURL>/MediaServer/ContentDirectory/Control` +
			`</controlURL></service></serviceList></device></root>`))
		return
	}
	io.Copy(io.Discard, r.Body) // read whole: only then does the server see a reader that gave up leave
	service, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
	f.mu.Lock()
	f.asked[action]++
	pause := f.pause
	f.mu.Unlock()
	out := ""
	switch action {
	case "GetZoneGroupState":
		select {
		case <-time.After(pause):
		case <-r.Context().Done(): // given up: the reader closed its connection
			return
		}
		out = "<ZoneGroupState>" + esc(f.topo) + "</ZoneGroupState>"
	case "Browse":
		out = "<Result>" + esc(didlHead+`<container id="S://share" parentID="S:" childCount="1"><dc:title>Music</dc:title>`+
			`<upnp:class>object.container</upnp:class></container></DIDL-Lite>`) +
			"</Result><NumberReturned>1</NumberReturned><TotalMatches>1</TotalMatches><UpdateID>7</UpdateID>"
	}
	rw.Write([]byte(envelope + "<u:" + action + `Response xmlns:u="` + service + `">` + out + "</u:" + action +
		"Response></s:Body></s:Envelope>"))
}

// twinTopo is the household's grouping as its two players tell it, the first room called kitchen.
func twinTopo(a, b, kitchen string) string {
	m := func(id, host, name string) string {
		return `<ZoneGroupMember UUID="` + id + `" Location="http://` + host + `/xml/device_description.xml" ZoneName="` +
			name + `"/>`
	}
	return `<ZoneGroupState><ZoneGroups><ZoneGroup Coordinator="RINCON_A" ID="A:1">` + m("RINCON_A", a, kitchen) +
		`</ZoneGroup><ZoneGroup Coordinator="RINCON_B" ID="B:1">` + m("RINCON_B", b, "Living Room") +
		`</ZoneGroup></ZoneGroups></ZoneGroupState>`
}

// startTwins starts two players at one port (a player's address is known by Sonos's port alone), 127.0.0.1 and ::1.
func startTwins(t *testing.T) (a, b *twin, ha, hb string) {
	t.Helper()
	la, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("no loopback: %v", err)
	}
	_, port, _ := net.SplitHostPort(la.Addr().String())
	lb, err := net.Listen("tcp", "[::1]:"+port)
	if err != nil {
		la.Close()
		t.Skipf("no ::1 at the same port: %v", err)
	}
	ha, hb = la.Addr().String(), lb.Addr().String()
	topo := twinTopo(ha, hb, "Kitchen")
	a = &twin{name: "A", topo: topo, asked: map[string]int{}}
	b = &twin{name: "B", topo: topo, asked: map[string]int{}}
	for _, p := range []struct {
		f *twin
		l net.Listener
	}{{a, la}, {b, lb}} {
		srv := httptest.NewUnstartedServer(p.f)
		srv.Listener.Close()
		srv.Listener = p.l
		srv.Start()
		t.Cleanup(srv.Close)
	}
	old := playerPort
	playerPort = port
	t.Cleanup(func() { playerPort = old })
	t.Cleanup(swapLAN(func(netip.Addr) bool { return true }))
	return a, b, ha, hb
}

// TestFastest: the household comes from the player that answers first with rooms, one that is slow for longer than
// head doesn't hold it up, and a first that answers within head is the only one asked.
func TestFastest(t *testing.T) {
	a, b, ha, hb := startTwins(t)
	ctx := t.Context()

	a.setPause(2 * time.Second)
	t0 := time.Now()
	topo, host, err := fastest(ctx, ha, []string{hb}, 50*time.Millisecond)
	if err != nil || host != hb || len(topo.Groups) != 2 || time.Since(t0) > time.Second {
		t.Errorf("a slow first: %q, %d groups, %v, after %v", host, len(topo.Groups), err, time.Since(t0))
	}

	t0 = time.Now()
	if _, host, err = fastest(ctx, ha, []string{hb}, 0); err != nil || host != hb || time.Since(t0) > time.Second {
		t.Errorf("head 0, both at once: %q, %v, after %v", host, err, time.Since(t0))
	}

	a.setPause(0)
	before := b.count("GetZoneGroupState")
	if _, host, err = fastest(ctx, ha, []string{hb}, time.Second); err != nil || host != ha {
		t.Errorf("a first within head: %q, %v", host, err)
	}
	if n := b.count("GetZoneGroupState") - before; n != 0 {
		t.Errorf("a first within head: the other was asked %d times", n)
	}

	if _, host, err = fastest(ctx, "127.0.0.1:1", []string{hb}, time.Second); err != nil || host != hb {
		t.Errorf("a first that refuses: %q, %v", host, err)
	}
	if _, host, err = fastest(ctx, "", []string{ha, ha, ""}, time.Second); err != nil || host != ha {
		t.Errorf("no first: %q, %v", host, err)
	}
	if _, _, err = fastest(ctx, "127.0.0.1:1", []string{"127.0.0.1:2"}, 0); err == nil {
		t.Error("none answering: no error")
	}
	if _, _, err = fastest(ctx, "", nil, 0); err == nil {
		t.Error("none to ask: no error")
	}
}

// TestFastestTakesNoSub: a Sub (or a surround, a Boost) answers for its household, but isn't a room of it: with only
// it on, the rooms it names may all be off, and no speaker answered. With a room's player answering too, that one's
// household is taken.
func TestFastestTakesNoSub(t *testing.T) {
	a, b, ha, hb := startTwins(t)
	ctx := t.Context()
	b.mu.Lock()
	b.topo = `<ZoneGroupState><ZoneGroups><ZoneGroup Coordinator="RINCON_A" ID="A:1"><ZoneGroupMember UUID="RINCON_A" ` +
		`Location="http://` + ha + `/xml/device_description.xml" ZoneName="Living Room"/><ZoneGroupMember ` +
		`UUID="RINCON_B" Location="http://` + hb + `/xml/device_description.xml" ZoneName="Living Room" Invisible="1"/>` +
		`</ZoneGroup></ZoneGroups></ZoneGroupState>`
	b.mu.Unlock()

	if _, host, err := fastest(ctx, "", []string{hb}, 0); !errors.Is(err, errNotARoom) {
		t.Errorf("a Sub alone: %q, %v", host, err)
	}
	a.setPause(200 * time.Millisecond)
	if _, host, err := fastest(ctx, hb, []string{ha}, 0); err != nil || host != ha {
		t.Errorf("a Sub first, a room after: %q, %v", host, err)
	}
}

// TestReadHouse: a search takes the household from the player that answers first, whatever came first: the player
// used before, the players found and the rooms known are asked together; its favorites and library are its own.
func TestReadHouse(t *testing.T) {
	a, _, ha, hb := startTwins(t)
	a.setPause(2 * time.Second)
	h := newHousehold()
	locA, locB := "http://"+ha+"/xml/device_description.xml", "http://"+hb+"/xml/device_description.xml"

	t0 := time.Now()
	got := h.readHouse(t.Context(), []string{locA, locB, locA})
	if got.player != hb || len(got.topo.Rooms) != 2 || time.Since(t0) > time.Second {
		t.Fatalf("the players found: %q, %d rooms, after %v", got.player, len(got.topo.Rooms), time.Since(t0))
	}
	if got.favorites == nil || got.favorites.Host != hb || !strings.HasPrefix(got.favorites.Control, "http://"+hb+"/") {
		t.Errorf("favorites: %+v", got.favorites)
	}
	if got.library == nil || got.library.Host != hb || got.library.Detail != "Music" {
		t.Errorf("library: %+v", got.library)
	}

	// The player used before answers, if a little later than another: it stays, with the favorites it keeps.
	h.topo = got.topo
	h.player = ha
	a.setPause(50 * time.Millisecond)
	if got = h.readHouse(t.Context(), []string{locB}); got.player != ha {
		t.Errorf("the player used before, answering: %q", got.player)
	}

	// The player used before is slow, no player answered the search: the rooms known are asked as well.
	a.setPause(2 * time.Second)
	t0 = time.Now()
	if got = h.readHouse(t.Context(), nil); got.player != hb || time.Since(t0) > time.Second {
		t.Errorf("the rooms known: %q after %v", got.player, time.Since(t0))
	}

	if got = newHousehold().readHouse(t.Context(), nil); got.player != "" || got.topo.Groups != nil {
		t.Errorf("nobody to ask: %+v", got)
	}
}

// TestSnapshotDoesntWait: a page waits for a slow player no longer than it says, and not at all for a grouping that is
// merely old, and goes on with the grouping it has;
// the read goes on for the next page, which finds the household from the player that answered, favorites and library
// with it (as copies: a page may hold the others); an action waits for the grouping as it is.
func TestSnapshotDoesntWait(t *testing.T) {
	a, _, ha, hb := startTwins(t)
	newHouse := func() *household {
		h := newHousehold()
		close(h.ready)
		old, err := parseTopology(twinTopo(ha, hb, "Old kitchen"))
		if err != nil {
			t.Fatal(err)
		}
		h.topo, h.topoAt, h.player = old, time.Now().Add(-time.Minute), ha
		ctl := "http://" + ha + "/MediaServer/ContentDirectory/Control"
		h.favorites = &server{Name: "Favorites", Kind: kindFavorites, Host: ha, Control: ctl}
		h.servers = []*server{{Name: "Music library", Slug: "music-library", Kind: kindLibrary, Host: ha, Control: ctl},
			{Name: "MinimServer", Slug: "minimserver", Kind: kindServer, Host: "192.168.8.2:9790"}}
		return h
	}
	kitchen := func(s snapshot) string {
		for _, r := range s.Topo.Rooms {
			if r.ID == "RINCON_A" {
				return r.Name
			}
		}
		return ""
	}

	h := newHouse()
	fav, lib := h.favorites, h.servers[0]
	a.setPause(2 * time.Second)
	var wg sync.WaitGroup
	t0 := time.Now()
	for range 5 { // pages together: one read between them
		wg.Go(func() {
			if s := h.snapshot(t.Context(), 100*time.Millisecond); kitchen(s) != "Old kitchen" {
				t.Errorf("a page that didn't wait: %q", kitchen(s))
			}
		})
	}
	wg.Wait()
	if d := time.Since(t0); d > time.Second {
		t.Errorf("pages waited %v for a player that takes 2 s", d)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.mu.RLock()
		player := h.player
		h.mu.RUnlock()
		if player == hb || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	s := h.snapshot(t.Context(), 100*time.Millisecond)
	if s.Player != hb || kitchen(s) != "Kitchen" {
		t.Fatalf("the next page: player %q, kitchen %q", s.Player, kitchen(s))
	}
	if n := a.count("GetZoneGroupState"); n != 1 {
		t.Errorf("the slow player was asked %d times, by five pages", n)
	}
	if s.Favorites.Host != hb || !strings.HasPrefix(s.Favorites.Control, "http://"+hb+"/") {
		t.Errorf("favorites after the switch: %+v", s.Favorites)
	}
	if l := s.Servers[0]; l.Kind != kindLibrary || l.Host != hb || l.Slug != "music-library" {
		t.Errorf("library after the switch: %+v", l)
	}
	if s.Servers[1].Host != "192.168.8.2:9790" {
		t.Errorf("a server after the switch: %+v", s.Servers[1])
	}
	if fav.Host != ha || lib.Host != ha {
		t.Errorf("what a page held before changed: %+v %+v", fav, lib)
	}
	if u, _ := url.Parse(s.Favorites.Control); u == nil || u.Host != hb {
		t.Errorf("favorites' control %q", s.Favorites.Control)
	}

	// A page doesn't wait for a grouping that is merely old: nothing says it changed. It's read aside, for the next.
	h = newHouse()
	a.setPause(300 * time.Millisecond)
	t0 = time.Now()
	if s := h.snapshot(t.Context(), pageWait); kitchen(s) != "Old kitchen" || time.Since(t0) > 100*time.Millisecond {
		t.Errorf("a page with an old grouping: %q after %v", kitchen(s), time.Since(t0))
	}
	h.snapshot(t.Context(), lanDeadline) // that read done

	// An action wants the grouping as it is: it waits, for a player that answers before the others are asked.
	h = newHouse()
	a.setPause(300 * time.Millisecond)
	t0 = time.Now()
	s = h.snapshot(t.Context(), lanDeadline)
	if kitchen(s) != "Kitchen" || s.Player != ha || time.Since(t0) < 250*time.Millisecond {
		t.Errorf("an action: kitchen %q, player %q, after %v", kitchen(s), s.Player, time.Since(t0))
	}
}

// hangRoom is a fake room playing a track; its play state comes after pause, its favorites' counter (7) after
// favPause.
type hangRoom struct {
	mu       sync.Mutex
	title    string
	pause    time.Duration
	favPause time.Duration
}

func (f *hangRoom) set(title string, pause time.Duration) {
	f.mu.Lock()
	f.title, f.pause = title, pause
	f.mu.Unlock()
}

func (f *hangRoom) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	io.Copy(io.Discard, r.Body)
	service, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
	f.mu.Lock()
	title, pause := f.title, f.pause
	if action == "Browse" {
		pause = f.favPause
	}
	f.mu.Unlock()
	out := map[string]string{
		"GetTransportInfo": "<CurrentTransportState>PLAYING</CurrentTransportState>",
		"GetPositionInfo": "<Track>1</Track><TrackMetaData>" + esc(didlHead+`<item id="1" parentID="0" restricted="1"><dc:title>`+
			title+`</dc:title><upnp:class>object.item.audioItem.musicTrack</upnp:class></item></DIDL-Lite>`) +
			"</TrackMetaData><TrackDuration>0:05:00</TrackDuration><RelTime>0:00:02</RelTime>" +
			"<TrackURI>http://192.168.8.2:9790/a.flac</TrackURI>",
		"GetVolume": "<CurrentVolume>20</CurrentVolume>",
		"GetMute":   "<CurrentMute>0</CurrentMute>",
		"Browse":    "<Result></Result><NumberReturned>0</NumberReturned><TotalMatches>0</TotalMatches><UpdateID>7</UpdateID>",
	}[action]
	if action == "GetTransportInfo" || action == "Browse" {
		select {
		case <-time.After(pause):
		case <-r.Context().Done():
			return
		}
	}
	rw.Write([]byte(envelope + "<u:" + action + `Response xmlns:u="` + service + `">` + out + "</u:" + action +
		"Response></s:Body></s:Envelope>"))
}

// TestPageDoesntWaitForASlowRoom: while a page follows a room, the next page doesn't wait longer than pageWait for
// what plays: it shows what the room's watcher read last, the stream correcting it later. With no page following,
// there is no such reading, and the page waits for the room's own answer, a slow one included.
func TestPageDoesntWaitForASlowRoom(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	f := &hangRoom{title: "First"}
	srv := httptest.NewServer(f)
	defer srv.Close()
	host := srv.Listener.Addr().String()
	h := newHousehold()
	close(h.ready)
	k := room{ID: "RINCON_K", Name: "Kitchen", Host: host, Own: host, Players: []string{host}}
	h.topo, h.topoAt = topology{Groups: []room{k}, Rooms: []room{k}, GroupOf: map[string]string{k.ID: k.ID}}, time.Now()
	w := newWeb(h, testStore(t), pollDefault)
	page := func() (nowPlaying, time.Duration) {
		t0 := time.Now()
		v, _ := w.start(httptest.NewRequest("GET", "/now", nil), "now", nil)
		return v.Now, time.Since(t0)
	}

	if n, _ := page(); n.Title != "First" {
		t.Fatalf("a quick room: %q", n.Title)
	}
	wt := &watcher{room: k.ID, subs: map[chan []byte]time.Time{}, kick: make(chan struct{}, 1)}
	watched := func(on bool) { // under the lock: a page's read that was let go can still be ending
		w.live.mu.Lock()
		defer w.live.mu.Unlock()
		if delete(w.live.watchers, k.ID); on {
			w.live.watchers[k.ID] = wt
		}
	}
	watched(true)
	w.live.poll(wt) // a page follows the room: its watcher has read it

	f.set("Second", 5*time.Second)
	n, took := page()
	if n.Title != "First" || n.Room != "Kitchen" || !n.Playing || took < pageWait || took > 3*time.Second {
		t.Errorf("a page following a slow room: %q %q after %v", n.Room, n.Title, took)
	}

	watched(false) // no page follows it: nothing known to be right
	f.set("Second", 700*time.Millisecond)
	if n, took = page(); n.Title != "Second" || took < 700*time.Millisecond {
		t.Errorf("a page with no watcher: %q after %v", n.Title, took)
	}

	watched(true)
	f.set("Third", 0) // the room answers in time: the page's own read, not the watcher's
	if n, _ = page(); n.Title != "Third" {
		t.Errorf("a room that answers: %q", n.Title)
	}

	// The favorites' counter is due: read beside the room's state, not after it.
	watched(false)
	h.favorites = &server{Name: "Favorites", Kind: kindFavorites, Host: host, Control: "http://" + host + "/fav"}
	h.favs.control, h.favs.rev, h.favs.ids = h.favorites.Control, "7", map[string]string{"x": "FV:2/1"} // Deck's list kept
	f.mu.Lock()
	f.title, f.pause, f.favPause = "Fourth", 300*time.Millisecond, 300*time.Millisecond
	f.mu.Unlock()
	if n, took = page(); n.Title != "Fourth" || took > 500*time.Millisecond {
		t.Errorf("a page with the favorites' counter due: %q after %v", n.Title, took)
	}
}

// TestKnown: a watcher's reading goes to a page that won't wait with its place moved on while it plays; not one that
// found the room not answering, or was read long ago, or a room no page follows.
func TestKnown(t *testing.T) {
	l := newLive(nil, time.Hour)
	g := room{ID: "RINCON_K", Name: "Kitchen + 1", Host: "192.168.8.10:1400"}
	read := func(ago time.Duration, n nowPlaying, failed bool) {
		l.watchers = map[string]*watcher{"RINCON_K": {latestNow: n, latestFor: [2]string{g.ID, g.Host},
			latestAt: time.Now().Add(-ago), latest: liveState{Failed: failed}}}
	}
	if _, ok := l.known("RINCON_K", g); ok {
		t.Error("no page follows the room")
	}
	read(5*time.Second, nowPlaying{Room: "Kitchen", Title: "T", Playing: true, Elapsed: 10, Length: 100}, false)
	if n, ok := l.known("RINCON_K", g); !ok || n.Title != "T" || n.Room != "Kitchen + 1" || n.Elapsed != 15 {
		t.Errorf("a track that plays: %+v %v", n, ok)
	}
	if _, ok := l.known("RINCON_K", room{ID: "RINCON_L", Name: "Living Room + 1", Host: "192.168.8.11:1400"}); ok {
		t.Error("a reading from the group the room was in before")
	}
	read(5*time.Second, nowPlaying{Title: "T", Playing: true, Elapsed: 98, Length: 100}, false)
	if n, _ := l.known("RINCON_K", g); n.Elapsed != 100 {
		t.Errorf("past the track's end: %d", n.Elapsed)
	}
	read(5*time.Second, nowPlaying{Title: "T", Elapsed: 10, Length: 100}, false)
	if n, _ := l.known("RINCON_K", g); n.Elapsed != 10 {
		t.Errorf("a track that doesn't play: %d", n.Elapsed)
	}
	read(5*time.Second, nowPlaying{Failed: true}, true)
	if _, ok := l.known("RINCON_K", g); ok {
		t.Error("a room that didn't answer")
	}
	read(liveFresh+time.Second, nowPlaying{Title: "T"}, false)
	if _, ok := l.known("RINCON_K", g); ok {
		t.Error("a reading from long ago")
	}
}

// TestKeepSources: a source the search misses stays for sourceGrace, from the first search that missed it, with the
// name and address it had; one found again starts over; a search a person asked for lets go what it doesn't find.
func TestKeepSources(t *testing.T) {
	mini := func(host string) *server {
		return &server{Name: "MinimServer", Kind: kindServer, Host: host, UDN: "uuid:" + host, Control: "http://" + host + "/c"}
	}
	lib := func() *server {
		return &server{Name: "Music library", Kind: kindLibrary, Host: "192.168.8.10:1400", UDN: "uuid:p"}
	}
	names := func(ss []*server) string {
		var out []string
		for _, s := range ss {
			out = append(out, s.Name+"="+s.Slug)
		}
		return strings.Join(out, " ")
	}
	missed := map[string]time.Time{}
	held := keepSources([]*server{mini("192.168.8.2:9790"), mini("192.168.8.3:9790"), lib()}, nil, missed, true)
	const both = "MinimServer=minimserver MinimServer 2=minimserver-2 Music library=music-library"
	if got := names(held); got != both {
		t.Fatalf("first search: %q", got)
	}

	// The first of the two is missed, and the library: both stay, the second keeps its number.
	got := keepSources([]*server{mini("192.168.8.3:9790")}, held, missed, true)
	if names(got) != both || len(missed) != 2 {
		t.Errorf("one search that missed: %q, %d waiting", names(got), len(missed))
	}
	if got[0] == held[0] {
		t.Error("a source kept is the one a page may hold")
	}
	got[0].Name = "changed"
	if held[0].Name != "MinimServer" {
		t.Error("a copy shares the old one")
	}

	// Found again: the wait ends.
	again := keepSources([]*server{mini("192.168.8.2:9790"), mini("192.168.8.3:9790"), lib()}, held, missed, true)
	if names(again) != both || len(missed) != 0 {
		t.Errorf("found again: %q, %d waiting", names(again), len(missed))
	}

	// Missed again a search later, within the grace: still listed.
	got = keepSources([]*server{mini("192.168.8.3:9790")}, again, missed, true)
	got = keepSources([]*server{mini("192.168.8.3:9790")}, got, missed, true)
	if names(got) != both || len(missed) != 2 {
		t.Errorf("missed twice, within the grace: %q, %d waiting", names(got), len(missed))
	}

	// Missed past the grace: gone, the other left without its number.
	for k := range missed {
		missed[k] = time.Now().Add(-sourceGrace - time.Second)
	}
	got = keepSources([]*server{mini("192.168.8.3:9790")}, got, missed, true)
	if g := names(got); g != "MinimServer=minimserver" || got[0].Host != "192.168.8.3:9790" || len(missed) != 0 {
		t.Errorf("past the grace: %q (%s), %d waiting", g, got[0].Host, len(missed))
	}

	// A search a person asked for: what's not found is gone at once, and nothing waits.
	got = keepSources(nil, again, missed, false)
	if len(got) != 0 || len(missed) != 0 {
		t.Errorf("asked for: %q, %d waiting", names(got), len(missed))
	}

	// A server without a UDN is told by its address.
	n := &server{Name: "Plain", Kind: kindServer, Host: "192.168.8.9:80", Control: "http://192.168.8.9:80/c"}
	got = keepSources(nil, []*server{n}, missed, true)
	if len(got) != 1 || got[0].Slug != "plain" {
		t.Errorf("no UDN: %+v", got)
	}
	// Another at the same IP, at its own port, found: the first stays, missed, as a source of its own.
	o := &server{Name: "Other", Kind: kindServer, Host: "192.168.8.9:8080", Control: "http://192.168.8.9:8080/c"}
	if got = keepSources([]*server{o}, got, missed, true); len(got) != 2 {
		t.Errorf("two at one IP, without UDNs: %q", names(got))
	}
}

// TestNextSearch: a search that found the household is followed by one in rescanAge; one that didn't, by one sooner,
// then later each time, to rescanAge.
func TestNextSearch(t *testing.T) {
	for missed, want := range map[int]time.Duration{-1: rescanAge, 0: rescanAge, 1: 10 * time.Second, 2: 20 * time.Second,
		3: 40 * time.Second, 4: 80 * time.Second, 5: 160 * time.Second, 6: rescanAge, 7: rescanAge, 1 << 30: rescanAge} {
		if got := nextSearch(missed); got != want {
			t.Errorf("after %d searches that missed: %v, want %v", missed, got, want)
		}
	}
}

// TestNoOlderGrouping: a grouping read for a page that started before another was kept, as a regrouping seen through,
// doesn't replace it; nor does a search's, read before one kept meanwhile.
func TestNoOlderGrouping(t *testing.T) {
	a, _, ha, hb := startTwins(t)
	topo := func(kitchen string) topology {
		t.Helper()
		tp, err := parseTopology(twinTopo(ha, hb, kitchen))
		if err != nil {
			t.Fatal(err)
		}
		return tp
	}
	kitchen := func(h *household) string {
		h.mu.RLock()
		defer h.mu.RUnlock()
		for _, r := range h.topo.Rooms {
			if r.ID == "RINCON_A" {
				return r.Name
			}
		}
		return ""
	}

	reread := func(h *household, during func()) { // a read for a page, the players a moment slow, and during it
		a.setPause(100 * time.Millisecond)
		defer a.setPause(0)
		h.topoBusy = make(chan struct{})
		done := make(chan struct{})
		go func() { h.reread(ha); close(done) }()
		time.Sleep(30 * time.Millisecond)
		during()
		<-done
	}
	h := newHousehold()
	h.topo, h.topoAt, h.player = topo("Old"), time.Now().Add(-time.Minute), ha
	reread(h, func() { h.setTopo(topo("Regrouped"), time.Now()) }) // asked after the read: newer, whenever kept
	if k := kitchen(h); k != "Regrouped" {
		t.Errorf("a read for a page replaced a newer grouping: %q", k)
	}
	if h.topoBusy != nil {
		t.Error("those waiting for the read weren't let go")
	}
	// A search asked before the read, and kept while it was under way: the read, newer, is kept after it.
	searched := time.Now().Add(-time.Second)
	reread(h, func() { h.commit(houseRead{at: searched, topo: topo("Searched"), player: ha}, nil, nil, nil, true) })
	if k := kitchen(h); k != "Kitchen" {
		t.Errorf("a read asked after a search, kept after it: %q", k)
	}

	h = newHousehold()
	read := time.Now()
	h.setTopo(topo("Regrouped"), time.Now()) // after the search read its grouping
	h.commit(houseRead{at: read, topo: topo("Searched"), player: hb}, nil, nil, nil, true)
	if k := kitchen(h); k != "Regrouped" || h.player != "" {
		t.Errorf("a search's older grouping: %q from %q", k, h.player)
	}
	h.commit(houseRead{at: time.Now(), topo: topo("Searched"), player: hb}, nil, nil, nil, true)
	if k := kitchen(h); k != "Searched" || h.player != hb || !h.topoAt.Before(time.Now()) {
		t.Errorf("a search's newer grouping: %q from %q", k, h.player)
	}

	// A regrouping while the search waits for its answer, which the player made before it: the regrouping stays.
	a.setPause(200 * time.Millisecond)
	h = newHousehold()
	h.topo, h.topoAt, h.player = topo("Old"), time.Now().Add(-time.Minute), ha
	got := make(chan houseRead, 1)
	go func() { got <- h.readHouse(t.Context(), nil) }()
	time.Sleep(50 * time.Millisecond)
	h.setTopo(topo("Regrouped"), time.Now())
	h.commit(<-got, nil, nil, nil, true)
	if k := kitchen(h); k != "Regrouped" {
		t.Errorf("a search's answer from before a regrouping: %q", k)
	}
}

// TestSearchKeepsFavorites: a search by itself whose new player's description didn't come keeps the favorites, at
// that player, and the library is the favorites' player's, a library kept from before too; Search again keeps what
// it found alone.
func TestSearchKeepsFavorites(t *testing.T) {
	ctl := func(host string) string { return "http://" + host + "/MediaServer/ContentDirectory/Control" }
	const p1, p2 = "192.168.8.10:1400", "192.168.8.11:1400"
	h := newHousehold()
	h.player = p1
	h.favorites = &server{Name: "Favorites", Kind: kindFavorites, Host: p1, Control: ctl(p1)}
	lib := &server{Name: "Music library", Kind: kindLibrary, Host: p1, Control: ctl(p1)}
	h.servers = keepSources([]*server{lib}, nil, h.missed, true)
	tp := topology{Groups: []room{{ID: "K"}}}

	h.commit(houseRead{at: time.Now(), topo: tp, player: p2}, nil, nil, nil, true)
	if h.player != p2 || h.favorites == nil || h.favorites.Host != p2 || h.favorites.Control != ctl(p2) {
		t.Fatalf("favorites after a search with no description: %q %+v", h.player, h.favorites)
	}
	if l := h.servers[0]; l.Kind != kindLibrary || l.Host != p2 || l.Control != ctl(p2) || l == lib {
		t.Errorf("the library kept: %+v", l)
	}
	if lib.Host != p1 {
		t.Error("what a page held changed")
	}

	// A search's own library from another player than the favorites': the favorites' player's.
	h.player, h.topoAt = p1, time.Now().Add(time.Hour) // a newer grouping, from p1, kept meanwhile
	h.favorites = &server{Name: "Favorites", Kind: kindFavorites, Host: p1, Control: ctl(p1)}
	own := &server{Name: "Music library", Kind: kindLibrary, Host: p2, Control: ctl(p2)}
	h.commit(houseRead{at: time.Now(), topo: tp, player: p2}, nil, []*server{own}, nil, true)
	if l := h.servers[0]; h.player != p1 || l.Host != p1 || l.Control != ctl(p1) {
		t.Errorf("a search's library over the favorites' player %q: %+v", h.player, l)
	}

	h.topoAt = time.Time{}
	h.commit(houseRead{at: time.Now(), topo: tp, player: p2}, nil, nil, nil, false)
	if h.favorites != nil {
		t.Errorf("Search again kept favorites it didn't find: %+v", h.favorites)
	}
}

// TestSearchKeepsModels: a search no player answered keeps the grouping it had, and with it its rooms' models: their
// icons, and the TV's input (HDMI rather than TV).
func TestSearchKeepsModels(t *testing.T) {
	k := room{ID: "RINCON_K", Name: "Living Room", Host: "192.168.8.10:1400", Own: "192.168.8.10:1400"}
	h := newHousehold()
	h.topo, h.topoAt, h.player = topology{Groups: []room{k}, Rooms: []room{k}, GroupOf: map[string]string{k.ID: k.ID}},
		time.Now(), k.Host
	h.models = map[string]string{k.ID: "Arc"}
	h.commit(houseRead{}, nil, nil, map[string]string{}, true) // no player answered: readModels had no rooms of its own
	if m := h.snapshot(t.Context(), 0).Models[k.ID]; m != "Arc" {
		t.Errorf("the Living Room's model %q after a search no player answered, want Arc", m)
	}
}
