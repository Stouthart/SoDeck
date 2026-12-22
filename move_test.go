package main

import (
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// trace is what both fake speakers were asked, in the order they were asked it: "S:Pause" is the source's, "K:Play"
// the target's.
type trace struct {
	mu sync.Mutex
	in []string
}

func (t *trace) add(s string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.in = append(t.in, s)
}

func (t *trace) has(s string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Contains(t.in, s)
}

// order says whether want are all in it, in that order, with anything between.
func (t *trace) order(want ...string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	i := 0
	for _, s := range t.in {
		if i < len(want) && s == want[i] {
			i++
		}
	}
	return i == len(want)
}

// qItem is a track of a fake queue: its link, as Q:0 lists it, its protocol and its rate.
type qItem struct {
	link, proto string
	hz          int
}

// moveSource is the speaker a queue is moved from: its queue as Q:0 lists it, what plays from it, where, and what it
// was asked.
type moveSource struct {
	mu       sync.Mutex
	id       string
	queue    []qItem
	uri      string // what it plays; the queue's, from the speaker's own link, unless something else is set
	state    string
	track    int
	rel      string
	later    int    // from its second answer about the place on, this track plays (0: the same)
	radio    bool   // from its second answer on, a station plays: no place in the queue
	reads    int    // answers about the place so far
	mode     string // its play mode
	acts     string // what it takes now
	tr       *trace
	failOn   string // an action it refuses
	onBrowse func()
	onState  func()          // called as the transport state is read
	onActs   func()          // called as what it takes is read
	onPlace  func(reads int) // called as the place is read, with the answers so far
}

func (s *moveSource) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	_, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
	args := map[string]string{}
	for _, m := range tagRE.FindAllStringSubmatch(string(b), -1) {
		args[m[1]] = m[2]
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tr.add("S:" + action)
	if action == s.failOn {
		rw.WriteHeader(http.StatusInternalServerError)
		return
	}
	out, service := "", "AVTransport"
	switch action {
	case "GetMediaInfo":
		out = "<CurrentURI>" + esc(s.uri) + "</CurrentURI>"
	case "GetTransportInfo":
		if s.onState != nil {
			s.onState()
		}
		out = "<CurrentTransportState>" + s.state + "</CurrentTransportState>"
	case "GetCurrentTransportActions":
		if s.onActs != nil {
			s.onActs()
		}
		out = "<Actions>" + s.acts + "</Actions>"
	case "GetTransportSettings":
		out = "<PlayMode>" + s.mode + "</PlayMode>"
	case "GetPositionInfo":
		s.reads++
		if s.onPlace != nil {
			s.onPlace(s.reads)
		}
		n := s.track
		if s.later > 0 && s.reads > 1 {
			n = s.later
		}
		out = "<Track>" + strconv.Itoa(n) + "</Track><RelTime>" + s.rel + "</RelTime><TrackURI>" +
			esc(s.queue[n-1].link) + "</TrackURI>"
		if s.radio && s.reads > 1 {
			out = "<Track>0</Track><RelTime>0:00:09</RelTime><TrackURI>x-rincon-mp3radio://radio.example/live</TrackURI>"
		}
	case "Pause", "Stop":
		s.state = "PAUSED_PLAYBACK"
	case "Play":
		s.state = "PLAYING"
	case "Browse":
		if s.onBrowse != nil {
			s.onBrowse()
		}
		service = "ContentDirectory"
		start, _ := strconv.Atoi(args["StartingIndex"])
		count, _ := strconv.Atoi(args["RequestedCount"])
		var items strings.Builder
		n := 0
		for i := start; i < len(s.queue) && n < count; i++ {
			q := s.queue[i]
			rate := ""
			if q.hz > 0 {
				rate = ` sampleFrequency="` + strconv.Itoa(q.hz) + `"`
			}
			fmt.Fprintf(&items, `<item id="Q:0/%d" parentID="Q:0" restricted="true"><res protocolInfo="%s" duration="0:04:00"%s>%s</res>`+
				`<dc:title>T%d</dc:title><dc:creator>Alina</dc:creator><upnp:class>object.item.audioItem.musicTrack</upnp:class></item>`,
				i+1, esc(q.proto), rate, esc(q.link), i+1)
			n++
		}
		out = "<Result>" + esc(didlHead+items.String()+"</DIDL-Lite>") + "</Result><NumberReturned>" + strconv.Itoa(n) +
			"</NumberReturned><TotalMatches>" + strconv.Itoa(len(s.queue)) + "</TotalMatches><UpdateID>7</UpdateID>"
	}
	rw.Write(reply(service, action, out))
}

// tracedPlayer is the target: a fake player that tells the trace what it's asked, and refuses Play when asked to.
type tracedPlayer struct {
	f        *fakePlayer
	tr       *trace
	failPlay bool
}

func (p *tracedPlayer) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	_, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
	p.tr.add("K:" + action)
	if action == "Play" && p.failPlay {
		rw.WriteHeader(http.StatusInternalServerError)
		return
	}
	p.f.ServeHTTP(rw, r)
}

const (
	fileProto    = "x-file-cifs:*:audio/flac:*"
	nasA, nasC   = "x-file-cifs://nas/music/a.flac", "x-file-cifs://nas/music/c.flac"
	phoneFile    = "content://media/external/audio/media/1951" // a track of a phone's own library, as SoPlay queues it
	phoneProto   = "http-get:*:audio/mpeg:*"
	spotifyTrack = "x-sonos-spotify:spotify%3atrack%3aABC?sid=12&flags=8232&sn=3"
)

// moveHouse is the Living Room (S, the source) and the Kitchen (K, the target), as Deck sees them.
type moveHouse struct {
	s     *moveSource
	k     *tracedPlayer
	tr    *trace
	app   http.Handler
	w     *web
	src   room
	tgt   room
	srcAt string
}

func newMoveHouse(t *testing.T, lone bool) *moveHouse {
	t.Helper()
	t.Cleanup(swapLAN(func(netip.Addr) bool { return true }))
	tr := &trace{}
	s := &moveSource{id: "RINCON_L", tr: tr, state: "PLAYING", track: 2, rel: "0:01:23", mode: "SHUFFLE", acts: "Play,Pause,Next",
		queue: []qItem{{nasA, fileProto, 0}, {spotifyTrack, spotifyProtocol, 0}, {nasC, fileProto, 0}}}
	s.uri = "x-rincon-queue:RINCON_L#0"
	ss := httptest.NewServer(s)
	t.Cleanup(ss.Close)
	k := &tracedPlayer{f: &fakePlayer{}, tr: tr}
	ks := httptest.NewServer(k)
	t.Cleanup(ks.Close)
	sh, kh := ss.Listener.Addr().String(), ks.Listener.Addr().String()
	src := room{ID: "RINCON_L", Name: "Living Room", Host: sh, Own: sh}
	tgt := room{ID: "RINCON_K", Name: "Kitchen", Host: kh, Own: kh, Lone: lone}
	h := newHousehold()
	close(h.ready)
	h.topo, h.topoAt = topology{Groups: []room{tgt, src}, Rooms: []room{tgt, src},
		GroupOf: map[string]string{tgt.ID: tgt.ID, src.ID: src.ID}}, time.Now()
	w := newWeb(h, testStore(t), pollDefault)
	return &moveHouse{s: s, k: k, tr: tr, app: w.routes(), w: w, src: src, tgt: tgt, srcAt: sh}
}

func (m *moveHouse) move(to string) (note string, rec *httptest.ResponseRecorder) {
	rec = post(m.app, "/move", m.src.ID, url.Values{"to": {to}, "back": {"/now"}})
	note, _ = cookie(rec, "note")
	note, _ = url.QueryUnescape(note)
	return note, rec
}

// TestMove: the Kitchen gets the Living Room's queue, with the Spotify track written as the Sonos app queues one,
// plays the track that played from the second it stopped at, with the play mode, and the Living Room is stopped
// right before, not earlier; the device follows the Kitchen.
func TestMove(t *testing.T) {
	m := newMoveHouse(t, false)
	note, rec := m.move("RINCON_K")
	if rec.Code != http.StatusSeeOther || note != "" {
		t.Fatalf("move: %d, note %q", rec.Code, note)
	}
	if c, _ := cookie(rec, "room"); c != "RINCON_K" {
		t.Errorf("the device follows %q, want the Kitchen", c)
	}
	settled(m.tgt)
	f := m.k.f
	f.mu.Lock()
	defer f.mu.Unlock()
	if want := []string{nasA, spotifyTrack, nasC}; !slices.Equal(f.queue, want) {
		t.Errorf("queue %v, want %v", f.queue, want)
	}
	if len(f.metas) != 1 || !strings.Contains(f.metas[0], esc("10032020spotify%3atrack%3aABC")) ||
		!strings.Contains(f.metas[0], "SA_RINCON3079_X_#Svc3079-0-Token") {
		t.Errorf("the Spotify track's metadata: %v", f.metas)
	}
	if got := strings.Join(f.actions, ", "); !strings.Contains(got, "Seek 2, Seek 0:01:23, Play") || f.mode != "SHUFFLE" {
		t.Errorf("Kitchen: %s, mode %q", got, f.mode)
	}
	if !m.tr.order("K:AddMultipleURIsToQueue", "K:Seek", "S:Pause", "S:GetPositionInfo", "K:Seek", "K:Play") {
		t.Errorf("order: %v", m.tr.in)
	}
	if m.s.state != "PAUSED_PLAYBACK" || m.tr.has("S:RemoveAllTracksFromQueue") {
		t.Errorf("the Living Room: %s; its queue stays", m.s.state)
	}
}

// TestMoveStopOnly: a source that takes Stop and not Pause is stopped.
func TestMoveStopOnly(t *testing.T) {
	m := newMoveHouse(t, false)
	m.s.acts = "Play,Stop"
	if note, _ := m.move("RINCON_K"); note != "" || !m.tr.has("S:Stop") || m.tr.has("S:Pause") {
		t.Errorf("note %q, trace %v", note, m.tr.in)
	}
}

// TestMoveWhileItPlaysOn: the Living Room goes on to the next track, in the batch that is in, while the queue goes
// in: the Kitchen plays that one, from where it is.
func TestMoveWhileItPlaysOn(t *testing.T) {
	m := newMoveHouse(t, false)
	m.s.later = 3
	m.s.rel = "0:00:04"
	if note, _ := m.move("RINCON_K"); note != "" {
		t.Fatalf("note %q", note)
	}
	settled(m.tgt)
	m.k.f.mu.Lock()
	defer m.k.f.mu.Unlock()
	if got := strings.Join(m.k.f.actions, ", "); !strings.Contains(got, "Seek 2, Seek 3, Seek 0:00:04, Play") {
		t.Errorf("Kitchen: %s", got)
	}
}

// TestMoveAfterItChanged: the Living Room plays a station by the time it stops: the Kitchen plays the track from
// its start, as the station's time is no place in it.
func TestMoveAfterItChanged(t *testing.T) {
	m := newMoveHouse(t, false)
	m.s.radio = true
	if note, _ := m.move("RINCON_K"); note != "" {
		t.Fatalf("note %q", note)
	}
	settled(m.tgt)
	m.k.f.mu.Lock()
	defer m.k.f.mu.Unlock()
	if got := strings.Join(m.k.f.actions, ", "); !strings.Contains(got, "Seek 2, Play") || strings.Contains(got, "Seek 0:") {
		t.Errorf("Kitchen: %s", got)
	}
}

// TestMovePaused: a paused source moves too; it has nothing to stop, and the Kitchen plays.
func TestMovePaused(t *testing.T) {
	m := newMoveHouse(t, false)
	m.s.state = "PAUSED_PLAYBACK"
	if note, _ := m.move("RINCON_K"); note != "" || m.tr.has("S:Pause") || !m.tr.has("K:Play") {
		t.Errorf("note %q, trace %v", note, m.tr.in)
	}
}

// TestMoveFails: the Kitchen refuses to play, after the Living Room was stopped: it plays again, the note says so
// and the device stays.
func TestMoveFails(t *testing.T) {
	m := newMoveHouse(t, false)
	m.k.failPlay = true
	note, rec := m.move("RINCON_K")
	if !strings.Contains(note, "Kitchen didn't take it") {
		t.Errorf("note %q", note)
	}
	if _, moved := cookie(rec, "room"); moved {
		t.Error("the device follows a move that failed")
	}
	if !m.tr.order("S:Pause", "S:GetPositionInfo", "K:Play", "S:Play") || m.s.state != "PLAYING" {
		t.Errorf("the Living Room isn't playing again: %v, %s", m.tr.in, m.s.state)
	}
}

// TestMoveThatFailedSaysNothingOfLeftBehindFiles: the note on how many tracks came is for a move that happened.
func TestMoveThatFailedSaysNothingOfLeftBehindFiles(t *testing.T) {
	m := newMoveHouse(t, false)
	m.s.queue[0] = qItem{phoneFile, phoneProto, 0}
	m.k.failPlay = true
	if note, _ := m.move("RINCON_K"); !strings.Contains(note, "Kitchen didn't take it") {
		t.Fatalf("note %q", note)
	}
	r := httptest.NewRequest(http.MethodGet, "http://192.168.8.147:8788/settings", nil)
	r.AddCookie(&http.Cookie{Name: "room", Value: "RINCON_K"})
	rec := httptest.NewRecorder()
	m.app.ServeHTTP(rec, r)
	if strings.Contains(rec.Body.String(), "tracks in its queue") {
		t.Error("the Kitchen says how many tracks came, after a move that failed")
	}
}

func TestMoveDoesNotFollowAnUnstartedHandover(t *testing.T) {
	for _, tc := range []struct {
		name    string
		set     func(*moveHouse)
		note    string
		stopped bool     // the Living Room was paused, so it is taken back up
		absent  []string // never asked, in a request that is overtaken before it gets there
	}{
		{"superseded", func(m *moveHouse) {
			m.s.onBrowse = func() { takeTurn(m.tgt) }
		}, "newer request", false, nil},
		{"superseded as the source's state is read", func(m *moveHouse) {
			m.s.onState = func() { takeTurn(m.tgt) }
		}, "newer request", false, []string{"S:GetCurrentTransportActions"}},
		{"superseded as the source's actions are read", func(m *moveHouse) {
			m.s.onActs = func() { takeTurn(m.tgt) }
		}, "newer request", false, nil},
		{"superseded as the source's place is read", func(m *moveHouse) {
			m.s.onPlace = func(reads int) {
				if reads > 1 { // the first is the handler's, before the handover; this one comes after the pause
					takeTurn(m.tgt)
				}
			}
		}, "newer request", true, nil},
		{"source state unreadable", func(m *moveHouse) {
			m.s.failOn = "GetTransportInfo"
		}, "Living Room didn't report its playback state", false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newMoveHouse(t, false)
			tc.set(m)
			note, rec := m.move(m.tgt.ID)
			if !strings.Contains(note, tc.note) {
				t.Errorf("note %q; want %q", note, tc.note)
			}
			if c, _ := cookie(rec, "room"); c != "" || m.tr.has("K:Play") {
				t.Errorf("room cookie %q; trace %v", c, m.tr.in)
			}
			if paused := m.tr.has("S:Pause"); paused != tc.stopped {
				t.Errorf("the Living Room paused %v, want %v; trace %v", paused, tc.stopped, m.tr.in)
			}
			if tc.stopped {
				if !m.tr.order("S:Pause", "S:Play") {
					t.Errorf("the Living Room is not taken back up; trace %v", m.tr.in)
				}
				m.s.mu.Lock()
				state := m.s.state
				m.s.mu.Unlock()
				if state != "PLAYING" {
					t.Errorf("the Living Room is %s, want PLAYING", state)
				}
			}
			for _, a := range tc.absent {
				if m.tr.has(a) {
					t.Errorf("%s asked after the request was overtaken; trace %v", a, m.tr.in)
				}
			}
		})
	}
}

// TestMoveRefused: what can't move says why before the Living Room or the Kitchen is touched.
func TestMoveRefused(t *testing.T) {
	for _, c := range []struct {
		name string
		do   func(m *moveHouse)
		to   string
		lone bool
		want string
	}{
		{"unknown room", func(*moveHouse) {}, "RINCON_X", false, "isn't there any more"},
		{"the same room", func(*moveHouse) {}, "RINCON_L", false, "in the group already"},
		{"no queue", func(m *moveHouse) { m.s.uri = "x-sonos-htastream:RINCON_L:spdif" }, "RINCON_K", false, "plays no queue"},
		{"another service", func(m *moveHouse) {
			m.s.queue[2] = qItem{"x-sonos-http:song%3a1.mp4?sid=204&flags=8224&sn=2", "sonos.com-http:*:audio/mp4:*", 0}
		}, "RINCON_K", false, "Not moved: the queue has tracks of a music service SoDeck doesn't queue"},
		{"above 48 kHz", func(m *moveHouse) { m.s.queue[1].hz = 96000 }, "RINCON_K", false, "Kitchen plays up to 48 kHz"},
		{"Spotify to a room on its own", func(m *moveHouse) {
			m.s.queue[0], m.s.queue[2] = m.s.queue[1], m.s.queue[1]
		}, "RINCON_K", true, "Kitchen can't take it: Spotify plays on Sonos rooms only"},
		{"a share's song to a room on its own", func(*moveHouse) {}, "RINCON_K", true, "Kitchen can't take it: its song is on a share"},
		{"a song on the device itself", func(m *moveHouse) { m.s.queue[1] = qItem{phoneFile, phoneProto, 0} }, "RINCON_K", false,
			"Not moved: that song is only available on Living Room."},
		{"a song on the device itself, to a room on its own", func(m *moveHouse) { m.s.queue[1] = qItem{phoneFile, phoneProto, 0} },
			"RINCON_K", true, "Not moved: that song is only available on Living Room."},
	} {
		m := newMoveHouse(t, c.lone)
		c.do(m)
		note, _ := m.move(c.to)
		if !strings.Contains(note, c.want) {
			t.Errorf("%s: note %q, want it to say %q", c.name, note, c.want)
		}
		if m.tr.has("S:Pause") || m.tr.has("K:RemoveAllTracksFromQueue") {
			t.Errorf("%s: a room was touched: %v", c.name, m.tr.in)
		}
	}
}

// TestMoveToARoomOnItsOwn: tracks a room on its own fetches itself move to it, in the order they have.
func TestMoveToARoomOnItsOwn(t *testing.T) {
	m := newMoveHouse(t, true)
	for i := range m.s.queue {
		m.s.queue[i] = qItem{"http://" + m.srcAt + "/" + strconv.Itoa(i) + ".flac", "http-get:*:audio/flac:*", 96000}
	}
	if note, _ := m.move("RINCON_K"); note != "" {
		t.Fatalf("note %q", note)
	}
	settled(m.tgt)
	m.k.f.mu.Lock()
	defer m.k.f.mu.Unlock()
	if len(m.k.f.queue) != 3 || !strings.HasSuffix(m.k.f.queue[1], "/1.flac") {
		t.Errorf("queue %v", m.k.f.queue)
	}
}

// TestMoveFromARoomOnItsOwn: a room on its own holds the files of a shared folder by Deck's own address. They move to
// a speaker as the share's links the speaker opens, and on to another room on its own by Deck's address again.
func TestMoveFromARoomOnItsOwn(t *testing.T) {
	links := []string{"x-file-cifs://192.168.1.2/music/a.flac", "x-file-cifs://192.168.1.2/music/b%23.flac", "x-file-cifs://192.168.1.2/music/c.flac"}
	for _, lone := range []bool{false, true} {
		t.Run(map[bool]string{false: "to a speaker", true: "to a room on its own"}[lone], func(t *testing.T) {
			m := newMoveHouse(t, lone)
			m.w.files = &shares{folders: map[string]string{"music": "/mnt/usb/music"}, own: func(string) bool { return true }}
			held := &fileLinks{base: "https://deck.home.example.com:8788", sh: m.w.files}
			for i, l := range links {
				own, ok := held.of(l)
				if !ok {
					t.Fatalf("%s: no address", l)
				}
				m.s.queue[i] = qItem{own, "http-get:*:audio/flac:*", 0}
			}
			if note, _ := m.move("RINCON_K"); note != "" {
				t.Fatalf("note %q", note)
			}
			settled(m.tgt)
			m.k.f.mu.Lock()
			defer m.k.f.mu.Unlock()
			if len(m.k.f.queue) != len(links) {
				t.Fatalf("queue %v", m.k.f.queue)
			}
			for i, got := range m.k.f.queue {
				if lone { // by Deck's address again, as any file of a share gets for such a room
					back, ok := shareLink(got)
					if !ok || back != links[i] {
						t.Errorf("track %d: %q, which leads to %q (%v)", i+1, got, back, ok)
					}
					if !strings.HasPrefix(got, "http://192.168.8.147:8788/file?") { // the address this move was made through
						t.Errorf("track %d: %q, not by the address the request reached Deck at", i+1, got)
					}
				} else if got != links[i] {
					t.Errorf("track %d: %q, want the share's link %q", i+1, got, links[i])
				}
			}
			if !m.tr.has("K:Play") || !m.tr.has("S:Pause") {
				t.Errorf("not played over there: %v", m.tr.in)
			}
		})
	}
}

// TestMoveGrouped: the room that gave the music up leaves a group it was in.
func TestMoveGrouped(t *testing.T) {
	m := newMoveHouse(t, false)
	b := room{ID: "RINCON_B", Name: "Bedroom", Host: m.srcAt, Own: m.srcAt}
	m.src.Members = 1
	h := newHousehold()
	close(h.ready)
	h.setTopo(topology{Groups: []room{m.tgt, m.src}, Rooms: []room{m.tgt, m.src, b},
		GroupOf: map[string]string{m.tgt.ID: m.tgt.ID, m.src.ID: m.src.ID, b.ID: m.src.ID}}, time.Now())
	m.app = newWeb(h, testStore(t), pollDefault).routes()
	rec := post(m.app, "/move", b.ID, url.Values{"to": {"RINCON_K"}, "back": {"/now"}})
	if note, _ := cookie(rec, "note"); note != "" || !m.tr.order("S:Pause", "K:Play", "S:BecomeCoordinatorOfStandaloneGroup") {
		t.Errorf("note %q, trace %v", note, m.tr.in)
	}
}

// TestPlayingAt: the track playing is found by its link, the nearest to its place where a queue has it twice; by
// its place when no link is.
func TestPlayingAt(t *testing.T) {
	links := []string{"a", "b", "a", "c"}
	from := func(first int) (slots []slot) {
		for i, l := range links {
			slots = append(slots, slot{l, first + i})
		}
		return slots
	}
	for _, c := range []struct {
		first, n int
		uri      string
		want     int
	}{{0, 3, "a", 2}, {0, 1, "a", 0}, {0, 2, "c", 3}, {0, 2, "gone", 1}, {0, 9, "gone", -1}, {10, 12, "b", 1}, {0, 4, "", 3}} {
		if got := playingAt(from(c.first), c.n, c.uri); got != c.want {
			t.Errorf("first %d, place %d, %q: %d, want %d", c.first, c.n, c.uri, got, c.want)
		}
	}
	// A queue with tracks left out keeps the places of the first room's: the second "a" there is place 4, number 2 here.
	left := []slot{{"a", 2}, {"c", 3}, {"a", 4}}
	for _, c := range []struct {
		n    int
		uri  string
		want int
	}{{3, "a", 0}, {5, "a", 2}, {4, "c", 1}, {4, "gone", 1}, {1, "gone", -1}, {2, "", -1}} {
		if got := playingAt(left, c.n, c.uri); got != c.want {
			t.Errorf("left out, place %d, %q: %d, want %d", c.n, c.uri, got, c.want)
		}
	}
}

// spotifyQueues: Deck queues Spotify's tracks, as when Qobuz isn't linked.
func spotifyQueues(link string) bool { return strings.HasPrefix(link, "x-sonos-spotify:") }

// TestRequeue: a Spotify track gets its id and protocol back from its link, a track with no link is left out, but not
// the one playing, and a track of another service stops the move.
func TestRequeue(t *testing.T) {
	es := []entry{
		{ID: "Q:0/1", Title: "A", Res: &res{URL: spotifyTrack, ProtocolInfo: "x"}},
		{ID: "Q:0/2", Title: "B"},
		{ID: "Q:0/3", Title: "C", Res: &res{URL: nasC}},
	}
	out, slots, at, err := requeue(t.Context(), es, 10, 2, spotifyQueues)
	if err != nil || len(out) != 2 || at != 1 || out[0].ID != "spotify:track:ABC" || out[0].Res.ProtocolInfo != spotifyProtocol ||
		slots[1] != (slot{nasC, 12}) || slots[0].place != 10 {
		t.Errorf("%+v %v %d %v", out, slots, at, err)
	}
	if es[0].Res.ProtocolInfo != "x" {
		t.Error("the queue as read was changed")
	}
	if _, _, _, err := requeue(t.Context(), es, 0, 1, spotifyQueues); err == nil {
		t.Error("the track playing has no link, and it moves")
	}
	es[2].Res.URL = "x-sonosapi-hls-static:album%3a1?sid=2"
	if _, _, _, err := requeue(t.Context(), es, 0, 0, spotifyQueues); err != errNoService {
		t.Errorf("a track of another service: %v", err)
	}
	// A file of the device itself stays behind, and the track playing may not be one.
	es[2].Res.URL = phoneFile
	if out, _, at, err := requeue(t.Context(), es, 0, 0, spotifyQueues); err != nil || len(out) != 1 || at != 0 {
		t.Errorf("a song on the device itself, not playing: %+v %d %v", out, at, err)
	}
	if _, _, _, err := requeue(t.Context(), es, 0, 2, spotifyQueues); !errors.Is(err, errDeviceFile) {
		t.Errorf("a song on the device itself, playing: %v", err)
	}
	es[2].Res.URL = "file:///sdcard/Music/c.mp3"
	if _, _, _, err := requeue(t.Context(), es, 0, 2, spotifyQueues); !errors.Is(err, errDeviceFile) {
		t.Errorf("a file by its path: %v", err)
	}
}

// TestDeviceOnly: links no other room can open, and the ones it can.
func TestDeviceOnly(t *testing.T) {
	for link, want := range map[string]bool{
		phoneFile:                        true,
		"file:///sdcard/Music/c.mp3":     true,
		"CONTENT://media/external/x/1":   true,
		nasA:                             false,
		spotifyTrack:                     false,
		"http://192.168.8.2:8200/a.flac": false,
		"https://deck.home.example.com:8788/file?u=x&s=y": false,
		"x-rincon-mp3radio://radio.example/live":          false,
		"":                                                false,
	} {
		if got := deviceOnly(link); got != want {
			t.Errorf("deviceOnly(%q) = %v, want %v", link, got, want)
		}
	}
}

// TestMoveLeavesOutFilesOfTheDevice: a queue of a phone's own files and a server's moves with the files left behind
// when the one playing can move, and the target's next page says how many came, once.
func TestMoveLeavesOutFilesOfTheDevice(t *testing.T) {
	m := newMoveHouse(t, false)
	m.s.queue[0] = qItem{phoneFile, phoneProto, 0} // not the one playing (the second)
	note, rec := m.move("RINCON_K")
	if note != "" || rec.Code != http.StatusSeeOther {
		t.Fatalf("the move: %d, note %q", rec.Code, note)
	}
	settled(m.tgt)
	m.k.f.mu.Lock()
	queue := slices.Clone(m.k.f.queue)
	m.k.f.mu.Unlock()
	if want := []string{spotifyTrack, nasC}; !slices.Equal(queue, want) {
		t.Errorf("queue %v, want %v", queue, want)
	}
	if !m.tr.has("K:Play") {
		t.Errorf("the Kitchen doesn't play: %v", m.tr.in)
	}
	page := func() string {
		r := httptest.NewRequest(http.MethodGet, "http://192.168.8.147:8788/settings", nil)
		r.AddCookie(&http.Cookie{Name: "room", Value: "RINCON_K"})
		rec := httptest.NewRecorder()
		m.app.ServeHTTP(rec, r)
		return rec.Body.String()
	}
	if p := page(); !strings.Contains(html.UnescapeString(p), "Kitchen has 2 of 3 tracks in its queue: the others can't be moved.") {
		t.Error("the Kitchen's next page doesn't say that a track stayed behind")
	}
	if p := page(); strings.Contains(p, "tracks in its queue") {
		t.Error("the note is said more than once")
	}
}

// TestMoveKeepsThePlaceOfTheTrackAmongTheOnesLeftOut: with songs of the device left out ahead of it, the track playing
// is still found by the place it had in the first room's queue, among a link that comes twice: the first A plays, and
// the first A is what the new room plays on, not the last.
func TestMoveKeepsThePlaceOfTheTrackAmongTheOnesLeftOut(t *testing.T) {
	m := newMoveHouse(t, false)
	m.s.queue = []qItem{
		{phoneFile, phoneProto, 0},
		{phoneFile, phoneProto, 0},
		{nasA, fileProto, 0},
		{nasC, fileProto, 0},
		{nasA, fileProto, 0},
	}
	m.s.track = 3 // the first A: number 1 of the three that stay
	if note, _ := m.move("RINCON_K"); note != "" {
		t.Fatal(note)
	}
	settled(m.tgt)
	m.k.f.mu.Lock()
	defer m.k.f.mu.Unlock()
	actions := strings.Join(m.k.f.actions, ", ")
	if strings.Contains(actions, "Seek 3") {
		t.Fatalf("the first A moved on as the last A: %s", actions)
	}
	if !strings.Contains(actions, "Seek 1, Seek 0:01:23, Play") {
		t.Fatalf("the first A isn't the one that plays on: %s", actions)
	}
}

// TestMoveFromTheWindowOfALongQueue: a queue of 620 tracks is read as a window from track 121; the track playing
// (550, one link all through) is number 430 of it, the 14th of the batch of 16 that goes in first (number 417 to 432),
// found by its place in the whole queue and not by its place in the window.
func TestMoveFromTheWindowOfALongQueue(t *testing.T) {
	m := newMoveHouse(t, false)
	m.s.queue = nil
	for range 620 {
		m.s.queue = append(m.s.queue, qItem{nasA, fileProto, 0})
	}
	m.s.track = 550
	if note, _ := m.move("RINCON_K"); note != "" {
		t.Fatal(note)
	}
	settled(m.tgt)
	m.k.f.mu.Lock()
	defer m.k.f.mu.Unlock()
	if got := strings.Join(m.k.f.actions, ", "); !strings.Contains(got, "Seek 14, Seek 0:01:23, Play") || len(m.k.f.queue) != maxQueue {
		t.Errorf("Kitchen: %d tracks, %s", len(m.k.f.queue), got)
	}
}

// TestReadQueueWindow: a queue longer than maxQueue is read as a window of maxQueue around the track playing; a
// shorter one whole, in pages.
func TestReadQueueWindow(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	tr := &trace{}
	s := &moveSource{tr: tr}
	for range 620 {
		s.queue = append(s.queue, qItem{nasA, fileProto, 0})
	}
	srv := httptest.NewServer(s)
	defer srv.Close()
	g := room{ID: "RINCON_L", Host: srv.Listener.Addr().String()}
	check := func(string) string { return "" }
	es, first, err := readQueue(t.Context(), g, check, 550)
	if err != nil || len(es) != maxQueue || first != 120 || es[0].Title != "T121" || es[maxQueue-1].Title != "T620" {
		t.Errorf("window: %d tracks from %d (%v), first %q", len(es), first, err, es[0].Title)
	}
	es, first, err = readQueue(t.Context(), g, check, 3)
	if err != nil || len(es) != maxQueue || first != 0 || es[0].Title != "T1" {
		t.Errorf("start: %d tracks from %d (%v)", len(es), first, err)
	}
	s.queue = s.queue[:230]
	if es, first, err = readQueue(t.Context(), g, check, 3); err != nil || len(es) != 230 || first != 0 {
		t.Errorf("whole: %d tracks from %d (%v)", len(es), first, err)
	}
}

// TestMoveIcon: Now Playing has the icon and the panel while a track of a queue plays and a room outside the group
// is there; not when the room plays something else, and not in a house of one room.
func TestMoveIcon(t *testing.T) {
	f, app, _ := newFakeHouse(t)
	get := func() string {
		r := httptest.NewRequest(http.MethodGet, "http://192.168.8.147:8788/now", nil)
		r.AddCookie(&http.Cookie{Name: "room", Value: "RINCON_L"})
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, r)
		return rec.Body.String()
	}
	f.mu.Lock()
	f.uri, f.track = "x-file-cifs://nas/music/a.flac", 2
	f.mu.Unlock()
	page := get()
	// The title, not a room, starts inside the panel for Tab without a ring after a tap.
	for _, want := range []string{`popovertarget="move"`, `title="Move to… · ⌥⇧M"`, `id="move"`, `action="/move"`,
		`<h2 id="move-title" tabindex="-1" autofocus>Move to…</h2>`,
		`<button class="pick" name="to" value="RINCON_K">`, `<input type="hidden" name="room" value="RINCON_L">`} {
		if !strings.Contains(page, want) {
			t.Errorf("Now Playing lacks %q", want)
		}
	}
	if strings.Contains(page, `name="to" value="RINCON_L"`) {
		t.Error("the room that plays is offered")
	}
	if i, j := strings.Index(page, `popovertarget="move"`), strings.Index(page, `popovertarget="rooms"`); i < 0 || j < 0 || i > j {
		t.Error("the icon isn't left of the room's pill")
	}
	css, _ := webFS.ReadFile("web/static/style.css")
	if !strings.Contains(string(css), `body:has(#move:popover-open) .bar .icon[popovertarget="move"]`) {
		t.Error("the icon isn't lit while its panel is open")
	}
	f.mu.Lock()
	f.uri = "x-sonos-htastream:RINCON_L:spdif"
	f.mu.Unlock()
	if page = get(); !strings.Contains(page, `aria-keyshortcuts="Alt+Shift+M" hidden>`) {
		t.Error("the Move to… button isn't hidden while the TV plays")
	}
}

// TestMoveShortQueue: a batch of the queue that the Kitchen doesn't take, after the first plays: the move itself went
// well, the Living Room's play mode comes over all the same, and the Kitchen's next page says how far the queue got.
func TestMoveShortQueue(t *testing.T) {
	m := newMoveHouse(t, false)
	m.s.queue = nil
	for i := range 40 {
		m.s.queue = append(m.s.queue, qItem{"x-file-cifs://nas/music/" + strconv.Itoa(i) + ".flac", fileProto, 0})
	}
	m.k.f.refuse = 2
	note, rec := m.move("RINCON_K")
	if note != "" || rec.Code != http.StatusSeeOther {
		t.Fatalf("the move: %d, note %q", rec.Code, note)
	}
	settled(m.tgt)
	m.k.f.mu.Lock()
	mode := m.k.f.mode
	m.k.f.mu.Unlock()
	if mode != "SHUFFLE" {
		t.Errorf("play mode %q after a short queue, want the Living Room's SHUFFLE", mode)
	}
	page := func() string {
		r := httptest.NewRequest(http.MethodGet, "http://192.168.8.147:8788/settings", nil)
		r.AddCookie(&http.Cookie{Name: "room", Value: "RINCON_K"})
		rec := httptest.NewRecorder()
		m.app.ServeHTTP(rec, r)
		return rec.Body.String()
	}
	if p := page(); !strings.Contains(p, "Kitchen has 16 of 40 tracks in its queue: ") {
		t.Errorf("the Kitchen's next page doesn't say how far the queue got")
	}
	if p := page(); strings.Contains(p, "tracks in its queue") {
		t.Error("a late note is said more than once")
	}
}

// TestLateNoteWaitsForAnotherMessage: a page that shows a message of its own leaves a late note for the next page, which
// says it, once.
func TestLateNoteWaitsForAnotherMessage(t *testing.T) {
	f, app, _ := newFakeHouse(t)
	lateNote(room{Host: f.host}, "Kitchen has 16 of 40 tracks in its queue: a batch of tracks took too long to answer.")
	get := func(method, note string) string {
		r := httptest.NewRequest(method, "http://192.168.8.147:8788/now", nil)
		r.AddCookie(&http.Cookie{Name: "room", Value: "RINCON_L"})
		if note != "" {
			r.AddCookie(&http.Cookie{Name: "note", Value: note})
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, r)
		return rec.Body.String()
	}
	if p := get(http.MethodGet, "Another+message."); !strings.Contains(p, "Another message.") || strings.Contains(p, "tracks in its queue") {
		t.Error("a page with a message of its own takes the late note too")
	}
	get(http.MethodHead, "")
	if p := get(http.MethodGet, ""); !strings.Contains(p, "16 of 40 tracks in its queue") {
		t.Error("the late note was lost")
	}
	if p := get(http.MethodGet, ""); strings.Contains(p, "tracks in its queue") {
		t.Error("the late note is said twice")
	}
}

// TestEnqueueTimedOutBatch: a batch of Spotify's whose answer comes after Deck stopped waiting but was queued all the
// same is taken as queued, where the queue grew by it; one that isn't there is not sent again, but its error stays.
func TestEnqueueTimedOutBatch(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	tr := lan.Transport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = 50 * time.Millisecond
	oldLookup, oldTries, oldEvery := lanLookup, landTries, landEvery
	lanLookup, landTries, landEvery = &http.Client{Transport: tr, Timeout: time.Second}, 20, 20*time.Millisecond
	defer func() { lanLookup, landTries, landEvery = oldLookup, oldTries, oldEvery }()
	batch := []entry{{ID: "spotify:track:ABC", Title: "T", Res: &res{URL: spotifyTrack, ProtocolInfo: spotifyProtocol}}}

	f := &fakePlayer{delay: 200 * time.Millisecond}
	srv := httptest.NewServer(f)
	defer srv.Close()
	g := room{ID: "RINCON_K", Name: "Kitchen", Host: srv.Listener.Addr().String()}
	n, err := enqueue(t.Context(), g, batch, 0, false)
	if err != nil || n != 1 {
		t.Errorf("a slow batch that was queued: place %d, error %v", n, err)
	}

	f2 := &fakePlayer{delay: 200 * time.Millisecond, skipAdd: true}
	srv2 := httptest.NewServer(f2)
	defer srv2.Close()
	g2 := room{ID: "RINCON_K", Name: "Kitchen", Host: srv2.Listener.Addr().String()}
	if _, err := enqueue(t.Context(), g2, batch, 0, false); err == nil {
		t.Error("a batch that isn't in the queue is taken as queued")
	}
	time.Sleep(300 * time.Millisecond) // the slow request ends on the fake: nothing was sent twice
	f2.mu.Lock()
	defer f2.mu.Unlock()
	if f2.adds != 1 {
		t.Errorf("the batch was sent %d times, want once", f2.adds)
	}

	f3 := &fakePlayer{delay: 200 * time.Millisecond, skipAdd: true}
	srv3 := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("SOAPACTION"), "#AddMultipleURIsToQueue") {
			f3.mu.Lock()
			f3.queue = append(f3.queue, nasA)
			f3.mu.Unlock()
		}
		f3.ServeHTTP(rw, r)
	}))
	defer srv3.Close()
	g.Host = srv3.Listener.Addr().String()
	if _, err := enqueue(t.Context(), g, batch, 0, false); err == nil {
		t.Error("a different track added while the request timed out was counted as the batch")
	}
}
