package main

import (
	"fmt"
	"html"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestItemFavorites: an album or playlist of a service, or of the Music library, saves as the Sonos app saves one
// (itemFav): a service's by its own link, with the household's account and its cover; the library's by its playlist
// file, or its album at the speaker. A server's album, a track and an artist can't be one. A favorite matches the
// item however its link's escapes and flags are written, and whichever speaker's link a library album has.
func TestItemFavorites(t *testing.T) {
	f, _, h := newFakeHouse(t)
	w := newWeb(h, testStore(t), pollDefault)
	app := w.routes()
	list := entry{ID: "spotify:playlist:P", Title: "Mix & match", Class: "object.container.playlistContainer",
		Container: true, Art: "https://i.scdn.co/image/abc"}
	linkSpotify(t, w, map[string][]entry{"spotify:user:me:playlists": {list}})
	sp := &server{Name: "Spotify", Slug: "spotify", Kind: kindService, sv: w.svcs[0]}
	link, _, _ := w.svcs[0].container(list.ID, list.Title)

	key, didl := h.itemFav(sp, list)
	for _, want := range []string{esc(link), esc("x-rincon-cpcontainer:*:*:*"), "<r:description>Spotify</r:description>",
		"<upnp:albumArtURI>https://i.scdn.co/image/abc</upnp:albumArtURI>", esc("object.container.playlistContainer"),
		"SA_RINCON2311_X_#Svc2311-0-Token", "<dc:title>Mix &amp; match</dc:title>"} {
		if !strings.Contains(didl, want) {
			t.Errorf("service playlist lacks %q:\n%s", want, didl)
		}
	}
	if saved := strings.ReplaceAll(strings.Replace(link, "flags=8300", "flags=8236", 1), "%3a", "%3A"); key != favKey(saved) {
		t.Errorf("key %q, and the Sonos app's %q", key, favKey(saved))
	}

	lib := &server{Name: "Music library", Slug: "music-library", Kind: kindLibrary}
	m3u := entry{ID: "S://nas/podcasts/+Podcasts.m3u", Parent: "A:PLAYLISTS", Title: "+Podcasts", Container: true,
		Class: "object.container.playlistContainer",
		Res:   &res{URL: "x-file-cifs://nas/podcasts/+Podcasts.m3u", ProtocolInfo: "x-file-cifs:*:audio/mpegurl:*"}}
	if key, didl := h.itemFav(lib, m3u); key != m3u.Res.URL || !strings.Contains(didl, ">"+esc(m3u.Res.URL)+"<") ||
		!strings.Contains(didl, "<r:description>From Music Library</r:description>") ||
		!strings.Contains(didl, esc("RINCON_AssociatedZPUDN")) {
		t.Errorf("library playlist %q:\n%s", key, didl)
	}
	album := entry{ID: "A:ALBUM/Resident/Hernan%20Cattaneo", Parent: "A:ALBUM", Title: "Resident", Container: true,
		Class: "object.container.album.musicAlbum",
		Res:   &res{URL: "x-rincon-playlist:RINCON_L#A:ALBUM/Resident", ProtocolInfo: "x-rincon-playlist:*:*:*"}}
	if key, didl := h.itemFav(lib, album); key != favKey("x-rincon-playlist:RINCON_K#A:ALBUM/Resident") ||
		!strings.Contains(didl, esc("object.container.album.musicAlbum")) {
		t.Errorf("library album %q:\n%s", key, didl)
	}
	if got := onLibrary("http://192.168.8.10:1400/MediaServer/ContentDirectory/Control")(album.Res.URL); got != album.Res.URL {
		t.Errorf("the library's own album link dropped: %q", got)
	}
	minim := &server{Name: "MinimServer", Slug: "minimserver", Kind: kindServer}
	for _, c := range []struct {
		s *server
		e entry
	}{
		{minim, entry{ID: "0$albums$*a12", Title: "Whispers of Rain", Container: true, Class: "object.container.album.musicAlbum"}},
		{sp, entry{ID: "spotify:track:1", Title: "Song", Res: &res{URL: "x-sonos-spotify:spotify%3atrack%3a1?sid=9"}}},
		{sp, entry{ID: "spotify:artist:1", Title: "Band", Container: true, Class: "object.container.person.musicArtist"}},
	} {
		if key, _ := h.itemFav(c.s, c.e); key != "" {
			t.Errorf("%s of %s saves as a favorite: %q", c.e.Title, c.s.Name, key)
		}
	}

	// Through its ⋮'s form, as its row showed it (in title order, the level read whole): saved with its own link, its
	// ⋮ then on; removed again, that favorite alone, its ⋮ off.
	h.favorites = &server{Name: "Favorites", Kind: kindFavorites, Control: "http://" + f.host + "/MediaServer/ContentDirectory/Control"}
	f.favs["FV:2/7"] = "x-sonosapi-stream:s9?sid=254"
	send := func(path string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		method, body := http.MethodGet, ""
		if form != nil {
			method, body = http.MethodPost, form.Encode()
		}
		r := httptest.NewRequest(method, "http://192.168.8.147:8788"+path, strings.NewReader(body))
		if form != nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Origin", "http://192.168.8.147:8788")
		}
		r.AddCookie(&http.Cookie{Name: "order-items", Value: "title"})
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, r)
		return rec
	}
	heart := func() string {
		t.Helper()
		page := send("/spotify?id=spotify%3Auser%3Ame%3Aplaylists", nil).Body.String()
		if _, rest, ok := strings.Cut(page, `data-id="spotify:playlist:P"`); ok {
			if _, v, ok := strings.Cut(strings.SplitN(rest, ">", 2)[0], `data-fav="`); ok {
				return strings.SplitN(v, `"`, 2)[0]
			}
		}
		return ""
	}
	if got := heart(); got != "off" {
		t.Fatalf("⋮ before: %q, want off", got)
	}
	tap := func(do string) {
		t.Helper()
		rec := send("/favorite/item", url.Values{"do": {do}, "src": {"spotify"}, "level": {"spotify:user:me:playlists"},
			"id": {list.ID}, "n": {"0"}, "back": {"/spotify"}})
		if note, _ := cookie(rec, "note"); rec.Code != http.StatusSeeOther || note != "" {
			t.Fatalf("%s: %d, note %q", do, rec.Code, note)
		}
		synced(t, h) // the speakers follow aside
	}
	tap("save")
	if f.favs["FV:2/1"] != link || len(f.favs) != 2 {
		t.Errorf("save: favorites %v, want %q too", f.favs, link)
	}
	if got := heart(); got != "on" {
		t.Errorf("⋮ once saved: %q, want on", got)
	}
	tap("save") // what the ⋮ showed was older: no second one
	if len(f.favs) != 2 {
		t.Errorf("save again: favorites %v", f.favs)
	}
	tap("remove")
	if len(f.favs) != 1 || f.favs["FV:2/7"] == "" {
		t.Errorf("remove: favorites %v, want the station alone", f.favs)
	}
	if got := heart(); got != "off" {
		t.Errorf("⋮ once removed: %q, want off", got)
	}
	if rec := send("/favorite/item", url.Values{"do": {"save"}, "src": {"minimserver"}, "level": {"0$albums"},
		"id": {"0$albums$*a12"}, "back": {"/"}}); rec.Code != http.StatusBadRequest {
		t.Errorf("a server's album: %d, want refused", rec.Code)
	}
}

// TestItemFavAccount: an album or playlist saved from its ⋮ carries the household's account in its tag, as the Sonos
// app saves one: its link is x-rincon-cpcontainer, by whose service number the account is found too.
func TestItemFavAccount(t *testing.T) {
	_, _, h := newFakeHouse(t)
	w := newWeb(h, testStore(t), pollDefault)
	list := entry{ID: "spotify:playlist:P", Title: "Mix", Class: "object.container.playlistContainer", Container: true}
	linkSpotify(t, w, map[string][]entry{"spotify:user:me:playlists": {list}})
	h.favs.accounts = map[string]string{"2311": "cc4aaf16"} // Spotify's sid 9 → 9*256+7
	sp := &server{Name: "Spotify", Slug: "spotify", Kind: kindService, sv: w.svcs[0]}
	if _, didl := h.itemFav(sp, list); !strings.Contains(didl, "SA_RINCON2311_X_#Svc2311-cc4aaf16-Token") {
		t.Errorf("the favorite lacks the household's account:\n%s", didl)
	}
}

// TestFavKeyService: two services' albums of one number are two favorites, so a Remove takes its own; the Sonos app's
// way of saving the same album (capitals, other flags) is still that one.
func TestFavKeyService(t *testing.T) {
	qobuz := "x-rincon-cpcontainer:1004206calbum%3a1440857781?sid=31&flags=8300&sn=6"
	apple := "x-rincon-cpcontainer:1004206calbum%3a1440857781?sid=204&flags=8300&sn=3"
	saved := "x-rincon-cpcontainer:1004206calbum%3A1440857781?sid=31&flags=8236&sn=6"
	if favKey(qobuz) == favKey(apple) || favKey(qobuz) != favKey(saved) {
		t.Errorf("keys %q %q %q", favKey(qobuz), favKey(apple), favKey(saved))
	}
}

// TestSaveFavDone: a save of what is a favorite already (803), or a removal of what's gone already (701), is what was
// asked, from the heart as from the ⋮; the other way round, as any other refusal, it's told; nothing but a favorite's
// own id goes to DestroyObject.
func TestSaveFavDone(t *testing.T) {
	defer swapLAN(func(netip.Addr) bool { return true })()
	asked, code := 0, ""
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		asked++
		rw.WriteHeader(http.StatusInternalServerError)
		rw.Write([]byte(envelope + `<s:Fault><detail><UPnPError><errorCode>` + code + `</errorCode></UPnPError></detail>` +
			`</s:Fault></s:Body></s:Envelope>`))
	}))
	defer srv.Close()
	fav := &server{Control: srv.URL + "/control"}
	for _, c := range []struct{ do, fid, code string }{{"save", "", "803"}, {"remove", "FV:2/7", "701"}} {
		code = c.code
		if err := saveFav(t.Context(), fav, c.do, c.fid, "<DIDL-Lite/>"); err != nil {
			t.Errorf("%s answered %s: %v", c.do, c.code, err)
		}
	}
	for _, c := range []struct{ do, fid, code string }{{"save", "", "701"}, {"remove", "FV:2/7", "803"}, {"remove", "FV:2/7", "501"}} {
		code = c.code
		if err := saveFav(t.Context(), fav, c.do, c.fid, "<DIDL-Lite/>"); strconv.Itoa(upnpCode(err)) != c.code {
			t.Errorf("%s answered %s: %v, want it told", c.do, c.code, err)
		}
	}
	n := asked
	for _, id := range []string{"FV:2/../1", "FV:2/7 ", "FV:3/1", "Q:0", "FV:2/"} {
		if err := saveFav(t.Context(), fav, "remove", id, ""); err != nil || asked != n {
			t.Errorf("%q went to DestroyObject: %v", id, err)
		}
	}
}

// TestHeartsWait: a browse page waits pageWait at most for its ⋮s' hearts: the favorites read again (a content event
// made them stale) while the household's player takes a list in (busy) hold no page up.
func TestHeartsWait(t *testing.T) {
	f, _, h := newFakeHouse(t)
	w := newWeb(h, testStore(t), pollDefault)
	list := entry{ID: "spotify:playlist:P", Title: "Mix", Class: "object.container.playlistContainer", Container: true}
	linkSpotify(t, w, map[string][]entry{"spotify:user:me:playlists": {list}})
	sp := &server{Name: "Spotify", Slug: "spotify", Kind: kindService, sv: w.svcs[0]}
	fav := &server{Name: "Favorites", Kind: kindFavorites, Control: "http://" + f.host + "/MediaServer/ContentDirectory/Control"}
	if hs := w.hearts(t.Context(), fav, sp, []entry{list}); len(hs) != 1 || hs[0] != "off" {
		t.Fatalf("hearts %v", hs)
	}
	h.favs.stale()            // a content event: a queue's counter moved
	end := busy.start(f.host) // the player takes a batch of a service's tracks
	time.AfterFunc(2*time.Second, end)
	began := time.Now()
	w.hearts(t.Context(), fav, sp, []entry{list})
	if d := time.Since(began); d > time.Second {
		t.Errorf("the page waited %v for the ⋮s' hearts", d.Round(100*time.Millisecond))
	}
}

// TestItemKeyAgrees: a page's hearts' key alone (itemKey) is itemFav's key, linked or not, for every kind of entry.
func TestItemKeyAgrees(t *testing.T) {
	h := newHousehold()
	close(h.ready)
	w := newWeb(h, testStore(t), pollDefault)
	sp := &server{Name: "Spotify", Slug: "spotify", Kind: kindService, sv: w.svcs[0]}
	qb := &server{Name: "Qobuz", Slug: "qobuz", Kind: kindService, sv: w.svcs[1]}
	lib := &server{Name: "Music library", Slug: "music-library", Kind: kindLibrary}
	minim := &server{Name: "MinimServer", Slug: "minimserver", Kind: kindServer}
	es := []struct {
		s *server
		e entry
	}{
		{sp, entry{ID: "spotify:playlist:P", Title: "Mix & match", Class: "object.container.playlistContainer", Container: true}},
		{sp, entry{ID: "spotify:album:A", Title: "LP", Class: "object.container.album.musicAlbum", Container: true}},
		{qb, entry{ID: "album:xetru34w7hkdv", Title: "LP", Class: "object.container.album.musicAlbum", Container: true,
			Art: "https://static.qobuz.com/a.jpg"}},
		{qb, entry{ID: "playlist:1620151", Title: "New in Jazz", Class: "object.container.playlistContainer", Container: true}},
		{qb, entry{ID: "album:123?sid=204&sn=9", Title: "Not one", Class: "object.container.album.musicAlbum", Container: true}},
		{qb, entry{ID: "artist:1", Title: "Band", Class: "object.container.person.musicArtist", Container: true}},
		{sp, entry{ID: "spotify:track:1", Title: "Song", Res: &res{URL: "x-sonos-spotify:spotify%3atrack%3a1?sid=9"}}},
		{lib, entry{ID: "S://nas/p.m3u", Title: "p", Container: true, Class: "object.container.playlistContainer",
			Res: &res{URL: "x-file-cifs://nas/p.m3u", ProtocolInfo: "x-file-cifs:*:audio/mpegurl:*"}}},
		{lib, entry{ID: "A:ALBUM/R", Title: "R", Container: true, Class: "object.container.album.musicAlbum",
			Res: &res{URL: "x-rincon-playlist:RINCON_L#A:ALBUM/R"}}},
		{lib, entry{ID: "A:ALBUM/X", Title: "X", Container: true, Class: "object.container.album.musicAlbum"}},
		{minim, entry{ID: "0$albums$*a12", Title: "W", Container: true, Class: "object.container.album.musicAlbum"}},
	}
	check := func(when string) {
		for _, c := range es {
			want, _ := h.itemFav(c.s, c.e)
			if got := h.itemKey(c.s, c.e); got != want {
				t.Errorf("%s, %s of %s: itemKey %q, itemFav %q", when, c.e.Title, c.s.Name, got, want)
			}
		}
	}
	check("unlinked")
	w.st.update(func(s *settings) {
		s.Spotify = &serviceLogin{Service: 9, URI: "https://spotify-v5.ws.sonos.com/smapi", Household: "H", Device: "D",
			Token: "t", Key: "k", Account: 2}
		s.Qobuz = &serviceLogin{Service: 31, URI: "https://www.qobuz.com/api.xml/0.3/sonos", Household: "H", Device: "D",
			Token: "t", Key: "k"}
	})
	check("linked")
}

// TestHeartActsOnWhatItShowed: the heart's form names what it showed (key, the track's address in short); when
// another track plays by the time it arrives, nothing is saved or removed. Here the page showed A, a favorite, with
// its heart filled; B, a favorite too, plays when Remove arrives: B's favorite must stay.
func TestHeartActsOnWhatItShowed(t *testing.T) {
	f, app, h := newFakeHouse(t)
	didl := func(uri, title string) string {
		return `<DIDL-Lite xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/">` +
			`<item id="-1" parentID="-1"><dc:title>` + title + `</dc:title><res protocolInfo="http-get:*:audio/flac:*">` +
			uri + `</res></item></DIDL-Lite>`
	}
	a, b := "http://192.168.8.2:9790/minimserver/a.flac", "http://192.168.8.2:9790/minimserver/b.flac"
	f.mu.Lock()
	f.uri, f.meta, f.track = a, didl(a, "Song A"), 1
	f.favs["FV:2/7"], f.favs["FV:2/8"] = a, b
	f.mu.Unlock()
	h.favorites = &server{Name: "Favorites", Kind: kindFavorites, Control: "http://" + f.host + "/MediaServer/ContentDirectory/Control"}
	g, _ := h.snapshot(t.Context(), lanDeadline).Topo.group("RINCON_K")
	shown := readNow(t.Context(), g, nil, "", false, nil).Key // the page's own read, with A playing
	if shown == "" {
		t.Fatal("no key for what plays")
	}
	// The page names it in the heart's form (the script keeps it as the stream tells what plays).
	get := httptest.NewRequest("GET", "http://192.168.8.147:8788/now", nil)
	get.AddCookie(&http.Cookie{Name: "room", Value: "RINCON_K"})
	page := httptest.NewRecorder()
	app.ServeHTTP(page, get)
	if !strings.Contains(page.Body.String(), `<input type="hidden" name="key" value="`+shown+`">`) {
		t.Errorf("the heart's form doesn't name the track it is for (%s)", shown)
	}
	f.mu.Lock()
	f.uri, f.meta, f.track = b, didl(b, "Song B"), 2 // the next track plays as the heart is tapped
	f.mu.Unlock()
	f.took()
	rec := post(app, "/favorite", "RINCON_K", url.Values{"do": {"remove"}, "room": {"RINCON_K"}, "key": {shown},
		"back": {"/"}})
	f.mu.Lock()
	_, kept := f.favs["FV:2/8"]
	f.mu.Unlock()
	if took := f.took(); !kept || strings.Contains(took, "DestroyObject") {
		t.Errorf("a heart tapped for A removed B's favorite: %d, %q, favorites %v", rec.Code, took, f.favs)
	}
	// The heart for what does play still acts.
	now := readNow(t.Context(), g, nil, "", false, nil).Key
	post(app, "/favorite", "RINCON_K", url.Values{"do": {"remove"}, "room": {"RINCON_K"}, "key": {now}, "back": {"/"}})
	synced(t, h)
	if took := f.took(); !strings.Contains(took, "DestroyObject FV:2/8") {
		t.Errorf("the heart of what plays: %q", took)
	}
}

// TestHeartOnALoneRoom: a room on its own plays a library file, or a service's track, by Deck's own address (Deck on
// HTTP or HTTPS). Its heart is that of the link a speaker opens: a favorite is saved with that link, and then shows
// as one; a library file plays from the Music library.
func TestHeartOnALoneRoom(t *testing.T) {
	lib, qobuz := "x-file-cifs://192.168.1.2/music/a.flac", "x-sonos-http:track%3a1%3a6.flac?sid=31&flags=8232&sn=6"
	for _, scheme := range []string{"http", "https"} {
		f, _, h := newFakeHouse(t)
		st := testStore(t)
		if err := st.update(func(s *settings) {
			s.Qobuz = &serviceLogin{Service: 31, URI: "https://qobuz.invalid/", Household: "Sonos_H", Device: "D", Token: "t", Key: "k", Account: 6}
		}); err != nil {
			t.Fatal(err)
		}
		app := newWeb(h, st, pollDefault).routes()
		g := room{ID: "P", Name: "Phone", Host: f.host, Own: f.host, Lone: true}
		h.lone = []room{g}
		h.favorites = &server{Name: "Favorites", Kind: kindFavorites, Control: "http://" + f.host + "/MediaServer/ContentDirectory/Control"}
		plays := func(link string) nowPlaying {
			own := scheme + "://192.168.8.147:8788/file?u=" + url.QueryEscape(link) + "&s=" + fileSign(link)
			f.mu.Lock()
			f.uri, f.track = own, 1
			f.meta = trackDIDL(entry{ID: "1", Title: "Song", Res: &res{URL: own, ProtocolInfo: "http-get:*:audio/flac:*"}})
			f.mu.Unlock()
			return readNow(t.Context(), g, nil, "", false, nil)
		}
		if key := h.favoriteKey(plays(qobuz).item); key != favKey(qobuz) {
			t.Errorf("%s, a service's track: the heart of %q, want %q", scheme, key, favKey(qobuz))
		}
		now := plays(lib)
		if now.Source != "Music library" {
			t.Errorf("%s, a library file: from %q", scheme, now.Source)
		}
		rec := post(app, "/favorite", "P", url.Values{"do": {"save"}, "room": {"P"}, "key": {now.Key}, "back": {"/"}})
		synced(t, h)
		f.mu.Lock()
		saved := slices.Collect(maps.Values(f.favs))
		f.mu.Unlock()
		if note, _ := cookie(rec, "note"); !slices.Equal(saved, []string{lib}) {
			t.Errorf("%s: saved %q, note %q", scheme, saved, note)
		}
		h.favs.forget()
		if got := h.heart(t.Context(), h.favorites, now.item); got != "on" {
			t.Errorf("%s: the heart of the favorite saved: %q", scheme, got)
		}
	}
}

// TestFavoritesShortPages: with a speaker that gives fewer favorites at a time than asked, all of them are listed, as
// they come and sorted, each plays at a tap, and each has its heart.
func TestFavoritesShortPages(t *testing.T) {
	f, app, h := newFakeHouse(t)
	h.favorites = &server{Name: "Favorites", Kind: kindFavorites, Host: f.host, Control: "http://" + f.host + "/control"}
	link := func(i int) string { return "x-sonosapi-stream:s" + strconv.Itoa(i) + "?sid=254&flags=32" }
	for i := 1; i <= 120; i++ {
		f.favs["FV:2/"+strconv.Itoa(i)] = link(i)
	}
	title := regexp.MustCompile(`>Favorite (\d+)<`)
	for _, most := range []int{500, 100, 25} { // 500: as many as asked, of which a reply has a hundred at most taken
		f.mu.Lock()
		f.most = most
		f.mu.Unlock()
		for _, order := range []string{"custom", "title"} {
			for _, c := range []struct {
				path     string
				from, to int
			}{{"/", 1, 100}, {"/?start=100", 101, 120}} {
				r := httptest.NewRequest(http.MethodGet, c.path, nil)
				r.AddCookie(&http.Cookie{Name: "order-items", Value: order})
				r.AddCookie(&http.Cookie{Name: "order-tracks", Value: order})
				rec := httptest.NewRecorder()
				app.ServeHTTP(rec, r)
				body := rec.Body.String()
				var got, want []string
				for _, m := range title.FindAllStringSubmatch(body[strings.Index(body, "<main"):], -1) {
					got = append(got, m[1])
				}
				for i := c.from; i <= c.to; i++ {
					want = append(want, fmt.Sprintf("%03d", i))
				}
				if !slices.Equal(got, want) {
					t.Errorf("%s, %s, %d at a time: %d favorites, %v; want %d to %d", c.path, order, most, len(got), got, c.from, c.to)
				}
			}
		}
		h.favs.forget()
		ids, rev, ok := h.favs.lookup(t.Context(), h.favorites, true)
		if !ok || rev != "7" || len(ids) != 120 {
			t.Errorf("%d at a time: %d hearts, change counter %q, %v; want 120", most, len(ids), rev, ok)
		}
		for _, i := range []int{26, 60, 120} {
			f.took()
			rec := post(app, "/play/favorite", "RINCON_K", url.Values{"id": {"FV:L/" + strconv.Itoa(i)}, "back": {"/"}})
			note, _ := cookie(rec, "note")
			if took := f.took(); note != "" || !strings.Contains(html.UnescapeString(took), "SetAVTransportURI "+link(i)) {
				t.Errorf("%d at a time: favorite %d: %q, note %q", most, i, took, note)
			}
			if key := favKey(link(i)); ids[key] != "FV:2/"+strconv.Itoa(i) {
				t.Errorf("%d at a time: favorite %d has no heart", most, i)
			}
		}
	}
}
