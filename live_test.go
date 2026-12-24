package main

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeRoom answers what a poll asks a speaker: the play state, the position, the volume, mute and play mode.
type fakeRoom struct {
	mu      sync.Mutex
	state   string
	elapsed string
	volume  string
	asked   int
	place   string // the newer API's playback reply for group RINCON_K:1; "": no such API
	mode    string // the play mode; "": NORMAL
	sleep   string // what the sleep timer has left; "": none runs
	acts    string // the transport actions; "": not told
	// hold, when set, keeps the next position read under way, its place already taken, till it's closed; held says
	// when that read came.
	hold, held chan struct{}
}

func (f *fakeRoom) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	io.ReadAll(r.Body)
	if strings.HasPrefix(r.URL.Path, "/api/") {
		f.mu.Lock()
		place := f.place
		f.mu.Unlock()
		if place == "" || r.URL.Path != "/api/v1/groups/RINCON_K:1/playback" {
			http.NotFound(rw, r)
			return
		}
		rw.Write([]byte(place))
		return
	}
	action := strings.TrimSuffix(strings.SplitN(r.Header.Get("SOAPACTION"), "#", 2)[1], `"`)
	service := strings.TrimPrefix(strings.SplitN(r.Header.Get("SOAPACTION"), "#", 2)[0], `"`)
	f.mu.Lock()
	f.asked++
	out := map[string]string{
		"GetTransportInfo":               "<CurrentTransportState>" + f.state + "</CurrentTransportState>",
		"GetPositionInfo":                "<Track>1</Track><TrackMetaData></TrackMetaData><TrackDuration>0:05:00</TrackDuration><RelTime>" + f.elapsed + "</RelTime><TrackURI>http://192.168.8.2:9790/a.flac</TrackURI>",
		"GetVolume":                      "<CurrentVolume>" + f.volume + "</CurrentVolume>",
		"GetMute":                        "<CurrentMute>0</CurrentMute>",
		"GetTransportSettings":           "<PlayMode>" + cmp.Or(f.mode, "NORMAL") + "</PlayMode>",
		"GetCurrentTransportActions":     "<Actions>" + f.acts + "</Actions>",
		"GetRemainingSleepTimerDuration": "<RemainingSleepTimerDuration>" + f.sleep + "</RemainingSleepTimerDuration>",
	}[action]
	if action == "GetZoneGroupAttributes" && f.place != "" {
		out = "<CurrentZoneGroupID>RINCON_K:1</CurrentZoneGroupID>"
	}
	var hold, held chan struct{}
	if action == "GetPositionInfo" && f.hold != nil {
		hold, held, f.hold = f.hold, f.held, nil
	}
	f.mu.Unlock()
	if hold != nil {
		held <- struct{}{}
		<-hold
	}
	rw.Write([]byte(envelope + "<u:" + action + `Response xmlns:u="` + service + `">` + out + "</u:" + action +
		"Response></s:Body></s:Envelope>"))
}

// TestExactPlace: a Sonos room's place comes to the millisecond from the newer API, where it's the same queue item and
// agrees with the whole seconds read beside it; else, as for a room on its own, the whole seconds alone (ms -1).
func TestExactPlace(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	f := &fakeRoom{state: "PLAYING", elapsed: "0:01:01", volume: "20"}
	srv := httptest.NewServer(f)
	defer srv.Close()
	host := srv.Listener.Addr().String()
	k := room{ID: "RINCON_K", Name: "Kitchen", Host: host, Own: host, Players: []string{host}}
	for _, c := range []struct {
		place string
		lone  bool
		ms    int
	}{
		{`{"itemId":"1","positionMillis":61734}`, false, 61734},
		{`{"itemId":"2","positionMillis":61734}`, false, -1}, // another track's: a skip between the reads
		{`{"itemId":"1","positionMillis":75000}`, false, -1}, // far from the whole seconds
		{`{"itemId":"1","positionMillis":61734}`, true, -1},  // a room on its own isn't asked
	} {
		f.mu.Lock()
		f.place = c.place
		f.mu.Unlock()
		k.Lone = c.lone
		n := readNow(t.Context(), k, nil, "", true, &slow{}) // as a watcher reads it: a page shows whole seconds
		if s := stateOf(n); n.Failed || s.Ms != c.ms || s.Elapsed != 61 {
			t.Errorf("%s (lone %v): ms %d elapsed %d, want %d 61", c.place, c.lone, s.Ms, s.Elapsed, c.ms)
		}
	}
	if got := moveOnMs(61734, 300, 1500*time.Millisecond); got != 63234 {
		t.Errorf("moved on to %d", got)
	}
	if got := moveOnMs(-1, 300, time.Second); got != -1 {
		t.Errorf("none moved on to %d", got)
	}
}

// TestLive follows a room: the page gets its state at once, a change (here the volume) when the room is next asked,
// nothing while only the position moves on by playing, and the room isn't asked once no page follows it.
func TestLive(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	f := &fakeRoom{state: "PLAYING", elapsed: "0:01:00", volume: "20"}
	srv := httptest.NewServer(f)
	defer srv.Close()
	host := srv.Listener.Addr().String()
	h := newHousehold()
	close(h.ready)
	k := room{ID: "RINCON_K", Name: "Kitchen", Host: host, Own: host, Players: []string{host}}
	h.topo, h.topoAt = topology{Groups: []room{k}, Rooms: []room{k}, GroupOf: map[string]string{k.ID: k.ID}}, time.Now()
	l := newLive(h, 100*time.Millisecond)

	ch, done := l.follow(k.ID, time.Time{})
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
	if s := next(); s.Room != "Kitchen" || !s.Playing || s.Elapsed != 60 || s.Length != 300 || s.Volume != 20 {
		t.Fatalf("first state %+v", s)
	}
	select { // the position moves on, 0.1 s a poll, as playing does: nothing to say
	case b := <-ch:
		t.Fatalf("a state while nothing changed: %s", b)
	case <-time.After(350 * time.Millisecond):
	}
	f.mu.Lock()
	f.volume = "35"
	f.mu.Unlock()
	if s := next(); s.Volume != 35 {
		t.Errorf("after the volume changed: %+v", s)
	}
	f.mu.Lock()
	f.elapsed = "0:04:00" // a seek elsewhere
	f.mu.Unlock()
	if s := next(); s.Elapsed != 240 {
		t.Errorf("after a seek: %+v", s)
	}

	done()
	time.Sleep(250 * time.Millisecond) // the watcher sees no page left at its next poll, and stops
	f.mu.Lock()
	n := f.asked
	f.mu.Unlock()
	time.Sleep(300 * time.Millisecond)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.asked != n {
		t.Errorf("the room was asked %d more times with no page following it", f.asked-n)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.watchers) != 0 {
		t.Errorf("%d watchers left", len(l.watchers))
	}
}

// TestLiveJoinsNow: a page that starts following a room another page follows gets where its track is now, not where
// it was at the last state sent: the latest read, though playing on sent nothing, its place moved on since.
func TestLiveJoinsNow(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	f := &fakeRoom{state: "PLAYING", elapsed: "0:00:10", volume: "20"}
	srv := httptest.NewServer(f)
	defer srv.Close()
	host := srv.Listener.Addr().String()
	h := newHousehold()
	k := room{ID: "RINCON_K", Name: "Kitchen", Host: host, Own: host, Players: []string{host}}
	h.topo, h.topoAt = topology{Groups: []room{k}, Rooms: []room{k}, GroupOf: map[string]string{k.ID: k.ID}}, time.Now()
	l := newLive(h, pollDefault)
	first := make(chan []byte, 1)
	w := &watcher{room: k.ID, subs: map[chan []byte]time.Time{first: {}}}
	l.watchers[k.ID] = w
	l.poll(w)
	if len(first) != 1 {
		t.Fatal("the first read sent nothing")
	}
	<-first
	// Half a minute on, the track played on: 40s in, as foreseen, so nothing is sent.
	w.at = w.at.Add(-30 * time.Second)
	f.mu.Lock()
	f.elapsed = "0:00:40"
	f.mu.Unlock()
	l.poll(w)
	if len(first) != 0 {
		t.Fatalf("sent while only the place moved on by playing: %s", <-first)
	}
	joined := func() int {
		t.Helper()
		ch, done := l.follow(k.ID, time.Time{})
		defer done()
		var s liveState
		select {
		case b := <-ch:
			if err := json.Unmarshal(b, &s); err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatal("a page joining got no state")
		}
		return s.Elapsed
	}
	if got := joined(); got != 40 {
		t.Errorf("a page joining: %ds in; want 40, not the 10 last sent", got)
	}
	l.mu.Lock()
	w.latestAt = w.latestAt.Add(-5 * time.Second) // the next read isn't due yet: 5s on
	l.mu.Unlock()
	if got := joined(); got != 45 {
		t.Errorf("a page joining 5s after the read: %ds in; want 45", got)
	}
	// A page read after the stream's last reading: that one would only set it back.
	l.mu.Lock()
	at := w.latestBegan
	l.mu.Unlock()
	ch, done := l.follow(k.ID, at.Add(time.Millisecond))
	if len(ch) != 0 {
		t.Errorf("a page newer than the stream's reading got it: %s", <-ch)
	}
	time.Sleep(2 * time.Millisecond) // past the page's own reading, which the polls so far may have been quicker than
	l.poll(w)                        // nothing changed: the page that has no state gets this reading all the same, the others nothing
	if len(ch) != 1 {
		t.Error("a page waiting for its first state didn't get the next reading")
	}
	if len(first) != 0 {
		t.Errorf("a page that has the state got it again: %s", <-first)
	}
	done()
	ch, done = l.follow(k.ID, at.Add(-time.Millisecond))
	if len(ch) != 1 {
		t.Error("a page older than the stream's reading didn't get it")
	}
	done()
}

// TestKickSends: after a change made from Deck (kick), the room's state goes out though only its place moved within
// the drift, as after a 2s seek while paused, the old place having gone out with a Mute say; a read under way when
// the kick came, with the old place, doesn't stand for it. Without a kick, such a move says nothing.
func TestKickSends(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	f := &fakeRoom{state: "PAUSED_PLAYBACK", elapsed: "0:00:20", volume: "20"}
	srv := httptest.NewServer(f)
	defer srv.Close()
	host := srv.Listener.Addr().String()
	h := newHousehold()
	close(h.ready)
	k := room{ID: "RINCON_K", Name: "Kitchen", Host: host, Own: host, Players: []string{host}}
	h.topo, h.topoAt = topology{Groups: []room{k}, Rooms: []room{k}, GroupOf: map[string]string{k.ID: k.ID}}, time.Now()
	l := newLive(h, 100*time.Millisecond)
	ch, done := l.follow(k.ID, time.Time{})
	defer done()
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
	quiet := func(why string) {
		t.Helper()
		select {
		case b := <-ch:
			t.Fatalf("%s: a state came: %s", why, b)
		case <-time.After(350 * time.Millisecond):
		}
	}
	if s := next(); s.Elapsed != 20 {
		t.Fatalf("first state %+v", s)
	}
	f.mu.Lock()
	f.hold, f.held = make(chan struct{}), make(chan struct{})
	hold, held := f.hold, f.held
	f.mu.Unlock()
	<-held // a read under way, with 20
	f.mu.Lock()
	f.elapsed = "0:00:22" // the seek, from Deck
	f.mu.Unlock()
	l.kick(k.ID)
	close(hold) // the read under way ends with its 20: nothing to say
	if s := next(); s.Elapsed != 22 {
		t.Errorf("the kick's read: %+v, want 22", s)
	}
	f.mu.Lock()
	f.elapsed = "0:00:24" // moved 2s elsewhere, no kick: within the drift
	f.mu.Unlock()
	quiet("a 2s move without a kick")
}

// TestPinnedRoom: a page read again in place (X-Deck-Room) and its stream (?room=) keep to the page's own room,
// whatever another tab chose for the device since; a stream for a room that's gone ends at once.
func TestPinnedRoom(t *testing.T) {
	a := room{ID: "RINCON_A", Name: "Kitchen"}
	b := room{ID: "RINCON_B", Name: "Living Room"}
	h := newHousehold()
	close(h.ready)
	h.topo = topology{Groups: []room{a, b}, Rooms: []room{a, b}, GroupOf: map[string]string{a.ID: a.ID, b.ID: b.ID}}
	h.topoAt = time.Now()
	w := newWeb(h, testStore(t), pollDefault)
	r := httptest.NewRequest(http.MethodGet, "/queue", nil)
	r.AddCookie(&http.Cookie{Name: "room", Value: b.ID})
	r.Header.Set("X-Deck-Room", a.ID)
	if _, id, ok := chosenGroup(r, h.snapshot(r.Context(), lanDeadline)); !ok || id != a.ID {
		t.Fatalf("read again in place: %q, want %q", id, a.ID)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // a stream that fell back to the cookie would end at once too, with 200: told apart by the code
	r = httptest.NewRequestWithContext(ctx, http.MethodGet, "/events?room=RINCON_GONE", nil)
	r.AddCookie(&http.Cookie{Name: "room", Value: b.ID})
	rec := httptest.NewRecorder()
	w.events(rec, r)
	if rec.Code != http.StatusNoContent {
		t.Errorf("a stream for a room that's gone: %d, want 204", rec.Code)
	}
}

// TestRoomGone: a room that leaves the household while a page follows it is said gone, once, so the page comes anew
// with the rooms there are, rather than keeping the room's last state.
func TestRoomGone(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	f := &fakeRoom{state: "PLAYING", elapsed: "0:01:00", volume: "20"}
	srv := httptest.NewServer(f)
	defer srv.Close()
	host := srv.Listener.Addr().String()
	h := newHousehold()
	close(h.ready)
	k := room{ID: "RINCON_K", Name: "Kitchen", Host: host, Own: host, Players: []string{host}}
	b := room{ID: "RINCON_B", Name: "Living Room", Host: host, Own: host, Players: []string{host}}
	h.topo, h.topoAt = topology{Groups: []room{k, b}, Rooms: []room{k, b},
		GroupOf: map[string]string{k.ID: k.ID, b.ID: b.ID}}, time.Now()
	l := newLive(h, 100*time.Millisecond)
	ch, done := l.follow(k.ID, time.Time{})
	defer done()
	next := func() (liveState, bool) {
		select {
		case m := <-ch:
			var s liveState
			if err := json.Unmarshal(m, &s); err != nil {
				t.Fatal(err)
			}
			return s, true
		case <-time.After(500 * time.Millisecond):
			return liveState{}, false
		}
	}
	if s, ok := next(); !ok || s.Gone || s.Room != "Kitchen" {
		t.Fatalf("first state %+v", s)
	}
	h.mu.Lock()
	h.topo = topology{Groups: []room{b}, Rooms: []room{b}, GroupOf: map[string]string{b.ID: b.ID}}
	h.mu.Unlock()
	if s, ok := next(); !ok || !s.Gone || s.Groups != h.topo.groupsKey() {
		t.Fatalf("after the room left: %+v", s)
	}
	if s, ok := next(); ok {
		t.Errorf("said again: %+v", s)
	}
}

// TestStreamAfterStart: a page asking for its room's stream right after Deck starts (an update) waits for the rooms
// to be found, however long the first search takes (here longer than a page waits for it), rather than being told
// its room is gone, which would bring it anew.
func TestStreamAfterStart(t *testing.T) {
	t.Parallel()
	a := room{ID: "RINCON_A", Name: "Kitchen"}
	h := newHousehold() // not searched yet: no rooms
	w := newWeb(h, testStore(t), pollDefault)
	go func() {
		time.Sleep(firstWait + 300*time.Millisecond)
		h.mu.Lock()
		h.topo = topology{Groups: []room{a}, Rooms: []room{a}, GroupOf: map[string]string{a.ID: a.ID}}
		h.topoAt = time.Now()
		h.mu.Unlock()
		close(h.ready)
	}()
	ctx, cancel := context.WithTimeout(t.Context(), firstWait+800*time.Millisecond)
	defer cancel()
	rec := httptest.NewRecorder()
	w.events(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/events?room="+a.ID, nil))
	if ct := rec.Header().Get("Content-Type"); rec.Code != http.StatusOK || ct != "text/event-stream" {
		t.Errorf("a stream asked for before the first search: %d %q, want 200, a stream", rec.Code, ct)
	}
}

// tvRoom is a soundbar playing its TV input, the TV sending code: what Now Playing reads of it.
type tvRoom struct {
	code   string
	zoneAt atomic.Int32 // GetZoneInfo asked
}

func (f *tvRoom) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	io.ReadAll(r.Body)
	service, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
	out := map[string]string{
		"GetTransportInfo":           "<CurrentTransportState>PLAYING</CurrentTransportState>",
		"GetPositionInfo":            "<Track>0</Track><TrackMetaData></TrackMetaData><TrackDuration>0:00:00</TrackDuration><RelTime>0:00:00</RelTime><TrackURI>x-sonos-htastream:RINCON_L:spdif</TrackURI>",
		"GetVolume":                  "<CurrentVolume>20</CurrentVolume>",
		"GetMute":                    "<CurrentMute>0</CurrentMute>",
		"GetTransportSettings":       "<PlayMode>NORMAL</PlayMode>",
		"GetZoneInfo":                "<SerialNumber>x</SerialNumber><HTAudioIn>" + f.code + "</HTAudioIn>",
		"GetCurrentTransportActions": "<Actions>Set, Play</Actions>",
	}[action]
	if action == "GetZoneInfo" {
		f.zoneAt.Add(1)
	}
	rw.Write([]byte(envelope + "<u:" + action + `Response xmlns:u="` + service + `">` + out + "</u:" + action +
		"Response></s:Body></s:Envelope>"))
}

// TestTVNow: a soundbar on its TV input shows TV, its input (HDMI) and the format the TV sends; asked only for the
// full state, as Now Playing's.
func TestTVNow(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	f := &tvRoom{code: "63"}
	srv := httptest.NewServer(f)
	defer srv.Close()
	host := srv.Listener.Addr().String()
	g := room{ID: "RINCON_L", Name: "Living Room", Host: host, Own: host}
	if n := readNow(t.Context(), g, nil, "Beam Ultra", true, nil); n.Title != "TV" || n.Source != "HDMI" ||
		n.Format != "Dolby Atmos (MAT)" || n.Lossless || n.Can != (can{}) {
		t.Errorf("TV: %q, %q, %q, lossless %v, can %+v", n.Title, n.Source, n.Format, n.Lossless, n.Can)
	}
	asked := f.zoneAt.Load()
	n := readNow(t.Context(), g, nil, "Beam Ultra", false, nil)
	if n.Format != "" || f.zoneAt.Load() != asked || n.Can != (can{}) {
		t.Errorf("not the full state: format %q, zone info asked %d more, can %+v", n.Format, f.zoneAt.Load()-asked, n.Can)
	}
}

// TestStarting: a track the speaker is still opening (TRANSITIONING) plays, Pause on its button, but its pages hold
// the bar where it is: Starting goes with the state; once it plays, not.
func TestStarting(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	var state atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body)
		service, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
		out := map[string]string{
			"GetTransportInfo": "<CurrentTransportState>" + state.Load().(string) + "</CurrentTransportState>",
			"GetPositionInfo": "<Track>2</Track><TrackMetaData></TrackMetaData><TrackDuration>0:00:30</TrackDuration>" +
				"<RelTime>0:00:00</RelTime><TrackURI>x-sonos-http:track%3a1%3a5.mp3?sid=31&amp;flags=8232&amp;sn=6</TrackURI>",
		}[action]
		rw.Write([]byte(envelope + "<u:" + action + `Response xmlns:u="` + service + `">` + out + "</u:" + action +
			"Response></s:Body></s:Envelope>"))
	}))
	defer srv.Close()
	host := srv.Listener.Addr().String()
	g := room{ID: "RINCON_L", Name: "Living Room", Host: host, Own: host}
	for st, want := range map[string]bool{"TRANSITIONING": true, "PLAYING": false} {
		state.Store(st)
		s := stateOf(readNow(t.Context(), g, nil, "Beam Ultra", false, nil))
		if !s.Playing || s.Starting != want || s.Length != 30 {
			t.Errorf("%s: playing %v, starting %v, length %d", st, s.Playing, s.Starting, s.Length)
		}
		if b, _ := json.Marshal(s); !strings.Contains(string(b), `"starting":`+strconv.FormatBool(want)) {
			t.Errorf("%s: the page isn't told: %s", st, b)
		}
	}
}

// TestOpens: after a Next or Previous, the read that answers it holds the bar of the track it finds at 0:00, as the
// speaker says it plays a moment before it opens it; the room is read again eventPause later, evented or not, and
// the bar moves once a read finds the track playing.
func TestOpens(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	f := &fakeRoom{state: "PLAYING", elapsed: "0:00:00", volume: "20"}
	srv := httptest.NewServer(f)
	defer srv.Close()
	host := srv.Listener.Addr().String()
	h := newHousehold()
	k := room{ID: "RINCON_K", Name: "Kitchen", Host: host, Own: host, Players: []string{host}}
	h.topo, h.topoAt = topology{Groups: []room{k}, Rooms: []room{k}, GroupOf: map[string]string{k.ID: k.ID}}, time.Now()
	l := newLive(h, pollDefault)
	w := &watcher{room: k.ID, subs: map[chan []byte]time.Time{}, evented: true}
	l.watchers[k.ID] = w
	l.opens(k.ID)
	l.poll(w)
	now := time.Now()
	if !w.latest.Starting || !stillOpening(w) || !due(w, true, true, now) || l.next(w, now, now) > eventPause {
		t.Errorf("after Next: starting %v, read again in %v", w.latest.Starting, l.next(w, now, now))
	}
	l.mu.Lock()
	w.latestAt = w.latestAt.Add(-1200 * time.Millisecond) // a page opened a while after that read: held there too
	l.mu.Unlock()
	if n, ok := l.known(k.ID, k); !ok || !n.Starting || n.Elapsed != 0 {
		t.Errorf("a page opened after Next: starting %v at %d s", n.Starting, n.Elapsed)
	}
	l.poll(w)                      // the next read: playing, its bar moves
	w.readAt, w.queueAt = now, now // read lately, its counter too: a look at the interval alone reads nothing
	if w.latest.Starting || stillOpening(w) || due(w, true, true, now) {
		t.Errorf("playing: starting %v", w.latest.Starting)
	}
	f.mu.Lock()
	f.state = "TRANSITIONING"
	f.mu.Unlock()
	l.poll(w) // a speaker that says it opens the track holds it all the same
	if !w.latest.Starting || !stillOpening(w) {
		t.Errorf("opening: starting %v", w.latest.Starting)
	}
	// Its events wait for no second since the last read: it's read again eventPause after that.
	w.kick, w.nudge = make(chan struct{}, 1), make(chan struct{}, 1)
	w.readAt, w.heardAt, w.pause = time.Now(), time.Now(), eventSettle
	l.settle(w)
	if took := time.Since(w.readAt); took < eventPause-50*time.Millisecond || took > eventSettle {
		t.Errorf("opening: read %v after the last, want about %v", took, eventPause)
	}
}

// TestCan: what the buttons may do follows what the speaker takes now: a queue's track every one, the first track
// Previous by its start; a list not given or empty, every one, as before.
func TestCan(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	acts := ""
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body)
		service, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
		out := map[string]string{
			"GetTransportInfo":           "<CurrentTransportState>PLAYING</CurrentTransportState>",
			"GetPositionInfo":            "<Track>1</Track><TrackMetaData></TrackMetaData><TrackDuration>0:05:00</TrackDuration><RelTime>0:00:02</RelTime><TrackURI>http://192.168.8.2:9790/a.flac</TrackURI>",
			"GetTransportSettings":       "<PlayMode>NORMAL</PlayMode>",
			"GetCurrentTransportActions": "<Actions>" + acts + "</Actions>",
		}[action]
		rw.Write([]byte(envelope + "<u:" + action + `Response xmlns:u="` + service + `">` + out + "</u:" + action +
			"Response></s:Body></s:Envelope>"))
	}))
	defer srv.Close()
	g := room{ID: "RINCON_K", Name: "Kitchen", Host: srv.Listener.Addr().String(), Own: srv.Listener.Addr().String()}
	for _, c := range []struct {
		acts string
		want can
	}{
		{"Set, Stop, Pause, Play, X_DLNA_SeekTime, Next, X_DLNA_SeekTrackNr", can{true, true, true, true, true}},
		{"Set, Stop, Pause, Play", can{true, false, false, false, true}},
		{"Set, Stop, Play, X_DLNA_SeekTime", can{true, true, false, true, true}}, // a stream that stops, not pauses
		{"Set, Play", can{false, false, false, false, true}},
		{"", canAll},
		{", ,", canAll}, // commas alone: none, as an empty list
	} {
		acts = c.acts
		stops := c.acts == "Set, Stop, Play, X_DLNA_SeekTime"
		if n := readNow(t.Context(), g, nil, "Era 300", true, nil); n.Can != c.want || n.StopOnly != stops {
			t.Errorf("%q: %+v, stop-only %v; want %+v, %v", c.acts, n.Can, n.StopOnly, c.want, stops)
		}
	}
}

// TestNextRead: a room is asked again at the polling interval, or a second after its playing track should end when
// that's sooner; paused, without a length, or past the end, at the interval.
func TestNextRead(t *testing.T) {
	l := newLive(nil, 5*time.Second)
	read := time.Now()
	for name, c := range map[string]struct {
		was   liveState
		since time.Duration // from the read to now
		want  time.Duration
	}{
		"long track":        {liveState{Playing: true, Elapsed: 10, Length: 200}, 0, 5 * time.Second},
		"ends in 3s":        {liveState{Playing: true, Elapsed: 197, Length: 200}, 0, 4 * time.Second},
		"ends in 3s, 1s on": {liveState{Playing: true, Elapsed: 197, Length: 200}, time.Second, 3 * time.Second},
		"at its end":        {liveState{Playing: true, Elapsed: 200, Length: 200}, 0, time.Second},
		"paused":            {liveState{Elapsed: 197, Length: 200}, 0, 5 * time.Second},
		"no length":         {liveState{Playing: true, Elapsed: 30}, 0, 5 * time.Second},
		"past its end":      {liveState{Playing: true, Elapsed: 199, Length: 200}, 3 * time.Second, 5 * time.Second},
	} {
		w := &watcher{was: c.was, at: read}
		now := read.Add(c.since)
		if got := l.next(w, now, now); got != c.want {
			t.Errorf("%s: next read in %v, want %v", name, got, c.want)
		}
	}
}

// TestPollingBudget: the interval counts from the start of a read, so a read's own time comes off the wait, and one
// that took the whole interval or longer is followed at once (never overlapping).
func TestPollingBudget(t *testing.T) {
	l := newLive(nil, 5*time.Second)
	started := time.Now()
	for _, c := range []struct {
		read, want time.Duration
	}{
		{2 * time.Second, 3 * time.Second},
		{5 * time.Second, 0},
		{8 * time.Second, 0},
	} {
		now := started.Add(c.read)
		w := &watcher{was: liveState{Playing: true, Elapsed: 10, Length: 200}, at: now}
		if got := l.next(w, started, now); got != c.want {
			t.Errorf("after a %v read: wait %v, want %v", c.read, got, c.want)
		}
	}
}

// TestToggleLabel: Play/Pause says what it does: Play, Pause, or Stop for what takes Stop but not Pause.
func TestToggleLabel(t *testing.T) {
	tpl := newWeb(newHousehold(), testStore(t), pollDefault).tpl
	for _, c := range []struct {
		n    nowPlaying
		want string
	}{
		{nowPlaying{Can: canAll}, `aria-label="Play"`},
		{nowPlaying{Playing: true, Can: canAll}, `aria-label="Pause"`},
		{nowPlaying{Playing: true, StopOnly: true, Can: canAll}, `stop-only" name="do" value="toggle" title="Stop · Space" aria-label="Stop"`},
	} {
		var b strings.Builder
		if err := tpl.ExecuteTemplate(&b, "toggle", c.n); err != nil || !strings.Contains(b.String(), c.want) {
			t.Errorf("%+v: %s %v, want %s", c.n, b.String(), err, c.want)
		}
	}
}

// A room on its own's output line, below the format's: the output's rate, green at the track's own and in the warning
// color when it resamples, then in the warning color how many times it ran out of sound, and last the name of what it
// plays to in the line's own color, with the dots between the parts; the count alone when the output tells no rate;
// no line when there is none.
func TestOutputLineHasTheUnderrunCount(t *testing.T) {
	tpl := newWeb(newHousehold(), testStore(t), pollDefault).tpl
	for _, c := range []struct {
		n    nowPlaying
		want string
	}{
		{nowPlaying{Source: "MinimServer", Format: "FLAC", Output: "Direct 96 kHz", OutputName: "Cayin RU7", OutputDry: "2 underruns"},
			`<span>FLAC</span></p>` + "\n" + `<p class="meta dev"><span class="good">Direct 96 kHz</span><span> · </span>` +
				`<span class="warn">2 underruns</span><span> · Cayin RU7</span></p>`},
		{nowPlaying{Source: "MinimServer", Format: "FLAC", OutputDry: "1 underrun"},
			`<span class="good"></span><span></span><span class="warn">1 underrun</span><span></span></p>`},
		{nowPlaying{Source: "MinimServer", Format: "FLAC"}, `<p class="meta dev" hidden>`},
		{nowPlaying{Source: "MinimServer", Format: "FLAC", Output: "Output 44.1 kHz"},
			`<span class="good">Output 44.1 kHz</span><span></span><span class="warn"></span><span></span></p>`},
		{nowPlaying{Source: "MinimServer", Format: "FLAC", Output: "Output 48 kHz", OutputWarn: true, OutputName: "Cayin RU7"},
			`<span class="warn">Output 48 kHz</span><span></span><span class="warn"></span><span> · Cayin RU7</span></p>`},
	} {
		var b strings.Builder
		if err := tpl.ExecuteTemplate(&b, "now", view{Page: "now", HasRoom: true, RoomID: "LOCAL", Step: 2, Now: c.n}); err != nil || !strings.Contains(b.String(), c.want) {
			t.Errorf("%+v: %v, want %s in the page", c.n, err, c.want)
		}
	}
}

// A room may recover before the first live update; the page needs the controls even if they start hidden.
func TestOfflinePlayerHasHiddenControls(t *testing.T) {
	tpl := newWeb(newHousehold(), testStore(t), pollDefault).tpl
	v := view{Page: "now", HasRoom: true, RoomID: "LOCAL", Now: nowPlaying{Failed: true}}
	var b strings.Builder
	if err := tpl.ExecuteTemplate(&b, "now", v); err != nil {
		t.Fatal(err)
	}
	for _, control := range []string{
		`class="controls" method="post" action="/control" hidden`,
		`class="ctl" id="nowvol" method="post" action="/control" hidden`,
		`aria-label="Shuffle" aria-keyshortcuts="Alt+S" aria-pressed="false" hidden`,
	} {
		if !strings.Contains(b.String(), control) {
			t.Errorf("missing hidden control: %s", control)
		}
	}
	b.Reset()
	v.Page = "browse"
	if err := tpl.ExecuteTemplate(&b, "dock", v); err != nil || !strings.Contains(b.String(), `class="ctl" method="post" action="/control" hidden`) {
		t.Errorf("missing hidden dock controls: %v", err)
	}
}

// slowRoom counts what it's asked, by action; its track, its actions and whether it answers them can change.
type slowRoom struct {
	mu    sync.Mutex
	asked map[string]int
	uri   string
	acts  string
}

func (f *slowRoom) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	io.ReadAll(r.Body)
	service, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
	f.mu.Lock()
	f.asked[action]++
	out := map[string]string{
		"GetTransportInfo": "<CurrentTransportState>PLAYING</CurrentTransportState>",
		"GetPositionInfo": "<Track>1</Track><TrackMetaData></TrackMetaData><TrackDuration>0:05:00</TrackDuration>" +
			"<RelTime>0:00:02</RelTime><TrackURI>" + f.uri + "</TrackURI>",
		"GetVolume":                  "<CurrentVolume>20</CurrentVolume>",
		"GetMute":                    "<CurrentMute>0</CurrentMute>",
		"GetTransportSettings":       "<PlayMode>SHUFFLE</PlayMode>",
		"GetCurrentTransportActions": "<Actions>" + f.acts + "</Actions>",
	}[action]
	f.mu.Unlock()
	rw.Write([]byte(envelope + "<u:" + action + `Response xmlns:u="` + service + `">` + out + "</u:" + action +
		"Response></s:Body></s:Envelope>"))
}

// slow is how often the play mode and the transport actions were asked, and the rest once per read.
func (f *slowRoom) slow() [2]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return [2]int{f.asked["GetTransportSettings"], f.asked["GetCurrentTransportActions"]}
}

// TestSlowReads: a watcher asks a room's play mode and transport actions once, not at every read: again when the
// track changes, slowAge later, and at the read after a change made from Deck and the one after that; actions that
// couldn't be read are asked again at the next read. The state sent keeps them meanwhile; a page's own read asks all.
func TestSlowReads(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	f := &slowRoom{asked: map[string]int{}, uri: "http://192.168.8.2:9790/a.flac", acts: "Set, Stop, Pause, Play"}
	srv := httptest.NewServer(f)
	defer srv.Close()
	host := srv.Listener.Addr().String()
	h := newHousehold()
	close(h.ready)
	k := room{ID: "RINCON_K", Name: "Kitchen", Host: host, Own: host, Players: []string{host}}
	h.topo, h.topoAt = topology{Groups: []room{k}, Rooms: []room{k}, GroupOf: map[string]string{k.ID: k.ID}}, time.Now()
	l := newLive(h, time.Hour)
	w := &watcher{room: k.ID, subs: map[chan []byte]time.Time{}, kick: make(chan struct{}, 1)}
	step := func(what string, want [2]int) {
		t.Helper()
		l.poll(w)
		if got := f.slow(); got != want {
			t.Errorf("%s: mode and actions asked %v times, want %v", what, got, want)
		}
		if s := w.latest; !s.HasMode || !s.Shuffle || s.Can.Next {
			t.Errorf("%s: state %+v", what, s)
		}
	}
	step("first read", [2]int{1, 1})
	step("nothing changed", [2]int{1, 1})
	step("nothing changed, again", [2]int{1, 1})

	f.mu.Lock()
	f.uri = "http://192.168.8.2:9790/b.flac"
	f.mu.Unlock()
	step("another track", [2]int{2, 2})
	step("the same track", [2]int{2, 2})

	w.kept.modeAt = w.kept.modeAt.Add(-slowAge)
	step("the mode's age", [2]int{3, 2})
	w.kept.actsAt = w.kept.actsAt.Add(-slowAge)
	step("the actions' age", [2]int{3, 3})

	l.mu.Lock()
	w.kicks++ // as kick does, after a change made from Deck
	l.mu.Unlock()
	step("after a change from Deck", [2]int{4, 4})
	step("and the read after it", [2]int{5, 5})
	step("then kept again", [2]int{5, 5})

	f.mu.Lock()
	f.acts, f.uri = "", "http://192.168.8.2:9790/c.flac" // a list with none: not read, every button, and not kept
	f.mu.Unlock()
	for i, want := range [][2]int{{6, 6}, {6, 7}} {
		l.poll(w)
		if got := f.slow(); got != want || w.latest.Can != canAll || !w.latest.HasMode {
			t.Errorf("unread actions, read %d: asked %v, want %v; can %+v", i+1, got, want, w.latest.Can)
		}
	}

	g, _ := h.snapshot(t.Context(), lanDeadline).Topo.group(k.ID)
	readNow(t.Context(), g, nil, "Era 300", true, nil)
	readNow(t.Context(), g, nil, "Era 300", true, nil)
	if got := f.slow(); got != [2]int{8, 9} {
		t.Errorf("a page's own reads: asked %v, want [8 9]", got)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if n := f.asked["GetPositionInfo"]; n != 14 || f.asked["GetVolume"] != n || f.asked["GetTransportInfo"] != n {
		t.Errorf("the rest, asked at every one of 14 reads: %v", f.asked)
	}
}

// TestNextReadWhileLoading: a track that plays and has no length yet is read again soon, a few times, then at the
// usual interval.
func TestNextReadWhileLoading(t *testing.T) {
	l := newLive(nil, 5*time.Second)
	read := time.Now()
	for name, c := range map[string]struct {
		quick int
		since time.Duration // from the read's start to now
		want  time.Duration
	}{
		"not loading":                 {0, 0, 5 * time.Second},
		"first read of a loading one": {1, 0, quickEvery},
		"last quick read":             {quickReads, 0, quickEvery},
		"past the budget":             {quickReads + 1, 0, 5 * time.Second},
		"the read took 300 ms":        {1, 300 * time.Millisecond, 200 * time.Millisecond},
		"the read took longer":        {1, time.Second, 0},
	} {
		w := &watcher{was: liveState{Playing: true}, at: read, quick: c.quick}
		if got := l.next(w, read, read.Add(c.since)); got != c.want {
			t.Errorf("%s: next read in %v, want %v", name, got, c.want)
		}
	}
}

func TestLoading(t *testing.T) {
	for name, c := range map[string]struct {
		s    liveState
		want bool
	}{
		"playing, no length yet": {liveState{Playing: true}, true},
		"playing with a length":  {liveState{Playing: true, Length: 200}, false},
		"still opening":          {liveState{Playing: true, Starting: true, Length: 200}, true},
		"paused":                 {liveState{}, false},
		"failed":                 {liveState{Playing: true, Failed: true}, false},
		"gone":                   {liveState{Playing: true, Gone: true}, false},
	} {
		if got := loading(c.s); got != c.want {
			t.Errorf("%s: loading %v, want %v", name, got, c.want)
		}
	}
}

// TestJoinWhileOpening: a page that starts following a room whose last read found its track still being opened
// (Starting: playing, not moving yet) gets the place as read, not moved on by the time since: the track hasn't
// started, as poll and the page count it. known does the same.
func TestJoinWhileOpening(t *testing.T) {
	l := newLive(nil, pollDefault)
	w := &watcher{room: "R", subs: map[chan []byte]time.Time{}, kick: make(chan struct{}, 1), nudge: make(chan struct{}, 1)}
	w.latest = liveState{Room: "R", Playing: true, Starting: true, Elapsed: 0, Ms: 0, Length: 200}
	w.latestAt = time.Now().Add(-1200 * time.Millisecond)
	w.latestBegan = w.latestAt
	w.latestNow = nowPlaying{Room: "R", Playing: true, Starting: true, Length: 200, Ms: 0}
	w.latestFor = [2]string{"G", "h:1400"}
	w.evented = true
	l.watchers["R"] = w
	ch, done := l.follow("R", time.Time{})
	defer done()
	if b := <-ch; !strings.Contains(string(b), `"elapsed":0,"ms":0,`) {
		t.Errorf("joined while opening: %s", b)
	}
	if n, ok := l.known("R", room{ID: "G", Host: "h:1400"}); !ok || n.Elapsed != 0 || n.Ms != 0 {
		t.Errorf("known while opening: %d s %d ms", n.Elapsed, n.Ms)
	}
}
