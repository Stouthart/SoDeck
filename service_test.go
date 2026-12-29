package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// spotifyOf is Deck's Spotify, with its sign-in kept in st; qobuzOf, its Qobuz.
func spotifyOf(st *store) *musicService { return newServices(st)[0] }
func qobuzOf(st *store) *musicService   { return newServices(st)[1] }

// TestSpotifyPage reads a getMetadata reply as Sonos's Spotify service sends it: a playlist as a container, a track
// as the queue link the Sonos app uses, with its artist, album and length from its trackMetadata; a cover from
// anywhere but Spotify's image servers is dropped. The track's queue metadata names Sonos's id and the service.
func TestSpotifyPage(t *testing.T) {
	reply := `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><getMetadataResponse ` +
		`xmlns="http://www.sonos.com/Services/1.1"><getMetadataResult><index>0</index><count>3</count><total>40</total>` +
		`<mediaCollection><id>spotify:playlist:37i9</id><itemType>playlist</itemType><title>Mix &amp; Match</title>` +
		`<canPlay>true</canPlay><albumArtURI>https://mosaic.scdn.co/640/abc</albumArtURI></mediaCollection>` +
		`<mediaMetadata><id>spotify:track:6rqhFgbbKwnb9MLmUQDhG6</id><itemType>track</itemType><title>Song</title>` +
		`<trackMetadata><artist>Band</artist><album>LP</album><duration>215</duration>` +
		`<albumArtURI>https://evil.example/x.jpg</albumArtURI></trackMetadata></mediaMetadata>` +
		`<mediaMetadata><id>spotify:episode:1</id><itemType>program</itemType><title>Talk</title></mediaMetadata>` +
		`<mediaMetadata><id>spotify:track:4P8u</id><itemType>track</itemType><title>Jungle Crack</title><trackMetadata>` +
		`<duration>381</duration><canPlay>false</canPlay></trackMetadata></mediaMetadata>` +
		`</getMetadataResult></getMetadataResponse></s:Body></s:Envelope>`
	p := spotifyOf(nil).page([]byte(reply), "root", 9, 2)
	if len(p.Entries) != 4 || p.Total != 40 || p.Returned != 3 {
		t.Fatalf("page %+v", p)
	}
	pl, tr, ep := p.Entries[0], p.Entries[1], p.Entries[2]
	if !pl.Container || pl.Class != "object.container.playlistContainer" || pl.Title != "Mix & Match" ||
		pl.Art != "https://mosaic.scdn.co/640/abc" || pl.Parent != "root" {
		t.Errorf("playlist %+v", pl)
	}
	if tr.Container || tr.Res == nil || tr.Artist != "Band" || tr.Album != "LP" || tr.Art != "" ||
		tr.Res.URL != "x-sonos-spotify:spotify%3atrack%3a6rqhFgbbKwnb9MLmUQDhG6?sid=9&flags=8232&sn=2" ||
		tr.Res.Duration != "0:03:35" || !tr.Playable() {
		t.Errorf("track %+v %+v", tr, tr.Res)
	}
	if ep.Playable() || p.Entries[3].Playable() {
		t.Error("an episode, or a track Spotify says can't play, plays")
	}
	d := trackDIDL(tr)
	if !strings.Contains(d, `id="10032020spotify%3atrack%3a6rqhFgbbKwnb9MLmUQDhG6"`) ||
		!strings.Contains(d, ">SA_RINCON2311_X_#Svc2311-0-Token</desc>") {
		t.Errorf("queue metadata %s", d)
	}

	list := `<Services><Service Capabilities="2" Id="31" Name="Qobuz" SecureUri="https://qobuz.example/smapi"/>` +
		`<Service Id="9" Name="Spotify" Uri="http://spotify-v5.ws.sonos.com/smapi" ` +
		`SecureUri="https://spotify-v5.ws.sonos.com/smapi"/></Services>`
	if id, uri, ok := spotifyOf(nil).find(list); !ok || id != 9 || uri != "https://spotify-v5.ws.sonos.com/smapi" {
		t.Errorf("service %d %q %v", id, uri, ok)
	}
	if _, _, ok := spotifyOf(nil).find(strings.ReplaceAll(list, "sonos.com", "sonos.com.evil.example")); ok {
		t.Error("a service off sonos.com taken")
	}
	// Spotify's image host, with sonos.com in the path: the old check took it, as one of Deck's internet hosts with
	// "sonos.com" somewhere in the address, and would have sent the sign-in there.
	if _, _, ok := spotifyOf(nil).find(strings.ReplaceAll(list, "spotify-v5.ws.sonos.com", "i.scdn.co/sonos.com")); ok {
		t.Error("a cover host accepted as a credential recipient")
	}
	if _, ok := internetURL("https://i.scdn.co/image/a"); !ok {
		t.Error("Spotify's covers refused")
	}
	for _, u := range []string{"http://i.scdn.co/a", "https://scdn.co.evil.example/a", "https://192.168.8.2/a"} {
		if _, ok := internetURL(u); ok {
			t.Errorf("%s taken", u)
		}
	}
}

// TestQobuz reads a getMetadata reply as Qobuz's service on Sonos sends it: an album, and a track as the queue link
// the Sonos app uses, x-sonos-http ending in its file's kind, queued with Sonos's id and the service's tag; the album
// whole by its own link. A track's link gives its id back, as Move to… and Now Playing read it, whatever numbers it
// carries. Qobuz's service is on qobuz.com, its covers too.
func TestQobuz(t *testing.T) {
	q := qobuzOf(nil)
	reply := `<getMetadataResponse xmlns="http://www.sonos.com/Services/1.1"><getMetadataResult><index>0</index>` +
		`<count>2</count><total>2</total><mediaCollection><id>album:xetru34w7hkdv</id><itemType>album</itemType>` +
		`<title>LP</title><albumArtURI>https://static.qobuz.com/images/covers/dv/34/xetru34w7hkdv_600.jpg</albumArtURI>` +
		`</mediaCollection><mediaMetadata><id>track:392210560:5</id><itemType>track</itemType><title>Song</title>` +
		`<mimeType>audio/mp3</mimeType><trackMetadata><artist>Band</artist><duration>391</duration></trackMetadata>` +
		`</mediaMetadata></getMetadataResult></getMetadataResponse>`
	p := q.page([]byte(reply), "root", 31, 6)
	if len(p.Entries) != 2 || !p.Entries[0].Container || p.Entries[0].Art == "" {
		t.Fatalf("page %+v", p)
	}
	tr := p.Entries[1]
	const link = "x-sonos-http:track%3a392210560%3a5.mp3?sid=31&flags=8232&sn=6"
	if tr.Res == nil || tr.Res.URL != link || tr.Res.ProtocolInfo != "sonos.com-http:*:audio/mpeg:*" || !tr.Playable() {
		t.Fatalf("track %+v %+v", tr, tr.Res)
	}
	if d := trackDIDL(tr); !strings.Contains(d, `id="10032020track%3a392210560%3a5"`) ||
		!strings.Contains(d, ">SA_RINCON7943_X_#Svc7943-0-Token</desc>") {
		t.Errorf("queue metadata %s", d)
	}
	if uri, _, ok := q.containerOf("album:xetru34w7hkdv", "LP", 31, 6); !ok ||
		uri != "x-rincon-cpcontainer:1004206calbum%3axetru34w7hkdv?sid=31&flags=8300&sn=6" {
		t.Errorf("album %q %v", uri, ok)
	}
	if id, ok := linkID(link); !ok || id != "track:392210560:5" || !sameQueuedTrack(link, strings.Replace(link, "sn=6", "sn=1", 1)) {
		t.Errorf("id %q %v", id, ok)
	}
	if mimeExt("audio/flac") != ".flac" || mimeExt("audio/mpeg") != ".mp3" || mimeExt("audio/x-a b") != ".mp3" {
		t.Error("file kinds")
	}
	list := `<Services><Service Id="31" Name="Qobuz" Uri="https://www.qobuz.com/api.xml/0.3/sonos" ` +
		`SecureUri="https://www.qobuz.com/api.xml/0.3/sonos"/></Services>`
	if id, uri, ok := q.find(list); !ok || id != 31 || uri != "https://www.qobuz.com/api.xml/0.3/sonos" {
		t.Errorf("service %d %q %v", id, uri, ok)
	}
	if _, _, ok := q.find(strings.ReplaceAll(list, "www.qobuz.com", "qobuz.com.evil.example")); ok {
		t.Error("a service off qobuz.com taken")
	}
}

// TestQobuzOnItsOwn: a room on its own gets a linked Qobuz's track by Deck's own address, which sends it on to the
// address the service gives for it; none where that wants a header of the service's own. Moved back to a speaker, the
// track is the service's link again.
func TestQobuzOnItsOwn(t *testing.T) {
	h := newHousehold()
	close(h.ready)
	w := newWeb(h, testStore(t), pollDefault)
	if err := w.st.update(func(s *settings) {
		s.Qobuz = &serviceLogin{Service: 31, URI: "https://www.qobuz.com/api.xml/0.3/sonos", Household: "Sonos_H",
			Device: "D", Token: "t", Key: "k"}
	}); err != nil {
		t.Fatal(err)
	}
	header := ""
	var asked []string // the ids asked for, in order
	old := internet
	internet = &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		id := fields(body, "id")["id"]
		asked = append(asked, id)
		b := `<getMediaURIResponse xmlns="http://www.sonos.com/Services/1.1"><getMediaURIResult>` +
			`https://streaming.example/file?eid=` + id + `&amp;hmac=x</getMediaURIResult>` + header + `</getMediaURIResponse>`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(b)), Header: http.Header{},
			Request: r}, nil
	})}
	t.Cleanup(func() { internet = old })
	const link = "x-sonos-http:track%3a1%3a5.mp3?sid=31&flags=8232&sn=6"
	es := []entry{{ID: "track:1:5", Res: &res{URL: link, ProtocolInfo: linkProtocol(link)}}}
	ownFiles(w.forRoom(t.Context(), httptest.NewRequest("GET", "http://192.168.8.2:8788/now", nil), room{Lone: true}), es)
	u := es[0].Res.URL
	if !strings.HasPrefix(u, "http://192.168.8.2:8788/file?u=") || es[0].Res.ProtocolInfo != "http-get:*:audio/mpeg:*" {
		t.Fatalf("for a room on its own: %+v", es[0].Res)
	}
	ask := func(quality string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest("GET", u, nil)
		if quality != "" {
			r.Header.Set("X-Deck-Quality", quality)
		}
		w.routes().ServeHTTP(rec, r)
		return rec
	}
	// The service's own quality, asked once: a seek fetches it again, and is sent on to the address kept. Another
	// quality is another address; one Deck doesn't know is the service's own.
	for _, c := range []struct{ quality, to string }{
		{"", "track:1:5"}, {"", "track:1:5"}, {"27", "track:1:27"}, {"27", "track:1:27"}, {"9", "track:1:5"},
	} {
		if rec := ask(c.quality); rec.Code != http.StatusFound ||
			rec.Header().Get("Location") != "https://streaming.example/file?eid="+c.to+"&hmac=x" {
			t.Errorf("sent on, quality %q: %d %v", c.quality, rec.Code, rec.Header())
		}
	}
	if !slices.Equal(asked, []string{"track:1:5", "track:1:27"}) {
		t.Errorf("asked the service for %q", asked)
	}
	// A room's output rate, as SoPlay tells it: the quality SoDeck picks by it (roomQuality), its address kept.
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("GET", u, nil)
	r.Header.Set("X-Deck-Rate", "192000")
	w.routes().ServeHTTP(rec, r)
	if rec.Header().Get("Location") != "https://streaming.example/file?eid=track:1:27&hmac=x" {
		t.Errorf("sent on, rate 192000: %d %v", rec.Code, rec.Header())
	}
	header = `<httpHeaders><httpHeader><header>Cookie</header><value>x</value></httpHeader></httpHeaders>`
	if rec := ask("7"); rec.Code != http.StatusBadGateway {
		t.Errorf("an address that wants a header: %d", rec.Code)
	}
	queues := func(l string) bool { return w.trackOf(l) != nil }
	back, _, _, err := requeue(t.Context(), es, 0, 0, queues)
	if err != nil || len(back) != 1 || back[0].ID != "track:1:5" || back[0].Res.URL != link ||
		back[0].Res.ProtocolInfo != "sonos.com-http:*:audio/mpeg:*" {
		t.Errorf("back to a speaker: %+v %v", back, err)
	}
	// From one speaker to another, while linked: the speaker's link, read from its queue.
	q := []entry{{ID: "Q:0/1", Res: &res{URL: link, ProtocolInfo: "x"}}}
	if out, _, _, err := requeue(t.Context(), q, 0, 0, queues); err != nil || out[0].ID != "track:1:5" ||
		out[0].Res.ProtocolInfo != "sonos.com-http:*:audio/mpeg:*" {
		t.Errorf("speaker to speaker: %+v %v", out, err)
	}
	w.svcs[1].unlink()
	if _, _, _, err := requeue(t.Context(), q, 0, 0, queues); err != errNoService {
		t.Errorf("unlinked: %v", err)
	}
	w.svcs[1].mu.Lock()
	if w.svcs[1].streams != nil {
		t.Errorf("addresses kept past the unlink: %v", w.svcs[1].streams)
	}
	w.svcs[1].mu.Unlock()
}

func TestInQuality(t *testing.T) {
	for _, c := range []struct{ id, q, want string }{
		{"track:1:5", "27", "track:1:27"},
		{"track:1:27", "7", "track:1:7"},
		{"track:1:6", "7", "track:1:7"},
		{"track:1:6", "5", "track:1:6"},      // 5 and 6 aren't asked
		{"track:1:5", "", "track:1:5"},       // no quality asked
		{"track:1:5", "9", "track:1:5"},      // not a format
		{"track:1:5", "27x", "track:1:5"},    // nor that
		{"track:1", "27", "track:1"},         // an id that ends in no format
		{"track:12:34", "27", "track:12:34"}, // nor that
	} {
		if got := inQuality(c.id, c.q); got != c.want {
			t.Errorf("inQuality(%q, %q) = %q, want %q", c.id, c.q, got, c.want)
		}
	}
}

func TestSpotifyLinkTimeout(t *testing.T) {
	old := internet
	defer func() { internet = old }()
	for _, replaced := range []bool{false, true} {
		t.Run(map[bool]string{false: "expired", true: "replaced"}[replaced], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), linkEvery+time.Second)
				defer cancel()
				l := &serviceLink{URL: "old page", uri: "https://spotify-v5.ws.sonos.com/smapi", cancel: cancel}
				sp := spotifyOf(nil)
				sp.pending = l
				asked := false
				internet = &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
					asked = true
					if replaced {
						sp.mu.Lock()
						sp.pending = &serviceLink{URL: "new page", cancel: func() {}}
						sp.mu.Unlock()
						cancel()
					}
					<-r.Context().Done()
					return nil, r.Context().Err()
				})}
				sp.wait(ctx, l)
				page, failed := sp.state()
				if !asked {
					t.Fatal("the timeout wasn't during a request")
				}
				if replaced {
					if page != "new page" || failed != "" {
						t.Errorf("the new sign-in was changed: %q, %q", page, failed)
					}
				} else if page != "" || !strings.Contains(failed, "took too long") {
					t.Errorf("expired sign-in: page %q, failure %q", page, failed)
				}
			})
		})
	}
}

// TestGone: a level the service answers "not found" for (HTTP 404, as Qobuz for a withdrawn album, or ItemNotFound)
// is said to be gone, by its kind; any other refusal, or no answer, isn't.
func TestGone(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{&smapiFault{code: "Server.ServiceUnknownError", text: "404", status: 500}, true}, // Qobuz's withdrawn album
		{&smapiFault{code: "Server.ServiceUnknownError", info: "404", status: 500}, true},
		{&smapiFault{code: "Server.ServiceUnknownError", status: 404}, true},
		{&smapiFault{code: "Client.ItemNotFound", status: 500}, true},
		{&smapiFault{code: "Server.ServiceUnknownError", text: "Internal error", status: 500}, false},
		{&statusError{status: 404}, false},
		{errors.New("timeout"), false},
	} {
		if got := gone(fmt.Errorf("browse: %w", c.err)); got != c.want {
			t.Errorf("%v: gone %v, want %v", c.err, got, c.want)
		}
	}
	if got := goneNote("Qobuz", "album"); got != "Qobuz no longer has this album. It may have been withdrawn, or replaced by another edition." {
		t.Errorf("album: %s", got)
	}
	if got := goneNote("Spotify", "playlist"); got != "Spotify no longer has this playlist. It may have been withdrawn." {
		t.Errorf("playlist: %s", got)
	}
	if got := goneNote("Qobuz", "favorites"); got != "Qobuz no longer has this. It may have been withdrawn." {
		t.Errorf("other: %s", got)
	}
}

// TestServiceHeart: a queued service track and the Sonos app's saved one match by their id, however their escapes
// are written; it's saved as the Sonos app saves one, with the household's account in the service's tag.
func TestServiceHeart(t *testing.T) {
	queued := "x-sonos-spotify:spotify%3atrack%3a0iASDY9Yk0u77K6lrRq8tt?sid=9&flags=8232&sn=2"
	saved := "x-sonos-spotify:spotify%3Atrack%3A0iASDY9Yk0u77K6lrRq8tt?sid=9&flags=8232&sn=2"
	if favKey(queued) != favKey(saved) {
		t.Errorf("keys %q %q", favKey(queued), favKey(saved))
	}
	d := serviceFav(queued, "Euphrates", "http://192.168.8.10:1400/getaa?s=1&u=x", "cc4aaf16", "Spotify")
	for _, want := range []string{esc(saved), "<r:description>Spotify</r:description>", spotifyProtocol,
		esc(`id="10032028spotify%3Atrack%3A0iASDY9Yk0u77K6lrRq8tt"`), "SA_RINCON2311_X_#Svc2311-cc4aaf16-Token"} {
		if !strings.Contains(d, want) {
			t.Errorf("saved favorite lacks %q:\n%s", want, d)
		}
	}
	if serviceFav("x-sonos-vli:RINCON_X:2,spotify:abc", "Spotify", "", "0", "Spotify") != "" {
		t.Error("Spotify Connect saved as a favorite")
	}
	queued = "x-sonos-http:track%3a392210560%3a5.mp3?sid=31&flags=8232&sn=6"
	saved = "x-sonos-http:track%3A392210560%3A5.mp3?sid=31&flags=8232&sn=6"
	if favKey(queued) != favKey(saved) {
		t.Errorf("keys %q %q", favKey(queued), favKey(saved))
	}
	d = serviceFav(queued, "Dreams", "", "aaa53815", "Qobuz")
	for _, want := range []string{esc(saved), "<r:description>Qobuz</r:description>", esc("sonos.com-http:*:audio/mpeg:*"),
		esc(`id="10032028track%3A392210560%3A5"`), "SA_RINCON7943_X_#Svc7943-aaa53815-Token"} {
		if !strings.Contains(d, want) {
			t.Errorf("saved favorite lacks %q:\n%s", want, d)
		}
	}
	if serviceFav("x-sonos-http:album%3a1234.mp3?sid=31&flags=8232&sn=6", "An album", "", "0", "Qobuz") != "" {
		t.Error("an album link saved as a track")
	}
	f := &favs{accounts: map[string]string{"7943": "aaa53815"}}
	if a, b := f.account(queued), f.account("x-sonos-spotify:spotify%3atrack%3a1?sid=9"); a != "aaa53815" || b != "0" {
		t.Errorf("accounts %q %q", a, b)
	}
	if m := serviceTag.FindStringSubmatch("<desc>SA_RINCON2311_X_#Svc2311-cc4aaf16-Token</desc>"); m == nil || m[3] != "cc4aaf16" {
		t.Errorf("account %v", m)
	}
}

// TestSpotifySignIns: a request under way while Spotify is unlinked and linked again (here, another account) keeps
// nothing for the new sign-in: not the level it read, nor a refused token's unlink, which would undo the new one;
// nor does a refusal of a token renewed meanwhile unlink the renewed one.
func TestSpotifySignIns(t *testing.T) {
	var during func() // what happens while the service answers
	fault, text := "", ""
	srv := httptest.NewTLSServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body)
		if during != nil {
			during()
		}
		if fault != "" {
			rw.WriteHeader(http.StatusInternalServerError)
			rw.Write([]byte(`<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><s:Fault>` +
				`<faultcode>s:` + fault + `</faultcode><faultstring>` + text + `</faultstring></s:Fault></s:Body>` +
				`</s:Envelope>`))
			return
		}
		rw.Write([]byte(`<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><getMetadataResponse ` +
			`xmlns="http://www.sonos.com/Services/1.1"><getMetadataResult><index>0</index><count>1</count><total>1</total>` +
			`<mediaMetadata><id>spotify:track:1</id><itemType>track</itemType><title>Song</title><trackMetadata>` +
			`<duration>200</duration></trackMetadata></mediaMetadata></getMetadataResult></getMetadataResponse>` +
			`</s:Body></s:Envelope>`))
	}))
	defer srv.Close()
	old := internet
	defer func() { internet = old }()
	c := srv.Client()
	tr := c.Transport.(*http.Transport)
	tr.TLSClientConfig.ServerName = "example.com" // the test server's certificate's, whatever host was asked
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	internet = c

	st := testStore(t)
	sp := spotifyOf(st)
	login := func(token string) *serviceLogin {
		return &serviceLogin{Service: 9, URI: "https://spotify-v5.ws.sonos.com/smapi", Household: "Sonos_H",
			Device: "D", Token: token, Key: "k"}
	}
	relink := func(token string) { // as a sign-in from Settings does: unlinked, then linked again
		sp.unlink()
		l := &serviceLink{cancel: func() {}}
		sp.mu.Lock()
		sp.pending = l
		sp.mu.Unlock()
		sp.finish(l, login(token), "")
	}
	relink("a")

	during = func() { during = nil; relink("b") }
	if _, err := sp.allKept(t.Context(), "", "spotify:playlist:1", false); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	kept := len(sp.levels)
	sp.mu.Unlock()
	if kept != 0 {
		t.Error("a level read with the sign-in before was kept for the new one")
	}

	fault = "Client.LoginUnauthorized"
	during = func() { during = nil; relink("c") }
	sp.call(t.Context(), "getMetadata", "")
	if l, ok := sp.login(); !ok || l.Token != "c" {
		t.Errorf("the sign-in after a refusal for the one before: %+v, %v", l, ok)
	}
	during = func() { // another call has the token renewed, while this one's old token is refused
		during = nil
		l, _ := sp.login()
		sp.still(l, func(k *serviceLogin) { k.Token = "c2" })
	}
	sp.call(t.Context(), "getMetadata", "")
	if l, ok := sp.login(); !ok || l.Token != "c2" {
		t.Errorf("the sign-in after a refusal for the token before its renewal: %+v, %v", l, ok)
	}
	if _, _, err := sp.call(t.Context(), "getMetadata", ""); err != errUnlinked || sp.linked() {
		t.Errorf("refused for the sign-in kept: %v, linked %v", err, sp.linked())
	}

	relink("d") // as Qobuz answers an album it has withdrawn: 404 as the refusal's text, in a reply of HTTP 500
	fault, text = "Server.ServiceUnknownError", "404"
	if _, err := sp.browse(t.Context(), "", "album:1", 0, 100); !gone(err) {
		t.Errorf("a withdrawn album's refusal isn't gone: %v", err)
	}
}

// TestQobuzOwnSignIn: Qobuz is linked with no Sonos speaker, as Deck's own household: Link asks Qobuz's own address
// for its page, with a household made at the first sign-in and kept in the settings, the same at the next, and Deck
// itself as its device; the sign-in under way names Qobuz's number on Sonos. Spotify's Link still needs the
// household's player.
func TestQobuzOwnSignIn(t *testing.T) {
	var mu sync.Mutex
	var asked []string // each request's host and body
	srv := httptest.NewTLSServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		asked = append(asked, r.Host+r.URL.Path+" "+string(b))
		mu.Unlock()
		rw.Write([]byte(`<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><getAppLinkResponse ` +
			`xmlns="http://www.sonos.com/Services/1.1"><getAppLinkResult><authorizeAccount><deviceLink>` +
			`<regUrl>https://www.qobuz.com/signin/external?linkToken=x</regUrl><linkCode>c</linkCode>` +
			`<linkDeviceId>d</linkDeviceId></deviceLink></authorizeAccount></getAppLinkResult></getAppLinkResponse>` +
			`</s:Body></s:Envelope>`))
	}))
	defer srv.Close()
	old := internet
	defer func() { internet = old }()
	c := srv.Client()
	tr := c.Transport.(*http.Transport)
	tr.TLSClientConfig.ServerName = "example.com" // the test server's certificate's, whatever host was asked
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	internet = c

	st := testStore(t)
	w := newWeb(newHousehold(), st, pollDefault) // no player
	qb, sp := w.svcs[1], w.svcs[0]
	defer qb.cancel()
	link := func(sv *musicService) *http.Response {
		rec := httptest.NewRecorder()
		w.link(rec, httptest.NewRequest("POST", "/"+sv.slug+"/link", nil), sv)
		return rec.Result()
	}
	household := ""
	for i := range 2 {
		if res := link(qb); res.StatusCode != http.StatusSeeOther || len(res.Cookies()) > 0 {
			t.Fatalf("Qobuz's link without a player: %d, %v", res.StatusCode, res.Cookies())
		}
		qb.mu.Lock()
		l := *qb.pending
		qb.mu.Unlock()
		if household == "" {
			household = st.get().Household
		}
		if !strings.HasPrefix(household, "SoDeck_") || len(household) < 20 || l.household != household ||
			l.serial != household || l.service != 31 || l.uri != "https://www.qobuz.com/api.xml/0.3/sonos" ||
			l.URL != "https://www.qobuz.com/signin/external?linkToken=x" {
			t.Fatalf("sign-in %d: %+v, household kept %q", i, l, household)
		}
		mu.Lock()
		a := asked[len(asked)-1]
		mu.Unlock()
		if !strings.HasPrefix(a, "www.qobuz.com/api.xml/0.3/sonos ") ||
			!strings.Contains(a, "<deviceId>"+household+"</deviceId>") ||
			!strings.Contains(a, "<householdId>"+household+"</householdId>") {
			t.Errorf("sign-in %d asked %s", i, a)
		}
		if st.get().Household != household {
			t.Errorf("sign-in %d: another household %q, was %q", i, st.get().Household, household)
		}
	}
	res := link(sp)
	note := ""
	for _, k := range res.Cookies() {
		note += k.Value
	}
	if !strings.Contains(note, "No+Sonos+speaker") && !strings.Contains(note, "No%20Sonos%20speaker") {
		t.Errorf("Spotify's link without a player: %d, note %q", res.StatusCode, note)
	}
	mu.Lock()
	n := len(asked)
	mu.Unlock()
	if n != 2 {
		t.Errorf("%d requests to the services, want Qobuz's two", n)
	}
}

// TestContainerIDQuery: an album or playlist id that would add to its link's query is none: the link the speaker gets
// names the household's service and account alone.
func TestContainerIDQuery(t *testing.T) {
	for _, id := range []string{"album:123?sid=204&sn=9", "album:123&sn=9", "album:1#x", "album:1%3f", "album:1 2", "album:1\n"} {
		if uri, _, ok := qobuzOf(nil).containerOf(id, "X", 31, 6); ok {
			t.Errorf("%q made %q", id, uri)
		}
	}
	if _, _, ok := qobuzOf(nil).containerOf("album:xetru34w7hkdv", "X", 31, 6); !ok {
		t.Error("an album refused")
	}
}

// TestSourceNoAnswer: a service that no longer has what was asked says so, from Play and the ⋮ as from its page;
// anything else, and another source, is the plain note.
func TestSourceNoAnswer(t *testing.T) {
	qb := &server{Name: "Qobuz", Kind: kindService, sv: qobuzOf(nil)}
	withdrawn := &smapiFault{code: "Server.ServiceUnknownError", text: "404", status: http.StatusInternalServerError}
	if got := sourceNoAnswer(qb, "album:yrvnw0o8setua", withdrawn); got != goneNote("Qobuz", "album") {
		t.Errorf("withdrawn: %q", got)
	}
	if got := sourceNoAnswer(qb, "album:1", errors.New("timeout")); got != "Qobuz didn't answer: timeout." {
		t.Errorf("no answer: %q", got)
	}
	lib := &server{Name: "Music library", Kind: kindLibrary}
	if got := sourceNoAnswer(lib, "A:ALBUM/X", withdrawn); !strings.HasPrefix(got, "Music library didn't answer: ") {
		t.Errorf("library: %q", got)
	}
}

// TestRoomQuality: the highest rate a room's output takes picks the quality, above 96 kHz up to 24-bit 192 kHz, else
// up to 24-bit 96 kHz, over a quality an older SoPlay names; neither, or a rate that isn't one, is the service's own.
func TestRoomQuality(t *testing.T) {
	for _, c := range []struct{ rate, quality, want string }{
		{"384000", "", "27"}, {"192000", "", "27"}, {"176400", "", "27"}, {"96000", "", "7"}, {"48000", "", "7"},
		{"96000", "27", "7"}, {"", "27", "27"}, {"", "7", "7"}, {"", "", ""}, {"x", "", ""}, {"0", "", ""},
	} {
		h := http.Header{}
		if c.rate != "" {
			h.Set("X-Deck-Rate", c.rate)
		}
		if c.quality != "" {
			h.Set("X-Deck-Quality", c.quality)
		}
		if got := roomQuality(h); got != c.want {
			t.Errorf("rate %q, quality %q: %q, want %q", c.rate, c.quality, got, c.want)
		}
	}
}

// TestSpotifyNeedsSonos: Spotify, which only a Sonos speaker plays, is a source while Deck has the speakers'
// favorites, and gone with no speaker, as the Music library is; Qobuz, which Deck signs in to itself, either way.
func TestSpotifyNeedsSonos(t *testing.T) {
	h := newHousehold()
	close(h.ready)
	w := newWeb(h, testStore(t), pollDefault)
	if err := w.st.update(func(s *settings) {
		s.Spotify = &serviceLogin{Service: 9, URI: "https://spotify.example/sonos", Household: "Sonos_H", Device: "D",
			Token: "t", Key: "k"}
		s.Qobuz = &serviceLogin{Service: 31, URI: "https://www.qobuz.com/api.xml/0.3/sonos", Household: "SoDeck_H",
			Device: "SoDeck_H", Token: "t", Key: "k"}
	}); err != nil {
		t.Fatal(err)
	}
	sources := func() []string {
		var out []string
		for _, s := range h.snapshot(t.Context(), 0).Servers {
			if s.Kind == kindService {
				out = append(out, s.Slug)
			}
		}
		return out
	}
	cards := func() (spotify, qobuz bool) {
		rec := httptest.NewRecorder()
		w.settings(rec, httptest.NewRequest(http.MethodGet, "http://192.168.8.147:8788/settings", nil))
		page := rec.Body.String()
		return strings.Contains(page, `id="spotify"`), strings.Contains(page, `id="qobuz"`)
	}
	if got := sources(); !slices.Equal(got, []string{"qobuz"}) {
		t.Errorf("no speaker: %q", got)
	}
	if spotify, qobuz := cards(); spotify || !qobuz {
		t.Errorf("no speaker, Settings' cards: Spotify %v, Qobuz %v", spotify, qobuz)
	}
	h.mu.Lock()
	h.player, h.favorites = "192.168.8.10:1400", &server{Name: "Favorites", Kind: kindFavorites, Host: "192.168.8.10:1400",
		Control: "http://192.168.8.10:1400/MediaServer/ContentDirectory/Control"}
	h.mu.Unlock()
	if got := sources(); !slices.Equal(got, []string{"spotify", "qobuz"}) {
		t.Errorf("with a speaker: %q", got)
	}
	if spotify, qobuz := cards(); !spotify || !qobuz {
		t.Errorf("with a speaker, Settings' cards: Spotify %v, Qobuz %v", spotify, qobuz)
	}
}
