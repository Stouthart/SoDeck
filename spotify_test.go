package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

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
	p := spotifyPage([]byte(reply), "root", 9, 2)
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
	if id, uri, ok := spotifyService(list); !ok || id != 9 || uri != "https://spotify-v5.ws.sonos.com/smapi" {
		t.Errorf("service %d %q %v", id, uri, ok)
	}
	if _, _, ok := spotifyService(strings.ReplaceAll(list, "sonos.com", "sonos.com.evil.example")); ok {
		t.Error("a service off sonos.com taken")
	}
	// Spotify's image host, with sonos.com in the path: the old check took it, as one of Deck's internet hosts with
	// "sonos.com" somewhere in the address, and would have sent the sign-in there.
	if _, _, ok := spotifyService(strings.ReplaceAll(list, "spotify-v5.ws.sonos.com", "i.scdn.co/sonos.com")); ok {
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

func TestSpotifyLinkTimeout(t *testing.T) {
	old := internet
	defer func() { internet = old }()
	for _, replaced := range []bool{false, true} {
		t.Run(map[bool]string{false: "expired", true: "replaced"}[replaced], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), linkEvery+time.Second)
				defer cancel()
				l := &spotifyLink{URL: "old page", uri: "https://spotify-v5.ws.sonos.com/smapi", cancel: cancel}
				sp := &spotify{pending: l}
				asked := false
				internet = &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
					asked = true
					if replaced {
						sp.mu.Lock()
						sp.pending = &spotifyLink{URL: "new page", cancel: func() {}}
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

// TestSpotifyHeart: a queued Spotify track and the Sonos app's saved one match by their id, however their escapes
// are written; it's saved as the Sonos app saves one, with the household's account in the service's tag.
func TestSpotifyHeart(t *testing.T) {
	queued := "x-sonos-spotify:spotify%3atrack%3a0iASDY9Yk0u77K6lrRq8tt?sid=9&flags=8232&sn=2"
	saved := "x-sonos-spotify:spotify%3Atrack%3A0iASDY9Yk0u77K6lrRq8tt?sid=9&flags=8232&sn=2"
	if favKey(queued) != favKey(saved) {
		t.Errorf("keys %q %q", favKey(queued), favKey(saved))
	}
	d := spotifyFav(queued, "Euphrates", "http://192.168.8.10:1400/getaa?s=1&u=x", "cc4aaf16")
	for _, want := range []string{esc(saved), "<r:description>Spotify</r:description>", spotifyProtocol,
		esc(`id="10032028spotify%3Atrack%3A0iASDY9Yk0u77K6lrRq8tt"`), "SA_RINCON2311_X_#Svc2311-cc4aaf16-Token"} {
		if !strings.Contains(d, want) {
			t.Errorf("saved favorite lacks %q:\n%s", want, d)
		}
	}
	if spotifyFav("x-sonos-vli:RINCON_X:2,spotify:abc", "Spotify", "", "0") != "" {
		t.Error("Spotify Connect saved as a favorite")
	}
	if m := spotifyTag.FindStringSubmatch("<desc>SA_RINCON2311_X_#Svc2311-cc4aaf16-Token</desc>"); m == nil || m[3] != "cc4aaf16" {
		t.Errorf("account %v", m)
	}
}

// TestSpotifySignIns: a request under way while Spotify is unlinked and linked again (here, another account) keeps
// nothing for the new sign-in: not the level it read, nor a refused token's unlink, which would undo the new one;
// nor does a refusal of a token renewed meanwhile unlink the renewed one.
func TestSpotifySignIns(t *testing.T) {
	var during func() // what happens while the service answers
	fault := ""
	srv := httptest.NewTLSServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body)
		if during != nil {
			during()
		}
		if fault != "" {
			rw.WriteHeader(http.StatusInternalServerError)
			rw.Write([]byte(`<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><s:Fault>` +
				`<faultcode>s:` + fault + `</faultcode></s:Fault></s:Body></s:Envelope>`))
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
	sp := &spotify{st: st}
	login := func(token string) *spotifyLogin {
		return &spotifyLogin{Service: 9, URI: "https://spotify-v5.ws.sonos.com/smapi", Household: "Sonos_H",
			Device: "D", Token: token, Key: "k"}
	}
	relink := func(token string) { // as a sign-in from Settings does: unlinked, then linked again
		sp.unlink()
		l := &spotifyLink{cancel: func() {}}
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
		sp.still(l, func(k *spotifyLogin) { k.Token = "c2" })
	}
	sp.call(t.Context(), "getMetadata", "")
	if l, ok := sp.login(); !ok || l.Token != "c2" {
		t.Errorf("the sign-in after a refusal for the token before its renewal: %+v, %v", l, ok)
	}
	if _, _, err := sp.call(t.Context(), "getMetadata", ""); err != errUnlinked || sp.linked() {
		t.Errorf("refused for the sign-in kept: %v, linked %v", err, sp.linked())
	}
}
