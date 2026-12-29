package main

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// eventPlayer is a speaker that takes subscriptions as a Sonos player does: a SUBSCRIBE with a callback gets a new id,
// one with an id renews it (412 for one it doesn't hold), an UNSUBSCRIBE ends it. Its household is the one room it
// plays in, the Kitchen; a Browse gives its queue's counter, CheckForUpdate the update it offers, the rest goes to
// room, what plays. send sends a service's event.
type eventPlayer struct {
	room    *fakeRoom
	mu      sync.Mutex
	timeout string // the TIMEOUT it gives
	refuse  int    // the status it answers every SUBSCRIBE with, as a player that sends no events; 0: none
	greet   bool   // a new subscription gets its first event at once, as from a Sonos player
	subs    map[string]string
	paths   map[string]string // the subscriptions' callbacks and services, by id
	seq     map[string]int
	n       int
	asked   []string    // the subscription requests: "SUBSCRIBE", "RENEW" or "UNSUBSCRIBE", and the path
	head    http.Header // the last new SUBSCRIBE's headers
	actions map[string]int
	queue   string        // the queue's counter
	offered string        // the UpdateItem CheckForUpdate gives; "fail": a fault
	version string        // the version CheckForUpdate was asked with
	hold    chan struct{} // the next grouping's read waits for it
	state   string        // the household's grouping
}

// newEventPlayer starts one, at a port taken for every player's while the test runs, with the household its own:
// the household as it reads it, and its address.
func newEventPlayer(t *testing.T) (*eventPlayer, *household, string) {
	t.Helper()
	p := &eventPlayer{room: &fakeRoom{state: "PLAYING", elapsed: "0:01:00", volume: "20"}, timeout: "Second-3600",
		subs: map[string]string{}, paths: map[string]string{}, seq: map[string]int{}, actions: map[string]int{},
		queue: "7"}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	host := srv.Listener.Addr().String()
	_, port, _ := net.SplitHostPort(host)
	old := playerPort
	playerPort = port
	t.Cleanup(func() { playerPort = old })
	p.state = `<ZoneGroupState><ZoneGroups><ZoneGroup Coordinator="RINCON_K" ID="K:1"><ZoneGroupMember UUID="RINCON_K" ` +
		`Location="http://` + host + `/xml/device_description.xml" ZoneName="Kitchen" SoftwareVersion="98.1-83231"/>` +
		`</ZoneGroup></ZoneGroups></ZoneGroupState>`
	topo, err := parseTopology(p.state)
	if err != nil {
		t.Fatal(err)
	}
	h := newHousehold()
	close(h.ready)
	h.topo, h.topoAt, h.player = topo, time.Now(), host
	return p, h, host
}

func (p *eventPlayer) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		b, _ := io.ReadAll(r.Body)
		service, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
		p.mu.Lock()
		p.actions[action]++
		hold := p.hold
		if action == "GetZoneGroupState" {
			p.hold = nil
		}
		queue, offered, state := p.queue, p.offered, p.state
		if m := regexp.MustCompile(`<Version>(.*?)</Version>`).FindSubmatch(b); m != nil {
			p.version = string(m[1])
		}
		p.mu.Unlock()
		out := ""
		switch action {
		case "Browse":
			out = "<Result></Result><NumberReturned>0</NumberReturned><TotalMatches>0</TotalMatches><UpdateID>" +
				queue + "</UpdateID>"
		case "CheckForUpdate":
			if offered == "fail" {
				rw.WriteHeader(http.StatusInternalServerError)
				return
			}
			out = "<UpdateItem>" + html.EscapeString(offered) + "</UpdateItem>"
		case "GetZoneGroupState":
			if hold != nil {
				<-hold
			}
			out = "<ZoneGroupState>" + html.EscapeString(state) + "</ZoneGroupState>"
		default:
			r.Body = io.NopCloser(strings.NewReader(string(b)))
			p.room.ServeHTTP(rw, r)
			return
		}
		rw.Write([]byte(envelope + "<u:" + action + `Response xmlns:u="` + service + `">` + out + "</u:" + action +
			"Response></s:Body></s:Envelope>"))
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	sid := r.Header.Get("SID")
	switch {
	case r.Method != "SUBSCRIBE" && r.Method != "UNSUBSCRIBE":
		rw.WriteHeader(http.StatusNotFound)
	case p.refuse != 0:
		p.asked = append(p.asked, "SUBSCRIBE "+r.URL.Path)
		rw.WriteHeader(p.refuse)
	case r.Method == "UNSUBSCRIBE":
		p.asked = append(p.asked, "UNSUBSCRIBE "+r.URL.Path)
		delete(p.subs, sid)
	case sid != "":
		p.asked = append(p.asked, "RENEW "+r.URL.Path)
		if _, ok := p.subs[sid]; !ok {
			rw.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		rw.Header()["SID"], rw.Header()["TIMEOUT"] = []string{sid}, []string{p.timeout}
	default:
		p.asked = append(p.asked, "SUBSCRIBE "+r.URL.Path)
		p.n++
		sid = fmt.Sprintf("uuid:RINCON_FAKE01400_sub%010d", p.n)
		p.subs[sid], p.paths[sid], p.head = strings.Trim(r.Header.Get("CALLBACK"), "<>"), r.URL.Path, r.Header.Clone()
		rw.Header()["SID"], rw.Header()["TIMEOUT"] = []string{sid}, []string{p.timeout}
		if p.greet {
			go sendEvent(p.subs[sid], sid, "0") // as soon as the answer, which it can pass
		}
	}
}

// count is how many subscription requests of kind ("SUBSCRIBE", "RENEW", "UNSUBSCRIBE") it was sent.
func (p *eventPlayer) count(kind string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, a := range p.asked {
		if strings.HasPrefix(a, kind+" ") {
			n++
		}
	}
	return n
}

func (p *eventPlayer) asks(action string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.actions[action]
}

// send sends an event of the service at path to its subscriber, as the player would: the status it got back.
func (p *eventPlayer) send(t *testing.T, path string) int {
	t.Helper()
	p.mu.Lock()
	var sid string
	for s, pp := range p.paths {
		if _, on := p.subs[s]; on && pp == path {
			sid = s
		}
	}
	p.seq[sid]++
	seq, cb := p.seq[sid], p.subs[sid]
	p.mu.Unlock()
	if sid == "" {
		t.Fatalf("no subscription to %s", path)
	}
	return notify(t, cb, sid, strconv.Itoa(seq))
}

func notify(t *testing.T, url, sid, seq string) int {
	t.Helper()
	status, err := sendEvent(url, sid, seq)
	if err != nil {
		t.Fatal(err)
	}
	return status
}

// sendEvent sends an event to url, as a player does: the status it got back.
func sendEvent(url, sid, seq string) (int, error) {
	req, err := http.NewRequest("NOTIFY", url, strings.NewReader(`<e:propertyset xmlns:e="urn:schemas-upnp-org:event-1-0">`+
		`<e:property><LastChange>&lt;Event/&gt;</LastChange></e:property></e:propertyset>`))
	if err != nil {
		return 0, err
	}
	req.Header["SID"], req.Header["SEQ"] = []string{sid}, []string{seq}
	req.Header["NT"], req.Header["NTS"] = []string{"upnp:event"}, []string{"upnp:propchange"}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}

// until waits up to d for ok, failing with what with what it says then.
func until(t *testing.T, d time.Duration, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(d); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%s didn't come within %v", what, d)
		}
	}
}

// serveEvents takes l's events at a port of its own, until the returned function ends them.
func serveEvents(t *testing.T, h *household, l *live) (*events, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	e := newEvents(h, l, port)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		e.serve(ctx, ln)
		close(done)
	}()
	return e, func() {
		cancel()
		<-done
	}
}

// startEvents follows room k of h, polled every interval while it isn't evented, and takes the events: the page's
// states, its leaving, and the events' own end.
func startEvents(t *testing.T, h *household, k string, every time.Duration) (*events, func() liveState, func(), func()) {
	t.Helper()
	l := newLive(h, every)
	e, stop := serveEvents(t, h, l)
	ch, leave := l.follow(k, time.Time{})
	next := func() liveState {
		t.Helper()
		select {
		case b := <-ch:
			var s liveState
			if err := json.Unmarshal(b, &s); err != nil {
				t.Fatal(err)
			}
			return s
		case <-time.After(2 * time.Second):
			t.Fatal("no state came")
		}
		return liveState{}
	}
	t.Cleanup(func() { // the room let go, its watcher ended, then the events: nothing reads on into another test
		leave()
		l.heardAll(0)
		until(t, 2*time.Second, "the watcher's end", func() bool {
			l.mu.Lock()
			defer l.mu.Unlock()
			return len(l.watchers) == 0
		})
		stop()
	})
	return e, next, leave, stop
}

// TestEvents follows a room and takes its player's events: SoDeck subscribes to what plays, the volume, the group's
// volume and the queue at the room's player, and the grouping and the favorites at the household's, with a callback
// at its own address, port and path. Each event has the room read at once (the poll is far off): the new volume
// comes; the queue's counter, read at the first look, comes anew after its event; a change to what plays has the play mode asked anew; the
// grouping's event has the grouping read again. An event SoDeck holds no subscription for is refused, but a first one,
// which can come before the subscription's answer. Once no page follows the room, every subscription is ended.
func TestEvents(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	p, h, _ := newEventPlayer(t)
	e, next, leave, stop := startEvents(t, h, "RINCON_K", 10*time.Second) // a poll too slow to matter: events read
	if s := next(); s.Volume != 20 || s.Queue != "7" {
		t.Fatalf("first state %+v", s)
	}
	until(t, 2*time.Second, "six subscriptions", func() bool { return p.count("SUBSCRIBE") == 6 })
	if got := e.l.eventState(t.Context(), room{ID: "RINCON_K"}); got != "Not arriving · polling every 10 seconds" {
		t.Errorf("before an event reached SoDeck: %q", got)
	}
	p.mu.Lock()
	for _, path := range eventPaths {
		if !slices.Contains(p.asked, "SUBSCRIBE "+path) {
			t.Errorf("no subscription to %s: %q", path, p.asked)
		}
	}
	cb, nt, tout := p.head.Get("CALLBACK"), p.head.Get("NT"), p.head.Get("TIMEOUT")
	p.mu.Unlock()
	if want := "<http://127.0.0.1:" + e.port + e.path + ">"; cb != want || !regexp.MustCompile(`^/events/[0-9a-f]{32}$`).MatchString(e.path) {
		t.Errorf("callback %q, want %q", cb, want)
	}
	if nt != "upnp:event" || tout != "Second-600" {
		t.Errorf("NT %q, TIMEOUT %q", nt, tout)
	}

	p.room.mu.Lock()
	p.room.volume = "35"
	p.room.mu.Unlock()
	if got := p.send(t, eventPaths[svcVolume]); got != http.StatusOK {
		t.Fatalf("the volume's event: %d", got)
	}
	if s := next(); s.Volume != 35 {
		t.Errorf("after the volume's event: %+v", s)
	}
	if got := e.l.eventState(t.Context(), room{ID: "RINCON_K"}); got != "Enabled · live" {
		t.Errorf("after an event reached SoDeck: %q", got)
	}
	p.mu.Lock()
	p.queue = "8"
	p.mu.Unlock()
	p.send(t, eventPaths[svcQueue])
	if s := next(); s.Queue != "8" {
		t.Errorf("after the queue's event: %+v", s)
	}
	modes := p.asks("GetTransportSettings")
	p.send(t, eventPaths[svcTransport])
	next() // sent whatever it is, as after a change made from Deck
	if p.asks("GetTransportSettings") == modes {
		t.Error("the play mode wasn't asked anew after what plays changed")
	}
	groupings, reads := p.asks("GetZoneGroupState"), p.asks("GetPositionInfo")
	p.send(t, eventPaths[svcGrouping]) // a speaker idle a while, say: the grouping as it was
	until(t, time.Second, "a read of the grouping", func() bool { return p.asks("GetZoneGroupState") > groupings })
	time.Sleep(eventFloor + eventPause)
	if p.asks("GetPositionInfo") != reads {
		t.Error("the room was read after a grouping's event that changed nothing")
	}
	p.mu.Lock()
	p.state = strings.Replace(p.state, `ZoneName="Kitchen"`, `ZoneName="Kitchen Bar"`, 1)
	p.mu.Unlock()
	groupings = p.asks("GetZoneGroupState")
	p.send(t, eventPaths[svcGrouping])
	until(t, 2*time.Second, "a read of the grouping, then of the room", func() bool {
		return p.asks("GetZoneGroupState") > groupings && p.asks("GetPositionInfo") > reads
	})
	if _, ok := h.snapshot(t.Context(), 0).Topo.group("RINCON_K"); !ok {
		t.Error("the room left the household after the grouping's read")
	}

	for _, c := range []struct {
		method, path, sid, seq string
		want                   int
	}{
		{"NOTIFY", e.path, "uuid:RINCON_FAKE01400_sub9999999999", "3", http.StatusPreconditionFailed},
		{"NOTIFY", e.path, "uuid:RINCON_FAKE01400_sub9999999999", "0", http.StatusPreconditionFailed}, // none asked for now
		{"NOTIFY", "/events/00", "uuid:RINCON_FAKE01400_sub0000000001", "9", http.StatusNotFound},
		{"GET", e.path, "", "", http.StatusNotFound},
	} {
		req, _ := http.NewRequest(c.method, "http://127.0.0.1:"+e.port+c.path, nil)
		req.Header["SID"], req.Header["SEQ"] = []string{c.sid}, []string{c.seq}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("%s %s %s SEQ %s: %d, want %d", c.method, c.path, c.sid, c.seq, resp.StatusCode, c.want)
		}
	}

	if n := p.count("UNSUBSCRIBE"); n != 0 {
		t.Fatalf("%d unsubscriptions while a page follows the room", n)
	}
	leave()
	p.send(t, eventPaths[svcVolume]) // woken by it, the room's watcher finds no page left, and ends
	until(t, 2*time.Second, "six unsubscriptions", func() bool { return p.count("UNSUBSCRIBE") == 6 })
	stop()
	if n := p.count("UNSUBSCRIBE"); n != 6 {
		t.Errorf("%d unsubscriptions after the stop, want the same 6", n)
	}
}

// TestEventRenewal: a subscription is renewed halfway through the time the player gave it, with its id; a player
// that no longer holds it (412, as after a restart) gets a new subscription, whose events are taken.
func TestEventRenewal(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	p, h, _ := newEventPlayer(t)
	p.timeout = "Second-2"
	_, next, _, _ := startEvents(t, h, "RINCON_K", 10*time.Second)
	next()
	until(t, 2*time.Second, "six subscriptions", func() bool { return p.count("SUBSCRIBE") == 6 })
	until(t, 3*time.Second, "six renewals", func() bool { return p.count("RENEW") >= 6 })
	if n := p.count("SUBSCRIBE"); n != 6 {
		t.Errorf("%d subscriptions after the renewals, want the same 6", n)
	}
	p.room.mu.Lock()
	p.room.volume = "30" // told of by no event: the player started anew
	p.room.mu.Unlock()
	p.mu.Lock()
	clear(p.subs)
	p.mu.Unlock()
	if s := next(); s.Volume != 30 {
		t.Errorf("after a renewal found its subscription gone: %+v", s)
	}
	until(t, 3*time.Second, "six new subscriptions", func() bool { return p.count("SUBSCRIBE") == 12 })
	p.room.mu.Lock()
	p.room.volume = "35"
	p.room.mu.Unlock()
	if got := p.send(t, eventPaths[svcVolume]); got != http.StatusOK {
		t.Fatalf("an event of the new subscription: %d", got)
	}
	if s := next(); s.Volume != 35 {
		t.Errorf("after the new subscription's event: %+v", s)
	}
}

// TestEventsRefused: a room on its own (a SoPlay) is asked for what plays and its volume alone; one that refuses, as
// a SoPlay that sends no events does, isn't asked again for a while, however often the subscriptions are looked over,
// and is polled meanwhile.
func TestEventsRefused(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	p, _, host := newEventPlayer(t)
	p.refuse = http.StatusNotFound
	h := newHousehold()
	close(h.ready)
	h.lone, h.topoAt = []room{{ID: "RINCON_S", Name: "Tablet", Own: host}}, time.Now()
	e, next, _, _ := startEvents(t, h, "RINCON_S", 50*time.Millisecond)
	next()
	reads := p.asks("GetPositionInfo")
	until(t, 2*time.Second, "the polling", func() bool { return p.asks("GetPositionInfo") >= reads+3 })
	until(t, 2*time.Second, "two subscriptions", func() bool { return p.count("SUBSCRIBE") == 2 })
	for range 5 {
		e.poked()
		time.Sleep(50 * time.Millisecond)
	}
	if n := p.count("SUBSCRIBE"); n != 2 {
		t.Errorf("%d subscriptions asked of a player that refused, want 2: %q", n, p.asked)
	}
	if got := e.l.eventState(t.Context(), room{ID: "RINCON_S"}); got != "Refused · polling every 0.05 seconds" {
		t.Errorf("the room's line: %q", got)
	}
	for _, a := range p.asked {
		if a != "SUBSCRIBE "+eventPaths[svcTransport] && a != "SUBSCRIBE "+eventPaths[svcVolume] {
			t.Errorf("a room on its own was asked %s", a)
		}
	}
}

// TestEventsInsteadOfPolling: a room whose player tells of its changes isn't polled, once its events reach SoDeck (the
// first comes with the subscription); when its subscriptions lapse, unanswered, it's polled again.
func TestEventsInsteadOfPolling(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	p, h, _ := newEventPlayer(t)
	p.greet, p.timeout = true, "Second-2"
	e, next, _, _ := startEvents(t, h, "RINCON_K", 50*time.Millisecond)
	next()
	until(t, 2*time.Second, "six subscriptions", func() bool { return p.count("SUBSCRIBE") == 6 })
	quiet := func() bool { // no read in four intervals
		n := p.asks("GetPositionInfo")
		time.Sleep(200 * time.Millisecond)
		return p.asks("GetPositionInfo") == n
	}
	until(t, 2*time.Second, "the polling's end", quiet)
	if got := e.l.eventState(t.Context(), room{ID: "RINCON_K"}); got != "Enabled · live" {
		t.Errorf("the room's line while evented: %q", got)
	}
	// A page that comes now, its own reading newer than the room's latest, gets a reading all the same, at once.
	ch, leave := e.l.follow("RINCON_K", time.Now())
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Error("a page following an evented room got no reading")
	}
	leave()
	p.mu.Lock()
	p.refuse = http.StatusInternalServerError // renewals unanswered, and new subscriptions
	p.mu.Unlock()
	reads := p.asks("GetPositionInfo")
	until(t, 4*time.Second, "the polling again", func() bool { return p.asks("GetPositionInfo") >= reads+3 })
	if got := e.l.eventState(t.Context(), room{ID: "RINCON_K"}); !strings.HasSuffix(got, " · polling every 0.05 seconds") {
		t.Errorf("the room's line once polled again: %q", got)
	}
}

// TestPageReadServesItsStream: a page of a room whose player tells of its changes has it read once, by the page
// itself: with nothing changed since, its stream starts with what the room's watcher has, at no request more. Where
// the page found something else, of which no event came, its stream starts with that, and not with what the watcher
// had, nor with what a read under way as the page asked still finds, begun before.
func TestPageReadServesItsStream(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	p, h, _ := newEventPlayer(t)
	p.greet, p.room.state = true, "PAUSED_PLAYBACK"
	e, next, _, _ := startEvents(t, h, "RINCON_K", 50*time.Millisecond)
	next()
	asked := func() int {
		p.mu.Lock()
		defer p.mu.Unlock()
		n := 0
		for _, c := range p.actions {
			n += c
		}
		return n
	}
	until(t, 5*time.Second, "the polling's end", func() bool {
		e.l.mu.Lock()
		w := e.l.watchers["RINCON_K"]
		read := w.evented && w.heardAt.IsZero() // and what the first events told of is read
		e.l.mu.Unlock()
		n := asked()
		time.Sleep(200 * time.Millisecond)
		return read && asked() == n
	})
	w := newWeb(h, testStore(t), pollDefault)
	w.live = e.l
	stream := func(page string, read func() int64, meanwhile func()) (s liveState, more int) {
		t.Helper()
		began := read()
		before := asked()
		ch, leave := e.l.follow("RINCON_K", time.UnixMilli(began))
		defer leave()
		meanwhile()
		select {
		case b := <-ch:
			if err := json.Unmarshal(b, &s); err != nil {
				t.Fatal(err)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s: the page's stream got no state", page)
		}
		time.Sleep(200 * time.Millisecond)
		return s, asked() - before
	}
	open := func(page string) (liveState, int) {
		t.Helper()
		return stream(page, func() int64 {
			v, _ := w.start(httptest.NewRequest("GET", "/", nil), page, nil)
			return v.Read
		}, func() {})
	}
	for _, page := range []string{"browse", "now", "browse"} {
		if _, more := open(page); more != 0 {
			t.Errorf("%s: a page's stream, nothing changed: %d requests more", page, more)
		}
	}
	p.room.mu.Lock()
	p.room.volume = "31"
	p.room.mu.Unlock()
	if s, more := open("browse"); s.Volume != 31 || more == 0 { // this read has the watcher keep the mode it finds
		t.Errorf("browse, the volume changed meanwhile: %d, %d requests more", s.Volume, more)
	}
	p.room.mu.Lock()
	p.room.mode, p.room.sleep = "SHUFFLE", "0:20:00"
	p.room.mu.Unlock()
	if s, more := open("now"); !s.Shuffle || s.Sleep != 20 || more == 0 {
		t.Errorf("now, shuffle on and a sleep timer set meanwhile: shuffle %v, sleep %d, %d requests more", s.Shuffle, s.Sleep, more)
	}
	if s, more := open("now"); !s.Shuffle || s.Sleep != 20 || more != 0 {
		t.Errorf("now, again: shuffle %v, sleep %d, %d requests more", s.Shuffle, s.Sleep, more)
	}

	// Room settings reads the sleep timer itself: one set since, of which no event came.
	p.room.mu.Lock()
	p.room.sleep = "0:45:00"
	p.room.mu.Unlock()
	began := time.Now().UnixMilli()
	if s, _ := stream("rooms", func() int64 {
		rec := httptest.NewRecorder()
		w.routes().ServeHTTP(rec, httptest.NewRequest("GET", "http://192.168.8.147:8788/rooms", nil))
		if !strings.Contains(rec.Body.String(), "Stops in 45 min") {
			t.Fatalf("Room settings: %d, without the timer", rec.Code)
		}
		return began
	}, func() {}); s.Sleep != 45 {
		t.Errorf("rooms, a sleep timer set meanwhile: %d minutes, want 45", s.Sleep)
	}

	// The watcher's read under way as the page is asked for, which has the volume as it was: it ends before the page
	// asks for its stream, or after.
	for i, volume := range []string{"40", "41"} {
		hold, held := make(chan struct{}), make(chan struct{}, 1)
		p.room.mu.Lock()
		p.room.hold, p.room.held = hold, held
		p.room.mu.Unlock()
		e.l.kick("RINCON_K")
		<-held
		time.Sleep(50 * time.Millisecond) // the rest of that read
		p.room.mu.Lock()
		p.room.volume = volume
		p.room.mu.Unlock()
		if s, _ := stream("browse", func() int64 {
			v, _ := w.start(httptest.NewRequest("GET", "/", nil), "browse", nil)
			if i == 0 {
				close(hold)
				time.Sleep(50 * time.Millisecond)
			}
			return v.Read
		}, func() {
			if i == 1 {
				close(hold)
			}
		}); strconv.Itoa(s.Volume) != volume {
			t.Errorf("a read under way from before, ended %d: volume %d, want %s", i, s.Volume, volume)
		}
	}

	// Room settings finds another sleep timer during the read a page's stream waits for: that read is stale, no event
	// comes, and the stream gets its state all the same.
	hold, held := make(chan struct{}), make(chan struct{}, 1)
	if s, _ := stream("rooms, read again in place", func() int64 {
		p.room.mu.Lock()
		p.room.hold, p.room.held = hold, held
		p.room.mu.Unlock()
		return time.Now().UnixMilli()
	}, func() {
		<-held
		p.room.mu.Lock()
		p.room.sleep = "0:30:00"
		p.room.mu.Unlock()
		w.routes().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "http://192.168.8.147:8788/rooms", nil))
		close(hold)
	}); s.Sleep != 30 {
		t.Errorf("rooms, read again in place as a stream waits: %d minutes, want 30", s.Sleep)
	}
}

// TestMiniPlayerButtons: every page comes with the mini player's buttons as the room allows them, as its stream then
// says, with no request more: grayed out with nothing to play, Stop for a station.
func TestMiniPlayerButtons(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	button := regexp.MustCompile(`<button class="icon[^>]* value="(previous|toggle|next)"[^>]*aria-label="(\w+)"[^>]*>`)
	for _, c := range []struct {
		state, acts, want string
		can               can
	}{
		{"STOPPED", "Set", "", can{}},
		{"PLAYING", "Set, Stop, Play", "Stop ", can{Toggle: true}},
		{"PLAYING", "Set, Stop, Pause, Play, Next, Previous", "Previous Pause Next ", can{Toggle: true, Prev: true, Next: true}},
	} {
		p, h, _ := newEventPlayer(t)
		p.room.state, p.room.acts = c.state, c.acts
		w := newWeb(h, testStore(t), pollDefault)
		rec := httptest.NewRecorder()
		w.routes().ServeHTTP(rec, httptest.NewRequest("GET", "http://192.168.8.147:8788/settings", nil))
		all, on := button.FindAllStringSubmatch(rec.Body.String(), -1), ""
		for _, b := range all {
			if !strings.Contains(b[0], " disabled") {
				on += b[2] + " "
			}
		}
		if len(all) != 3 || on != c.want {
			t.Errorf("%s, %s: %d buttons, on: %q, want %q", c.state, c.acts, len(all), on, c.want)
		}
		ch, leave := w.live.follow("RINCON_K", time.Now())
		var s liveState
		if err := json.Unmarshal(<-ch, &s); err != nil || s.Can.Toggle != c.can.Toggle || s.Can.Prev != c.can.Prev || s.Can.Next != c.can.Next {
			t.Errorf("%s, %s: the stream says %+v, want %+v", c.state, c.acts, s.Can, c.can)
		}
		leave()
	}
}

// TestEventBursts: a burst of events gets one read: a track change's two, 350 ms apart, one once the new track plays;
// a volume dragged in the Sonos app, a few a second rather than one an event; and a change made from Deck in the
// meantime is read at once, not held up by the wait.
func TestEventBursts(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	p, h, _ := newEventPlayer(t)
	e, next, _, _ := startEvents(t, h, "RINCON_K", 10*time.Second) // a poll too slow to matter: events read
	next()
	until(t, 2*time.Second, "six subscriptions", func() bool { return p.count("SUBSCRIBE") == 6 })
	reads := func() int { return p.asks("GetPositionInfo") }
	time.Sleep(eventFloor) // the first read a while ago

	n := reads()
	p.send(t, eventPaths[svcTransport]) // TRANSITIONING
	time.Sleep(350 * time.Millisecond)
	if reads() != n {
		t.Error("read while the new track was still opening")
	}
	p.send(t, eventPaths[svcTransport]) // PLAYING
	time.Sleep(eventSettle)
	if got := reads() - n; got != 1 {
		t.Errorf("a track change's two events: %d reads, want 1", got)
	}

	n = reads()
	for range 20 { // a second's drag
		p.send(t, eventPaths[svcVolume])
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(eventPause + 100*time.Millisecond)
	if got := reads() - n; got < 1 || got > 2 { // once a second (eventFloor)
		t.Errorf("a second's volume drag, 20 events: %d reads, want 1 or 2", got)
	}

	n = reads()
	p.send(t, eventPaths[svcTransport])
	time.Sleep(50 * time.Millisecond)
	e.l.kick("RINCON_K") // Pause tapped in Deck meanwhile
	until(t, 200*time.Millisecond, "the read of a change made from Deck", func() bool { return reads() > n })
}

// TestWhyPolled: a room is polled until each of its subscriptions holds, at its player and the household's,
// unlapsed, and their events reach SoDeck; a room on its own needs no group's volume or queue. Why is said: a refusal
// first, then a subscription without an answer, then events that don't arrive.
func TestWhyPolled(t *testing.T) {
	h := newHousehold()
	h.player = "192.168.8.10:1400"
	e := newEvents(h, newLive(h, pollDefault), "8789")
	room, house := "192.168.8.20:1400", h.player
	why := func(want string, lone bool) {
		t.Helper()
		if got := e.why(room, lone); got != want {
			t.Errorf("why(lone %v) = %q, want %q", lone, got, want)
		}
	}
	why("No answer", false) // nothing subscribed yet
	for i, svc := range []service{svcTransport, svcVolume, svcGroupVolume, svcQueue} {
		e.add(subKey{room, svc}, "uuid:R_sub"+strconv.Itoa(i), time.Hour)
	}
	e.add(subKey{house, svcGrouping}, "uuid:H_sub1", time.Hour)
	e.add(subKey{house, svcContent}, "uuid:H_sub2", time.Hour)
	why("Not arriving", false)
	e.reached[addrOf(room)] = true
	why("Not arriving", false) // the household's player's don't
	e.reached[addrOf(house)] = true
	why("", false)
	why("", true)
	e.subs[subKey{room, svcQueue}].lapsing = true
	why("No answer", false)
	why("", true) // a room on its own has no queue
	e.subs[subKey{room, svcQueue}].lapsing = false
	e.subs[subKey{house, svcContent}].until = time.Now()
	why("No answer", false)
	e.subs[subKey{house, svcContent}].until = time.Now().Add(time.Hour)
	e.drop(e.subs[subKey{room, svcVolume}])
	e.wait(subKey{room, svcVolume}, &statusError{status: http.StatusNotFound})
	e.subs[subKey{room, svcQueue}].lapsing = true
	why("Refused", false) // before the lapsing queue's
	delete(e.waiting, subKey{room, svcVolume})
	e.add(subKey{room, svcVolume}, "uuid:R_sub9", time.Hour)
	e.subs[subKey{room, svcQueue}].lapsing = false
	h.player = "192.168.8.30:1400" // another household's player, not subscribed to yet
	why("No answer", false)
	h.player = ""
	why("", false) // no household's player to subscribe at
}

// TestEventState: a room's About card says its events: on, or why not, and the polling instead. A room a page follows
// as its watcher has them, the room's own last read first; another as its group's player answers a probe.
func TestEventState(t *testing.T) {
	h := newHousehold()
	l := newLive(h, 1500*time.Millisecond)
	x := room{ID: "R", Host: "192.168.8.20:1400", Lone: true}
	state := func(want string) {
		t.Helper()
		if got := l.eventState(t.Context(), x); got != want {
			t.Errorf("eventState = %q, want %q", got, want)
		}
	}
	state("Disabled · polling every 1.5 seconds") // no events at all
	why, asked, probed := "", false, ""
	l.whyPolled = func(host string, lone bool) string {
		asked = host == x.Host && lone
		return why
	}
	l.probe = func(_ context.Context, host string) string {
		probed = host
		return "Refused"
	}
	state("Refused · polling every 1.5 seconds")
	if probed != x.Host || asked {
		t.Errorf("a room no page follows: probed %q, its watcher asked %v", probed, asked)
	}
	l.watchers["R"] = &watcher{latestFor: [2]string{"G", x.Host}, latestLone: true}
	state("Enabled · live")
	if !asked {
		t.Error("a room a page follows: its watcher's player not asked as a room on its own")
	}
	why = "Refused"
	state("Refused · polling every 1.5 seconds")
	l.watchers["R"].latest.Failed = true
	state("No answer · polling every 1.5 seconds")
	l.every = time.Second
	state("No answer · polling every second")
}

// TestProbe: a room no page follows is tried by a subscription to what plays, ended at once: its first event, which
// comes with it, reaching SoDeck or not; refused; or not answered.
func TestProbe(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	p, h, host := newEventPlayer(t)
	e, stop := serveEvents(t, h, newLive(h, pollDefault))
	defer stop()
	again := func() { // past probeKeep
		e.mu.Lock()
		clear(e.probes)
		e.mu.Unlock()
	}
	if got := e.probe(t.Context(), host); got != "Not arriving" {
		t.Errorf("no first event: %q", got)
	}
	p.mu.Lock()
	p.greet = true
	p.mu.Unlock()
	if got := e.probe(t.Context(), host); got != "Not arriving" || p.count("SUBSCRIBE") != 1 {
		t.Errorf("a card opened again within %v: %q after %d subscriptions, want the same answer, from one", probeKeep, got, p.count("SUBSCRIBE"))
	}
	again()
	if got := e.probe(t.Context(), host); got != "" {
		t.Errorf("its first event reaching SoDeck: %q", got)
	}
	until(t, time.Second, "the probes' ends", func() bool { return p.count("UNSUBSCRIBE") == 2 })
	p.mu.Lock()
	p.refuse = http.StatusNotFound
	p.mu.Unlock()
	again()
	if got := e.probe(t.Context(), host); got != "Refused" {
		t.Errorf("refused: %q", got)
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0") // a player that's gone: nothing answers there
	gone := ln.Addr().String()
	ln.Close()
	if got := e.probe(t.Context(), gone); got != "No answer" {
		t.Errorf("gone: %q", got)
	}
}

// TestEventFrom: an event is taken only from the player its subscription is at (an IPv4 address within IPv6 too),
// to SoDeck's path, as a NOTIFY.
func TestEventFrom(t *testing.T) {
	defer swapLAN(netip.Addr.IsPrivate)()
	h := newHousehold()
	e := newEvents(h, newLive(h, pollDefault), "8789")
	e.add(subKey{"192.168.8.10:1400", svcVolume}, "uuid:RINCON_A_sub1", time.Hour)
	e.asking[netip.MustParseAddr("192.168.8.12")] = 1 // a player SoDeck asks for a subscription this moment
	for _, c := range []struct {
		method, path, sid, seq, from string
		want                         int
	}{
		{"NOTIFY", e.path, "uuid:RINCON_A_sub1", "4", "192.168.8.10:50000", http.StatusOK},
		{"NOTIFY", e.path, "uuid:RINCON_A_sub1", "4", "[::ffff:192.168.8.10]:50000", http.StatusOK},
		{"NOTIFY", e.path, "uuid:RINCON_A_sub1", "4", "192.168.8.11:50000", http.StatusPreconditionFailed},
		{"NOTIFY", e.path, "uuid:RINCON_A_sub2", "4", "192.168.8.10:50000", http.StatusPreconditionFailed},
		{"NOTIFY", e.path, "uuid:RINCON_A_sub2", "0", "192.168.8.10:50000", http.StatusPreconditionFailed}, // not asked
		{"NOTIFY", e.path, "uuid:RINCON_C_sub1", "0", "192.168.8.12:50000", http.StatusOK},                 // before its answer
		{"NOTIFY", e.path, "uuid:RINCON_C_sub1", "1", "192.168.8.12:50000", http.StatusOK},
		{"NOTIFY", e.path, "uuid:RINCON_A_sub1", "4", "203.0.113.5:50000", http.StatusNotFound}, // not the home network
		{"NOTIFY", "/", "uuid:RINCON_A_sub1", "4", "192.168.8.10:50000", http.StatusNotFound},
		{"POST", e.path, "uuid:RINCON_A_sub1", "4", "192.168.8.10:50000", http.StatusNotFound},
	} {
		r := httptest.NewRequest(c.method, c.path, strings.NewReader("<e:propertyset/>"))
		r.RemoteAddr = c.from
		r.Header.Set("SID", c.sid)
		r.Header.Set("SEQ", c.seq)
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, r)
		if rec.Code != c.want {
			t.Errorf("%s %s %s from %s: %d, want %d", c.method, c.path, c.sid, c.from, rec.Code, c.want)
		}
	}
	want := map[netip.Addr]bool{netip.MustParseAddr("192.168.8.10"): true, netip.MustParseAddr("192.168.8.12"): true}
	if !maps.Equal(e.reached, want) {
		t.Errorf("reached %v, want %v: from the players alone, to SoDeck's path", e.reached, want)
	}
}

// TestHolds: a subscription holds what its player says, up to what was asked; a TIMEOUT without a number, that.
func TestHolds(t *testing.T) {
	for v, want := range map[string]time.Duration{"Second-600": 10 * time.Minute, "Second-2": 2 * time.Second, "Second-3600": eventFor,
		"Second-86400": eventFor, "infinite": eventFor, "": eventFor, "Second-0": eventFor, "Second--5": eventFor} {
		if got := holds(v); got != want {
			t.Errorf("holds(%q) = %v, want %v", v, got, want)
		}
	}
}

// TestReadUpdate: an update waits when the household's player offers a version a room's player doesn't run, from
// what it knows (CachedOnly), asked with its own version; one it can't say keeps what was known.
func TestReadUpdate(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	p, h, host := newEventPlayer(t)
	_, port, _ := net.SplitHostPort(host)
	state := `<ZoneGroupState><ZoneGroups><ZoneGroup Coordinator="RINCON_A" ID="A:1"><ZoneGroupMember UUID="RINCON_A" ` +
		`Location="http://` + host + `/xml/device_description.xml" ZoneName="Living Room" SoftwareVersion="98.1-83231"/>` +
		`</ZoneGroup><ZoneGroup Coordinator="RINCON_B" ID="B:1"><ZoneGroupMember UUID="RINCON_B" Location="http://` +
		`127.0.0.2:` + port + `/xml/device_description.xml" ZoneName="Kitchen" SoftwareVersion="98.1-83231"/>` +
		`</ZoneGroup></ZoneGroups></ZoneGroupState>`
	topo, err := parseTopology(state)
	if err != nil {
		t.Fatal(err)
	}
	h.topo = topo
	item := func(v string) string {
		return `<UpdateItem xmlns="urn:schemas-rinconnetworks-com:update-1-0" Type="Software" Version="` + v +
			`" UpdateURL="https://update.sonos.com/x" DownloadSize="0"/>`
	}
	for _, c := range []struct {
		offered string
		want    bool
	}{
		{item("98.1-83231"), false},
		{item("99.0-10000"), true},
		{"fail", true}, // kept
		{`<!DOCTYPE x><UpdateItem Version="1"/>`, true},
		{item("98.1-83231"), false},
		{"", false},
	} {
		p.mu.Lock()
		p.offered = c.offered
		p.mu.Unlock()
		h.readUpdate(t.Context())
		if got := h.snapshot(t.Context(), 0).Update; got != c.want {
			t.Errorf("offered %q: update %v, want %v", c.offered, got, c.want)
		}
	}
	if p.version != "98.1-83231" {
		t.Errorf("asked with version %q, want the player's own", p.version)
	}
}

// TestRegrouped: the household's player's event has the grouping read at once; when a read is under way, which may
// have begun before the change, it waits for one more.
func TestRegrouped(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	p, h, _ := newEventPlayer(t)
	h.regrouped(t.Context())
	if n := p.asks("GetZoneGroupState"); n != 1 {
		t.Fatalf("%d reads of the grouping, want 1", n)
	}
	hold := make(chan struct{})
	p.mu.Lock()
	p.hold = hold
	p.mu.Unlock()
	h.mu.Lock()
	h.rereadLocked() // a read under way, held at the player
	h.mu.Unlock()
	until(t, time.Second, "the held read", func() bool { return p.asks("GetZoneGroupState") == 2 })
	done := make(chan struct{})
	go func() {
		h.regrouped(t.Context())
		close(done)
	}()
	time.Sleep(50 * time.Millisecond)
	select {
	case <-done:
		t.Fatal("regrouped returned with the read begun before it still under way")
	default:
	}
	close(hold)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("regrouped didn't return")
	}
	if n := p.asks("GetZoneGroupState"); n != 3 {
		t.Errorf("%d reads of the grouping, want 3: one more after the one under way", n)
	}
	if h.topoTold {
		t.Error("still told of a change after the read that followed it")
	}
}

// TestUpdateLine: where the sidebar's Settings says SoDeck's version, and a phone's Settings page too, an update
// waiting says so, in green.
func TestUpdateLine(t *testing.T) {
	_, app, h := newFakeHouse(t)
	get := func() string {
		r := httptest.NewRequest(http.MethodGet, "http://192.168.8.147:8788/settings", nil)
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, r)
		return rec.Body.String()
	}
	if b := get(); !strings.Contains(b, `<span class="meta">SoDeck `+version+`</span>`) ||
		!strings.Contains(b, `<span class="phone">SoDeck `+version+` · </span>`) || strings.Contains(b, "update") {
		t.Errorf("no update: the version isn't where it goes, or an update is said:\n%s", b)
	}
	h.mu.Lock()
	h.update = true
	h.mu.Unlock()
	if b := get(); !strings.Contains(b, `<span class="meta good">Sonos update available</span>`) ||
		!strings.Contains(b, `<span class="phone"><span class="good">Sonos update available</span> · </span>`) ||
		strings.Contains(b, "SoDeck "+version) {
		t.Errorf("an update waits: it isn't said in place of the version:\n%s", b)
	}
}

// TestLaterReads: an evented room whose read found a track's quality or a station's format still to come is read
// again for it after qualityRetry, up to laterReads times; otherwise only its look at the polling interval.
func TestLaterReads(t *testing.T) {
	l := newLive(newHousehold(), pollDefault)
	now := time.Now()
	for later, want := range map[int]time.Duration{0: pollDefault, 1: qualityRetry, laterReads: qualityRetry, laterReads + 1: pollDefault} {
		w := &watcher{evented: true, later: later}
		if got := l.next(w, now, now); got != want {
			t.Errorf("%d reads with something to come: next in %v, want %v", later, got, want)
		}
	}
}

// TestEventSafe: an evented room is read at the interval once its last read or its queue's counter is eventSafe old,
// each on its own, and the counter asked at its first read and then eventSafe apart: an event lost on the way leaves
// either stale that long at most.
func TestEventSafe(t *testing.T) {
	now := time.Now()
	w := &watcher{evented: true, readAt: now.Add(time.Second - eventSafe), queueAt: now.Add(2*time.Second - eventSafe)}
	if due(w, true, true, now) || !due(w, true, true, now.Add(time.Second)) {
		t.Error("an evented room is read at the interval only once its last read is eventSafe old")
	}
	w.readAt = now.Add(-5 * time.Second) // a read for an event, which asked no counter
	if due(w, true, true, now.Add(time.Second)) || !due(w, true, true, now.Add(2*time.Second)) {
		t.Error("an evented room is read at the interval only once its queue's counter is eventSafe old")
	}
	if !due(w, false, true, now) || !due(w, true, false, now) {
		t.Error("a kick, a nudge or a room that isn't evented is read at once")
	}
	page := make(chan []byte, 1)
	if w.subs = map[chan []byte]time.Time{page: {}}; due(w, true, true, now) {
		t.Error("an evented room is read at the interval though its pages have their state")
	}
	if w.subs[page] = now; !due(w, true, true, now) {
		t.Error("an evented room isn't read at the interval though a page waits for its first state")
	}
	w.nudge = make(chan struct{}, 1)
	if w.stale(); len(w.nudge) != 1 {
		t.Error("a page found the room otherwise, and no read comes at once")
	}

	defer swapLAN(func(netip.Addr) bool { return true })()
	p, h, _ := newEventPlayer(t)
	l := newLive(h, pollDefault)
	browses := func() int {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.actions["Browse"]
	}
	w = &watcher{room: "RINCON_K", evented: true}
	l.poll(w)
	if w.latest.Queue != "7" || browses() != 1 {
		t.Fatalf("first read: queue %q after %d asks, want 7 after 1", w.latest.Queue, browses())
	}
	l.poll(w)
	if browses() != 1 {
		t.Error("the queue's counter asked again before eventSafe, without its event")
	}
	w.queueAt = w.queueAt.Add(-eventSafe)
	l.poll(w)
	if browses() != 2 {
		t.Error("the queue's counter not asked again after eventSafe")
	}
}

// TestLoneQueueHeard: a room on its own (SoPlay) has no queue's event, so its event of what plays has the queue's
// counter asked too, as a track taken out or the queue cleared there tells of it so alone; its volume's event doesn't,
// and a speaker's event of what plays doesn't either, as its queue has an event of its own.
func TestLoneQueueHeard(t *testing.T) {
	l := newLive(newHousehold(), pollDefault)
	lone := &watcher{latestFor: [2]string{"P", "192.168.8.101:1400"}, latestLone: true}
	speaker := &watcher{latestFor: [2]string{"K", "192.168.8.10:1400"}}
	l.watchers["P"], l.watchers["K"] = lone, speaker
	l.heard(lone.latestFor[1], false, false, eventPause)
	if lone.queueAsked {
		t.Error("a room on its own's volume event asked its queue's counter")
	}
	l.heard(lone.latestFor[1], true, false, eventSettle)
	l.heard(speaker.latestFor[1], true, false, eventSettle)
	if !lone.queueAsked {
		t.Error("a room on its own's event of what plays didn't ask its queue's counter")
	}
	if speaker.queueAsked {
		t.Error("a speaker's event of what plays asked its queue's counter, which has an event of its own")
	}
}

// TestLoneQueueRetry: a queue's counter that can't be read after an event is asked once more at the next look, not
// eventSafe later; one more failure waits for that as before.
func TestLoneQueueRetry(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	p, h, host := newEventPlayer(t)
	h.topo, h.player = topology{}, ""
	const id = "RINCON_PHONE"
	h.lone = []room{{ID: id, Name: "Phone", Own: host}}
	l := newLive(h, pollDefault)
	e := newEvents(h, l, "8789")
	w := &watcher{room: id, evented: true}
	l.watchers[id] = w
	l.poll(w)
	if w.latest.Queue != "7" {
		t.Fatalf("first counter: %q, want 7", w.latest.Queue)
	}
	setRev := func(rev string) {
		p.mu.Lock()
		p.queue = rev
		p.mu.Unlock()
	}
	pollDue := func() bool {
		w.readAt = time.Now()
		return due(w, true, true, w.readAt)
	}
	setRev("") // the counter can't be read at the read the event asked for
	e.told(subKey{host, svcTransport})
	l.poll(w)
	if w.latest.Queue != "7" || !pollDue() {
		t.Fatalf("a failed read: counter %q, want 7 and one more try", w.latest.Queue)
	}
	setRev("8")
	l.poll(w)
	if w.latest.Queue != "8" || pollDue() {
		t.Fatalf("the try again: counter %q, want 8 and no more", w.latest.Queue)
	}
	setRev("")
	e.told(subKey{host, svcTransport})
	l.poll(w)
	l.poll(w)
	if w.latest.Queue != "8" || pollDue() {
		t.Fatalf("two failures: counter %q, want 8 and no more tries", w.latest.Queue)
	}
}

// TestLost: a read of a room that went unanswered lets its player's subscriptions go, as it may have started anew and
// forgotten them, and has them asked for again; another player's stay.
func TestLost(t *testing.T) {
	h := newHousehold()
	e := newEvents(h, newLive(h, pollDefault), "8789")
	e.add(subKey{"192.168.8.10:1400", svcTransport}, "uuid:A_sub1", time.Hour)
	e.add(subKey{"192.168.8.10:1400", svcVolume}, "uuid:A_sub2", time.Hour)
	e.add(subKey{"192.168.8.11:1400", svcTransport}, "uuid:B_sub1", time.Hour)
	e.l.lost("192.168.8.10:1400")
	if len(e.subs) != 1 || len(e.bySID) != 1 || e.subs[subKey{"192.168.8.11:1400", svcTransport}] == nil {
		t.Errorf("after a read went unanswered: %v", e.subs)
	}
	select {
	case <-e.poke:
	default:
		t.Error("the subscriptions weren't looked over")
	}
}

// TestSharedRead: the watchers of a group's rooms, nudged by one event, share a read of the group begun after it
// was asked for; one begun before isn't theirs.
func TestSharedRead(t *testing.T) {
	l := newLive(newHousehold(), pollDefault)
	from := [2]string{"RINCON_K:1", "192.168.8.10:1400"}
	var reads atomic.Int32
	release := make(chan struct{})
	read := func() nowPlaying { reads.Add(1); <-release; return nowPlaying{Title: "Shared"} }
	asked := time.Now()
	got := make(chan nowPlaying, 2)
	go func() { got <- l.shared(from, asked, read) }()
	until(t, time.Second, "the first read", func() bool { return reads.Load() == 1 })
	go func() { got <- l.shared(from, asked, read) }() // asked before the first began: it's answered by it
	time.Sleep(20 * time.Millisecond)
	close(release)
	for range 2 {
		if n := <-got; n.Title != "Shared" {
			t.Errorf("read %+v", n)
		}
	}
	if n := reads.Load(); n != 1 {
		t.Errorf("%d reads for one event, want 1", n)
	}
	release = make(chan struct{})
	close(release)
	l.shared(from, time.Now(), read) // nothing under way: its own
	if n := reads.Load(); n != 2 {
		t.Errorf("%d reads, want 2", n)
	}
}
