package main

import (
	"bytes"
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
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
	action := strings.TrimSuffix(strings.SplitN(r.Header.Get("SOAPACTION"), "#", 2)[1], `"`)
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
	if n != 16 || !strings.Contains(buf.String(), "queue on Kitchen, after its first tracks: HTTP 500") {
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

// TestQueueChoices: Play next puts tracks right after the one playing, without playing; Play now puts them there and
// plays the first, shuffle off meanwhile and back after; Add to end of queue puts them last.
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
		wanted := always
		if how == "now" {
			wanted = takeTurn(g)
		}
		if err := queueTracks(t.Context(), g, tracks(names...), how, wanted); err != nil {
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
	f.mode = "SHUFFLE"
	if got := step("now", "z"); got != "abzxycd GetMediaInfo,GetTransportSettings,SetPlayMode,GetPositionInfo,AddMultipleURIsToQueue,Seek 3,Play,GetTransportInfo,SetPlayMode" {
		t.Errorf("now: %s", got)
	}
	if got := step("end", "w"); got != "abzxycdw GetMediaInfo,AddMultipleURIsToQueue" {
		t.Errorf("end: %s", got)
	}
}

// TestQueueContainer: a Spotify album or playlist goes in whole by its own link, one request, as the Sonos app's
// choices say; Play now and Replace queue play its first track, shuffle off meanwhile and back after.
func TestQueueContainer(t *testing.T) {
	album, meta, ok := spotifyContainer("spotify:album:6PAB5rJADQ7HFjp0fzKjba", "LP & more", 9, 2)
	if !ok || album != "x-rincon-cpcontainer:1004206cspotify%3aalbum%3a6PAB5rJADQ7HFjp0fzKjba?sid=9&flags=8300&sn=2" ||
		!strings.Contains(meta, `id="1004206cspotify%3aalbum%3a6PAB5rJADQ7HFjp0fzKjba"`) ||
		!strings.Contains(meta, "<dc:title>LP &amp; more</dc:title>") ||
		!strings.Contains(meta, "<upnp:class>object.container.album.musicAlbum</upnp:class>") ||
		!strings.Contains(meta, ">SA_RINCON2311_X_#Svc2311-0-Token</desc>") {
		t.Fatalf("album %q %s", album, meta)
	}
	list, _, ok := spotifyContainer("spotify:playlist:1445a78tePUIYkMYrI5b9n", "Mix", 9, 2)
	if !ok || list != "x-rincon-cpcontainer:1006206cspotify%3aplaylist%3a1445a78tePUIYkMYrI5b9n?sid=9&flags=8300&sn=2" {
		t.Errorf("playlist %q", list)
	}
	for _, c := range []struct {
		id               string
		service, account int
	}{{"spotify:track:1", 9, 2}, {"yourmusic_songs", 9, 2}, {"spotify:album:1", 0, 2}, {"spotify:album:1", 9, 0}} {
		if _, _, ok := spotifyContainer(c.id, "x", c.service, c.account); ok {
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
		if how == "now" || how == "replace" {
			wanted = takeTurn(g)
		}
		if err := queueContainer(t.Context(), g, list, meta, how, wanted); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.added != list {
			t.Errorf("%s queued %q", how, f.added)
		}
		return strings.Join(f.queue, "") + " " + strings.Join(f.actions, ",")
	}
	if got := step("next"); got != "abC1C2C3cd GetMediaInfo,GetPositionInfo,AddURIToQueue" {
		t.Errorf("next: %s", got)
	}
	if got := step("end"); got != "abC1C2C3cdC1C2C3 GetMediaInfo,AddURIToQueue" {
		t.Errorf("end: %s", got)
	}
	f.mode = "SHUFFLE"
	if got := step("now"); got != "abC1C2C3C1C2C3cdC1C2C3 GetMediaInfo,GetTransportSettings,SetPlayMode,GetPositionInfo,AddURIToQueue,Seek 3,Play,GetTransportInfo,SetPlayMode" {
		t.Errorf("now: %s", got)
	}
	// Replace queue with shuffle on starts a random track, as the Sonos app: here the last of three.
	defer func(p func(int) int) { pick = p }(pick)
	pick = func(n int) int { return n - 1 }
	if got := step("replace"); got != "C1C2C3 GetMediaInfo,GetTransportSettings,SetPlayMode,RemoveAllTracksFromQueue,AddURIToQueue,Seek 3,Play,GetTransportInfo,SetPlayMode" {
		t.Errorf("replace: %s", got)
	}
	if f.mode != "SHUFFLE" {
		t.Errorf("play mode %q after, want SHUFFLE back", f.mode)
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
	if err := queueContainer(t.Context(), g, "x-rincon-cpcontainer:old", "", "replace", older); err != nil {
		t.Fatal(err)
	}
	if err := playFavorite(t.Context(), g, favorite{URI: "x-sonosapi-stream:old"}, older); err != nil {
		t.Fatal(err)
	}
	if q := queue(); q != "" {
		t.Errorf("after Clear queue, an older play changed the queue: %q", q)
	}
}
