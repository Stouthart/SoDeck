package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestFill: the tapped item's batch goes in first and plays, then the next, then the earlier and the rest; the queue
// ends in the list's order, whichever batch holds the tapped item.
func TestFill(t *testing.T) {
	list := make([]int, 40)
	for i := range list {
		list[i] = i
	}
	var batches [][]int
	for i := 0; i < len(list); i += 16 {
		batches = append(batches, list[i:min(i+16, len(list))])
	}
	for _, play := range []int{0, 5, 16, 20, 39} {
		var queue []int // as a speaker keeps it: position n is queue[n-1]
		var order []int // the batches, by their first item, in the order they went in
		played := -1
		err := fill(batches, play, func() bool { return true }, func(n int) error {
			played = queue[n-1]
			return nil
		}, func(b []int, pos int) (int, error) {
			order = append(order, b[0])
			if pos == 0 {
				pos = len(queue) + 1
			}
			queue = slices.Insert(queue, pos-1, b...)
			return pos, nil
		})
		if err != nil || !slices.Equal(queue, list) || played != play {
			t.Errorf("play %d: err %v, played %d, queue %v", play, err, played, queue)
		}
		if k := play / 16; order[0] != k*16 {
			t.Errorf("play %d: batch %d went in first, want %d", play, order[0], k*16)
		}
	}
	// Overtaken by a newer play after the first batch: nothing more goes in.
	n := 0
	fill(batches, 0, func() bool { return n < 1 }, func(int) error { return nil }, func(b []int, pos int) (int, error) {
		n++
		return 1, nil
	})
	if n != 1 {
		t.Errorf("an overtaken fill put in %d batches, want 1", n)
	}
}

// fakePlayer answers a speaker's AVTransport actions as far as a play needs, keeping its queue and recording the
// actions in order.
type fakePlayer struct {
	mu      sync.Mutex
	queue   []string
	actions []string
	mode    string
	track   int           // the queue track playing, from 1
	added   string        // the last album's or playlist's own link queued
	adds    int           // batches taken
	metas   []string      // the metadata of each batch taken
	refuse  int           // from this batch on, they're refused (500); 0: none
	delay   time.Duration // a batch is answered this late, after it is taken (a speaker looking its tracks up)
	skipAdd bool          // a batch is answered but not queued
	api     int           // the newer local API: 0 none, 1 takes an album or playlist (playback/content), 2 refuses it
	loaded  string        // the last playback/content body taken
	loads   []string      // what playback/content queues: L1, L2 and L3 when none
}

// settled waits till g's queue is filled: the rest of a list goes in after the answer, under the fill's lock, so
// taking that lock once is the wait.
func settled(g room) {
	f := fillOf(g)
	f.mu.Lock()
	defer f.mu.Unlock()
}

var tagRE = regexp.MustCompile(`<(\w+)>([^<]*)</`)

func (f *fakePlayer) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	if r.URL.Path == "/api/v1/groups/RINCON_K:1/playback/content" && f.api == 1 { // three tracks, as the speaker queues them
		var c struct{ QueueAction string }
		json.Unmarshal(b, &c)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.actions, f.loaded = append(f.actions, "content "+c.QueueAction), string(b)
		at := len(f.queue)
		if c.QueueAction == "INSERT_NEXT" {
			at = f.track
		}
		loads := f.loads
		if loads == nil {
			loads = []string{"L1", "L2", "L3"}
		}
		f.queue = slices.Insert(f.queue, at, loads...)
		rw.Write([]byte("{}"))
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		http.NotFound(rw, r)
		return
	}
	_, action, ok := strings.Cut(r.Header.Get("SOAPACTION"), "#")
	if !ok { // a page or a cover the player doesn't serve
		http.NotFound(rw, r)
		return
	}
	action = strings.TrimSuffix(action, `"`)
	args := map[string]string{}
	for _, m := range tagRE.FindAllStringSubmatch(string(b), -1) {
		args[m[1]] = m[2]
	}
	if action == "AddMultipleURIsToQueue" && f.delay > 0 {
		time.Sleep(f.delay)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.actions = append(f.actions, action)
	out := ""
	switch action {
	case "Browse":
		start, _ := strconv.Atoi(args["StartingIndex"])
		count, _ := strconv.Atoi(args["RequestedCount"])
		var items strings.Builder
		returned := 0
		for i := start; i < len(f.queue) && returned < count; i++ {
			items.WriteString("<item><res>")
			items.WriteString(esc(f.queue[i]))
			items.WriteString("</res></item>")
			returned++
		}
		rw.Write(reply("ContentDirectory", "Browse", "<Result>"+esc(didlHead+items.String()+"</DIDL-Lite>")+
			"</Result><NumberReturned>"+strconv.Itoa(returned)+"</NumberReturned><TotalMatches>"+
			strconv.Itoa(len(f.queue))+"</TotalMatches><UpdateID>1</UpdateID>"))
		return
	case "GetZoneGroupAttributes":
		if f.api > 0 {
			out = "<CurrentZoneGroupID>RINCON_K:1</CurrentZoneGroupID>"
		}
		rw.Write(reply("ZoneGroupTopology", "GetZoneGroupAttributes", out))
		return
	case "GetMediaInfo":
		out = "<CurrentURI>x-rincon-queue:RINCON_K#0</CurrentURI>"
	case "GetTransportSettings":
		out = "<PlayMode>" + f.mode + "</PlayMode>"
	case "GetTransportInfo": // a track started plays at once
		out = "<CurrentTransportState>PLAYING</CurrentTransportState>"
	case "GetPositionInfo":
		out = "<Track>" + strconv.Itoa(f.track) + "</Track>"
	case "SetPlayMode":
		f.mode = args["NewPlayMode"]
	case "RemoveAllTracksFromQueue":
		f.queue = nil
	case "AddMultipleURIsToQueue":
		if f.adds++; f.refuse > 0 && f.adds >= f.refuse {
			http.Error(rw, "busy", http.StatusInternalServerError)
			return
		}
		f.metas = append(f.metas, args["EnqueuedURIsMetaData"])
		if f.skipAdd {
			out = "<FirstTrackNumberEnqueued>1</FirstTrackNumberEnqueued>"
			break
		}
		uris := strings.Fields(strings.ReplaceAll(args["EnqueuedURIs"], "&amp;", "&"))
		pos, _ := strconv.Atoi(args["DesiredFirstTrackNumberEnqueued"])
		if pos == 0 {
			pos = len(f.queue) + 1
		}
		f.queue = slices.Insert(f.queue, pos-1, uris...)
		out = "<FirstTrackNumberEnqueued>" + strconv.Itoa(pos) + "</FirstTrackNumberEnqueued>"
	case "AddURIToQueue": // a whole album or playlist: the speaker queues its three tracks itself
		pos, _ := strconv.Atoi(args["DesiredFirstTrackNumberEnqueued"])
		if pos == 0 {
			pos = len(f.queue) + 1
		}
		f.queue = slices.Insert(f.queue, pos-1, "C1", "C2", "C3")
		f.added = strings.ReplaceAll(args["EnqueuedURI"], "&amp;", "&")
		out = "<FirstTrackNumberEnqueued>" + strconv.Itoa(pos) + "</FirstTrackNumberEnqueued><NumTracksAdded>3</NumTracksAdded>"
	case "Seek":
		f.actions[len(f.actions)-1] += " " + args["Target"]
	}
	rw.Write([]byte(envelope + "<u:" + action + `Response xmlns:u="urn:schemas-upnp-org:service:AVTransport:1">` + out +
		"</u:" + action + "Response></s:Body></s:Envelope>"))
}

// TestPlayTracks plays the 20th of 40 tracks on a fake speaker with shuffle on: shuffle goes off while the queue
// fills, the tapped track plays as soon as its batch is in, the queue ends whole and in order, and shuffle comes back.
func TestPlayTracks(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	f := &fakePlayer{mode: "SHUFFLE"}
	srv := httptest.NewServer(f)
	defer srv.Close()
	g := room{ID: "RINCON_K", Name: "Kitchen", Host: srv.Listener.Addr().String()}
	var tracks []entry
	for i := range 40 {
		tracks = append(tracks, entry{ID: strconv.Itoa(i), Title: "T" + strconv.Itoa(i),
			Res: &res{URL: "http://192.168.8.2:9790/" + strconv.Itoa(i) + ".flac", ProtocolInfo: "http-get:*:audio/flac:*"}})
	}
	if err := playTracks(context.Background(), g, tracks, 19, takeTurn(g)); err != nil {
		t.Fatal(err)
	}
	fillOf(g).mu.Lock() // the rest of the queue goes in after the answer: wait for it
	defer fillOf(g).mu.Unlock()
	f.mu.Lock()
	defer f.mu.Unlock()
	want := make([]string, 40)
	for i := range want {
		want[i] = tracks[i].Res.URL
	}
	if !slices.Equal(f.queue, want) {
		t.Errorf("queue %v", f.queue)
	}
	if f.mode != "SHUFFLE" {
		t.Errorf("play mode %q after, want SHUFFLE back", f.mode)
	}
	// Shuffle off before the queue changes; the tapped track (4th of batch 2, at 4) plays right after its batch.
	got := strings.Join(f.actions, ", ")
	if !strings.HasPrefix(got, "GetMediaInfo, GetTransportSettings, SetPlayMode, RemoveAllTracksFromQueue, "+
		"AddMultipleURIsToQueue, Seek 4, Play, AddMultipleURIsToQueue") || !strings.HasSuffix(got, "SetPlayMode") {
		t.Errorf("actions: %s", got)
	}
}

// TestFillFails: a batch refused after the tapped track plays is said in the log, as its page has its answer by then;
// the play itself went well.
func TestFillFails(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	f := &fakePlayer{refuse: 2}
	srv := httptest.NewServer(f)
	defer srv.Close()
	g := room{ID: "RINCON_K", Name: "Kitchen", Host: srv.Listener.Addr().String()}
	var tracks []entry
	for i := range 40 {
		tracks = append(tracks, entry{ID: strconv.Itoa(i), Title: "T" + strconv.Itoa(i),
			Res: &res{URL: "http://192.168.8.2:9790/" + strconv.Itoa(i) + ".flac", ProtocolInfo: "http-get:*:audio/flac:*"}})
	}
	if err := playTracks(context.Background(), g, tracks, 0, takeTurn(g)); err != nil {
		t.Fatalf("the play, its first batch in: %v", err)
	}
	settled(g) // the rest goes in after the answer: wait for it
	f.mu.Lock()
	n := len(f.queue)
	f.mu.Unlock()
	if n != 16 || !strings.Contains(buf.String(), `queue on "Kitchen", after its first tracks: HTTP 500`) {
		t.Errorf("%d tracks queued, want the first 16; log %q", n, buf.String())
	}
	// A first batch refused is the play's own error, not the log's.
	buf.Reset()
	f.mu.Lock()
	f.adds, f.refuse = 0, 1
	f.mu.Unlock()
	if err := playTracks(context.Background(), g, tracks, 0, takeTurn(g)); err == nil || buf.Len() != 0 {
		t.Errorf("a first batch refused: err %v, log %q", err, buf.String())
	}
}

// TestQueueChoices: Play next puts tracks right after the one playing, without playing; Add to end of queue puts them
// last.
func TestQueueChoices(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	f := &fakePlayer{mode: "NORMAL", track: 2, queue: []string{"a", "b", "c", "d"}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	g := room{ID: "RINCON_K", Name: "Kitchen", Host: srv.Listener.Addr().String()}
	tracks := func(names ...string) []entry {
		var es []entry
		for _, n := range names {
			es = append(es, entry{ID: n, Title: n, Res: &res{URL: n, ProtocolInfo: "http-get:*:audio/flac:*"}})
		}
		return es
	}
	step := func(how string, names ...string) string {
		t.Helper()
		f.mu.Lock()
		f.actions = nil
		f.mu.Unlock()
		if err := queueTracks(t.Context(), g, tracks(names...), how, always); err != nil {
			t.Fatal(err)
		}
		settled(g) // the rest goes in after the answer: wait for it
		f.mu.Lock()
		defer f.mu.Unlock()
		return strings.Join(f.queue, "") + " " + strings.Join(f.actions, ",")
	}
	if got := step("next", "x", "y"); got != "abxycd GetMediaInfo,GetPositionInfo,AddMultipleURIsToQueue" {
		t.Errorf("next: %s", got)
	}
	if got := step("end", "w"); got != "abxycdw GetMediaInfo,AddMultipleURIsToQueue" {
		t.Errorf("end: %s", got)
	}
}

// TestQueueContainer: a Spotify album or playlist goes in whole by its own link, one request, as the ⋮'s choices say;
// Play all (replace) empties the queue and plays its first track, shuffle off meanwhile and back after.
func TestQueueContainer(t *testing.T) {
	album, meta, ok := spotifyOf(nil).containerOf("spotify:album:6PAB5rJADQ7HFjp0fzKjba", "LP & more", 9, 2)
	if !ok || album != "x-rincon-cpcontainer:1004206cspotify%3aalbum%3a6PAB5rJADQ7HFjp0fzKjba?sid=9&flags=8300&sn=2" ||
		!strings.Contains(meta, `id="1004206cspotify%3aalbum%3a6PAB5rJADQ7HFjp0fzKjba"`) ||
		!strings.Contains(meta, "<dc:title>LP &amp; more</dc:title>") ||
		!strings.Contains(meta, "<upnp:class>object.container.album.musicAlbum</upnp:class>") ||
		!strings.Contains(meta, ">SA_RINCON2311_X_#Svc2311-0-Token</desc>") {
		t.Fatalf("album %q %s", album, meta)
	}
	list, _, ok := spotifyOf(nil).containerOf("spotify:playlist:1445a78tePUIYkMYrI5b9n", "Mix", 9, 2)
	if !ok || list != "x-rincon-cpcontainer:1006206cspotify%3aplaylist%3a1445a78tePUIYkMYrI5b9n?sid=9&flags=8300&sn=2" {
		t.Errorf("playlist %q", list)
	}
	for _, c := range []struct {
		id               string
		service, account int
	}{{"spotify:track:1", 9, 2}, {"yourmusic_songs", 9, 2}, {"spotify:album:1", 0, 2}, {"spotify:album:1", 9, 0}} {
		if _, _, ok := spotifyOf(nil).containerOf(c.id, "x", c.service, c.account); ok {
			t.Errorf("%+v taken as an album or playlist", c)
		}
	}

	defer swapLAN(func(netip.Addr) bool { return true })()
	f := &fakePlayer{mode: "NORMAL", track: 2, queue: []string{"a", "b", "c", "d"}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	g := room{ID: "RINCON_K", Name: "Kitchen", Host: srv.Listener.Addr().String()}
	step := func(how string) string {
		t.Helper()
		f.mu.Lock()
		f.actions = nil
		f.mu.Unlock()
		wanted := always
		if how == "replace" {
			wanted = takeTurn(g)
		}
		if err := queueContainer(t.Context(), g, list, meta, how, "", 0, nil, wanted); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.added != list {
			t.Errorf("%s queued %q", how, f.added)
		}
		return strings.Join(f.queue, "") + " " + strings.Join(f.actions, ",")
	}
	// A speaker without the newer API (no group id): the album or playlist goes in by AddURIToQueue.
	if got := step("next"); got != "abC1C2C3cd GetMediaInfo,GetPositionInfo,GetZoneGroupAttributes,AddURIToQueue" {
		t.Errorf("next: %s", got)
	}
	if got := step("end"); got != "abC1C2C3cdC1C2C3 GetMediaInfo,GetZoneGroupAttributes,AddURIToQueue" {
		t.Errorf("end: %s", got)
	}
	// Play all with shuffle on starts a random track, as the Sonos app: here the last of three.
	f.mode = "SHUFFLE"
	defer func(p func(int) int) { pick = p }(pick)
	pick = func(n int) int { return n - 1 }
	if got := step("replace"); got != "C1C2C3 GetMediaInfo,GetTransportSettings,SetPlayMode,RemoveAllTracksFromQueue,GetZoneGroupAttributes,AddURIToQueue,Seek 3,Play,GetTransportInfo,SetPlayMode" {
		t.Errorf("replace: %s", got)
	}
	if f.mode != "SHUFFLE" {
		t.Errorf("play mode %q after, want SHUFFLE back", f.mode)
	}
}

// TestLoadContainer: where the speaker has the newer API, a service's album or playlist goes in by playback/content,
// as the Sonos app adds one, naming it by its id, service and account; at the end, or after the track playing; Play
// all (replace) waits till it's in and plays its first track (with shuffle on, a random one), as by AddURIToQueue.
// A speaker refusing it gets AddURIToQueue.
func TestLoadContainer(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	defer func(d time.Duration) { loadEvery = d }(loadEvery)
	loadEvery = time.Millisecond
	list, meta, _ := spotifyOf(nil).containerOf("spotify:playlist:1445a78tePUIYkMYrI5b9n", "Mix", 9, 2)
	f := &fakePlayer{mode: "NORMAL", track: 2, queue: []string{"a", "b", "c", "d"}, api: 1}
	srv := httptest.NewServer(f)
	defer srv.Close()
	g := room{ID: "RINCON_K", Name: "Kitchen", Host: srv.Listener.Addr().String()}
	step := func(how string) string {
		t.Helper()
		f.mu.Lock()
		f.actions = nil
		f.mu.Unlock()
		wanted := always
		if how == "replace" {
			wanted = takeTurn(g)
		}
		if err := queueContainer(t.Context(), g, list, meta, how, "", 0, nil, wanted); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		return strings.Join(f.queue, "") + " " + strings.Join(f.actions, ",")
	}
	if got := step("next"); got != "abL1L2L3cd GetMediaInfo,GetPositionInfo,GetZoneGroupAttributes,Browse,content INSERT_NEXT,Browse" {
		t.Errorf("next: %s", got)
	}
	if want := `{"id":{"accountId":"sn_2","objectId":"spotify:playlist:1445a78tePUIYkMYrI5b9n","serviceId":"9"},"queueAction":"INSERT_NEXT","type":"playlist"}`; f.loaded != want {
		t.Errorf("loaded %s, want %s", f.loaded, want)
	}
	if got := step("end"); got != "abL1L2L3cdL1L2L3 GetMediaInfo,GetZoneGroupAttributes,Browse,content APPEND,Browse" {
		t.Errorf("end: %s", got)
	}
	f.mode = "SHUFFLE"
	defer func(p func(int) int) { pick = p }(pick)
	pick = func(n int) int { return n - 1 }
	if got := step("replace"); got != "L1L2L3 GetMediaInfo,GetTransportSettings,SetPlayMode,RemoveAllTracksFromQueue,GetZoneGroupAttributes,Browse,content APPEND,Browse,Seek 3,Play,GetTransportInfo,SetPlayMode" {
		t.Errorf("replace: %s", got)
	}
	if f.added != "" {
		t.Errorf("AddURIToQueue asked: %s", f.added)
	}
	f.api = 2
	if got := step("end"); got != "L1L2L3C1C2C3 GetMediaInfo,GetZoneGroupAttributes,Browse,AddURIToQueue" {
		t.Errorf("refused: %s", got)
	}

	// From a tapped track: at its place in the list, or found among the tracks where the speaker left one out; the
	// first where it isn't there. Where the queue has it more than once, by how many the list has before it.
	f.api, f.mode = 1, "NORMAL"
	link := func(id string) string { return "x-sonos-spotify:spotify%3atrack%3a" + id + "?sid=9&flags=8224&sn=2" }
	f.loads = []string{link("A"), link("B"), link("C"), link("B"), link("D")}
	for _, c := range []struct {
		track         string
		place, before int
		seek          string
	}{{"spotify:track:C", 2, 0, "Seek 3"}, {"spotify:track:C", 3, 0, "Seek 3"}, {"spotify:track:B", 1, 0, "Seek 2"},
		{"spotify:track:B", 3, 1, "Seek 4"}, {"spotify:track:B", 3, 0, "Seek 2"}, {"spotify:track:B", 4, 1, "Seek 4"},
		{"spotify:track:B", 4, maxQueue, "Seek 4"}, {"spotify:track:D", 0, 0, "Seek 5"}, {"spotify:track:Z", 1, 0, "Seek 1"}} {
		f.mu.Lock()
		f.actions = nil
		f.mu.Unlock()
		if err := queueContainer(t.Context(), g, list, meta, "replace", c.track, c.place, func() int { return c.before }, takeTurn(g)); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		got := strings.Join(f.actions, ",")
		f.mu.Unlock()
		if !strings.Contains(got, ","+c.seek+",Play") {
			t.Errorf("%s at %d: %s, want %s", c.track, c.place, got, c.seek)
		}
	}
}

// TestPlayAllShuffled: Play all (k -1) starts the first track, or with shuffle on a random one; shuffle goes back on
// once it plays.
func TestPlayAllShuffled(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	defer func(p func(int) int) { pick = p }(pick)
	pick = func(n int) int { return n - 2 }
	tracks := make([]entry, 5)
	for i := range tracks {
		tracks[i] = entry{ID: strconv.Itoa(i), Title: "T", Res: &res{URL: strconv.Itoa(i), ProtocolInfo: "http-get:*:audio/flac:*"}}
	}
	for _, c := range []struct{ mode, want string }{{"NORMAL", "Seek 1"}, {"SHUFFLE", "Seek 4"}} {
		f := &fakePlayer{mode: c.mode}
		srv := httptest.NewServer(f)
		g := room{ID: "RINCON_" + c.mode, Name: "Kitchen", Host: srv.Listener.Addr().String()}
		if err := playTracks(t.Context(), g, tracks, -1, takeTurn(g)); err != nil {
			t.Fatal(err)
		}
		settled(g)
		f.mu.Lock()
		got := strings.Join(f.actions, ",")
		f.mu.Unlock()
		if !strings.Contains(got, c.want+",Play") || c.mode == "SHUFFLE" && !strings.HasSuffix(got, "Play,GetTransportInfo,SetPlayMode") {
			t.Errorf("%s: %s", c.mode, got)
		}
		srv.Close()
	}
}

// TestTurns: a play takes the room's turn as it's asked for, before its tracks are read. An older play whose tracks
// come late, after a newer play and a Clear queue went through, changes nothing: the queue stays as they left it.
func TestTurns(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	f := &fakePlayer{mode: "NORMAL"}
	srv := httptest.NewServer(f)
	defer srv.Close()
	g := room{ID: "RINCON_T", Name: "Kitchen", Host: srv.Listener.Addr().String()}
	tracks := func(names ...string) []entry {
		var es []entry
		for _, n := range names {
			es = append(es, entry{ID: n, Title: n, Res: &res{URL: n, ProtocolInfo: "http-get:*:audio/flac:*"}})
		}
		return es
	}
	settle := func() { settled(g) }
	queue := func() string { f.mu.Lock(); defer f.mu.Unlock(); return strings.Join(f.queue, "") }

	older := takeTurn(g) // asked for first; its tracks are still being read
	if err := playTracks(t.Context(), g, tracks("n", "e", "w"), 0, takeTurn(g)); err != nil {
		t.Fatal(err)
	}
	settle()
	if err := playTracks(t.Context(), g, tracks("o", "l", "d"), 0, older); err != nil { // its tracks came late
		t.Fatal(err)
	}
	settle()
	if q := queue(); q != "new" {
		t.Errorf("after a newer play, the older one's tracks came: queue %q, want new", q)
	}

	older = takeTurn(g)
	clear := takeTurn(g) // Clear queue, asked for after it
	f.mu.Lock()
	if clear() {
		f.queue = nil
	}
	f.mu.Unlock()
	if err := queueContainer(t.Context(), g, "x-rincon-cpcontainer:old", "", "replace", "", 0, nil, older); err != nil {
		t.Fatal(err)
	}
	if err := playFavorite(t.Context(), g, favorite{URI: "x-sonosapi-stream:old"}, older); err != nil {
		t.Fatal(err)
	}
	if q := queue(); q != "" {
		t.Errorf("after Clear queue, an older play changed the queue: %q", q)
	}
}

// TestLoadInSteps: a speaker may take a long list in more than one step (3 tracks, then 3 more 30 ms later): a track
// tapped past the first step is waited for, and plays, rather than the list from its first track.
func TestLoadInSteps(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	defer func(d time.Duration) { loadEvery = d }(loadEvery)
	loadEvery = time.Millisecond
	list, meta, _ := spotifyOf(nil).containerOf("spotify:playlist:1445a78tePUIYkMYrI5b9n", "Mix", 9, 2)
	link := func(id string) string { return "x-sonos-spotify:spotify%3atrack%3a" + id + "?sid=9&flags=8224&sn=2" }
	f := &fakePlayer{mode: "NORMAL", track: 1, queue: []string{"a"}, api: 1,
		loads: []string{link("A"), link("B"), link("C")}}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		f.ServeHTTP(rw, r)
		if strings.HasSuffix(r.URL.Path, "/playback/content") {
			go func() { // the rest of the list, a moment later
				time.Sleep(30 * time.Millisecond)
				f.mu.Lock()
				f.queue = append(f.queue, link("D"), link("E"), link("F"))
				f.mu.Unlock()
			}()
		}
	}))
	defer srv.Close()
	g := room{ID: "RINCON_K", Name: "Kitchen", Host: srv.Listener.Addr().String()}
	if err := queueContainer(t.Context(), g, list, meta, "replace", "spotify:track:E", 4, nil, takeTurn(g)); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	got := strings.Join(f.actions, ",")
	f.mu.Unlock()
	if !strings.Contains(got, ",Seek 5,Play") {
		t.Errorf("tapped the 5th track: %s, want Seek 5", got)
	}
}

// TestTapOvertaken: a newer Play or Clear that comes while the tapped track is looked for in what came is the one
// that counts: the tapped track isn't played after it.
func TestTapOvertaken(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	defer func(d time.Duration) { loadEvery = d }(loadEvery)
	loadEvery = time.Millisecond
	list, meta, _ := spotifyOf(nil).containerOf("spotify:playlist:1445a78tePUIYkMYrI5b9n", "Mix", 9, 2)
	link := func(id string) string { return "x-sonos-spotify:spotify%3atrack%3a" + id + "?sid=9&flags=8224&sn=2" }
	f := &fakePlayer{mode: "NORMAL", track: 1, queue: []string{"a"}, api: 1,
		loads: []string{link("A"), link("B"), link("C")}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	g := room{ID: "RINCON_K", Name: "Kitchen", Host: srv.Listener.Addr().String()}
	asks := 0
	wanted := func() bool { asks++; return asks <= 3 } // the turn is still this one's until the list is in
	if err := queueContainer(t.Context(), g, list, meta, "replace", "spotify:track:B", 1, nil, wanted); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	got := strings.Join(f.actions, ",")
	f.mu.Unlock()
	if asks != 4 || strings.Contains(got, "Seek") || strings.Contains(got, "Play") {
		t.Errorf("asked the turn %d times; played after a newer one: %s", asks, got)
	}
}

// TestLoadUnknownAccount: a service's album whose link has the account Deck uses while it knows none goes in by
// AddURIToQueue, where the speaker puts the household's own in; the newer API took that number and loaded nothing.
// Then the account is learned from the queue: not from a link with that number still in it, from the speaker's own.
func TestLoadUnknownAccount(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	list, meta, ok := qobuzOf(nil).containerOf("album:x1", "LP", 31, accountFallback)
	f := &fakePlayer{mode: "NORMAL", track: 1, queue: []string{"a"}, api: 1}
	srv := httptest.NewServer(f)
	defer srv.Close()
	g := room{ID: "RINCON_K", Name: "Kitchen", Host: srv.Listener.Addr().String()}
	if err := queueContainer(t.Context(), g, list, meta, "end", "", 0, nil, always); !ok || err != nil {
		t.Fatal(ok, err)
	}
	f.mu.Lock()
	if f.loaded != "" || f.added != list {
		t.Errorf("loaded %q, added %q", f.loaded, f.added)
	}
	f.mu.Unlock()

	st := testStore(t)
	if err := st.update(func(s *settings) {
		s.Qobuz = &serviceLogin{Service: 31, URI: "https://www.qobuz.com/api.xml/0.3/sonos", Token: "t", Key: "k"}
	}); err != nil {
		t.Fatal(err)
	}
	sv := qobuzOf(st)
	link := func(sn string) string {
		return "<res>x-sonos-http:track%3a1%3a6.flac?sid=31&amp;flags=8232&amp;sn=" + sn + "</res>"
	}
	queue := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body)
		rw.Write(reply("ContentDirectory", "Browse", "<Result>"+esc("<DIDL-Lite><item>"+link("1")+"</item><item>"+
			link("6")+"</item></DIDL-Lite>")+"</Result>"))
	}))
	defer queue.Close()
	sv.relearn(t.Context(), queue.Listener.Addr().String())
	if l, _ := sv.login(); l.Account != 6 {
		t.Errorf("account learned: %d, want 6", l.Account)
	}
}

// TestLoadTakenUnanswered: a speaker that took a list in but didn't answer in time has it once, also where the first
// read of the queue finds it as it was: it isn't asked again the older way (AddURIToQueue), which would queue it twice.
func TestLoadTakenUnanswered(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	defer func(d time.Duration) { loadEvery = d }(loadEvery)
	loadEvery = time.Millisecond
	list, meta, _ := spotifyOf(nil).containerOf("spotify:playlist:1445a78tePUIYkMYrI5b9n", "Mix", 9, 2)
	f := &fakePlayer{mode: "NORMAL", track: 1, queue: []string{"a"}, api: 1}
	taking := false // under f.mu
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/playback/content") {
			f.mu.Lock()
			taking = true // taken, and no answer: the connection ends
			f.mu.Unlock()
			if c, _, err := http.NewResponseController(rw).Hijack(); err == nil {
				c.Close()
			}
			return
		}
		f.ServeHTTP(rw, r)
		f.mu.Lock()
		if taking { // in after the first read, which still finds the queue as it was
			f.queue, taking = append(f.queue, "L1", "L2", "L3"), false
		}
		f.mu.Unlock()
	}))
	defer srv.Close()
	g := room{ID: "RINCON_K", Name: "Kitchen", Host: srv.Listener.Addr().String()}
	if err := queueContainer(t.Context(), g, list, meta, "end", "", 0, nil, always); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.added != "" || len(f.queue) != 4 {
		t.Errorf("queue %q, AddURIToQueue %q", f.queue, f.added)
	}
}

// TestFavoritePlaysOn: a favorite plays though the page that asked went elsewhere meanwhile, as a play does.
func TestFavoritePlaysOn(t *testing.T) {
	f, app, h := newFakeHouse(t)
	h.favs.local.adopt([]entry{{ID: "FV:2/1", Title: "A", Fav: &favorite{URI: "http://192.0.2.1/a.flac"}}}, true)
	h.snapshot(t.Context(), lanDeadline) // the rooms, read before
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the page is gone already
	f.took()
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "http://192.168.8.147:8788/play/favorite",
		strings.NewReader(url.Values{"id": {"FV:L/1"}, "back": {"/"}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://192.168.8.147:8788")
	r.AddCookie(&http.Cookie{Name: "room", Value: "RINCON_K"})
	app.ServeHTTP(httptest.NewRecorder(), r)
	if took := f.took(); !strings.Contains(took, "Play") {
		t.Errorf("the favorite didn't play: %q", took)
	}
	h.snapshot(t.Context(), lanDeadline) // the rooms' read the play started, done before the fake goes
}

// TestMuteUnread: Mute toggles from the state read right before; a read that fails sends nothing, rather than mute a
// room that may be muted already (a tap meant to unmute it would then leave it muted, and say nothing). An answer
// without the state, or with a word that isn't one, is as unread; a state as UPnP may spell it is read.
func TestMuteUnread(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	for _, c := range []struct {
		name, answer, set string // answer "": the read fails; set "": nothing may be sent
	}{
		{"failed", "", ""},
		{"no state", "<Other>0</Other>", ""},
		{"another word", "<CurrentMute>unknown</CurrentMute>", ""},
		{"muted", "<CurrentMute>1</CurrentMute>", "<DesiredMute>0</DesiredMute>"},
		{"not muted, as a word", "<CurrentMute>False</CurrentMute>", "<DesiredMute>1</DesiredMute>"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var mu sync.Mutex
			var sent []string
			srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				_, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
				mu.Lock()
				sent = append(sent, action+" "+string(body))
				mu.Unlock()
				if action == "GetMute" {
					if c.answer == "" {
						http.Error(rw, "busy", http.StatusInternalServerError)
						return
					}
					rw.Write(reply("RenderingControl", action, c.answer))
					return
				}
				rw.Write(reply("RenderingControl", action, ""))
			}))
			defer srv.Close()
			g := room{ID: "RINCON_K", Name: "Kitchen", Host: srv.Listener.Addr().String(), Own: srv.Listener.Addr().String()}
			err := toggleMute(t.Context(), g)
			mu.Lock()
			defer mu.Unlock()
			set := slices.IndexFunc(sent, func(s string) bool { return strings.HasPrefix(s, "SetMute ") })
			if c.set == "" && (err == nil || set >= 0) {
				t.Errorf("toggle with the mute unread: %v, sent %v", err, sent)
			}
			if c.set != "" && (err != nil || set < 0 || !strings.Contains(sent[set], c.set)) {
				t.Errorf("toggle with the mute read: %v, sent %v, want %s", err, sent, c.set)
			}
		})
	}
}

// TestPlayFavoriteListFile: a favorite that is a music library's playlist file (x-file-cifs://…/name.m3u), an album
// or a playlist by its description, goes into the queue, which it replaces, and plays from its first track; given to
// the speaker to play, it stepped through its tracks with the queue empty. So does a single track, which played with
// the queue empty too, a library's, a server's or a service's. A station plays as it is, and the queue stays.
func TestPlayFavoriteListFile(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	meta := func(link, class string) string {
		return `<DIDL-Lite xmlns:dc="http://purl.org/dc/elements/1.1/" ` +
			`xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/" xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/">` +
			`<item id="S:` + link + `" parentID="" restricted="true">` +
			`<dc:title>+Podcasts</dc:title><upnp:class>` + class + `</upnp:class></item></DIDL-Lite>`
	}
	list := "x-file-cifs://192.168.8.2/podcasts/+Podcasts.m3u"
	track, station := "x-file-cifs://192.168.8.2/podcasts/Episode.mp3", "x-sonosapi-stream:s1?sid=254&flags=32"
	song := "object.item.audioItem.musicTrack"
	for _, c := range []struct {
		f      favorite
		queued bool
	}{
		{favorite{URI: list, Meta: meta(list, "object.container.playlistContainer")}, true},
		{favorite{URI: track, Meta: meta(track, song)}, true},
		{favorite{URI: "http://192.168.8.2:9790/a.flac", Meta: meta("a", song)}, true},
		{favorite{URI: "x-sonos-spotify:spotify%3Atrack%3AA?sid=9&flags=8232&sn=2", Meta: meta("b", song)}, true},
		{favorite{URI: station, Meta: meta(station, "object.item.audioItem.audioBroadcast")}, false},
	} {
		f := &fakePlayer{queue: []string{"old"}}
		srv := httptest.NewServer(f)
		g := room{ID: "RINCON_K", Name: "Living Room", Host: srv.Listener.Addr().String()}
		if err := playFavorite(t.Context(), g, c.f, always); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		queued := f.added == c.f.URI && slices.Equal(f.queue, []string{"C1", "C2", "C3"})
		direct := slices.Contains(f.actions, "SetAVTransportURI") && !slices.Contains(f.actions, "AddURIToQueue") &&
			slices.Equal(f.queue, []string{"old"})
		if queued != c.queued || direct == c.queued {
			t.Errorf("%s: queue %v, actions %v", c.f.URI, f.queue, f.actions)
		}
		f.mu.Unlock()
		srv.Close()
	}
}

// TestFavoriteOvertaken: a newer play asked for while a favorite's is under way is the one that counts: the favorite
// neither empties the queue nor plays after it.
func TestFavoriteOvertaken(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	fav := favorite{URI: "x-sonos-spotify:spotify%3atrack%3aA?sid=9",
		Meta: "<upnp:class>object.item.audioItem.musicTrack</upnp:class>"}
	for during, not := range map[string]string{"GetMediaInfo": "RemoveAllTracksFromQueue", "AddURIToQueue": "Play"} {
		f := &fakePlayer{queue: []string{"old"}}
		g := room{ID: "RINCON_K", Name: "Kitchen"}
		srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.Header.Get("SOAPACTION"), "#"+during+`"`) {
				takeTurn(g)
			}
			f.ServeHTTP(rw, r)
		}))
		g.Host = srv.Listener.Addr().String()
		if err := playFavorite(t.Context(), g, fav, takeTurn(g)); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		if !slices.Contains(f.actions, during) || slices.Contains(f.actions, not) {
			t.Errorf("a newer play during %s: %v", during, f.actions)
		}
		f.mu.Unlock()
		srv.Close()
	}
}

func TestSupersededPlayPreservesQueue(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	for _, name := range []string{"tracks", "container"} {
		t.Run(name, func(t *testing.T) {
			f := &fakePlayer{mode: "SHUFFLE", queue: []string{"original"}}
			var wanted atomic.Bool
			wanted.Store(true)
			srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.Header.Get("SOAPACTION"), "#GetTransportSettings\"") {
					wanted.Store(false) // a newer action took the turn while the speaker was answering
				}
				f.ServeHTTP(rw, r)
			}))
			defer srv.Close()
			g := room{ID: "RINCON_K", Host: srv.Listener.Addr().String()}
			var err error
			if name == "tracks" {
				es := []entry{{ID: "song", Res: &res{URL: "http://" + g.Host + "/song.flac"}}}
				err = replace(t.Context(), g, es, 0, wanted.Load, func() { t.Error("superseded play started") })
			} else {
				err = queueContainer(t.Context(), g, "x-rincon-cpcontainer:playlist", "", "replace", "", 0, nil, wanted.Load)
			}
			if err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if !slices.Equal(f.queue, []string{"original"}) || f.mode != "SHUFFLE" {
				t.Errorf("queue %v, mode %q, actions %v", f.queue, f.mode, f.actions)
			}
		})
	}
}
