package main

import (
	"bytes"
	"errors"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// favSpeaker is a speaker's favorites alone (FV:2), in their order, each as it was saved (favItem), as
// ContentDirectory lists, saves and removes them; what was saved and removed, in order.
type favSpeaker struct {
	mu    sync.Mutex
	items []string // each favorite's <item>…</item>, its id in it
	next  int
	rev   int
	did   []string
	deny  string        // a title whose save is refused (UPnP error 402), as a speaker refuses what it can't take
	pause time.Duration // before each answer
	mode  string        // "short": a list read in pages comes short; "changing": its counter moves between pages;
	// "blank", "uncounted", "unrevised", "overfull": a reply with neither counts nor counter, without counts, without its
	// counter, or with more than its total
	whole int // the reads of the list from its start, more than the counter
}

func newFavSpeaker(t *testing.T, saved ...string) (*favSpeaker, string) {
	t.Helper()
	f := &favSpeaker{}
	for _, d := range saved {
		f.add(d)
	}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv.URL + "/MediaServer/ContentDirectory/Control"
}

// add saves didl, as favItem makes one, at the end, under the next number. Under mu, or before serving.
func (f *favSpeaker) add(didl string) string {
	f.next++
	f.rev++
	id := "FV:2/" + strconv.Itoa(f.next)
	_, item, _ := strings.Cut(didl, "<item ")
	item, _, _ = strings.Cut(item, "</DIDL-Lite>")
	f.items = append(f.items, "<item "+strings.Replace(item, `id=""`, `id="`+id+`"`, 1))
	return id
}

// drop removes the favorite titled title, as the Sonos app does.
func (f *favSpeaker) drop(title string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.items = slices.DeleteFunc(f.items, func(it string) bool { return strings.Contains(it, "<dc:title>"+title+"</dc:title>") })
	f.rev++
}

func (f *favSpeaker) took() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	d := f.did
	f.did = nil
	return d
}

func (f *favSpeaker) titles() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, it := range f.items {
		_, t, _ := strings.Cut(it, "<dc:title>")
		t, _, _ = strings.Cut(t, "<")
		out = append(out, t)
	}
	return out
}

func (f *favSpeaker) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	_, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
	arg := func(name string) string {
		_, v, _ := strings.Cut(string(b), "<"+name+">")
		v, _, _ = strings.Cut(v, "</"+name+">")
		return html.UnescapeString(v)
	}
	f.mu.Lock()
	pause := f.pause
	f.mu.Unlock()
	time.Sleep(pause)
	f.mu.Lock()
	defer f.mu.Unlock()
	out := ""
	switch action {
	case "Browse":
		all, rev := f.items, f.rev
		start, _ := strconv.Atoi(arg("StartingIndex"))
		count, _ := strconv.Atoi(arg("RequestedCount"))
		if count == 0 {
			count = len(all)
		}
		items := all[min(start, len(all)):min(start+count, len(all))]
		if count != 1 && start == 0 {
			f.whole++
		}
		if f.mode != "" && count != 1 {
			if f.mode == "changing" && start > 0 { // the first one removed meanwhile: the rest moved up one
				all, rev = all[1:], rev+1
			}
			items = all[min(start, len(all)):min(start+1, len(all))] // a page of one
			if f.mode == "short" && start > 0 {
				items = nil
			}
		}
		out = "<Result>" + esc(`<DIDL-Lite `+didlNS+`>`+strings.Join(items, "")+`</DIDL-Lite>`) +
			"</Result><NumberReturned>" + strconv.Itoa(len(items)) + "</NumberReturned><TotalMatches>" +
			strconv.Itoa(len(all)) + "</TotalMatches><UpdateID>" + strconv.Itoa(rev) + "</UpdateID>"
		if arg("RequestedCount") != "1" {
			empty := "<Result>" + esc(`<DIDL-Lite `+didlNS+`></DIDL-Lite>`) + "</Result>"
			switch f.mode {
			case "blank": // no counts, no change counter: an empty list, by the look of it
				out = empty
			case "uncounted": // the change counter, without counts
				out = empty + "<UpdateID>" + strconv.Itoa(rev) + "</UpdateID>"
			case "unrevised": // counts of none, without the change counter
				out = empty + "<NumberReturned>0</NumberReturned><TotalMatches>0</TotalMatches>"
			case "overfull": // one, of a list of none
				out = "<Result>" + esc(`<DIDL-Lite `+didlNS+`>`+all[0]+`</DIDL-Lite>`) +
					"</Result><NumberReturned>1</NumberReturned><TotalMatches>0</TotalMatches><UpdateID>" +
					strconv.Itoa(rev) + "</UpdateID>"
			}
		}
	case "CreateObject":
		el := arg("Elements")
		_, t, _ := strings.Cut(el, "<dc:title>")
		t, _, _ = strings.Cut(t, "<")
		f.did = append(f.did, "save "+t)
		if t == f.deny {
			rw.WriteHeader(http.StatusInternalServerError)
			rw.Write([]byte(envelope + `<s:Fault><detail><UPnPError><errorCode>402</errorCode></UPnPError></detail>` +
				`</s:Fault></s:Body></s:Envelope>`))
			return
		}
		f.add(el)
	case "DestroyObject":
		id := arg("ObjectID")
		f.did = append(f.did, "remove "+id)
		f.items = slices.DeleteFunc(f.items, func(it string) bool { return strings.Contains(it, `id="`+id+`"`) })
		f.rev++
	}
	rw.Write(reply("ContentDirectory", action, out))
}

// Favorites as the Sonos app and SoDeck save them: a Qobuz track, with the household's account (6); a Spotify track; a
// TuneIn station; a server's track; a Qobuz album saved with no speaker, without the account (0).
var (
	qobuzTrack  = serviceFav("x-sonos-http:track%3a1%3a6.flac?sid=31&flags=8232&sn=6", "Song", "https://static.qobuz.com/a.jpg", "6", "Qobuz")
	spotifyFav  = serviceFav("x-sonos-spotify:spotify%3atrack%3aA?sid=9&flags=8232&sn=2", "Hit", "https://i.scdn.co/image/a", "2", "Spotify")
	tuneIn      = stationFav(station{Name: "Radio", URI: "x-sonosapi-stream:s1?sid=254&flags=8224&sn=0"}, "TuneIn")
	serverTrack = serverFav("http://192.168.8.5:9790/a.flac", track{Title: "Nocturne", Artist: "Alina"},
		`<DIDL-Lite><item><dc:title>Nocturne</dc:title><upnp:class>object.item.audioItem.musicTrack</upnp:class></item></DIDL-Lite>`)
	qobuzAlbumLink = "x-rincon-cpcontainer:1004206calbum%3aB?sid=31&flags=8300&sn=1"
	qobuzAlbum     = favItem("Album", "x-rincon-cpcontainer:*:*:*", qobuzAlbumLink, "https://static.qobuz.com/b.jpg", "Qobuz",
		`<DIDL-Lite `+didlNS+`><item id="1004206calbum%3aB" parentID="" restricted="true"><dc:title>Album</dc:title>`+
			`<upnp:class>object.container.album.musicAlbum</upnp:class><desc id="cdudn" nameSpace="urn:schemas-rinconnetworks-com:metadata-1-0/">`+
			`SA_RINCON7943_X_#Svc7943-0-Token</desc></item></DIDL-Lite>`)
)

// localIn is the list in dir, opened as at a start.
func localIn(t *testing.T, dir string) *localFavs {
	t.Helper()
	l, err := openLocal(dir)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// TestLocalSetAside: a list that isn't one is set aside, and a second one beside the first; one that can't be read is
// left as it is, and Deck doesn't start, as the next change would be written over it.
func TestLocalSetAside(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, localFile)
	for _, bad := range []string{"", `{"items": [`} {
		if err := os.WriteFile(name, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		st, err := openStore(dir, "")
		if err != nil || len(st.local.s.Items) != 0 {
			t.Fatalf("%q: %v", bad, err)
		}
	}
	if a, b := readFile(t, name+".bad"), readFile(t, name+".bad.2"); len(a) != 0 || string(b) != `{"items": [` {
		t.Errorf("set aside: %q, then %q", a, b)
	}
	if err := os.Mkdir(name, 0o700); err != nil { // reading it fails, and not as a missing one
		t.Fatal(err)
	}
	if _, err := openStore(dir, ""); err == nil {
		t.Error("started without the list it couldn't read")
	}
	if _, err := os.Stat(name); err != nil {
		t.Errorf("the one it couldn't read is gone: %v", err)
	}
}

func localTitles(l *localFavs) []string {
	var out []string
	for _, e := range l.page(nil).Entries {
		out = append(out, e.Title)
	}
	return out
}

// TestLocalFavorites: Favorites is Deck's own list, kept in favorites.json, with a speaker or none. It takes in every
// favorite the speakers have, a Spotify track and a TuneIn station too, and a removal in the Sonos app; a server's
// album stays in it alone; one saved in the Sonos app comes in after the one before it there; a save here goes to
// the speakers, a Qobuz album with the household's account. With no speaker, a save and a removal are made to the list
// alone, and the heart is none for what only a speaker plays; once one is back, they go to it, once.
func TestLocalFavorites(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	sp, control := newFavSpeaker(t, qobuzTrack, spotifyFav, tuneIn, serverTrack)
	st := testStore(t)
	h := newHousehold()
	close(h.ready)
	newWeb(h, st, pollDefault)
	l := h.favs.local
	sonos := &server{Name: "Favorites", Kind: kindFavorites, Control: control}
	ctx := t.Context()
	speakers := func(s *server) *server {
		h.mu.Lock()
		h.favorites = s
		h.mu.Unlock()
		return h.snapshot(ctx, 0).Favorites
	}
	step := func(name string, own *server, want ...string) {
		t.Helper()
		if _, _, ok := h.favs.lookup(ctx, own, true); !ok {
			t.Fatalf("%s: unread", name)
		}
		if got := localTitles(l); !slices.Equal(got, want) {
			t.Fatalf("%s: the list %q, want %q", name, got, want)
		}
	}

	own := speakers(sonos)
	if own == nil || own.lf != l || own.sonos != sonos {
		t.Fatalf("Favorites with a speaker: %+v", own)
	}
	step("from the speakers", own, "Song", "Hit", "Radio", "Nocturne")
	if b, err := os.ReadFile(filepath.Join(st.dir, localFile)); err != nil || !strings.Contains(string(b), `"Hit"`) {
		t.Fatalf("not kept: %v %s", err, b)
	}
	sp.drop("Nocturne") // in the Sonos app
	step("removed in the Sonos app", own, "Song", "Hit", "Radio")

	minim := favItem("Minim", "x-deck-container:*:*:*", serverContainer(container{udn: "uuid:m", id: "0$albums$*a1",
		title: "Minim", artist: "A"}), "", "A", `<DIDL-Lite `+didlNS+`><item id="0$albums$*a1" parentID="0$albums">`+
		`<dc:title>Minim</dc:title><upnp:class>object.container.album.musicAlbum</upnp:class></item></DIDL-Lite>`)
	if err := saveFav(ctx, own, "save", "", minim); err != nil {
		t.Fatal(err)
	}
	step("a server's album", own, "Song", "Hit", "Radio", "Minim")
	if did := sp.took(); len(did) != 0 {
		t.Errorf("a server's album sent to the speakers: %q", did)
	}
	sp.mu.Lock()
	sp.add(favItem("Fresh", "x-rincon-mp3radio:*:*:*", "x-rincon-mp3radio://stream.example/live", "", "",
		`<DIDL-Lite `+didlNS+`><item><dc:title>Fresh</dc:title><upnp:class>object.item.audioItem.audioBroadcast</upnp:class></item></DIDL-Lite>`))
	sp.mu.Unlock()
	step("saved in the Sonos app", own, "Song", "Hit", "Radio", "Fresh", "Minim")
	if err := saveFav(ctx, own, "save", "", qobuzAlbum); err != nil {
		t.Fatal(err)
	}
	step("saved here", own, "Song", "Hit", "Radio", "Fresh", "Minim", "Album")
	if did := sp.took(); !slices.Equal(did, []string{"save Album"}) {
		t.Errorf("sent to the speakers: %q", did)
	}
	sp.mu.Lock()
	saved := sp.items[len(sp.items)-1]
	sp.mu.Unlock()
	if !strings.Contains(saved, esc("_X_#Svc7943-6-Token")) {
		t.Errorf("the album saved without the household's account: %s", saved)
	}

	own = speakers(nil) // the speakers gone
	if own == nil || own.lf != l || own.sonos != nil {
		t.Fatalf("Favorites with no speaker: %+v", own)
	}
	ids, _, _ := h.favs.lookup(ctx, own, false)
	song := ids[favKey("x-sonos-http:track%3a1%3a6.flac?sid=31")]
	if !localID.MatchString(song) {
		t.Fatalf("the list's ids: %v", ids)
	}
	if err := saveFav(ctx, own, "remove", song, ""); err != nil {
		t.Fatal(err)
	}
	if err := saveFav(ctx, own, "save", "", serverTrack); err != nil {
		t.Fatal(err)
	}
	if err := saveFav(ctx, own, "save", "", serverTrack); err != nil { // a favorite already: what was asked
		t.Fatal(err)
	}
	step("with no speaker", own, "Hit", "Radio", "Fresh", "Minim", "Album", "Nocturne")
	spotify := playing{kind: srcSpotify, uri: "x-sonos-spotify:spotify%3atrack%3aA?sid=9&flags=8232&sn=2",
		t: track{Title: "Hit"}}
	svcs := h.svcs
	h.svcs = newServices(nil) // unlinked: the heart reads nothing more
	if heart, _ := h.favState(ctx, own, spotify); heart != "" {
		t.Errorf("the heart for a Spotify track with no speaker: %q", heart)
	}
	h.svcs = svcs

	own = speakers(sonos) // a speaker again
	step("a speaker again", own, "Hit", "Radio", "Fresh", "Minim", "Album", "Nocturne")
	if did := sp.took(); !slices.Equal(did, []string{"save Nocturne", "remove FV:2/1"}) {
		t.Errorf("sent to the speakers: %q", did)
	}
	if got := sp.titles(); !slices.Equal(got, []string{"Hit", "Radio", "Fresh", "Album", "Nocturne"}) {
		t.Errorf("the speakers' favorites: %q", got)
	}
	step("read once more", own, "Hit", "Radio", "Fresh", "Minim", "Album", "Nocturne")
	if did := sp.took(); len(did) != 0 {
		t.Errorf("sent again: %q", did)
	}

	l2 := localIn(t, st.dir) // as at the next start
	if got := localTitles(l2); !slices.Equal(got, []string{"Hit", "Radio", "Fresh", "Minim", "Album", "Nocturne"}) {
		t.Errorf("read back: %q", got)
	}
}

// TestLocalKeeps: what a room plays with no speaker (keeps): a Qobuz track, album or playlist, a server's track, album
// or playlist, a station by its web address, a file of a share Deck hands out while it does; not a Spotify track, a
// service's station, a Music library album, or a Qobuz level other than an album or playlist. The list holds those
// too, a Music library playlist's file among them: only a Sonos room plays them.
func TestLocalKeeps(t *testing.T) {
	h := newHousehold()
	w := newWeb(h, testStore(t), pollDefault)
	for _, c := range []struct {
		link string
		want bool
	}{
		{"x-sonos-http:track%3a1%3a6.flac?sid=31", true},
		{qobuzAlbumLink, true},
		{"x-rincon-cpcontainer:1006206cplaylist%3aP?sid=31&flags=8300&sn=1", true},
		{"x-rincon-cpcontainer:1004206cartist%3aA?sid=31&flags=8300&sn=1", false},
		{"x-rincon-cpcontainer:1004206calbum%3aB?sid=204&flags=8300&sn=1", false},
		{"x-sonos-http:track%3a1.mp3?sid=204", false},
		{"http://192.168.8.5:9790/a.flac", true},
		{"x-rincon-mp3radio://stream.example/live", true},
		{"x-sonos-spotify:spotify%3atrack%3aA?sid=9", false},
		{"x-sonosapi-stream:s1", false},
		{"x-rincon-playlist:#A:ALBUM/Resident", false},
		{"x-file-cifs://nas/music/a.flac", false}, // no shares
		{serverContainer(container{udn: "uuid:m", id: "0$albums$*a1", title: "Minim"}), true},
	} {
		if got := w.keeps(favKey(c.link)); got != c.want {
			t.Errorf("%s: kept %v", c.link, got)
		}
	}
	w.files = &shares{folders: map[string]string{"music": "/mnt/usb/music"}, own: func(string) bool { return true }}
	if !w.keeps("x-file-cifs://nas/music/a.flac") {
		t.Error("a share's file, while Deck hands them out, isn't kept")
	}
	l := h.favs.local
	list := entry{Title: "List", Fav: &favorite{URI: "x-file-cifs://nas/music/List.m3u", Meta: `<DIDL-Lite><item ` +
		`id="S://nas/music/List.m3u"><upnp:class>object.container.playlistContainer</upnp:class></item></DIDL-Lite>`}}
	if _, ok := l.fromEntry(list); !ok {
		t.Error("a Music library playlist's file isn't in the list")
	}
	if _, ok := l.fromEntry(entry{Title: "Page", Fav: &favorite{}}); ok {
		t.Error("a shortcut to a service's page, which has no link, is in the list")
	}
}

// TestQobuzFavoriteOnALoneRoom: a Qobuz album favorite plays in a room on its own, with no speaker: its tracks, read
// from Qobuz, by Deck's own address, from the first.
func TestQobuzFavoriteOnALoneRoom(t *testing.T) {
	h := newHousehold()
	close(h.ready)
	player := &fakePlayer{mode: "NORMAL"}
	srv := httptest.NewServer(player)
	defer srv.Close()
	g := room{ID: "PHONE", Name: "Phone", Own: srv.Listener.Addr().String(), Host: srv.Listener.Addr().String(), Lone: true}
	h.lone = []room{g}
	defer swapLAN(func(netip.Addr) bool { return true })()
	w := newWeb(h, testStore(t), pollDefault)
	if err := w.st.update(func(s *settings) {
		s.Qobuz = &serviceLogin{Service: 31, URI: "https://www.qobuz.com/api.xml/0.3/sonos", Household: "SoDeck_H",
			Device: "SoDeck_H", Token: "t", Key: "k"}
	}); err != nil {
		t.Fatal(err)
	}
	var asked []string
	old := internet
	internet = &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		asked = append(asked, fields(body, "id")["id"])
		track := func(n string) string {
			return `<mediaMetadata><id>track:` + n + `:6</id><itemType>track</itemType><title>T` + n + `</title>` +
				`<mimeType>audio/flac</mimeType><trackMetadata><duration>200</duration></trackMetadata></mediaMetadata>`
		}
		b := `<getMetadataResponse xmlns="http://www.sonos.com/Services/1.1"><getMetadataResult><index>0</index>` +
			`<count>2</count><total>2</total>` + track("1") + track("2") + `</getMetadataResult></getMetadataResponse>`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(b)), Header: http.Header{},
			Request: r}, nil
	})}
	defer func() { internet = old }()
	own := h.snapshot(t.Context(), 0).Favorites
	if err := saveFav(t.Context(), own, "save", "", qobuzAlbum); err != nil {
		t.Fatal(err)
	}
	rec := post(w.routes(), "/play/favorite", g.ID, url.Values{"id": {"FV:L/1"}, "back": {"/"}})
	settled(g)
	note, _ := cookie(rec, "note")
	note, _ = url.QueryUnescape(note)
	file := func(n string) string {
		link := "x-sonos-http:track%3a" + n + "%3a6.flac?sid=31&flags=8232&sn=1"
		return "http://192.168.8.147:8788/file?u=" + url.QueryEscape(link) + "&s=" + fileSign(link)
	}
	player.mu.Lock()
	queue := slices.Clone(player.queue)
	player.mu.Unlock()
	if note != "" || !slices.Equal(queue, []string{file("1"), file("2")}) || !slices.Equal(asked, []string{"album:B"}) {
		t.Errorf("note %q, queue %q, asked %q", note, queue, asked)
	}
}

// TestFavoritesWhenSpeakersGo: Favorites is Deck's own throughout. Once no speaker answers a search, the speakers'
// favorites it's kept in step with go as a source missed does: the searches by themselves keep them for sourceGrace, a
// search asked for at once, and their rooms go with them. A speaker answering again brings them back.
func TestFavoritesWhenSpeakersGo(t *testing.T) {
	h := newHousehold()
	close(h.ready)
	newWeb(h, testStore(t), pollDefault)
	sonos := &server{Name: "Favorites", Kind: kindFavorites, Control: "http://192.168.8.10:1400/MediaServer/ContentDirectory/Control"}
	favorites := func() *server {
		h.mu.Lock()
		h.topoAt = time.Time{} // each read here as new as the last
		h.mu.Unlock()
		return h.snapshot(t.Context(), 0).Favorites
	}
	kitchen := room{ID: "RINCON_K", Name: "Kitchen", Own: "192.168.8.10:1400", Host: "192.168.8.10:1400"}
	phone := room{ID: "PHONE", Name: "Phone", Own: "192.168.8.30:1400", Host: "192.168.8.30:1400", Lone: true}
	found := houseRead{at: time.Now(), player: "192.168.8.10:1400", favorites: sonos, topo: topology{Rooms: []room{kitchen}}}
	rooms := func() []string {
		var out []string
		for _, g := range h.snapshot(t.Context(), 0).Topo.Rooms {
			out = append(out, g.ID)
		}
		return out
	}
	h.commit(found, nil, nil, map[string]string{}, true)
	if f := favorites(); f == nil || f.lf == nil || f.sonos != sonos {
		t.Fatalf("with a speaker: %+v", f)
	}
	h.commit(houseRead{}, nil, nil, map[string]string{}, true)
	if f := favorites(); f.sonos != sonos {
		t.Errorf("a search by itself, at once: %+v", f)
	}
	h.mu.Lock()
	h.missed[favsMissed] = time.Now().Add(-sourceGrace - time.Second)
	h.mu.Unlock()
	h.commit(houseRead{}, []room{phone}, nil, map[string]string{}, true)
	if f := favorites(); f == nil || f.lf == nil || f.sonos != nil {
		t.Errorf("a search by itself, after sourceGrace: %+v", f)
	}
	h.mu.RLock()
	player := h.player
	h.mu.RUnlock()
	if got := rooms(); !slices.Equal(got, []string{"PHONE"}) || player != "" {
		t.Errorf("the speakers' rooms, gone: %q, read from %q", got, player)
	}
	found.at = time.Now()
	h.commit(found, nil, nil, map[string]string{}, true)
	if f := favorites(); f.sonos != sonos {
		t.Errorf("a speaker again: %+v", f)
	}
	if got := rooms(); !slices.Contains(got, "RINCON_K") {
		t.Errorf("the speakers' rooms, back: %q", got)
	}
	h.commit(houseRead{}, []room{phone}, nil, map[string]string{}, false)
	if f := favorites(); f == nil || f.lf == nil || f.sonos != nil {
		t.Errorf("a search asked for: %+v", f)
	}
	if got := rooms(); !slices.Equal(got, []string{"PHONE"}) {
		t.Errorf("the speakers' rooms, after a search asked for: %q", got)
	}
}

// TestFavoriteCovers: a favorite's cover at a speaker, as a Music library file's, is kept once at a read of the
// speakers' favorites; Favorites shows it, and /art serves it, with no speaker, whichever speaker's address it has. It
// outlives a restart, and goes with its favorite.
func TestFavoriteCovers(t *testing.T) {
	w := newWeb(newHousehold(), testStore(t), pollDefault)
	l := w.local
	l.keep = func(string) bool { return true }
	jpeg := []byte("\xff\xd8\xff\xe0\x00\x10JFIF\x00\x01")
	asked := 0
	l.getArt = func(string) ([]byte, string, error) { asked++; return jpeg, "jpg", nil }
	art := "http://192.168.8.12:1400/getaa?u=x-file-cifs%3a%2f%2fnas%2fmusic%2fa.mp3&v=45"
	l.adopt([]entry{{Title: "A", Fav: &favorite{URI: "x-file-cifs://nas/music/a.mp3", Art: art}}}, true)
	if p := l.page(nil); len(p.Entries) != 1 || p.Entries[0].Art != "" {
		t.Fatalf("before it's kept: %+v", p.Entries)
	}
	l.keepArt()
	l.keepArt()
	if p := l.page(nil); asked != 1 || p.Entries[0].Art != art {
		t.Errorf("kept, fetched %d times: %q", asked, p.Entries[0].Art)
	}
	other := strings.Replace(art, "192.168.8.12", "192.168.8.13", 1)
	rec := httptest.NewRecorder()
	w.art(rec, httptest.NewRequest(http.MethodGet, "/art?u="+url.QueryEscape(other)+"&s="+artSign(other), nil))
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), jpeg) || rec.Header().Get("Content-Type") != "image/jpeg" {
		t.Errorf("/art with no speaker: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if _, _, ok := localIn(t, w.st.dir).artFile(art); !ok {
		t.Error("not there after a restart")
	}
	// From Deck's copy of the cover, with no speaker: as a favorite kept before its covers were.
	b := entry{Title: "B", Fav: &favorite{URI: "x-file-cifs://nas/music/b.mp3",
		Art: strings.Replace(art, "a.mp3", "b.mp3", 1)}}
	l.getArt = w.favArt
	if _, ext, _ := l.getArt(b.Fav.Art); ext != "" {
		t.Fatalf("no copy, no speaker: %q", ext)
	}
	w.covers.keep(coverKey(sharedCover(b.Fav.Art)), "jpg", jpeg)
	l.adopt([]entry{{Title: "A", Fav: &favorite{URI: "x-file-cifs://nas/music/a.mp3", Art: art}}, b}, true)
	l.keepArt()
	if _, _, ok := l.artFile(b.Fav.Art); !ok {
		t.Error("not kept from Deck's copy")
	}
	name, _, _ := l.artFile(art)
	l.adopt(nil, true)
	l.keepArt()
	if _, err := os.Stat(name); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("its favorite gone, the cover stays: %v", err)
	}
	if _, _, ok := l.artFile(art); ok {
		t.Error("its favorite gone, the cover is still served")
	}
}

// TestServerAlbumFavorite: a music server's album is saved as a favorite by its ⋮, in Deck's list alone (Sonos has no
// link for it); its ⋮ then shows it saved. It plays in a room on its own as its tracks; once the server's list has
// moved on, as MinimServer's ids are places in it, it's found again by its title and artist.
func TestServerAlbumFavorite(t *testing.T) {
	f, app, h := newFakeHouse(t)
	h.mu.Lock()
	h.favorites = &server{Name: "Favorites", Kind: kindFavorites, Control: "http://" + f.host + "/MediaServer/ContentDirectory/Control"}
	h.mu.Unlock()
	var mu sync.Mutex
	shifted, reused := false, false
	lone := "" // the search finds one album of the title, by another artist: "whole", that one alone; "short", of two;
	// "broken", of two counted, the second not readable
	ms := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPACTION"), `"`), "#")
		arg := func(name string) string {
			_, v, _ := strings.Cut(string(b), "<"+name+">")
			v, _, _ = strings.Cut(v, "</"+name+">")
			return html.UnescapeString(v)
		}
		album := func(id, title, artist string) string {
			return `<container id="` + id + `" parentID="0$albums" childCount="2"><dc:title>` + title + `</dc:title><upnp:artist>` +
				artist + `</upnp:artist><upnp:class>object.container.album.musicAlbum</upnp:class></container>`
		}
		mu.Lock()
		moved, other, alone := shifted, reused, lone
		mu.Unlock()
		var items string
		switch id := arg("ObjectID"); {
		case arg("BrowseFlag") == "BrowseMetadata" && other:
			items = album(id, "Blue", "Other")
		case action == "Search":
			if !strings.Contains(arg("SearchCriteria"), `dc:title = "Blue"`) {
				t.Errorf("searched for %q", arg("SearchCriteria"))
			}
			items = album("0$albums$*a2", "Blue", "Other") + album("0$albums$*a5", "Blue", "Miles")
			if alone != "" {
				items = album("0$albums$*a2", "Blue", "Other")
			}
			if alone == "broken" {
				items += `<container id="0$albums$*a9"><dc:title>Blue</dc:title></upnp:artist>`
			}
		case arg("BrowseFlag") == "BrowseMetadata" && moved:
			items = album(id, "Red", "Other")
		case arg("BrowseFlag") == "BrowseMetadata":
			items = album(id, "Blue", "Miles")
		case id == "0$albums":
			items = album("0$albums$*a1", "Blue", "Miles")
		default:
			for _, n := range []string{"1", "2"} {
				items += `<item id="` + id + "-" + n + `" parentID="` + id + `"><dc:title>T` + n + `</dc:title><upnp:class>` +
					`object.item.audioItem.musicTrack</upnp:class><res protocolInfo="http-get:*:audio/flac:*">http://` + r.Host +
					"/" + url.PathEscape(id) + "-" + n + `.flac</res></item>`
			}
		}
		n := strconv.Itoa(strings.Count(items, "<container ") + strings.Count(items, "<item "))
		total := n
		switch {
		case action == "Search" && alone == "short":
			total = "2"
		case action == "Search" && alone == "broken":
			n, total = "2", "2"
		}
		rw.Write(reply("ContentDirectory", action, "<Result>"+esc(didlHead+items+"</DIDL-Lite>")+"</Result><NumberReturned>"+
			n+"</NumberReturned><TotalMatches>"+total+"</TotalMatches><UpdateID>1</UpdateID>"))
	}))
	defer ms.Close()
	h.servers = []*server{{Name: "MinimServer", Slug: "minimserver", Kind: kindServer, Host: ms.Listener.Addr().String(),
		Control: ms.URL + "/control", UDN: "uuid:minim"}}
	player := &fakePlayer{mode: "NORMAL"}
	ps := httptest.NewServer(player)
	defer ps.Close()
	phone := room{ID: "PHONE", Name: "Phone", Own: ps.Listener.Addr().String(), Host: ps.Listener.Addr().String(), Lone: true}
	h.lone = []room{phone}

	rec := post(app, "/favorite/item", "RINCON_K", url.Values{"do": {"save"}, "src": {"minimserver"}, "level": {"0$albums"},
		"id": {"0$albums$*a1"}, "n": {"0"}, "back": {"/"}})
	if note, _ := cookie(rec, "note"); note != "" {
		t.Fatalf("saved: note %q", note)
	}
	if got := localTitles(h.favs.local); !slices.Equal(got, []string{"Blue"}) {
		t.Fatalf("Favorites: %q", got)
	}
	if took := f.took(); strings.Contains(took, "CreateObject") {
		t.Errorf("sent to the speakers: %q", took)
	}
	get := httptest.NewRequest(http.MethodGet, "http://192.168.8.147:8788/minimserver?id="+url.QueryEscape("0$albums"), nil)
	get.AddCookie(&http.Cookie{Name: "room", Value: "RINCON_K"})
	page := httptest.NewRecorder()
	app.ServeHTTP(page, get)
	if !strings.Contains(page.Body.String(), `data-fav="on"`) {
		t.Error("its ⋮ doesn't show it saved")
	}

	ids, _ := h.favs.local.ids()
	id := ids[favKey(serverContainer(container{udn: "uuid:minim", title: "Blue", artist: "Miles"}))]
	play := func(want string) {
		t.Helper()
		player.mu.Lock()
		player.queue = nil
		player.mu.Unlock()
		rec := post(app, "/play/favorite", phone.ID, url.Values{"id": {id}, "back": {"/"}})
		if note, _ := cookie(rec, "note"); note != "" {
			t.Fatalf("play: note %q", note)
		}
		settled(phone)
		player.mu.Lock()
		defer player.mu.Unlock()
		if len(player.queue) != 2 || !strings.Contains(player.queue[0], url.PathEscape(want)+"-1.flac") {
			t.Errorf("queue %q, want %s's tracks", player.queue, want)
		}
	}
	play("0$albums$*a1")
	mu.Lock()
	shifted = true
	mu.Unlock()
	play("0$albums$*a5")
	// Its id now names another artist's album of the same title: that one isn't played, but the saved one, found by
	// its artist.
	mu.Lock()
	shifted, reused = false, true
	mu.Unlock()
	play("0$albums$*a5")
	// Gone from its id, and no album by its artist: the only one of its title plays, when the search gave them all.
	mu.Lock()
	shifted, reused, lone = true, false, "whole"
	mu.Unlock()
	play("0$albums$*a2")
	// A search that gave one of two, or two of which one could be read: that one isn't taken as the only one.
	for _, mode := range []string{"short", "broken"} {
		mu.Lock()
		lone = mode
		mu.Unlock()
		player.mu.Lock()
		player.queue = nil
		player.mu.Unlock()
		rec = post(app, "/play/favorite", phone.ID, url.Values{"id": {id}, "back": {"/"}})
		if note, _ := cookie(rec, "note"); note == "" {
			t.Errorf("%s: one album of two played as the only one: no note", mode)
		}
		settled(phone)
		player.mu.Lock()
		if len(player.queue) != 0 {
			t.Errorf("%s: one album of two played as the only one: queue %q", mode, player.queue)
		}
		player.mu.Unlock()
	}
}

// TestSonosOnlyFavorites: Favorites lists what only a Sonos room plays (a Spotify track) in a room on its own too,
// marked and not played there; in a Sonos room it plays.
func TestSonosOnlyFavorites(t *testing.T) {
	f, app, h := newFakeHouse(t)
	f.mu.Lock()
	f.favs["FV:2/1"], f.favs["FV:2/2"] = "x-sonos-spotify:spotify%3atrack%3aA?sid=9&flags=8232&sn=2", "http://192.168.8.5:9790/a.flac"
	f.mu.Unlock()
	h.mu.Lock()
	h.favorites = &server{Name: "Favorites", Kind: kindFavorites, Control: "http://" + f.host + "/MediaServer/ContentDirectory/Control"}
	h.lone = []room{{ID: "PHONE", Name: "Phone", Own: "192.168.8.30:1400", Host: "192.168.8.30:1400", Lone: true}}
	h.mu.Unlock()
	page := func(room string) string {
		r := httptest.NewRequest(http.MethodGet, "http://192.168.8.147:8788/", nil)
		r.AddCookie(&http.Cookie{Name: "room", Value: room})
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, r)
		return rec.Body.String()
	}
	if p := page("PHONE"); strings.Count(p, "Plays on Sonos") != 1 || strings.Count(p, `form="fav" name="id"`) != 1 {
		t.Errorf("in a room on its own: %d marked, %d to play", strings.Count(p, "Plays on Sonos"),
			strings.Count(p, `form="fav" name="id"`))
	}
	if p := page("RINCON_K"); strings.Contains(p, "Plays on Sonos") || strings.Count(p, `form="fav" name="id"`) != 2 {
		t.Errorf("in a Sonos room: %d marked, %d to play", strings.Count(p, "Plays on Sonos"),
			strings.Count(p, `form="fav" name="id"`))
	}
	// ⊖ removes it from the list, and from the speakers right after, aside.
	ids, _ := h.favs.local.ids()
	f.took()
	post(app, "/favorite/remove", "RINCON_K", url.Values{"id": {ids["http://192.168.8.5:9790/a.flac"]}, "back": {"/"}})
	synced(t, h)
	if took := f.took(); !strings.Contains(took, "DestroyObject FV:2/2") {
		t.Errorf("removed from the speakers: %q", took)
	}
}

// TestFavoriteCoverOfAStation: a favorite's cover is kept by the address it was saved with where Deck fetches that
// itself (a service's image servers, a server here); a station's logo on a host of its own, which Deck doesn't reach,
// is the speaker's copy, as the speakers' list shows it, and so kept in artDir.
func TestFavoriteCoverOfAStation(t *testing.T) {
	l := localIn(t, t.TempDir())
	control := "http://192.168.8.13:1400/MediaServer/ContentDirectory/Control"
	for _, c := range []struct{ art, want string }{
		{"https://images.90s90s.de/files/trance.jpg", "http://192.168.8.13:1400/getaa?"},
		{"https://i.scdn.co/image/a", "https://i.scdn.co/image/a"},
		{"http://192.168.8.5:9790/a.jpg", "http://192.168.8.5:9790/a.jpg"},
	} {
		doc := stationFav(station{Name: "Trance", URI: "x-sonosapi-stream:s1?sid=254&flags=8224&sn=0", Art: c.art}, "TuneIn")
		es := parseFavorites(doc, control, func(string) bool { return false })
		if len(es) != 1 {
			t.Fatalf("%s: %d favorites", c.art, len(es))
		}
		it, ok := l.fromEntry(es[0])
		if !ok || !strings.HasPrefix(it.Art, c.want) {
			t.Errorf("%s: kept as %q, want %s…", c.art, it.Art, c.want)
		}
		if strings.HasPrefix(c.want, "http://192.168.8.13") && speakerArt(it.Art) == "" {
			t.Errorf("%s: the speaker's copy isn't kept in %s", c.art, artDir)
		}
	}
}

// inStepNow brings w's own favorites in step with the speakers' at once, as a page of them does.
func inStepNow(t *testing.T, w *web) {
	t.Helper()
	synced(t, w.h)
}

// synced waits for Deck's list and the speakers' to be in step, as after a save that has them follow aside (keepFav).
func synced(t *testing.T, h *household) {
	t.Helper()
	if _, _, ok := h.favs.lookup(t.Context(), h.snapshot(t.Context(), 0).Favorites, true); !ok {
		t.Fatal("the favorites weren't read")
	}
}

// TestRefusedFavorite: a favorite the speakers refuse to save stays in Deck's list alone, the others still go to
// them, and a change in the Sonos app still comes in; it isn't asked again at the next read.
func TestRefusedFavorite(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	sp, control := newFavSpeaker(t, tuneIn)
	h := newHousehold()
	close(h.ready)
	newWeb(h, testStore(t), pollDefault)
	l := h.favs.local
	l.keep = func(string) bool { return true }
	sonos := &server{Name: "Favorites", Kind: kindFavorites, Control: control}
	fav := &server{Name: "Favorites", Kind: kindFavorites, lf: l, sonos: sonos}
	read := func() {
		t.Helper()
		h.favs.forget()
		if _, _, ok := h.favs.lookup(t.Context(), fav, true); !ok {
			t.Fatal("not read")
		}
	}
	read()
	sp.mu.Lock()
	sp.deny = "Nocturne"
	sp.mu.Unlock()
	if err := l.save("save", "", serverTrack); err != nil {
		t.Fatal(err)
	}
	if err := l.save("save", "", qobuzTrack); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	sp.add(spotifyFav) // saved in the Sonos app meanwhile
	sp.mu.Unlock()
	read()
	if got := sp.took(); !slices.Equal(got, []string{"save Nocturne", "save Song"}) {
		t.Errorf("sent: %q", got)
	}
	if got := localTitles(l); !slices.Equal(got, []string{"Radio", "Hit", "Nocturne", "Song"}) {
		t.Errorf("the list: %q", got)
	}
	if got := sp.titles(); !slices.Equal(got, []string{"Radio", "Hit", "Song"}) {
		t.Errorf("the speakers: %q", got)
	}
	read()
	if got := sp.took(); len(got) != 0 {
		t.Errorf("asked again: %q", got)
	}
}

// TestFirstReadRemovesNothing: the first read of a speaker, after a start or from another one, which may lack a
// change made elsewhere yet, removes nothing from the list; a favorite still missing at the next read goes then.
func TestFirstReadRemovesNothing(t *testing.T) {
	l := localIn(t, t.TempDir())
	a := entry{Title: "A", Fav: &favorite{URI: "x-sonosapi-stream:a?sid=254"}}
	b := entry{Title: "B", Fav: &favorite{URI: "x-sonosapi-stream:b?sid=254"}}
	l.adopt([]entry{a, b}, true)
	l.adopt([]entry{a}, false)
	if got := localTitles(l); !slices.Equal(got, []string{"A", "B"}) {
		t.Errorf("a first read removed: %q", got)
	}
	l.adopt([]entry{a, b}, true) // the speaker caught up
	if got := localTitles(l); !slices.Equal(got, []string{"A", "B"}) {
		t.Errorf("once caught up: %q", got)
	}
	l.adopt([]entry{a}, false)
	l.adopt([]entry{a}, true) // still gone: removed in the Sonos app
	if got := localTitles(l); !slices.Equal(got, []string{"A"}) {
		t.Errorf("removed in the Sonos app: %q", got)
	}
}

// TestHeartDoesntWaitForSpeakers: a heart, ⊖ or ⋮ save is answered from Deck's list at once; the speakers follow
// aside, however slow they are.
func TestHeartDoesntWaitForSpeakers(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	sp, control := newFavSpeaker(t, tuneIn, serverTrack)
	f, app, h := newFakeHouse(t)
	f.mu.Lock()
	f.uri = "http://192.168.8.5:9790/b.flac"
	f.meta = trackDIDL(entry{ID: "1", Title: "Etude", Res: &res{URL: f.uri, ProtocolInfo: "http-get:*:audio/flac:*"}})
	f.mu.Unlock()
	h.mu.Lock()
	h.favorites = &server{Name: "Favorites", Kind: kindFavorites, Control: control}
	h.mu.Unlock()
	synced(t, h)
	sp.mu.Lock()
	sp.pause = 400 * time.Millisecond
	sp.mu.Unlock()
	t0 := time.Now()
	r := httptest.NewRequest(http.MethodPost, "http://192.168.8.147:8788/favorite",
		strings.NewReader(url.Values{"do": {"save"}, "room": {"RINCON_K"}, "back": {"/"}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://192.168.8.147:8788")
	r.Header.Set("X-Deck", "1")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, r)
	if took := time.Since(t0); rec.Body.String() != "on" || took > 300*time.Millisecond {
		t.Errorf("the heart: %q after %v", rec.Body, took)
	}
	ids, _ := h.favs.local.ids()
	t0 = time.Now()
	post(app, "/favorite/remove", "RINCON_K", url.Values{"id": {ids["http://192.168.8.5:9790/a.flac"]}, "back": {"/"}})
	if took := time.Since(t0); took > 300*time.Millisecond {
		t.Errorf("⊖ took %v", took)
	}
	synced(t, h)
	if got := sp.titles(); !slices.Equal(got, []string{"Radio", "Etude"}) {
		t.Errorf("the speakers after: %q", got)
	}
}

// TestSaveKeepsCoverAsGiven: a favorite saved with no cover has none, and a station's logo on a host of its own
// keeps that address, rather than a speaker's copy at no speaker; so neither goes to the speakers made up.
func TestSaveKeepsCoverAsGiven(t *testing.T) {
	l := localIn(t, t.TempDir())
	for _, c := range []struct{ title, art string }{{"None", ""}, {"Logo", "https://radio.example/logo.png"}} {
		didl := favItem(c.title, "x-rincon-mp3radio:*:*:*", "x-rincon-mp3radio://radio.example/"+c.title, c.art, "", "<DIDL-Lite/>")
		if err := l.save("save", "", didl); err != nil {
			t.Fatal(err)
		}
	}
	for i, want := range []string{"", "https://radio.example/logo.png"} {
		if got := l.s.Items[i].Art; got != want {
			t.Errorf("%s: cover %q, want %q", l.s.Items[i].Title, got, want)
		}
	}
}

// TestRevisionAfterRestart: the list's change counter isn't the one a page from before a restart had.
func TestRevisionAfterRestart(t *testing.T) {
	dir := t.TempDir()
	a := localIn(t, dir).revision()
	time.Sleep(2 * time.Millisecond)
	if b := localIn(t, dir).revision(); a == b {
		t.Errorf("the same counter after a restart: %q", a)
	}
}

// TestShortOrChangingFavoritesList: a list of the speakers' favorites that came short, changed between its pages, or
// came in a reply that doesn't add up, isn't taken as theirs: nothing goes from Deck's list for it.
func TestShortOrChangingFavoritesList(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	sp, control := newFavSpeaker(t, tuneIn, spotifyFav, serverTrack)
	h := newHousehold()
	close(h.ready)
	newWeb(h, testStore(t), pollDefault)
	l := h.favs.local
	fav := &server{Name: "Favorites", Kind: kindFavorites, lf: l, sonos: &server{Name: "Favorites", Kind: kindFavorites, Control: control}}
	read := func() {
		t.Helper()
		h.favs.forget()
		h.favs.lookup(t.Context(), fav, true)
	}
	read()
	read() // trusted from here on
	for _, mode := range []string{"short", "changing", "blank", "uncounted", "unrevised", "overfull"} {
		sp.mu.Lock()
		sp.mode = mode
		sp.mu.Unlock()
		read()
		if got := localTitles(l); !slices.Equal(got, []string{"Radio", "Hit", "Nocturne"}) {
			t.Errorf("a %s list: %q", mode, got)
		}
	}
}

// TestCappedListConfirmsNothing: a read that was to confirm one missing, which finds the speakers past what Deck's
// list follows, confirms nothing: from then on only the counter is asked, not the whole list each time.
func TestCappedListConfirmsNothing(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	sp, control := newFavSpeaker(t, tuneIn, spotifyFav, serverTrack)
	h := newHousehold()
	close(h.ready)
	newWeb(h, testStore(t), pollDefault)
	fav := &server{Name: "Favorites", Kind: kindFavorites, lf: h.favs.local, sonos: &server{Name: "Favorites", Kind: kindFavorites, Control: control}}
	h.favs.lookup(t.Context(), fav, true)
	sp.mu.Lock()
	for range maxFavs {
		sp.add(tuneIn)
	}
	sp.mu.Unlock()
	h.favs.mu.Lock()
	h.favs.confirm = true // one went missing at a read not trusted
	h.favs.mu.Unlock()
	for range 3 {
		h.favs.stale()
		h.favs.lookup(t.Context(), fav, false)
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.whole != 2 { // the first read, and the one at the cap
		t.Errorf("the whole list read %d times, want 2", sp.whole)
	}
	if got := localTitles(h.favs.local); !slices.Equal(got, []string{"Radio", "Hit", "Nocturne"}) {
		t.Errorf("Deck's list: %q", got)
	}
}

// TestFavoriteKeptOnlyOnTheDrive: a save or a removal the drive didn't take isn't made to the list, nor counted.
func TestFavoriteKeptOnlyOnTheDrive(t *testing.T) {
	dir := t.TempDir()
	l := localIn(t, dir)
	if err := l.save("save", "", tuneIn); err != nil {
		t.Fatal(err)
	}
	rev := l.revision()
	l.path = filepath.Join(dir, "gone", localFile) // a folder that isn't there: the write fails
	if err := l.save("save", "", serverTrack); err == nil {
		t.Error("a save the drive didn't take: no error")
	}
	if err := l.save("remove", "FV:L/1", ""); err == nil {
		t.Error("a removal the drive didn't take: no error")
	}
	if got := localTitles(l); !slices.Equal(got, []string{"Radio"}) || l.revision() != rev {
		t.Errorf("after both failed: %q, counter %q (was %q)", got, l.revision(), rev)
	}
}

// TestMissingAfterHandoffIsConfirmed: a favorite missing at the first read of another speaker stays, and the next
// read, whole though the speakers' counter didn't move, removes it if it's still missing.
func TestMissingAfterHandoffIsConfirmed(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	sp, control := newFavSpeaker(t, tuneIn, spotifyFav)
	h := newHousehold()
	close(h.ready)
	newWeb(h, testStore(t), pollDefault)
	l := h.favs.local
	fav := &server{Name: "Favorites", Kind: kindFavorites, lf: l, sonos: &server{Name: "Favorites", Kind: kindFavorites, Control: control}}
	h.favs.lookup(t.Context(), fav, true)
	h.favs.mu.Lock()
	h.favs.adopted = "http://192.168.8.99:1400/MediaServer/ContentDirectory/Control" // another speaker was read last
	h.favs.mu.Unlock()
	sp.drop("Hit")
	h.favs.stale()
	h.favs.lookup(t.Context(), fav, false)
	if got := localTitles(l); !slices.Equal(got, []string{"Radio", "Hit"}) {
		t.Errorf("at the first read: %q", got)
	}
	h.favs.stale() // the counter is asked again: it didn't move
	h.favs.lookup(t.Context(), fav, false)
	if got := localTitles(l); !slices.Equal(got, []string{"Radio"}) {
		t.Errorf("at the next read: %q", got)
	}
}
