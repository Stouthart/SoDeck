package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

func TestDSDAlternative(t *testing.T) {
	for _, rate := range []int{48000, 192000} {
		doc := `<DIDL-Lite><item id="1"><res protocolInfo="http-get:*:audio/x-dsf:*" sampleFrequency="2822400">http://s/a.dsf</res>` +
			`<res protocolInfo="http-get:*:audio/flac:*" sampleFrequency="` + strconv.Itoa(rate) + `">http://s/a.flac</res></item></DIDL-Lite>`
		es := parseDIDL(doc, func(u string) string { return u })
		anyRate(roomContext(t.Context(), room{Lone: true}), es)
		if !es[0].Playable() || es[0].TooHigh() || es[0].Res.URL != "http://s/a.flac" {
			t.Errorf("%d Hz alternative: playable=%v, selected=%+v", rate, es[0].Playable(), es[0].Res)
		}
		if md := trackDIDL(es[0]); strings.Contains(md, "a.dsf") || !strings.Contains(md, "a.flac") {
			t.Errorf("queued metadata names the wrong resource: %s", md)
		}
	}
}

func TestDSDWarningAndSharedFile(t *testing.T) {
	w := &web{files: &shares{folders: map[string]string{"music": "/test/music"}, own: func(string) bool { return true }}}
	ctx := w.forRoom(t.Context(), httptest.NewRequest("GET", "http://deck/music-library", nil), room{Lone: true})
	for _, link := range []string{"http://s/a.dff", "x-file-cifs://192.0.2.1/music/a.dsf"} {
		es := []entry{{Title: "Track", Res: &res{URL: link}}}
		anyRate(ctx, es)
		ownFiles(ctx, es)
		v := view{Entries: es, Here: "/server"}
		it := v.items("row")[0]
		if it.Playable || !it.TooHigh || it.Format != "DSD" {
			t.Errorf("%s: playable=%v, warning=%q, resource=%+v", link, it.Playable, it.Format, es[0].Res)
		}
	}
}

func TestDSDFavoriteMetadata(t *testing.T) {
	player, _, _ := newFakeHouse(t)
	meta := func(uri, protocol, rate string) string {
		return `<DIDL-Lite><item><res protocolInfo="` + protocol + `" sampleFrequency="` + rate + `">` + uri +
			`</res><res protocolInfo="http-get:*:audio/flac:*">http://s/other</res></item></DIDL-Lite>`
	}
	for _, c := range []struct {
		f   favorite
		dsd bool
	}{
		{favorite{URI: "http://s/a.dsf"}, true},
		{favorite{URI: "http://s/a", Meta: meta("http://s/a", "http-get:*:audio/dsd:*", "0")}, true},
		{favorite{URI: "http://s/a%20b", Meta: meta("http://s/a b", "http-get:*:audio/dsd:*", "0")}, true},
		{favorite{URI: "http://s/a", Meta: meta("http://s/a", "http-get:*:*:*", "2822400")}, true},
		{favorite{URI: "http://s/a", Meta: meta("http://s/a", "http-get:*:audio/dsd:*", "unknown")}, true},
		{favorite{URI: "http://s/other", Meta: meta("http://s/a", "http-get:*:audio/dsd:*", "2822400")}, false},
		{favorite{URI: "http://s/a", Meta: meta("http://s/a", "http-get:*:audio/flac:*", "192000")}, false},
	} {
		doc := `<DIDL-Lite><item id="FV:2/1"><res>` + esc(c.f.URI) + `</res><resMD>` + esc(c.f.Meta) +
			`</resMD></item></DIDL-Lite>`
		es := parseFavorites(doc, "http://127.0.0.1/control", func(string) bool { return true })
		if len(es) != 1 {
			t.Fatalf("favorite did not parse: %s", doc)
		}
		if !es[0].Playable() || es[0].TooHigh() {
			t.Error("Sonos favorite behavior changed")
		}
		anyRate(roomContext(t.Context(), room{Lone: true}), es)
		if es[0].Playable() == c.dsd || es[0].TooHigh() != c.dsd {
			t.Errorf("%+v: playable=%v, warning=%v", c.f, es[0].Playable(), es[0].TooHigh())
		}
		if c.dsd {
			g := room{ID: "DSD_TEST", Host: player.host, Lone: true}
			if err := playFavorite(t.Context(), g, c.f, always); upnpCode(err) != notHere || !strings.Contains(reason(g, err), "DSD") {
				t.Errorf("DSD favorite was not held back: %v", err)
			}
			if writes := player.took(); writes != "" {
				t.Errorf("DSD favorite changed the room: %s", writes)
			}
		}
	}
}

func TestDSDFavoritePageAndPlay(t *testing.T) {
	f, app, h := newFakeHouse(t)
	f.favs["FV:2/1"] = "http://192.0.2.1/a.dsf"
	g := room{ID: "PHONE", Name: "Phone", Own: f.host, Host: f.host, Lone: true}
	h.lone = []room{g}
	h.favorites = &server{Name: "Favorites", Kind: kindFavorites, Host: f.host, Control: "http://" + f.host + "/control"}
	for _, order := range []string{"custom", "title"} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.AddCookie(&http.Cookie{Name: "room", Value: g.ID})
		r.AddCookie(&http.Cookie{Name: "order-items", Value: order})
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, r)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `<span class="why">DSD</span>`) ||
			strings.Contains(rec.Body.String(), `form="fav" name="id" value="FV:2/1"`) {
			t.Errorf("%s favorites: status=%d, DSD favorite is not visibly held back", order, rec.Code)
		}
	}
	f.took()
	rec := post(app, "/play/favorite", g.ID, url.Values{"id": {"FV:2/1"}, "back": {"/"}})
	note, _ := cookie(rec, "note")
	note, _ = url.QueryUnescape(note)
	if !strings.Contains(note, "DSD") {
		t.Errorf("favorite refusal: %q", note)
	}
	if writes := f.took(); writes != "" {
		t.Errorf("DSD favorite changed the room: %s", writes)
	}
}

// TestDSD: a room on its own (Any) plays a file at any rate but no DSD, which Android has no reader for; a Sonos room
// is held to maxHz as before.
func TestDSD(t *testing.T) {
	track := func(url, protocol string, hz int, any bool) entry {
		return entry{Title: "T", Res: &res{URL: url, ProtocolInfo: protocol, Hz: hz}, Any: any}
	}
	for name, c := range map[string]struct {
		e                  entry
		dsd, play, tooHigh bool
	}{
		"hi-res FLAC, room on its own":  {track("http://s/a.flac", "http-get:*:audio/flac:*", 192000, true), false, true, false},
		"DSF by its rate":               {track("http://s/a.dsf", "http-get:*:audio/x-dsf:*", 2822400, true), true, false, true},
		"DSF with no rate, by its type": {track("http://s/a", "http-get:*:audio/x-dsf:*", 0, true), true, false, true},
		"DFF by its extension":          {track("http://s/a.DFF?x=1", "http-get:*:*:*", 0, true), true, false, true},
		"DSD by a type that says dsd":   {track("http://s/a", "http-get:*:audio/dsd:*", 0, true), true, false, true},
		"plain FLAC, room on its own":   {track("http://s/a.flac", "http-get:*:audio/flac:*", 44100, true), false, true, false},
		"hi-res FLAC, Sonos room":       {track("http://s/a.flac", "http-get:*:audio/flac:*", 96000, false), false, false, true},
		"plain FLAC, Sonos room":        {track("http://s/a.flac", "http-get:*:audio/flac:*", 44100, false), false, true, false},
		"DSF by its rate, Sonos room":   {track("http://s/a.dsf", "http-get:*:audio/x-dsf:*", 2822400, false), true, false, true},
		"a container is no DSD":         {entry{Container: true, Res: &res{URL: "http://s/a.dsf"}, Any: true}, false, true, false}, // as before: a container with a link counts as playable
	} {
		if got := c.e.dsd(); got != c.dsd {
			t.Errorf("%s: dsd %v, want %v", name, got, c.dsd)
		}
		if got := c.e.Playable(); got != c.play {
			t.Errorf("%s: playable %v, want %v", name, got, c.play)
		}
		if got := c.e.TooHigh(); got != c.tooHigh {
			t.Errorf("%s: too high %v, want %v", name, got, c.tooHigh)
		}
	}
}
