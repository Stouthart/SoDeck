package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// sleeper is a coordinator with a sleep timer: it tells what is left, takes a new one, and answers what a page asks
// about what plays; a player's own settings it hasn't got (a fault), so a room's page shows the timer's card alone.
type sleeper struct {
	mu     sync.Mutex
	left   string   // as the speaker says it: "0:23:10", or "" with none; "-" for a reply without the timer's fields
	set    []string // the durations it was given
	asked  int      // how often it was asked what is left
	reject bool     // the coordinator faults on timer reads
}

func (f *sleeper) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	service, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
	args := map[string]string{}
	for _, m := range tagRE.FindAllStringSubmatch(string(b), -1) {
		args[m[1]] = m[2]
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]string{
		"GetTransportInfo": "<CurrentTransportState>PLAYING</CurrentTransportState>",
		"GetPositionInfo": "<Track>1</Track><TrackMetaData></TrackMetaData><TrackDuration>0:05:00</TrackDuration>" +
			"<RelTime>0:00:02</RelTime><TrackURI>http://192.168.8.2:9790/a.flac</TrackURI>",
		"GetVolume":                  "<CurrentVolume>20</CurrentVolume>",
		"GetMute":                    "<CurrentMute>0</CurrentMute>",
		"GetTransportSettings":       "<PlayMode>NORMAL</PlayMode>",
		"GetCurrentTransportActions": "<Actions>Set, Stop, Pause, Play</Actions>",
		"GetRemainingSleepTimerDuration": "<RemainingSleepTimerDuration>" + f.left + "</RemainingSleepTimerDuration>" +
			"<CurrentSleepTimerGeneration>0</CurrentSleepTimerGeneration>",
		"ConfigureSleepTimer": "",
		"GetMediaInfo":        "<CurrentURI></CurrentURI><CurrentURIMetaData></CurrentURIMetaData>",
	}
	switch action {
	case "GetRemainingSleepTimerDuration":
		f.asked++
	case "ConfigureSleepTimer":
		d := args["NewSleepTimerDuration"]
		f.set, f.left = append(f.set, d), d
	}
	body := out[action]
	if action == "GetRemainingSleepTimerDuration" && f.left == "-" {
		body = ""
	}
	own := []string{"GetBass", "GetTreble", "GetLoudness", "GetRoomCalibrationStatus", "GetEQ", "GetLEDState",
		"GetButtonLockState"}
	if slices.Contains(own, action) || f.reject && action == "GetRemainingSleepTimerDuration" {
		rw.WriteHeader(http.StatusInternalServerError)
		rw.Write([]byte(envelope + `<s:Fault><detail><UPnPError xmlns="urn:schemas-upnp-org:control-1-0">` +
			`<errorCode>402</errorCode></UPnPError></detail></s:Fault></s:Body></s:Envelope>`))
		return
	}
	rw.Write([]byte(envelope + "<u:" + action + `Response xmlns:u="` + service + `">` + body + "</u:" + action +
		"Response></s:Body></s:Envelope>"))
}

// TestSleepCard: the card's row has the six choices, the one lit that covers what is left, Off with none; what is
// left stands beside the title; a grouped room's card says the timer is the group's.
func TestSleepCard(t *testing.T) {
	for _, c := range []struct {
		left, lit int
		head      string
	}{{-1, -1, "Unavailable"}, {0, 0, ""}, {1, 5, "Stops in 1 min"}, {5, 5, "Stops in 5 min"}, {6, 10, "Stops in 6 min"},
		{11, 15, "Stops in 11 min"}, {15, 15, "Stops in 15 min"}, {16, 30, "Stops in 16 min"}, {24, 30, "Stops in 24 min"},
		{31, 60, "Stops in 31 min"}, {60, 60, "Stops in 60 min"}, {61, 60, "Stops in 61 min"}, {120, 60, "Stops in 120 min"}} {
		card := sleepCard(c.left, false, true, "RINCON_K", "/rooms")
		it := card.Items[0]
		if card.ID != "sleep" || card.Left != c.head || card.Note != "" || !card.Live || it.V != c.lit ||
			len(it.Segs) != 6 || it.Segs[0].Name != "Off" || it.Segs[1].V != 5 || it.Segs[5].V != 60 || it.Key != sleepKey ||
			it.Room != "RINCON_K" || it.Card != "sleep" || it.Back != "/rooms" {
			t.Errorf("%d min left: %+v", c.left, card)
		}
	}
	if c := sleepCard(0, true, false, "RINCON_K", "/rooms"); c.Note == "" || c.Live {
		t.Errorf("a grouped room's card: %+v", c)
	}
	for secs, want := range map[int]int{-5: 0, 0: 0, 1: 1, 60: 1, 61: 2, 1390: 24} {
		if got := sleepMinutes(secs); got != want {
			t.Errorf("%d s left shown as %d min, want %d", secs, got, want)
		}
	}
}

// TestSleepTimer sets the timer through Room settings' form, on the group's coordinator though the room is a member:
// a choice as the speaker takes it, Off as none, anything else refused. The pages show it: its card first on Room
// settings, with what is left and the group's note, and Now Playing's line with its way there; neither says so with
// none running.
func TestSleepTimer(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	f := &sleeper{left: "0:23:10"}
	srv := httptest.NewServer(f)
	defer srv.Close()
	host := srv.Listener.Addr().String()
	lead := room{ID: "RINCON_L", Name: "Living Room + 1", Host: host, Own: host, Players: []string{host}, Members: 1}
	l := room{ID: "RINCON_L", Name: "Living Room", Host: host, Own: host, Players: []string{host}}
	k := room{ID: "RINCON_K", Name: "Kitchen", Host: host, Own: host, Players: []string{host}}
	study := room{ID: "RINCON_S", Name: "Study", Host: host, Own: host, Players: []string{host}}
	h := newHousehold()
	close(h.ready)
	h.setTopo(topology{Groups: []room{lead, study}, Rooms: []room{l, k, study},
		GroupOf: map[string]string{l.ID: l.ID, k.ID: l.ID, study.ID: study.ID}}, time.Now())
	app := newWeb(h, testStore(t), pollDefault).routes()
	page := func(path string) string {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "http://192.168.8.147:8788"+path, nil)
		r.AddCookie(&http.Cookie{Name: "room", Value: k.ID})
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, r)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d", path, rec.Code)
		}
		return rec.Body.String()
	}

	rooms := page("/rooms")
	if i, j := strings.Index(rooms, `<section class="section rs" id="sleep" data-live>`),
		strings.Index(rooms, `<section class="section rs"`); i < 0 || i != j {
		t.Error("the sleep timer isn't Room settings' first card, live")
	}
	for _, want := range []string{`<h2>Sleep timer</h2><span class="meta">Stops in 24 min</span>`,
		"the timer stops every room in the group", `<button class="seg on" name="v" value="30" aria-pressed="true">30<`,
		`<button class="seg" name="v" value="0" aria-pressed="false">Off<`, `name="key" value="Sleep"`} {
		if !strings.Contains(rooms, want) {
			t.Errorf("Room settings lacks %q", want)
		}
	}
	if strings.Contains(rooms, "data-sleep-seconds") {
		t.Error("the followed room's card is kept by its state: it has no seconds to count down from")
	}
	other := page("/rooms?room=" + study.ID)
	if strings.Contains(other, "the timer stops every room in the group") {
		t.Error("a room that isn't grouped has the group's warning")
	}
	if !strings.Contains(other, `id="sleep" data-sleep-seconds="1390"`) ||
		!strings.Contains(other, `<span class="meta">Stops in 24 min</span>`) {
		t.Error("another room's card: the minutes shown, and the seconds its countdown starts from")
	}
	now := page("/now")
	want := `<p class="meta sleep"><a href="/rooms?back=%2Fnow#sleep">Stops in <span>24</span> min</a>`
	if !strings.Contains(now, want) {
		t.Errorf("Now Playing lacks %q", want)
	}

	for _, c := range []struct {
		v    string
		code int
	}{{"5", 303}, {"60", 303}, {"0", 303}, {"20", 400}, {"45", 400}, {"120", 400}, {"-15", 400}, {"x", 400}} {
		rec := post(app, "/rooms/set", k.ID, url.Values{"room": {k.ID}, "key": {sleepKey}, "v": {c.v},
			"back": {"/rooms"}, "card": {"sleep"}})
		if rec.Code != c.code {
			t.Errorf("Sleep=%s: %d, want %d", c.v, rec.Code, c.code)
		}
		if c.code == 303 && rec.Header().Get("Location") != "/rooms#sleep" {
			t.Errorf("Sleep=%s goes back to %q", c.v, rec.Header().Get("Location"))
		}
	}
	f.mu.Lock()
	got := strings.Join(f.set, ",")
	f.mu.Unlock()
	if got != "00:05:00,01:00:00," {
		t.Errorf("the speaker was given %q", got)
	}
	gone := url.Values{"room": {"RINCON_GONE"}, "key": {sleepKey}, "v": {"30"}}
	if rec := post(app, "/rooms/set", k.ID, gone); rec.Code != http.StatusBadRequest {
		t.Errorf("a room that isn't there: %d", rec.Code)
	}

	// None running: Off is lit, nothing beside the title, and Now Playing's line stays away.
	rooms, now = page("/rooms"), page("/now")
	if !strings.Contains(rooms, `<div class="head"><h2>Sleep timer</h2><span class="meta"></span>`) ||
		!strings.Contains(rooms, `<button class="seg on" name="v" value="0" aria-pressed="true">Off<`) {
		t.Error("Room settings with no timer: Off isn't lit, or something stands beside the title")
	}
	if !strings.Contains(now, `<p class="meta sleep" hidden>`) {
		t.Error("Now Playing with no timer still has its line")
	}

	// A timer the coordinator doesn't tell, by something that isn't a time or by a reply without the timer's fields:
	// said so, no choice lit, never shown as Off; no line on Now Playing.
	for _, left := range []string{"NOT_IMPLEMENTED", "-"} {
		f.mu.Lock()
		f.left = left
		f.mu.Unlock()
		rooms, now = page("/rooms"), page("/now")
		if !strings.Contains(rooms, `<h2>Sleep timer</h2><span class="meta">Unavailable</span>`) || strings.Contains(rooms, `class="seg on"`) ||
			!strings.Contains(now, `<p class="meta sleep" hidden>`) {
			t.Errorf("a timer answered %q must not appear as Off or show a countdown", left)
		}
	}

	// The coordinator not answering: the note names its room, the timer's keeper, not the room the form was for.
	srv.Close()
	rec := post(app, "/rooms/set", k.ID, url.Values{"room": {k.ID}, "key": {sleepKey}, "v": {"30"}, "back": {"/rooms"}})
	note, _ := cookie(rec, "note")
	if msg, _ := url.QueryUnescape(note); msg != "Living Room didn't answer." {
		t.Errorf("the coordinator down: the note says %q", msg)
	}
}

// TestSleepWatched: a watcher asks the timer once, not at every read, and counts what is left on from then; the read
// after a change made from Deck asks again.
func TestSleepWatched(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	f := &sleeper{left: "0:23:10"}
	srv := httptest.NewServer(f)
	defer srv.Close()
	host := srv.Listener.Addr().String()
	h := newHousehold()
	close(h.ready)
	k := room{ID: "RINCON_K", Name: "Kitchen", Host: host, Own: host, Players: []string{host}}
	h.topo, h.topoAt = topology{Groups: []room{k}, Rooms: []room{k}, GroupOf: map[string]string{k.ID: k.ID}}, time.Now()
	l := newLive(h, time.Hour)
	w := &watcher{room: k.ID, subs: map[chan []byte]time.Time{}, kick: make(chan struct{}, 1)}
	step := func(what string, asked, left int) {
		t.Helper()
		l.poll(w)
		f.mu.Lock()
		n := f.asked
		f.mu.Unlock()
		if n != asked || w.latest.Sleep != left {
			t.Errorf("%s: asked %d times, %d min left; want %d and %d", what, n, w.latest.Sleep, asked, left)
		}
	}
	step("first read", 1, 24)
	step("the next", 1, 24)
	if got := w.latest.Key; got != trackKeys("http://192.168.8.2:9790/a.flac", "", "", "") {
		t.Errorf("a player with no TrackMetaData lost its address key: %q", got)
	}
	w.kept.sleepAt = w.kept.sleepAt.Add(-3 * time.Second) // as if asked 3 s ago: 23:07 left
	step("3 s on", 1, 24)
	w.kept.sleepAt = w.kept.sleepAt.Add(-10 * time.Second) // 22:57
	step("13 s on", 1, 23)
	f.mu.Lock()
	f.left = ""
	f.mu.Unlock()
	w.kept.sleepAsked = w.kept.sleepAsked.Add(-slowAge)
	step("its age: ended meanwhile", 2, 0)
	f.mu.Lock()
	f.left = "1:59:59"
	f.mu.Unlock()
	l.mu.Lock()
	w.kicks++ // as kick does, after a change made from Deck
	l.mu.Unlock()
	step("after a change from Deck", 3, 120)
	if b := fmt.Sprintf("%+v", w.was); !strings.Contains(b, "Sleep:120") {
		t.Errorf("the state sent: %s", b)
	}
}

// TestSleepCacheCoordinator: what a watcher keeps is its coordinator's. Another track leaves the timer kept; another
// coordinator, as after a regrouping, is asked at once, though the same plays there. One read that fails leaves the
// timer counting and the next read asks again; when that fails too it's -1, asked again slowAge later, not at every
// read, and read again once it answers. A single miss never shows.
func TestSleepCacheCoordinator(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	first, second := &sleeper{left: "0:23:10"}, &sleeper{left: "0:03:10"}
	a, b := httptest.NewServer(first), httptest.NewServer(second)
	defer a.Close()
	defer b.Close()
	kitchen := room{ID: "RINCON_K", Host: a.Listener.Addr().String()}
	study := room{ID: "RINCON_S", Host: b.Listener.Addr().String()}
	var kept slow
	step := func(g room, f *sleeper, track string, wantLeft, wantAsked int) {
		t.Helper()
		var now nowPlaying
		kept.read(t.Context(), g, track, &now)
		f.mu.Lock()
		asked := f.asked
		f.mu.Unlock()
		if now.Sleep != wantLeft || asked != wantAsked {
			t.Errorf("%s, track %s: %d min after %d reads; want %d min after %d", g.ID, track, now.Sleep, asked,
				wantLeft, wantAsked)
		}
	}
	step(kitchen, first, "a", 24, 1)
	step(kitchen, first, "b", 24, 1)
	step(study, second, "b", 4, 1)
	reject := func(on bool) {
		second.mu.Lock()
		second.reject = on
		second.mu.Unlock()
	}
	due := func() { kept.sleepAsked = kept.sleepAsked.Add(-slowAge) } // as if slowAge had passed since the last ask
	reject(true)
	due()
	step(study, second, "b", 4, 2)  // one miss: what was read counts on
	step(study, second, "b", -1, 3) // asked again at once, no answer again: unread
	step(study, second, "b", -1, 3) // and not asked at every read
	reject(false)
	due()
	step(study, second, "b", 4, 4)
	reject(true) // a single miss never shows: the read after it has the timer again
	due()
	step(study, second, "b", 4, 5)
	reject(false)
	step(study, second, "b", 4, 6)
	step(study, second, "b", 4, 6)
}
