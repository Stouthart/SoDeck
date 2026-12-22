package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestOrder: Title sorts by letters alone (Café as cafe, no capitals), then artist; Artist the other way round; equal
// ones as they came; Custom order as sent.
func TestOrder(t *testing.T) {
	es := []entry{{ID: "1", Title: "zebra", Artist: "B"}, {ID: "2", Title: "Café", Artist: "Z"}, {ID: "3", Title: "cafe", Artist: "A"},
		{ID: "4", Title: "Échos", Artist: "A"}, {ID: "5", Title: "cafe", Artist: "A"}}
	ids := func() string {
		var b strings.Builder
		for _, e := range es {
			b.WriteString(e.ID)
		}
		return b.String()
	}
	inOrder(es, orderCustom)
	if ids() != "12345" {
		t.Errorf("custom %s", ids())
	}
	inOrder(es, orderTitle)
	if ids() != "35241" { // cafe A, cafe A (as they came), Café Z, Échos, zebra
		t.Errorf("title %s", ids())
	}
	inOrder(es, orderArtist)
	if ids() != "35412" { // A: cafe, cafe, Échos; B: zebra; Z: Café
		t.Errorf("artist %s", ids())
	}
}

// TestOrderRecent: Recently added turns a list round, so what a playlist has last comes first; nothing in it is
// sorted, so equal titles keep their places turned too.
func TestOrderRecent(t *testing.T) {
	es := []entry{{ID: "1"}, {ID: "2"}, {ID: "3"}, {ID: "4"}}
	inOrder(es, orderRecent)
	if got := []string{es[0].ID, es[1].ID, es[2].ID, es[3].ID}; !slices.Equal(got, []string{"4", "3", "2", "1"}) {
		t.Errorf("recently added: %v", got)
	}
	one := []entry{{ID: "1"}}
	inOrder(one, orderRecent)
	inOrder(nil, orderRecent)
	if one[0].ID != "1" {
		t.Error("a list of one changed")
	}
}

// TestOrderSlots: a Spotify playlist's songs keep their order apart from the other lists of tracks, and Recently added
// is theirs alone: another list with a cookie that says so reads Custom.
func TestOrderSlots(t *testing.T) {
	sp := &server{Kind: kindService, Slug: "spotify", sv: spotifyOf(nil)}
	for _, c := range []struct {
		s          *server
		id, kind   string
		want, kept string
	}{
		{sp, "spotify:playlist:P", "tracks", "playlist", "playlist"},
		{sp, "spotify:playlist:P", "items", "items", "items"},
		{sp, "your_songs", "tracks", "tracks", "tracks"},
		{sp, "spotify:album:A", "tracks", "tracks", "tracks"},
		{sp, "yourmusic_root", "items", "items", "items"},
		{&server{Kind: kindLibrary}, "spotify:playlist:P", "tracks", "tracks", "tracks"},
		{&server{Kind: kindFavorites}, "FV:2", "tracks", "tracks", "tracks"},
	} {
		if got := orderKind(c.s, c.id, c.kind); got != c.want {
			t.Errorf("%s %s %s: kept in %q, want %q", c.s.Slug, c.id, c.kind, got, c.want)
		}
	}
	has := func(cookies ...string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		for _, c := range cookies {
			name, value, _ := strings.Cut(c, "=")
			r.AddCookie(&http.Cookie{Name: name, Value: value})
		}
		return r
	}
	for _, c := range []struct {
		r    *http.Request
		kind string
		want int
	}{
		{has("order-playlist=recent"), "playlist", orderRecent},
		{has("order-playlist=title"), "playlist", orderTitle},
		{has("order-tracks=title", "order-playlist=recent"), "tracks", orderTitle},
		{has("order-tracks=title"), "playlist", orderCustom}, // its own memory: the tracks' choice isn't its choice
		{has("order-tracks=recent"), "tracks", orderCustom},
		{has("order-items=recent"), "items", orderCustom},
		{has("order-playlist=newest"), "playlist", orderCustom},
		{has(), "playlist", orderCustom},
	} {
		if got := orderOf(c.r, c.kind); got != c.want {
			t.Errorf("%v as %q: %d, want %d", c.r.Header.Get("Cookie"), c.kind, got, c.want)
		}
	}
}

// TestSetOrder: a device's choice is kept in the memory of the kind of list it was made for; Recently added only for a
// playlist's songs.
func TestSetOrder(t *testing.T) {
	_, app, _ := newFakeHouse(t)
	for _, c := range []struct {
		kind, order string
		ok          bool
	}{
		{"playlist", "recent", true}, {"playlist", "title", true}, {"playlist", "custom", true}, {"playlist", "artist", true},
		{"tracks", "recent", false}, {"items", "recent", false}, {"tracks", "title", true}, {"items", "artist", true},
		{"album", "title", false}, {"playlist", "newest", false}, {"", "custom", false},
	} {
		rec := post(app, "/order", "", url.Values{"kind": {c.kind}, "order": {c.order}, "back": {"/spotify?start=100"}})
		got, set := cookie(rec, "order-"+c.kind)
		switch {
		case c.ok && (rec.Code != http.StatusSeeOther || !set || got != c.order || rec.Header().Get("Location") != "/spotify?"):
			t.Errorf("%s %s: %d, cookie %q %v, back %q", c.kind, c.order, rec.Code, got, set, rec.Header().Get("Location"))
		case !c.ok && (rec.Code != http.StatusBadRequest || set):
			t.Errorf("%s %s: %d, cookie %v; a bad form", c.kind, c.order, rec.Code, set)
		}
	}
}

// playlistSongs are a Spotify playlist's songs as the service sends them, in the playlist's own order: Charlie, Alpha,
// Bravo (so that Custom, Title and Recently added come out three ways).
func playlistSongs() []entry {
	song := func(id, title string) string {
		return "<mediaMetadata><id>spotify:track:" + id + "</id><itemType>track</itemType><title>" + title + " song</title>" +
			"<trackMetadata><artist>Band</artist><album>LP</album><duration>200</duration></trackMetadata></mediaMetadata>"
	}
	reply := `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><getMetadataResponse ` +
		`xmlns="http://www.sonos.com/Services/1.1"><getMetadataResult><index>0</index><count>3</count><total>3</total>` +
		song("CCC", "Charlie") + song("AAA", "Alpha") + song("BBB", "Bravo") +
		`</getMetadataResult></getMetadataResponse></s:Body></s:Envelope>`
	return spotifyOf(nil).page([]byte(reply), "spotify:playlist:P", 9, 2).Entries
}

// refusing is a transport that sends nothing anywhere.
type refusing struct{}

func (refusing) RoundTrip(r *http.Request) (*http.Response, error) {
	return nil, errors.New("no requests to " + r.URL.Host + " from a test")
}

// linkSpotify signs w in to Spotify, with the levels it holds read a moment ago: no request leaves the test.
func linkSpotify(t *testing.T, w *web, levels map[string][]entry) {
	t.Helper()
	old := internet // a request that isn't answered by a level held is refused here, not sent to Spotify
	internet = &http.Client{Transport: refusing{}}
	t.Cleanup(func() { internet = old })
	if err := w.st.update(func(s *settings) {
		s.Spotify = &serviceLogin{Service: 9, URI: "https://spotify-v5.ws.sonos.com/smapi", Household: "Sonos_H", Device: "D",
			Token: "t", Key: "k"}
	}); err != nil {
		t.Fatal(err)
	}
	w.svcs[0].levels = map[string]serviceLevel{}
	for id, es := range levels { // short enough to be read whole either way: from its start and from its end alike
		w.svcs[0].levels[levelKey(id, false)] = serviceLevel{es: es, at: time.Now()}
		w.svcs[0].levels[levelKey(id, true)] = serviceLevel{es: es, at: time.Now()}
	}
}

// titlesOf are the song names a page lists, in its order.
func titlesOf(page string) []string {
	var out []string
	for _, name := range []string{"Alpha song", "Bravo song", "Charlie song"} {
		if i := strings.Index(page, `data-title="`+name+`"`); i >= 0 {
			out = append(out, name)
		}
	}
	slices.SortFunc(out, func(a, b string) int {
		return strings.Index(page, `data-title="`+a+`"`) - strings.Index(page, `data-title="`+b+`"`)
	})
	return out
}

// TestPlaylistRecentlyAdded: a Spotify playlist's page, with the playlist's own choice, comes out turned round; the
// other lists' choices don't reach it, nor its choice theirs; and its Sort panel offers Recently added, as the only one.
func TestPlaylistRecentlyAdded(t *testing.T) {
	_, _, h := newFakeHouse(t)
	w := newWeb(h, testStore(t), pollDefault) // with Spotify signed in, which the fake house has none of
	app := w.routes()
	songs := playlistSongs()
	linkSpotify(t, w, map[string][]entry{"spotify:playlist:P": songs, "your_songs": songs})
	get := func(id string, cookies ...string) string {
		r := httptest.NewRequest(http.MethodGet, "http://192.168.8.147:8788/spotify?id="+url.QueryEscape(id), nil)
		for _, c := range cookies {
			name, value, _ := strings.Cut(c, "=")
			r.AddCookie(&http.Cookie{Name: name, Value: value})
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, r)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d", id, rec.Code)
		}
		return rec.Body.String()
	}
	for _, c := range []struct {
		id      string
		cookies []string
		want    []string
	}{
		{"spotify:playlist:P", []string{"order-playlist=recent"}, []string{"Bravo song", "Alpha song", "Charlie song"}},
		{"spotify:playlist:P", []string{"order-playlist=title"}, []string{"Alpha song", "Bravo song", "Charlie song"}},
		{"spotify:playlist:P", []string{"order-playlist=recent", "order-tracks=title", "order-items=title"}, []string{"Bravo song", "Alpha song", "Charlie song"}},
		{"your_songs", []string{"order-playlist=recent", "order-tracks=title"}, []string{"Alpha song", "Bravo song", "Charlie song"}},
		{"your_songs", []string{"order-playlist=recent", "order-tracks=recent", "order-items=title"}, []string{"Charlie song", "Alpha song", "Bravo song"}},
	} {
		if got := titlesOf(get(c.id, c.cookies...)); !slices.Equal(got, c.want) {
			t.Errorf("%s with %v: %v, want %v", c.id, c.cookies, got, c.want)
		}
	}
	playlist := get("spotify:playlist:P", "order-playlist=recent")
	for _, want := range []string{`name="kind" value="playlist"`, `<span class="t">Recently added</span>`,
		`class="row on" name="order" value="recent" aria-pressed="true"`, `class="row" name="order" value="custom" aria-pressed="false"`} {
		if !strings.Contains(playlist, want) {
			t.Errorf("the playlist's Sort panel lacks %s", want)
		}
	}
	liked := get("your_songs", "order-tracks=title")
	if strings.Contains(liked, "Recently added") || !strings.Contains(liked, `name="kind" value="tracks"`) {
		t.Error("Liked Songs' Sort panel offers Recently added, or keeps its choice apart from the other lists of tracks")
	}
}

// TestPlayPlaylistRecentlyAdded: Play all on a playlist in Recently added queues its songs turned round, one by one;
// in Custom it queues the playlist by its own link, whatever the other lists of tracks are sorted by.
func TestPlayPlaylistRecentlyAdded(t *testing.T) {
	m := newMoveHouse(t, false)
	songs := playlistSongs()
	linkSpotify(t, m.w, map[string][]entry{"spotify:playlist:P": songs})
	play := func(cookies ...string) {
		form := url.Values{"src": {"spotify"}, "id": {"spotify:playlist:P"}, "title": {"Mix"}, "back": {"/spotify"}}
		r := httptest.NewRequest(http.MethodPost, "http://192.168.8.147:8788/play", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "http://192.168.8.147:8788")
		r.AddCookie(&http.Cookie{Name: "room", Value: m.tgt.ID})
		for _, c := range cookies {
			name, value, _ := strings.Cut(c, "=")
			r.AddCookie(&http.Cookie{Name: name, Value: value})
		}
		rec := httptest.NewRecorder()
		m.app.ServeHTTP(rec, r)
		if note, _ := cookie(rec, "note"); note != "" {
			t.Fatalf("play: %d, note %q", rec.Code, note)
		}
		settled(m.tgt)
	}
	play("order-playlist=recent", "order-tracks=title")
	var want []string
	for _, i := range []int{2, 1, 0} { // Bravo, Alpha, Charlie: the playlist's own order, turned round
		want = append(want, songs[i].Res.URL)
	}
	m.k.f.mu.Lock()
	if !slices.Equal(m.k.f.queue, want) || m.k.f.added != "" {
		t.Errorf("recently added: queue %v, container %q; want %v", m.k.f.queue, m.k.f.added, want)
	}
	m.k.f.queue, m.k.f.added = nil, ""
	m.k.f.mu.Unlock()
	play("order-tracks=title") // another list's choice: the playlist is in its own order, queued by its link
	m.k.f.mu.Lock()
	defer m.k.f.mu.Unlock()
	if !strings.Contains(m.k.f.added, "spotify%3aplaylist%3aP") || slices.ContainsFunc(m.k.f.queue, func(u string) bool {
		return strings.HasPrefix(u, "x-sonos-spotify:")
	}) {
		t.Errorf("custom: queue %v, container %q; want the playlist's own link, not its songs one by one", m.k.f.queue, m.k.f.added)
	}
}

// TestQueueSongOfPlaylistRecentlyAdded: a song of a playlist shown in Recently added is found in the playlist as that
// page ordered it (the place its row had is in the turned list), and queued: a "Add to end of queue" on a row.
func TestQueueSongOfPlaylistRecentlyAdded(t *testing.T) {
	m := newMoveHouse(t, false)
	songs := playlistSongs()
	linkSpotify(t, m.w, map[string][]entry{"spotify:playlist:P": songs})
	row := func(cookies ...string) string { // the row of Alpha, second in Recently added (Bravo, Alpha, Charlie), as its ⋮ sends it
		form := url.Values{"src": {"spotify"}, "how": {"end"}, "track": {"1"}, "n": {"1"}, "id": {songs[1].ID},
			"level": {"spotify:playlist:P"}, "title": {"Alpha song"}, "back": {"/spotify"}}
		r := httptest.NewRequest(http.MethodPost, "http://192.168.8.147:8788/queue/add", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "http://192.168.8.147:8788")
		r.AddCookie(&http.Cookie{Name: "room", Value: m.tgt.ID})
		for _, c := range cookies {
			name, value, _ := strings.Cut(c, "=")
			r.AddCookie(&http.Cookie{Name: name, Value: value})
		}
		rec := httptest.NewRecorder()
		m.app.ServeHTTP(rec, r)
		note, _ := cookie(rec, "note")
		settled(m.tgt)
		return note
	}
	if note := row("order-playlist=recent"); note != "" {
		t.Fatalf("queue: note %q", note)
	}
	m.k.f.mu.Lock()
	defer m.k.f.mu.Unlock()
	if want := []string{songs[1].Res.URL}; !slices.Equal(m.k.f.queue, want) {
		t.Errorf("queue %v, want %v", m.k.f.queue, want)
	}
}

// TestPlayAllFromSong: a song's ⋮ Play all is a tap on its row: its whole list, in the order its page showed it,
// replaces the queue and plays from that song (here Alpha, second in Recently added: Bravo, Alpha, Charlie).
func TestPlayAllFromSong(t *testing.T) {
	m := newMoveHouse(t, false)
	songs := playlistSongs()
	linkSpotify(t, m.w, map[string][]entry{"spotify:playlist:P": songs})
	form := url.Values{"src": {"spotify"}, "how": {"replace"}, "track": {"1"}, "n": {"1"}, "id": {songs[1].ID},
		"level": {"spotify:playlist:P"}, "title": {"Alpha song"}, "list": {"Mix"}, "back": {"/spotify"}}
	r := httptest.NewRequest(http.MethodPost, "http://192.168.8.147:8788/queue/add", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://192.168.8.147:8788")
	r.AddCookie(&http.Cookie{Name: "room", Value: m.tgt.ID})
	r.AddCookie(&http.Cookie{Name: "order-playlist", Value: "recent"})
	rec := httptest.NewRecorder()
	m.app.ServeHTTP(rec, r)
	if note, _ := cookie(rec, "note"); note != "" {
		t.Fatalf("play all: note %q", note)
	}
	settled(m.tgt)
	m.k.f.mu.Lock()
	defer m.k.f.mu.Unlock()
	if want := []string{songs[2].Res.URL, songs[1].Res.URL, songs[0].Res.URL}; !slices.Equal(m.k.f.queue, want) {
		t.Errorf("queue %v, want the list as shown %v", m.k.f.queue, want)
	}
	if !slices.Contains(m.k.f.actions, "Seek 2") {
		t.Errorf("actions %v: not from Alpha (Seek 2)", m.k.f.actions)
	}
}

// longPlaylist is Spotify's service answering for a playlist of total songs, Song 0000 to the last: each page as asked
// for by its index and count, and no request elsewhere.
type longPlaylist struct{ total int }

func (l longPlaylist) RoundTrip(r *http.Request) (*http.Response, error) {
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	args := fields(b, "index", "count")
	start, _ := strconv.Atoi(args["index"])
	count, _ := strconv.Atoi(args["count"])
	end := min(start+count, l.total)
	var songs strings.Builder
	for i := start; i < end; i++ {
		fmt.Fprintf(&songs, "<mediaMetadata><id>spotify:track:T%04d</id><itemType>track</itemType><title>Song %04d</title>"+
			"<trackMetadata><artist>Band</artist><album>LP</album><duration>200</duration></trackMetadata></mediaMetadata>", i, i)
	}
	body := fmt.Sprintf(`<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><getMetadataResponse `+
		`xmlns="http://www.sonos.com/Services/1.1"><getMetadataResult><index>%d</index><count>%d</count><total>%d</total>%s`+
		`</getMetadataResult></getMetadataResponse></s:Body></s:Envelope>`, start, max(end-start, 0), l.total, songs.String())
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)),
		Request: r}, nil
}

// TestRecentlyAddedOfALongPlaylist: a playlist longer than a level is read whole (maxLevel) is turned from its real
// end: Recently added begins with its last song and lists the newest maxLevel, where the other orders list its first
// maxLevel; Play all queues from the newest, and a song's ⋮ finds a song of that end.
func TestRecentlyAddedOfALongPlaylist(t *testing.T) {
	_, _, h := newFakeHouse(t)
	w := newWeb(h, testStore(t), pollDefault)
	linkSpotify(t, w, nil)
	internet = &http.Client{Transport: longPlaylist{total: 2101}} // linkSpotify's cleanup puts the real one back
	app := w.routes()
	rows := regexp.MustCompile(`data-title="(Song [0-9]+)"`)
	page := func(order string, start int) (titles []string, body string) {
		r := httptest.NewRequest(http.MethodGet, "http://192.168.8.147:8788/spotify?id=spotify%3Aplaylist%3AP&start="+strconv.Itoa(start), nil)
		r.AddCookie(&http.Cookie{Name: "order-playlist", Value: order})
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, r)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s from %d: %d", order, start, rec.Code)
		}
		for _, m := range rows.FindAllStringSubmatch(rec.Body.String(), -1) {
			titles = append(titles, m[1])
		}
		return titles, rec.Body.String()
	}
	first, body := page("recent", 0)
	if len(first) != pageSize || first[0] != "Song 2100" || first[pageSize-1] != "Song 2001" || !strings.Contains(body, "start=100") {
		t.Errorf("recently added, first page: %d songs from %v to %v", len(first), first[:1], first[len(first)-1:])
	}
	if !strings.Contains(body, "of 2,000") && !strings.Contains(body, "of 2000") {
		t.Error("the pager doesn't count the 2,000 it lists")
	}
	last, body := page("recent", maxLevel-pageSize)
	if len(last) != pageSize || last[0] != "Song 0200" || last[pageSize-1] != "Song 0101" || strings.Contains(body, "start=2000") {
		t.Errorf("recently added, last page: %d songs from %v to %v", len(last), last[:1], last[len(last)-1:])
	}
	title, _ := page("title", 0) // the other orders are read from the start, as before
	if len(title) != pageSize || title[0] != "Song 0000" || title[pageSize-1] != "Song 0099" {
		t.Errorf("title: %d songs from %v to %v", len(title), title[:1], title[len(title)-1:])
	}
	// Play all queues the newest maxQueue, and a song's ⋮ finds one of the last part.
	m := newMoveHouse(t, false)
	m.w.svcs[0].levels = nil
	if err := m.w.st.update(func(s *settings) {
		s.Spotify = &serviceLogin{Service: 9, URI: "https://spotify-v5.ws.sonos.com/smapi", Household: "Sonos_H", Device: "D", Token: "t", Key: "k"}
	}); err != nil {
		t.Fatal(err)
	}
	post := func(path string, form url.Values) string {
		r := httptest.NewRequest(http.MethodPost, "http://192.168.8.147:8788"+path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "http://192.168.8.147:8788")
		r.AddCookie(&http.Cookie{Name: "room", Value: m.tgt.ID})
		r.AddCookie(&http.Cookie{Name: "order-playlist", Value: "recent"})
		rec := httptest.NewRecorder()
		m.app.ServeHTTP(rec, r)
		note, _ := cookie(rec, "note")
		settled(m.tgt)
		return note
	}
	if note := post("/play", url.Values{"src": {"spotify"}, "id": {"spotify:playlist:P"}, "title": {"Mix"}, "back": {"/spotify"}}); note != "" {
		t.Fatalf("play: note %q", note)
	}
	m.k.f.mu.Lock()
	if q := m.k.f.queue; len(q) != maxQueue || !strings.Contains(q[0], "T2100") || !strings.Contains(q[maxQueue-1], "T1601") {
		t.Errorf("play all: %d songs, from %q to %q", len(q), q[:1], q[len(q)-1:])
	}
	m.k.f.queue = nil
	m.k.f.mu.Unlock()
	if note := post("/queue/add", url.Values{"src": {"spotify"}, "how": {"end"}, "track": {"1"}, "n": {"0"}, "id": {"spotify:track:T2100"},
		"level": {"spotify:playlist:P"}, "title": {"Song 2100"}, "back": {"/spotify"}}); note != "" {
		t.Fatalf("queue: note %q", note)
	}
	m.k.f.mu.Lock()
	defer m.k.f.mu.Unlock()
	if q := m.k.f.queue; len(q) != 1 || !strings.Contains(q[0], "T2100") {
		t.Errorf("queue add of the newest song: %v", q)
	}
}
